package openai

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/store/document"
)

// codexFields are the only top-level fields the Codex backend accepts; any
// other makes it refuse the whole request.
var codexFields = map[string]bool{
	"model": true, "input": true, "instructions": true, "tools": true, "tool_choice": true, "stream": true,
	"store": true, "reasoning": true, "service_tier": true, "include": true, "prompt_cache_key": true,
	"client_metadata": true, "text": true, "parallel_tool_calls": true,
}

const (
	liteHeader      = "x-openai-internal-codex-responses-lite"
	capacityMessage = "Selected model is at capacity. Please try a different model."
	busyMessage     = "The upstream is overloaded. Please try again."
)

// Codex shapes a Responses body for the ChatGPT Codex backend and watches the
// start of its answer for errors that arrive inside a 200. It holds no state
// between requests: everything a call needs is in its Request.
type Codex struct {
	Default *executor.Default
	// PeekIdle ends the look at the start of an answer when no byte arrives for
	// this long, so a quiet upstream is the stream timers' business. Zero is no
	// bound.
	PeekIdle time.Duration
	// JSONIdle is the shorter bound for a call whose client reads one JSON
	// answer. Zero leaves PeekIdle.
	JSONIdle time.Duration
	// FirstEvent is how long a stream may take to begin.
	FirstEvent time.Duration
}

// peekIdle is how long the start of an answer may stay quiet: the shorter of
// the two bounds when the client waits on a single JSON reply.
func (c *Codex) peekIdle(buffered bool) time.Duration {
	if buffered && c.JSONIdle > 0 && (c.PeekIdle <= 0 || c.JSONIdle < c.PeekIdle) {
		return c.JSONIdle
	}
	return c.PeekIdle
}

// startWait is how long an answer that names no type may take to begin: a
// streaming client gets the longer of the two stream bounds, so a slow first
// event is not cut by the shorter silence bound. Zero is no bound.
func (c *Codex) startWait(buffered bool) time.Duration {
	idle := c.peekIdle(buffered)
	if buffered || idle <= 0 {
		return idle
	}
	return max(idle, c.FirstEvent)
}

// Execute sends one call.
func (c *Codex) Execute(ctx context.Context, req executor.Request) (executor.Response, error) {
	if req.Key == "" {
		return executor.Response{}, executor.ErrNoCredential
	}
	body, lite := shapeCodex(req)
	req.Body = body
	if req.Compact {
		req.URL = addPath(req.URL, "/compact")
	}
	if lite && req.Auth != nil {
		a := *req.Auth
		a.Headers = executor.WithHeaders(a.Headers, map[string]string{liteHeader: "true"})
		req.Auth = &a
	}
	rule := c.busyRule(req)
	recovered := false
	for attempt := 0; ; attempt++ {
		resp, err := c.Default.Execute(ctx, req)
		if err != nil {
			return resp, err
		}
		if resp.Status == http.StatusBadRequest && !req.Compact && !recovered && hasEncryptedReasoning(req.Body) {
			raw := executor.FailedBody(resp)
			if rejectedReasoning(resp.Status, raw) {
				recovered = true
				req.Body = withoutEncryptedReasoning(req.Body)
				attempt--
				continue
			}
			return executor.ReplyWith(resp, resp.Status, raw, "application/json"), nil
		}
		verdict, rest := peekClean, resp.Body
		if resp.Status >= 200 && resp.Status <= 299 && resp.Header.Get("Content-Type") == "" {
			if resp, verdict, err = nameType(ctx, resp, c.startWait(req.Buffered), c.peekIdle(req.Buffered), executor.MaxAnswer); err != nil {
				return executor.Response{}, err
			}
		}
		if verdict == peekClean {
			if resp.Status < 200 || resp.Status > 299 || !executor.IsEventStream(resp.Header) {
				return resp, nil
			}
			// The handshake is held for any number of accounts: releasing it would
			// commit a 200, and an overload that follows would reach the client as an
			// empty answer instead of a refusal the router can retry or fail over.
			verdict, rest = peekStreamMode(ctx, resp.Body, c.peekIdle(req.Buffered))
		}
		switch verdict {
		case peekClean:
			resp.Body = rest
			return resp, nil
		case peekFull:
			return failureResponse(capacityMessage), nil
		case peekRejected:
			// The look that refused it closed the body and returned none.
			if !req.Compact && !recovered && ctx.Err() == nil && hasEncryptedReasoning(req.Body) {
				recovered = true
				req.Body = withoutEncryptedReasoning(req.Body)
				attempt--
				continue
			}
			return rejectedResponse(), nil
		}
		// A refusal before any output says nothing about this account's data: a
		// rate limit or an overload is another account's to serve, so it leaves as
		// a 503 the pipeline rotates on rather than a retry here.
		if req.MoreAccounts {
			return failureResponse(busyMessage), nil
		}
		if attempt >= rule.Attempts {
			return failureResponse(busyMessage), nil
		}
		if err := executor.Wait(ctx, rule.Backoff(), c.Default.Sleep); err != nil {
			return executor.Response{}, err
		}
	}
}

// busyRule is the 503 rule in force for this provider: an overloaded answer
// inside a 200 means the same as a 503 status.
func (c *Codex) busyRule(req executor.Request) executor.Rule {
	return c.Default.RetryRules(req.Entry)[http.StatusServiceUnavailable]
}

// failureResponse is the 503 the pipeline sees in place of an answer that was
// an error under a 200 status. The text is fixed: what the upstream said is
// never kept.
func failureResponse(msg string) executor.Response {
	body := `{"error":{"message":` + document.Encode(msg) + `,"type":"server_error","code":"service_unavailable"}}`
	return executor.Response{
		Status: http.StatusServiceUnavailable,
		Header: http.Header{"Content-Type": {"application/json"}},
		Body:   io.NopCloser(strings.NewReader(body)),
	}
}

func addPath(target, suffix string) string {
	path, query, hasQuery := strings.Cut(target, "?")
	path = strings.TrimRight(path, "/") + suffix
	if hasQuery {
		return path + "?" + query
	}
	return path
}

// shapeCodex turns the Responses body the codec wrote into the one Codex
// accepts, and says whether it is a Lite request.
func shapeCodex(req executor.Request) (body []byte, lite bool) {
	b := req.Body
	b = executor.SetValue(b, "stream", true)
	b = executor.SetValue(b, "store", false)

	b, names := flattenTools(b, stripUnicodePatterns, "")
	b = fixToolChoice(b, names)

	lite = req.Spec.Lite && !hasWebSearch(b)
	if strings.TrimSpace(gjson.GetBytes(b, "instructions").String()) == "" {
		b = executor.SetValue(b, "instructions", executor.Instruction("codex"))
	}
	b = cacheKey(b, req.Session)
	b = dropForeignReasoning(b)

	b = codexReasoning(b, req.Levels, lite)
	b = codexServiceTier(b)
	if lite {
		b = liteBody(b)
	} else {
		b = executor.Remove(b, "parallel_tool_calls")
	}
	return keepOnly(b, codexFields), lite
}

// rejectedReasoning reports an answer that refused an encrypted reasoning item.
func rejectedReasoning(status int, raw []byte) bool {
	if status != http.StatusBadRequest {
		return false
	}
	low := bytes.ToLower(raw)
	if bytes.Contains(low, []byte("invalid_encrypted_content")) {
		return true
	}
	if !bytes.Contains(low, []byte("encrypted")) {
		return false
	}
	return bytes.Contains(low, []byte("could not be verified")) ||
		bytes.Contains(low, []byte("could not be decrypted")) ||
		bytes.Contains(low, []byte("was not issued to this caller"))
}

// withoutEncryptedReasoning removes reasoning items carrying encrypted_content.
func withoutEncryptedReasoning(body []byte) []byte {
	input := gjson.GetBytes(body, "input")
	if !input.IsArray() {
		return body
	}
	var out []string
	removed := false
	for _, it := range input.Array() {
		if it.Get("type").String() == "reasoning" && it.Get("encrypted_content").Exists() {
			removed = true
			continue
		}
		out = append(out, it.Raw)
	}
	if !removed {
		return body
	}
	return executor.SetRaw(body, "input", "["+strings.Join(out, ",")+"]")
}

// hasEncryptedReasoning reports a body that carries a reasoning item with a blob.
func hasEncryptedReasoning(body []byte) bool {
	for _, it := range gjson.GetBytes(body, "input").Array() {
		if it.Get("type").String() == "reasoning" && it.Get("encrypted_content").Type == gjson.String && it.Get("encrypted_content").String() != "" {
			return true
		}
	}
	return false
}

// rejectedResponse is the 400 the pipeline sees when the reasoning retry was
// already used or not possible.
func rejectedResponse() executor.Response {
	body := `{"error":{"message":"reasoning could not be replayed","type":"invalid_request_error","code":"invalid_encrypted_content"}}`
	return executor.Response{
		Status: http.StatusBadRequest,
		Header: http.Header{"Content-Type": {"application/json"}},
		Body:   io.NopCloser(strings.NewReader(body)),
	}
}

// codexSealed starts every reasoning blob Codex issues.
const codexSealed = "gAAAA"

// dropForeignReasoning removes the reasoning blobs another backend sealed, which
// Codex refuses the whole request over. A summary stays without its blob.
func dropForeignReasoning(b []byte) []byte {
	input := gjson.GetBytes(b, "input")
	if !input.IsArray() {
		return b
	}
	items := input.Array()
	out := make([]string, 0, len(items))
	changed := false
	for _, it := range items {
		blob := it.Get("encrypted_content")
		if it.Get("type").String() != "reasoning" || blob.Type != gjson.String || strings.HasPrefix(blob.String(), codexSealed) {
			out = append(out, it.Raw)
			continue
		}
		changed = true
		if len(it.Get("summary").Array()) > 0 {
			bare, _ := sjson.Delete(it.Raw, "encrypted_content")
			out = append(out, bare)
		}
	}
	if !changed {
		return b
	}
	return executor.SetRaw(b, "input", "["+strings.Join(out, ",")+"]")
}

// cacheKey makes the keyed session the backend's cache key. A key the client
// chose is never sent: it would let one tenant pick the cache another's
// conversation reads.
func cacheKey(b []byte, session string) []byte {
	if session == "" {
		return executor.Remove(b, "prompt_cache_key")
	}
	return executor.SetValue(b, "prompt_cache_key", session)
}

func hasWebSearch(body []byte) bool {
	for _, t := range gjson.GetBytes(body, "tools").Array() {
		if t.Get("type").String() == "web_search" {
			return true
		}
	}
	return false
}

// codexReasoning sets the effort the backend takes. A client's choice stays
// when the model accepts it; otherwise it is moved to the nearest level the
// model has, and Lite models cannot do without reasoning.
func codexReasoning(b []byte, levels []string, lite bool) []byte {
	effort := gjson.GetBytes(b, "reasoning.effort").String()
	if effort == "" {
		effort = "low"
		if lite {
			effort = "medium"
		}
	}
	effort = normalizeEffort(effort, levels, lite)
	b = executor.SetValue(b, "reasoning.effort", effort)
	if lite {
		b = executor.SetValue(b, "reasoning.context", "all_turns")
		b = executor.Remove(b, "reasoning.summary")
	} else if gjson.GetBytes(b, "reasoning.summary").String() == "" {
		b = executor.SetValue(b, "reasoning.summary", "auto")
	}
	if effort != "none" {
		return withInclude(b, "reasoning.encrypted_content")
	}
	return executor.Remove(b, "include")
}

// withInclude adds value to the include list without dropping what the client
// asked for.
func withInclude(b []byte, value string) []byte {
	cur := gjson.GetBytes(b, "include")
	if !cur.IsArray() {
		return executor.SetRaw(b, "include", `["`+value+`"]`)
	}
	for _, v := range cur.Array() {
		if v.String() == value {
			return b
		}
	}
	items := make([]string, 0, len(cur.Array())+1)
	for _, v := range cur.Array() {
		items = append(items, v.Raw)
	}
	items = append(items, `"`+value+`"`)
	return executor.SetRaw(b, "include", "["+strings.Join(items, ",")+"]")
}

func normalizeEffort(v string, levels []string, lite bool) string {
	switch {
	case v == "persistent":
		// Codex manages long-running turns itself; the wire only takes the word
		// on models that list it.
		if slices.Contains(levels, "persistent") {
			return "disabled"
		}
		if lite {
			return "medium"
		}
		return "low"
	case slices.Contains(levels, v):
		return v
	case lite && (v == "none" || v == "minimal"):
		return "low"
	case v == "ultra" && slices.Contains(levels, "max"):
		return "max"
	case v == "max" || v == "ultra":
		return "xhigh"
	}
	return v
}

func codexServiceTier(b []byte) []byte {
	tier := gjson.GetBytes(b, "service_tier").String()
	switch tier {
	case "fast":
		return executor.SetValue(b, "service_tier", "priority")
	case "", "priority":
		return b
	}
	return executor.Remove(b, "service_tier")
}

// liteBody moves the tools and the instructions into the input, where a Lite
// model reads them, and empties the fields they came from.
func liteBody(b []byte) []byte {
	tools := gjson.GetBytes(b, "tools")
	toolsRaw := "[]"
	if tools.IsArray() {
		toolsRaw = tools.Raw
	}
	input := gjson.GetBytes(b, "input")
	var items bytes.Buffer
	items.Grow(len(toolsRaw) + len(input.Raw) + 256)
	items.WriteString(`[{"type":"additional_tools","role":"developer","tools":`)
	items.WriteString(toolsRaw)
	items.WriteByte('}')
	if ins := strings.TrimSpace(gjson.GetBytes(b, "instructions").String()); ins != "" {
		msg, _ := sjson.Set(`{"type":"message","role":"developer","content":[{"type":"input_text"}]}`, "content.0.text", ins)
		items.WriteByte(',')
		items.WriteString(msg)
	}
	if input.IsArray() {
		for _, it := range input.Array() {
			items.WriteByte(',')
			items.WriteString(it.Raw)
		}
	}
	items.WriteByte(']')
	b = executor.SetRaw(b, "input", items.String())
	b = executor.SetValue(b, "instructions", "")
	b = executor.SetRaw(b, "tools", "null")
	if !gjson.GetBytes(b, "tool_choice").Exists() {
		b = executor.SetValue(b, "tool_choice", "auto")
	}
	return executor.SetValue(b, "parallel_tool_calls", false)
}
