package pipeline

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/gateway/account"
	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/llm/stream"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/file"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

// errNotOpen is what an error frame gets before the client's stream exists, so
// the pump does not count it as written.
var errNotOpen = errors.New("pipeline: the client stream is not open")

// maxAnswer bounds a buffered upstream answer.
const maxAnswer = executor.MaxAnswer

// respond turns a 2xx upstream answer into the client's answer. An answer that
// is not what was asked for (a page, an empty body, a broken stream before any
// byte) is the upstream's fault but not a verdict on the account, so it is
// answered 502 and nothing is locked or cleared.
func (c *call) respond(ctx context.Context, resp executor.Response) (Output, *accountFail) {
	kind := stream.KindOf(resp.Header.Get("Content-Type"))
	if c.compactJSON(kind) {
		return c.forwardCompact(ctx, resp)
	}
	if c.upStream && (kind == stream.KindSSE || kind == stream.KindNDJSON || kind == stream.KindEvents) {
		var src stream.Source = stream.NewReader(resp.Body)
		switch kind {
		case stream.KindNDJSON:
			src = stream.NewLines(resp.Body)
		case stream.KindEvents:
			src = stream.NewFrames(resp.Body, c.framesWire())
		}
		upFormat := c.dest.format
		if upFormat == translate.FormatOllama && kind == stream.KindSSE {
			upFormat = translate.FormatOpenAI
		}
		if c.clientStream {
			return c.relay(ctx, resp, src, upFormat)
		}
		return c.collect(ctx, resp, src, upFormat)
	}
	if c.clientStream || kind == stream.KindOther {
		return c.unexpected(resp, kind)
	}
	return c.buffered(ctx, resp)
}

// timers are the stream bounds in force for this call: the provider's own
// silence bound when its data sets one, else the shared value.
func (c *call) timers() stream.Timers {
	t := c.p.d.Timers
	if stall := c.dest.entry.Transport.Stall(); stall > 0 {
		t.Stall = stall
	}
	return t
}

// collectTimers are the waits for a stream that is read into one JSON answer.
// A Responses stream is held to the shorter idle, so a client that asked for no
// stream hears of a stalled upstream, and a combo moves on, sooner than the
// shared stall bound allows.
func (c *call) collectTimers() stream.Timers {
	t := c.timers()
	idle := c.p.d.ResponsesIdle
	if idle <= 0 || c.dest.format != translate.FormatResponses {
		return t
	}
	if t.FirstChunk <= 0 || idle < t.FirstChunk {
		t.FirstChunk = idle
	}
	if t.Stall <= 0 || idle < t.Stall {
		t.Stall = idle
	}
	return t
}

// framesWire is what a binary-framed answer carries. The executor knows, not
// the format: a Kiro request and a Claude request to another provider both go
// out in "claude", and only one of them frames its answer.
func (c *call) framesWire() stream.FramesWire {
	switch c.dest.entry.Executor {
	case upstream.ExecutorBedrock:
		return stream.FramesBedrockClaude
	case upstream.ExecutorBedrockXAI:
		return stream.FramesBedrockOpenAI
	}
	return stream.FramesKiro
}

// unexpected answers an upstream that sent a page, or JSON where a stream was
// asked for.
// unexpected answers an upstream that sent a page, or JSON where a stream was
// asked for. It is not the account's fault, so the request moves on without a
// lock and a combo reaches its next member.
func (c *call) unexpected(resp executor.Response, kind stream.Kind) (Output, *accountFail) {
	defer resp.Body.Close()
	msg := "The upstream did not send a stream"
	if kind == stream.KindOther {
		raw := file.ReadUpTo(resp.Body, executor.MaxErrorBody)
		msg = "The upstream returned an unexpected page"
		// A JSON body is the upstream's own error text, not a page's title.
		if t := bytes.TrimSpace(raw); len(t) == 0 || (t[0] != '{' && t[0] != '[') {
			if title := stream.PageTitle(raw); title != "" {
				msg += ": " + title
			}
		}
	}
	return c.fail(http.StatusBadGateway, "upstream_5xx", msg), &accountFail{
		status: http.StatusBadGateway, class: "upstream_5xx", text: msg, noReport: true,
	}
}

func (c *call) accept(ctx context.Context) {
	if c.p.d.Quota != nil && c.dest.provider == antigravityID {
		c.p.d.Quota.Succeeded(c.row.ConnectionID, c.dest.model)
	}
	if c.p.d.Health != nil {
		c.p.d.Health.Record(c.dest.provider, c.dest.model, true, time.Duration(c.row.TTFBMs)*time.Millisecond)
	}
	if err := c.p.d.Reporter.Succeed(ctx, c.row.ConnectionID, c.dest.model, c.attemptStart); err != nil && c.p.d.Log != nil {
		c.p.d.Log.Warnf("pipeline: clearing locks failed: %v", err)
	}
	c.learnVision(ctx)
}

// learnVision records a custom model that answered a turn carrying an image when
// the tables said nothing about its vision, so the next request orders it as
// one. A table's answer is never rewritten, and a built-in model has no row.
func (c *call) learnVision(ctx context.Context) {
	if c.p.d.Declarer == nil || c.req == nil || c.dest.provider == "" || !translate.DetectNeeds(c.req).Vision {
		return
	}
	if c.p.d.Caps.For(c.dest.provider, c.dest.model).VisionSet {
		return
	}
	on := true
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), learnBudget)
	defer cancel()
	found, err := c.p.d.Declarer.Remember(lctx, c.dest.provider, c.dest.model, upstream.Declared{Vision: &on})
	if err != nil {
		if c.p.d.Log != nil {
			c.p.d.Log.Warnf("pipeline: recording a learned capability failed: %v", err)
		}
		return
	}
	if found && c.p.d.Log != nil {
		c.p.d.Log.Infof("caps: %s/%s now reads images", logName(c.dest.provider), logName(c.dest.model))
	}
}

// learnBudget bounds the write that records a learned capability.
const learnBudget = 2 * time.Second

func (c *call) buffered(ctx context.Context, resp executor.Response) (Output, *accountFail) {
	raw, err := file.ReadCapped(resp.Body, c.p.d.MaxAnswer)
	_ = resp.Body.Close()
	if err != nil && !errors.Is(err, file.ErrTooLarge) {
		return c.readFailed(ctx)
	}
	if len(raw) == 0 || err != nil || (c.dest.format == translate.FormatResponses && !translate.ResponsesAnswer(raw)) {
		return c.fail(http.StatusBadGateway, "upstream_5xx", "The upstream sent no usable answer"), emptyAnswer
	}
	format := c.dest.format
	if format == translate.FormatOllama && gjson.GetBytes(raw, "choices.0.message").Exists() {
		format = translate.FormatOpenAI
	}
	up, ok := translate.Lookup(format)
	if !ok {
		return c.internal(ctx, errors.New("no codec for "+format)), nil
	}
	if c.dest.entry.Transport.Quirks.ClineEnvelope {
		raw = unwrapEnvelope(raw)
	}
	ans, err := up.ReadResponse(raw, c.tctx)
	if err != nil || !(hasContent(ans) || stream.Ended(ans.FinishReason)) {
		return c.fail(http.StatusBadGateway, "upstream_5xx", "The upstream sent no usable answer"), emptyAnswer
	}
	if ans.Usage.Prompt == 0 && ans.Usage.Completion == 0 {
		ans.Usage = stream.Estimate(len(c.body), len(ans.Message.Text())+len(ans.Message.Reasoning))
	}
	if c.native {
		return c.deliverRaw(ctx, ans, raw, resp.Header)
	}
	out, fail := c.deliver(ctx, ans)
	for k, v := range c.answerHeaders(resp.Header) {
		out.Header[k] = v
	}
	return out, fail
}

func (c *call) collect(ctx context.Context, resp executor.Response, src stream.Source, upFormat string) (Output, *accountFail) {
	got, err := stream.Collect(ctx, resp.Body, src, upFormat, c.tctx, c.collectTimers(), len(c.body))
	if err != nil {
		if ctx.Err() != nil {
			return c.readFailed(ctx)
		}
		return Output{}, streamFail(err)
	}
	ans := got.Response
	if !(hasContent(&ans) || stream.Ended(ans.FinishReason)) {
		return c.fail(http.StatusBadGateway, "upstream_5xx", "The upstream sent no usable answer"), emptyAnswer
	}
	return c.deliver(ctx, &ans)
}

// deliverRaw returns an accepted native Claude answer exactly as the upstream
// sent it. The body is parsed only for the usage row, a stored thinking block
// and the cache; a client that reads the upstream's own response fields and
// tool-use ids receives them unchanged.
func (c *call) deliverRaw(ctx context.Context, ans *translate.Response, raw []byte, header http.Header) (Output, *accountFail) {
	c.setUsage(ans.Usage)
	c.noteFiltered(ans.FinishReason)
	c.accept(ctx)
	c.rememberThinking()
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	for k, v := range c.answerHeaders(header) {
		h[k] = v
	}
	body := raw
	if c.stripInvisible(ctx) {
		body = text.StripInvisible(body)
	}
	if c.cacheKey != "" {
		c.remember(ans, body)
		h.Set(CacheHeader, cacheMiss)
		c.policyHeader(h)
	}
	return Output{Status: http.StatusOK, Header: h, Body: body}, nil
}

// deliver writes an accepted answer in the client's format and clears the
// account's locks.
func (c *call) deliver(ctx context.Context, ans *translate.Response) (Output, *accountFail) {
	if ans.Model == "" {
		ans.Model = c.dest.model
	}
	down, _ := translate.Lookup(c.format)
	if c.guardedAnswer() {
		c.guard.vault.RestoreResponse(ans)
	}
	body, err := down.WriteResponse(ans, c.tctx)
	if err != nil {
		return c.internal(ctx, err), nil
	}
	if c.stripInvisible(ctx) {
		body = text.StripInvisible(body)
	}
	c.setUsage(ans.Usage)
	c.noteFiltered(ans.FinishReason)
	c.accept(ctx)
	c.rememberThinking()
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	out := stream.AddClientBuffer(c.format, body)
	if c.cacheKey != "" {
		c.remember(ans, out)
		h.Set(CacheHeader, cacheMiss)
		c.policyHeader(h)
	}
	return Output{Status: http.StatusOK, Header: h, Body: out}, nil
}

func (c *call) readFailed(ctx context.Context) (Output, *accountFail) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return Output{}, &accountFail{status: http.StatusGatewayTimeout, class: "timeout", text: "The upstream did not answer in time"}
	}
	return c.closed(), nil
}

// emptyAnswer is the failure an answer with no content is, so a combo can move to
// its next member; a single-model request ends with it as it always did.
var emptyAnswer = &accountFail{status: http.StatusBadGateway, class: "upstream_5xx", text: "The upstream sent no usable answer", empty: true}

// filtered reports an answer the upstream's content filter ended. It is a served
// answer even with nothing in it: the same prompt would meet the same filter on
// the next account, so nothing is retried.
func filtered(finish string) bool { return finish == translate.FinishFilter }

func hasContent(r *translate.Response) bool {
	m := r.Message
	return len(m.Content) > 0 || len(m.ToolCalls) > 0 || m.Reasoning != ""
}

// noteFiltered records on the row that the upstream's filter ended the answer,
// so the log says why a 200 is short or empty.
func (c *call) noteFiltered(finish string) {
	if filtered(finish) && c.errClass == "" {
		c.errClass = classContentFilter
	}
}

// streamRefusal is a stream that ended on the upstream refusing this request. It
// is judged as a refusal before the stream opened is: the model did nothing
// wrong, so its breaker is not told.
func (c *call) streamRefusal(err error) bool {
	var named *stream.ChunkFailure
	if !errors.As(err, &named) {
		return false
	}
	return account.Classify(account.Input{Provider: c.dest.provider, Status: named.Status, Text: named.Reason}).RequestScoped
}

func streamFail(err error) *accountFail {
	return &accountFail{status: stream.Status(err), class: streamClass(err), text: stream.ReasonText(err)}
}

// logStreamBreak says who cut a stream that had already reached the client, so a
// 502 that was not our timer does not read as one.
func (c *call) logStreamBreak(res stream.Result) {
	if c.p.d.Log == nil {
		return
	}
	c.p.d.Log.Warnf("stream %s/%s broke after %dms · %d B · %s: %s",
		logName(c.dest.provider), logName(c.dest.model), c.p.d.Now().Sub(c.attemptStart).Milliseconds(),
		res.ContentLen, c.errClass, logName(res.Reason))
}

// relay streams the answer to the client. The client's stream is opened by the
// first frame, so an upstream that fails before sending anything can still be
// answered by the next account.
func (c *call) relay(ctx context.Context, resp executor.Response, src stream.Source, upFormat string) (Output, *accountFail) {
	if c.open == nil {
		_ = resp.Body.Close()
		return c.internal(ctx, errors.New("no way to open a stream")), nil
	}
	lc := &lazyClient{open: c.open, guard: c.firstToken, header: c.answerHeaders(resp.Header)}
	var client stream.Client = lc
	if c.stripInvisible(ctx) {
		client = stripClient{Client: lc}
	}
	keep := c.p.d.Keepalive
	if c.format == translate.FormatOllama {
		// NDJSON has no comment line, so a keepalive there would be a broken frame.
		keep = 0
	}
	onThinking, onToolUse := c.streamTap()
	res := stream.Run(ctx, stream.Job{
		Body: resp.Body, Source: src, UpstreamFormat: upFormat, ClientFormat: c.format, Ctx: c.tctx,
		Client: client, Timers: c.timers(), RequestBytes: len(c.body), Buffer: true, Now: c.p.d.Now,
		Keepalive:            keep,
		OpenWhenQuiet:        !c.mayFailover && !c.moreAccounts,
		Peek:                 c.peek(),
		Rewrite:              c.restoreEvent(),
		Restore:              c.guardRestore(),
		ReasoningAliasFields: c.dest.entry.Transport.Quirks.ReasoningAliasFields,
		OnThinking:           onThinking, OnToolUse: onToolUse,
	})
	if errors.Is(res.Err, stream.ErrClientGone) {
		c.setUsage(res.Usage)
		out := c.closed()
		if res.Usage.Prompt+res.Usage.Completion > 0 {
			// The upstream served and was paid for: the row must keep a status a
			// budget counts, with the reason in its class.
			c.rowStatus = http.StatusOK
		}
		return out, nil
	}
	if !lc.opened {
		if res.Err != nil {
			c.spendUsage(res.Usage)
			return Output{}, streamFail(res.Err)
		}
		return c.fail(http.StatusBadGateway, "upstream_5xx", "The upstream sent no usable answer"), emptyAnswer
	}
	c.setUsage(res.Usage)
	c.row.TTFBMs = res.TTFT.Milliseconds()
	if res.Err != nil {
		if c.p.d.Health != nil && !c.streamRefusal(res.Err) {
			c.p.d.Health.Record(c.dest.provider, c.dest.model, false, 0)
		}
		c.errClass = streamClass(res.Err)
		c.rowStatus = res.Status
		c.logStreamBreak(res)
		return Output{Status: http.StatusOK, Streamed: true}, nil
	}
	c.noteFiltered(res.Finish)
	if res.TTFT > 0 || stream.Ended(res.Finish) {
		c.accept(ctx)
		c.rememberThinking()
	}
	return Output{Status: http.StatusOK, Streamed: true}, nil
}

// peek is how long an answer is held before it carries content. Only a request
// another member or account can still answer gains the hold.
func (c *call) peek() time.Duration {
	if c.firstToken != nil {
		return c.firstToken.hold
	}
	if c.mayFailover || c.moreAccounts {
		return c.p.d.Peek
	}
	return 0
}

// stripClient removes the invisible characters a watermark uses from every frame
// and raw write on its way out.
type stripClient struct{ Client stream.Client }

func (s stripClient) Frame(f translate.Frame) error {
	f.Data = text.StripInvisible(f.Data)
	return s.Client.Frame(f)
}

func (s stripClient) Raw(b []byte) error {
	return s.Client.Raw(text.StripInvisible(b))
}

// Open passes the pump's request to open the stream through to the lazy client.
func (s stripClient) Open() error {
	if o, ok := s.Client.(stream.Opener); ok {
		return o.Open()
	}
	return nil
}

// stripInvisible is the watermark remover's answer half. A settings read that
// fails leaves the answer as it came.
func (c *call) stripInvisible(ctx context.Context) bool {
	if c.p == nil || c.p.d.Settings == nil {
		return false
	}
	doc, err := c.p.d.Settings.Effective(ctx)
	return err == nil && doc.Bool("watermarkStripEnabled", false)
}

// lazyClient opens the client's stream on the first frame. An error frame the
// pump offers before that is dropped: the pipeline turns the failure into a
// plain error response or a retry.
type lazyClient struct {
	open   Opener
	header http.Header
	client stream.Client
	opened bool
	err    error
	// guard is the combo member's first-token timer. Opening the stream commits
	// the answer, so it ends the timer, and a timer that has already fired keeps
	// the stream closed.
	guard *firstTokenGuard
}

func (l *lazyClient) start() error {
	if !l.opened {
		if l.guard.stop() {
			return errFirstToken
		}
		l.opened = true
		l.client, l.err = l.open(l.header)
	}
	return l.err
}

func (l *lazyClient) Frame(f translate.Frame) error {
	if err := l.start(); err != nil {
		return err
	}
	return l.client.Frame(f)
}

func (l *lazyClient) Raw(b []byte) error {
	if !l.opened || l.err != nil {
		return errNotOpen
	}
	return l.client.Raw(b)
}

// Open opens the client's stream before any frame, so a keepalive can reach a
// request with no failover left.
func (l *lazyClient) Open() error { return l.start() }

// restoreEvent undoes the disguise on a passthrough stream: the event that
// names a tool gets the client's name back. It is nil when the attempt renamed
// nothing, so an undisguised stream is forwarded byte for byte.
func (c *call) restoreEvent() func(event string, data []byte) []byte {
	if c.tctx.ToolName == nil {
		return nil
	}
	switch c.dest.format {
	case translate.FormatClaude:
		return func(_ string, data []byte) []byte {
			if gjson.GetBytes(data, "type").String() != "content_block_start" || gjson.GetBytes(data, "content_block.type").String() != "tool_use" {
				return data
			}
			name := gjson.GetBytes(data, "content_block.name").String()
			back := c.tctx.RestoreTool(name)
			if back == name {
				return data
			}
			out, err := sjson.SetBytes(data, "content_block.name", back)
			if err != nil {
				return data
			}
			return out
		}
	case translate.FormatOpenAI:
		return func(_ string, data []byte) []byte {
			if !bytes.Contains(data, []byte("tool_calls")) {
				return data
			}
			choices := gjson.GetBytes(data, "choices").Array()
			if len(choices) == 0 {
				return data
			}
			out := data
			for i := range choices {
				base := "choices." + strconv.Itoa(i) + ".delta.tool_calls"
				for j, tc := range gjson.GetBytes(data, base).Array() {
					name := tc.Get("function.name").String()
					back := c.tctx.RestoreTool(name)
					if back == name {
						continue
					}
					set, err := sjson.SetBytes(out, base+"."+strconv.Itoa(j)+".function.name", back)
					if err != nil {
						continue
					}
					out = set
				}
			}
			return out
		}
	case translate.FormatResponses:
		return func(_ string, data []byte) []byte {
			switch gjson.GetBytes(data, "type").String() {
			case "response.output_item.added", "response.output_item.done":
				return c.restoreItem(data, "item")
			case "response.completed", "response.done", "response.incomplete":
				out := data
				for i := range gjson.GetBytes(data, "response.output").Array() {
					out = c.restoreItem(out, "response.output."+strconv.Itoa(i))
				}
				return out
			}
			return data
		}
	}
	return nil
}

// restoreItem gives the client's name back to a Responses call item at path.
func (c *call) restoreItem(data []byte, path string) []byte {
	switch gjson.GetBytes(data, path+".type").String() {
	case "function_call", "custom_tool_call":
	default:
		return data
	}
	name := gjson.GetBytes(data, path+".name").String()
	back := c.tctx.RestoreTool(name)
	if back == name {
		return data
	}
	out, err := sjson.SetBytes(data, path+".name", back)
	if err != nil {
		return data
	}
	return out
}

// compactJSON is true for a context-compaction call to Codex that was answered
// with JSON. The call is sent as a stream, but the compaction route may answer
// with the compacted conversation in one piece.
func (c *call) compactJSON(kind stream.Kind) bool {
	return kind == stream.KindJSON && c.dest.entry.Executor == upstream.ExecutorCodex &&
		c.format == translate.FormatResponses && strings.HasSuffix(c.in.Path, "/compact")
}

// forwardCompact passes a compaction answer to the client as it came. Rebuilding
// it through the hub would drop the compaction items, which only the upstream
// knows how to read back. The usage is read for the row; the body is not kept.
func (c *call) forwardCompact(ctx context.Context, resp executor.Response) (Output, *accountFail) {
	raw, err := file.ReadCapped(resp.Body, c.p.d.MaxAnswer)
	_ = resp.Body.Close()
	if err != nil && !errors.Is(err, file.ErrTooLarge) {
		return c.readFailed(ctx)
	}
	if len(raw) == 0 || err != nil || !translate.ResponsesAnswer(raw) {
		return c.fail(http.StatusBadGateway, "upstream_5xx", "The upstream sent no usable answer"), emptyAnswer
	}
	if c.stripInvisible(ctx) {
		raw = text.StripInvisible(raw)
	}
	up, _ := translate.Lookup(c.dest.format)
	usage := stream.Estimate(len(c.body), len(raw))
	if ans, err := up.ReadResponse(raw, c.tctx); err == nil && (ans.Usage.Prompt > 0 || ans.Usage.Completion > 0) {
		usage = ans.Usage
	}
	c.setUsage(usage)
	c.accept(ctx)
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	return Output{Status: http.StatusOK, Header: h, Body: raw}, nil
}

// unwrapEnvelope returns the data of a {"success":true,"data":{...}} body, and
// any other body as it came. An error envelope never matches.
func unwrapEnvelope(raw []byte) []byte {
	if !gjson.ValidBytes(raw) {
		return raw
	}
	if ok := gjson.GetBytes(raw, "success"); ok.Type != gjson.True {
		return raw
	}
	if data := gjson.GetBytes(raw, "data"); data.IsObject() {
		return []byte(data.Raw)
	}
	return raw
}
