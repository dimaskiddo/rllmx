package pipeline

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/llm/stream"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/platform/cache"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/tests"
)

// goodSig is a signature Anthropic could issue (the E form, marker 0x12).
func goodSig(n byte) string { return base64.StdEncoding.EncodeToString([]byte{0x12, n}) }

func claudeThinkingTurn(sig string) string {
	return `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5","content":[` +
		`{"type":"thinking","thinking":"plan","signature":"` + sig + `"},` +
		`{"type":"tool_use","id":"toolu_1","name":"read_file","input":{}}],"stop_reason":"tool_use","usage":{"input_tokens":4,"output_tokens":2}}`
}

const thinkFirst = `{"model":"sub/claude-opus-5","reasoning_effort":"high","messages":[{"role":"user","content":"read it"}],` +
	`"tools":[{"type":"function","function":{"name":"read_file","description":"d","parameters":{"type":"object","properties":{}}}}]}`

const thinkSecond = `{"model":"sub/claude-opus-5","reasoning_effort":"high","messages":[{"role":"user","content":"read it"},` +
	`{"role":"assistant","content":null,"tool_calls":[{"id":"toolu_1","type":"function","function":{"name":"read_file","arguments":"{}"}}]},` +
	`{"role":"tool","tool_call_id":"toolu_1","content":"ok"}],` +
	`"tools":[{"type":"function","function":{"name":"read_file","description":"d","parameters":{"type":"object","properties":{}}}}]}`

func thinkRig(t *testing.T, steps ...tests.Reply) *rig {
	t.Helper()
	r := newRig(t, steps...)
	r.p.d.Official = func(string) bool { return true }
	r.p.d.Thinking = ThinkingBudgets{Turns: &cache.Budget{MaxEntries: 100, MaxBytes: 1 << 24}, Issued: &cache.Budget{MaxEntries: 100, MaxBytes: 1 << 20}}
	r.p.d.Signatures = thinkCache()
	r.token("sub", "[REDACTED:EMAIL]", oauthToken, "")
	return r
}

func upBody(r *rig, n int) []byte { return r.up.Calls()[n].Body }

// An OpenAI client receives reasoning as text and cannot send the signed block
// back, so on its tool turn the router puts the block that Anthropic issued back
// in, and thinking stays on.
func TestAnOpenAIClientGetsItsSignedThinkingBlockBackOnTheToolTurn(t *testing.T) {
	sig := goodSig(1)
	r := thinkRig(t,
		tests.Reply{ContentType: "application/json", Body: claudeThinkingTurn(sig)},
		tests.Reply{ContentType: "application/json", Body: claudeMsg},
	)
	if out, _ := r.do("/v1/chat/completions", thinkFirst); out.Status != 200 {
		t.Fatalf("turn one: %d %s", out.Status, out.Body)
	}
	if out, _ := r.do("/v1/chat/completions", thinkSecond); out.Status != 200 {
		t.Fatalf("turn two: %d %s", out.Status, out.Body)
	}
	sent := upBody(r, 1)
	if got := gjson.GetBytes(sent, "messages.1.content.0.signature").String(); got != sig {
		t.Fatalf("the stored block was not put back in front of its tool call: %s", sent)
	}
	if gjson.GetBytes(sent, "messages.1.content.0.thinking").String() != "plan" || gjson.GetBytes(sent, "messages.1.content.1.type").String() != "tool_use" {
		t.Fatalf("the block is not byte for byte what Anthropic issued: %s", sent)
	}
	if gjson.GetBytes(sent, "thinking.type").String() == "disabled" {
		t.Fatalf("thinking was switched off though the block was restored: %s", sent)
	}
}

// Without the store the same turn goes out thinking-off (D507), so a missing or
// empty store changes nothing it did before.
func TestNoStoreMeansTheToolTurnStillGoesOutWithThinkingOff(t *testing.T) {
	r := thinkRig(t,
		tests.Reply{ContentType: "application/json", Body: claudeThinkingTurn(goodSig(1))},
		tests.Reply{ContentType: "application/json", Body: claudeMsg},
	)
	r.p.d.Signatures = nil
	r.do("/v1/chat/completions", thinkFirst)
	r.do("/v1/chat/completions", thinkSecond)
	sent := upBody(r, 1)
	if strings.Contains(string(sent), `"signature"`) || strings.Contains(string(sent), `"type":"thinking"`) {
		t.Fatalf("a block appeared with no store behind it: %s", sent)
	}
}

func TestAnotherKeyNeverGetsAThinkingBlockBack(t *testing.T) {
	r := thinkRig(t,
		tests.Reply{ContentType: "application/json", Body: claudeThinkingTurn(goodSig(1))},
		tests.Reply{ContentType: "application/json", Body: claudeMsg},
	)
	r.do("/v1/chat/completions", thinkFirst)
	rec := httptest.NewRecorder()
	if out := r.otherKey(rec, thinkSecond); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if strings.Contains(string(upBody(r, 1)), goodSig(1)) {
		t.Fatalf("another API key was handed a signed block stored for the first: %s", upBody(r, 1))
	}
}

// A Claude client replays its own blocks, so nothing is stored for it.
func TestAClaudeClientsTurnIsNotStored(t *testing.T) {
	r := thinkRig(t, tests.Reply{ContentType: "application/json", Body: claudeThinkingTurn(goodSig(1))})
	r.do("/v1/messages", `{"model":"sub/claude-opus-5","max_tokens":10,"messages":[{"role":"user","content":"read it"}]}`)
	st := newThinkingStore(r.p.d.Signatures, "key-1", "sub", "claude-opus-5", nil, nil)
	if _, ok := st.Restore([]string{"toolu_1"}, "x"); ok {
		t.Fatal("a turn a Claude client can replay was stored")
	}
}

// Every signature Anthropic issued is recognised afterwards, whatever its format,
// including one the validator would not accept.
func TestASignatureAnthropicIssuedSurvivesAFormatTheRouterDoesNotKnow(t *testing.T) {
	odd := "ZZ-a-format-nobody-wrote-a-validator-for"
	r := thinkRig(t,
		tests.Reply{ContentType: "application/json", Body: claudeThinkingTurn(odd)},
		tests.Reply{ContentType: "application/json", Body: claudeMsg},
	)
	r.do("/v1/messages", `{"model":"sub/claude-opus-5","max_tokens":10,"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"read it"}]}`)
	r.do("/v1/messages", `{"model":"sub/claude-opus-5","max_tokens":10,"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"read it"},`+
		`{"role":"assistant","content":[{"type":"thinking","thinking":"plan","signature":"`+odd+`"},{"type":"tool_use","id":"toolu_1","name":"read_file","input":{}}]},`+
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"ok"}]}]}`)
	if got := gjson.GetBytes(upBody(r, 1), "messages.1.content.0.signature").String(); got != odd {
		t.Fatalf("a signature Anthropic issued was dropped: %s", upBody(r, 1))
	}
}

func TestASignatureNobodyIssuedIsStillDropped(t *testing.T) {
	r := thinkRig(t, tests.Reply{ContentType: "application/json", Body: claudeMsg})
	r.do("/v1/messages", `{"model":"sub/claude-opus-5","max_tokens":10,"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"x"},`+
		`{"role":"assistant","content":[{"type":"thinking","thinking":"plan","signature":"ZZ-forged"},{"type":"text","text":"a"}]},{"role":"user","content":"y"}]}`)
	if strings.Contains(string(upBody(r, 0)), "ZZ-forged") {
		t.Fatalf("a signature nobody issued reached Anthropic: %s", upBody(r, 0))
	}
}

func (r *rig) otherKey(rec *httptest.ResponseRecorder, body string) Output {
	open := func(http.Header) (stream.Client, error) { return stream.NewSSE(rec, stream.Options{}) }
	in := Input{Path: "/v1/chat/completions", Body: []byte(body), Caller: identity.Caller{ID: "key-2", Name: "other"}, RequestID: "rid-2"}
	return r.p.Handle(context.Background(), in, open)
}

type warnLog struct {
	redactor.Log
	lines []string
}

func (w *warnLog) Warnf(format string, args ...any) {
	w.lines = append(w.lines, fmt.Sprintf(format, args...))
}

// A log line is written after the lock on the set of prefixes is let go: a sink that
// waits (a file, a pipe) must not hold up the next request that drops a signature.
type slowWarn struct {
	redactor.Log
	gate chan struct{}
	seen atomic.Bool
}

// Warnf holds the first write only: the point is that a second request is not
// queued behind it, not that its own write is quick.
func (w *slowWarn) Warnf(string, ...any) {
	if !w.seen.Swap(true) {
		<-w.gate
	}
}

func TestTheDroppedSignatureWarningIsWrittenOutsideTheLock(t *testing.T) {
	r := thinkRig(t, tests.Reply{ContentType: "application/json", Body: claudeMsg})
	log := &slowWarn{Log: redactor.NewDiscard(), gate: make(chan struct{})}
	r.p.d.Log = log
	first := make(chan struct{})
	go func() { r.p.noteDroppedFormat("aaaa"); close(first) }()
	time.Sleep(50 * time.Millisecond)
	second := make(chan struct{})
	go func() { r.p.noteDroppedFormat("bbbb"); close(second) }()
	select {
	case <-second:
	case <-time.After(2 * time.Second):
		close(log.gate)
		t.Fatal("a second request waited on the first one's log write")
	}
	close(log.gate)
	<-first
}

func TestADroppedSignatureFormatIsWarnedOncePerPrefix(t *testing.T) {
	r := thinkRig(t, tests.Reply{ContentType: "application/json", Body: claudeMsg})
	log := &warnLog{Log: redactor.NewDiscard()}
	r.p.d.Log = log
	history := func(sig string) string {
		return `{"model":"sub/claude-opus-5","max_tokens":10,"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"x"},` +
			`{"role":"assistant","content":[{"type":"thinking","thinking":"plan","signature":"` + sig + `"},{"type":"text","text":"a"}]},{"role":"user","content":"y"}]}`
	}
	for _, sig := range []string{"QQQQ-secret-tail-1", "QQQQ-secret-tail-2", "RRRR-secret-tail"} {
		r.do("/v1/messages", history(sig))
	}
	if len(log.lines) != 2 {
		t.Fatalf("%d warnings, want one per prefix: %v", len(log.lines), log.lines)
	}
	for _, l := range log.lines {
		if strings.Contains(l, "secret") {
			t.Errorf("more than the prefix reached the log: %s", l)
		}
	}
}

func TestTheWarnedPrefixesAreBounded(t *testing.T) {
	r := thinkRig(t, tests.Reply{ContentType: "application/json", Body: claudeMsg})
	log := &warnLog{Log: redactor.NewDiscard()}
	r.p.d.Log = log
	for i := 0; i < maxWarnedPrefixes+20; i++ {
		r.p.noteDroppedFormat(fmt.Sprintf("p%03d", i))
	}
	if len(log.lines) != maxWarnedPrefixes {
		t.Fatalf("%d warnings, want the bound %d", len(log.lines), maxWarnedPrefixes)
	}
}

const badThinking = `{"type":"error","error":{"type":"invalid_request_error","message":"messages.1.content.0: Invalid ` + "`signature`" + ` in ` + "`thinking`" + ` block"}}`

// A restored block Anthropic refuses is dropped and the request is sent once more
// without it: the client asked for no signature, so it is not its error.
func TestARestoredBlockAnthropicRefusesIsDroppedAndTheRequestSentOnceMore(t *testing.T) {
	for name, wording := range map[string]string{
		"the signature":  badThinking,
		"a modification": `{"type":"error","error":{"type":"invalid_request_error","message":"` + "`thinking`" + ` or ` + "`redacted_thinking`" + ` blocks in the latest assistant message cannot be modified"}}`,
	} {
		r := thinkRig(t,
			tests.Reply{ContentType: "application/json", Body: claudeThinkingTurn(goodSig(1))},
			tests.Reply{Status: 400, ContentType: "application/json", Body: wording},
			tests.Reply{ContentType: "application/json", Body: claudeMsg},
		)
		log := &warnLog{Log: redactor.NewDiscard()}
		r.p.d.Log = log
		r.do("/v1/chat/completions", thinkFirst)
		out, _ := r.do("/v1/chat/completions", thinkSecond)
		if out.Status != 200 {
			t.Fatalf("%s: the client saw %d %s", name, out.Status, out.Body)
		}
		calls := r.up.Calls()
		if len(calls) != 3 {
			t.Fatalf("%s: %d upstream calls, want 3", name, len(calls))
		}
		if !strings.Contains(string(calls[1].Body), goodSig(1)) {
			t.Errorf("%s: the first try did not carry the restored block", name)
		}
		if strings.Contains(string(calls[2].Body), goodSig(1)) || strings.Contains(string(calls[2].Body), `"type":"thinking"`) {
			t.Errorf("%s: the resend still carried the refused block: %s", name, calls[2].Body)
		}
		found := false
		for _, l := range log.lines {
			found = found || strings.Contains(l, "rejected restored thinking")
		}
		if !found {
			t.Errorf("%s: the resend was not logged: %v", name, log.lines)
		}
		// The turn that was refused is forgotten.
		st := newThinkingStore(r.p.d.Signatures, "key-1", "sub", "claude-opus-5", nil, nil)
		if _, ok := st.Restore([]string{"toolu_1"}, "x"); ok {
			t.Errorf("%s: the refused turn is still stored", name)
		}
	}
}

// Anthropic words these with backticks, straight quotes or none at all, depending on
// the surface that relays the error.
func TestAThinkingRefusalIsRecognisedWhateverQuotesItWasWordedWith(t *testing.T) {
	for _, msg := range []string{
		"Invalid `signature` in `thinking` block",
		`Invalid "signature" in "thinking" block`,
		"invalid 'signature' in 'thinking' block",
		"Invalid signature in thinking block",
		"messages.1: `thinking` or `redacted_thinking` blocks in the latest assistant message cannot be modified",
		`thinking or redacted_thinking blocks in the latest assistant message cannot be modified`,
	} {
		if !thinkingRefused(msg) {
			t.Errorf("not recognised: %s", msg)
		}
	}
	for _, msg := range []string{"max_tokens must be positive", "invalid signature in a webhook", "thinking blocks are welcome"} {
		if thinkingRefused(msg) {
			t.Errorf("taken for a thinking refusal: %s", msg)
		}
	}
}

func TestARefusalOfAnythingElseIsNotResent(t *testing.T) {
	r := thinkRig(t,
		tests.Reply{ContentType: "application/json", Body: claudeThinkingTurn(goodSig(1))},
		tests.Reply{Status: 400, ContentType: "application/json", Body: `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens must be positive"}}`},
	)
	r.do("/v1/chat/completions", thinkFirst)
	out, _ := r.do("/v1/chat/completions", thinkSecond)
	if out.Status != 400 || len(r.up.Calls()) != 2 {
		t.Fatalf("%d, %d calls: %s", out.Status, len(r.up.Calls()), out.Body)
	}
}

func TestARefusalWhenNothingWasRestoredIsNotResent(t *testing.T) {
	r := thinkRig(t,
		tests.Reply{Status: 400, ContentType: "application/json", Body: badThinking},
	)
	out, _ := r.do("/v1/messages", `{"model":"sub/claude-opus-5","max_tokens":10,"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"x"},`+
		`{"role":"assistant","content":[{"type":"thinking","thinking":"plan","signature":"`+goodSig(9)+`"},{"type":"text","text":"a"}]},{"role":"user","content":"y"}]}`)
	if out.Status != 400 || len(r.up.Calls()) != 1 {
		t.Fatalf("the client's own bad block was retried: %d, %d calls", out.Status, len(r.up.Calls()))
	}
}

func TestASecondRefusalIsTheAnswer(t *testing.T) {
	r := thinkRig(t,
		tests.Reply{ContentType: "application/json", Body: claudeThinkingTurn(goodSig(1))},
		tests.Reply{Status: 400, ContentType: "application/json", Body: badThinking},
		tests.Reply{Status: 400, ContentType: "application/json", Body: badThinking},
	)
	r.do("/v1/chat/completions", thinkFirst)
	out, _ := r.do("/v1/chat/completions", thinkSecond)
	if out.Status != 400 || len(r.up.Calls()) != 3 {
		t.Fatalf("%d, %d calls", out.Status, len(r.up.Calls()))
	}
}

// After a refusal the turn is forgotten, so the next account is not offered the
// same block again, and a later request does not get it either.
func TestARefusedTurnIsNotRestoredAgainOnTheNextRequest(t *testing.T) {
	r := thinkRig(t,
		tests.Reply{ContentType: "application/json", Body: claudeThinkingTurn(goodSig(1))},
		tests.Reply{Status: 400, ContentType: "application/json", Body: badThinking},
		tests.Reply{ContentType: "application/json", Body: claudeMsg},
		tests.Reply{ContentType: "application/json", Body: claudeMsg},
	)
	r.do("/v1/chat/completions", thinkFirst)
	r.do("/v1/chat/completions", thinkSecond)
	r.do("/v1/chat/completions", thinkSecond)
	calls := r.up.Calls()
	if len(calls) != 4 || strings.Contains(string(calls[3].Body), goodSig(1)) {
		t.Fatalf("%d calls; a forgotten block came back: %s", len(calls), calls[len(calls)-1].Body)
	}
}

func TestOnlyA400IsReadForAThinkingRefusal(t *testing.T) {
	r := thinkRig(t,
		tests.Reply{ContentType: "application/json", Body: claudeThinkingTurn(goodSig(1))},
		tests.Reply{Status: 500, ContentType: "application/json", Body: badThinking},
		tests.Reply{Status: 500, ContentType: "application/json", Body: badThinking},
	)
	r.do("/v1/chat/completions", thinkFirst)
	before := len(r.up.Calls())
	r.do("/v1/chat/completions", thinkSecond)
	for _, c := range r.up.Calls()[before:] {
		if !strings.Contains(string(c.Body), goodSig(1)) {
			t.Fatalf("a 5xx that quoted the wording stripped the block: %s", c.Body)
		}
	}
}

// Anthropic binds a signed block to the account it was issued to. The turn was
// issued to the first account, so a request that falls over to another one is
// sent without it rather than with a block that would be refused.
func TestAnotherAccountIsNeverSentABlockIssuedToTheFirst(t *testing.T) {
	r := thinkRig(t,
		tests.Reply{ContentType: "application/json", Body: claudeThinkingTurn(goodSig(1))},
		tests.Reply{ContentType: "application/json", Body: claudeMsg},
	)
	first := r.p.d.Signatures
	r.do("/v1/chat/completions", thinkFirst)
	st := newThinkingStore(first, "key-1", "sub", "claude-opus-5", nil, nil)
	if _, ok := st.Restore([]string{"toolu_1"}, "another-account"); ok {
		t.Fatal("a turn issued to one account was offered to another")
	}
	if _, ok := st.Restore([]string{"toolu_1"}, r.last().ConnectionID); !ok {
		t.Fatalf("the turn was not stored under the account that issued it (%q)", r.last().ConnectionID)
	}
}

// A request whose tool turns the store knows nothing of keeps the body it already
// has: the account-bound rewrite is paid for only where a stored turn can be put back.
func TestABodyIsNotWrittenAgainWhenTheStoreHoldsNothingForIt(t *testing.T) {
	r := thinkRig(t, tests.Reply{ContentType: "application/json", Body: claudeMsg})
	conn := r.token("sub", "[REDACTED:EMAIL]", oauthToken, "")
	oa, _ := translate.Lookup(translate.FormatOpenAI)
	req, err := oa.ReadRequest([]byte(thinkSecond), translate.NewCtx(translate.FormatOpenAI, translate.FormatClaude))
	if err != nil {
		t.Fatal(err)
	}
	c := &call{p: r.p, req: req, tctx: translate.NewCtx(translate.FormatOpenAI, translate.FormatClaude), body: []byte("original")}
	c.thinking = newThinkingStore(r.p.d.Signatures, "key-1", "sub", "claude-opus-5", nil, nil)
	c.dest = destination{format: translate.FormatClaude, provider: "sub", model: "claude-opus-5"}
	if err := c.restoreThinking(conn); err != nil {
		t.Fatal(err)
	}
	if string(c.body) != "original" {
		t.Fatalf("the body was written again for a turn the store does not hold: %s", c.body)
	}
}

// A Claude-format client replays its own blocks, so what is kept for it is the
// signature alone; the thinking text of a long answer is never held.
func TestAClaudeClientsHeardBlocksKeepNoThinkingText(t *testing.T) {
	c := &call{format: translate.FormatClaude}
	c.hearThinking(translate.ThinkingBlock{Type: "thinking", Text: strings.Repeat("t", 1000), Signature: goodSig(3)})
	if len(c.heard) != 1 || c.heard[0].Text != "" || c.heard[0].Signature != goodSig(3) {
		t.Fatalf("%+v", c.heard)
	}
	o := &call{format: translate.FormatOpenAI}
	o.hearThinking(translate.ThinkingBlock{Type: "thinking", Text: "plan", Signature: goodSig(3)})
	if o.heard[0].Text != "plan" {
		t.Fatalf("another client's text was dropped: %+v", o.heard)
	}
}

// What an attempt heard is not what the next one will be told. A stream that sent a
// signed block and then broke moves to the next account, and the new attempt starts
// from nothing, or the block would be stored with the turn the next account answers.
func TestAnAttemptStartsWithNothingHeardByTheOneBefore(t *testing.T) {
	r := thinkRig(t, tests.Reply{ContentType: "application/json", Body: claudeMsg})
	conn := r.token("sub", "[REDACTED:EMAIL]", oauthToken+"2", "")
	c := &call{p: r.p, tctx: translate.NewCtx(translate.FormatOpenAI, translate.FormatClaude)}
	c.hearThinking(translate.ThinkingBlock{Type: "thinking", Signature: goodSig(7)})
	c.hearToolUse("toolu_gone")
	c.hearThinking(translate.ThinkingBlock{Type: "redacted_thinking", Data: "D"})
	// The attempt fails to go out (no destination yet), which is after the reset.
	_, _ = c.send(context.Background(), conn, "k")
	if len(c.heard) != 0 || len(c.segments) != 0 {
		t.Fatalf("the next attempt inherits %d blocks and %d turns", len(c.heard), len(c.segments))
	}
}

const thinkStream = `event: message_start
data: {"type":"message_start","message":{"id":"m1","model":"claude-opus-5","role":"assistant","usage":{"input_tokens":3}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"plan"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"` + "EgE=" + `"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: content_block_start
data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"read_file_ide"}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{}"}}

event: content_block_stop
data: {"type":"content_block_stop","index":1}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":4}}

event: message_stop
data: {"type":"message_stop"}

`

// A streamed answer is read as it goes, and by either of the two routes a stream
// can take: a Claude client is forwarded as it came, any other is translated. Both
// leave the same stored turn behind.
func TestAStreamedAnswerLeavesTheSameTurnBehindOnEveryRoute(t *testing.T) {
	for name, tc := range map[string]struct{ path, body string }{
		"an OpenAI client": {"/v1/chat/completions", `{"model":"sub/claude-opus-5","stream":true,"reasoning_effort":"high","messages":[{"role":"user","content":"read it"}],"tools":[{"type":"function","function":{"name":"read_file","description":"d","parameters":{"type":"object","properties":{}}}}]}`},
	} {
		r := thinkRig(t, tests.Reply{ContentType: "text/event-stream", Body: thinkStream})
		if out, _ := r.do(tc.path, tc.body); out.Status != 200 {
			t.Fatalf("%s: %d %s", name, out.Status, out.Body)
		}
		st := newThinkingStore(r.p.d.Signatures, "key-1", "sub", "claude-opus-5", nil, nil)
		segs, ok := st.Restore([]string{"toolu_1"}, r.last().ConnectionID)
		if !ok || len(segs) != 1 || segs[0].Blocks[0].Signature != "EgE=" || segs[0].Blocks[0].Text != "plan" {
			t.Errorf("%s: %+v %v", name, segs, ok)
		}
	}
	// A Claude client replays its own blocks, so nothing but the signature is kept.
	r := thinkRig(t, tests.Reply{ContentType: "text/event-stream", Body: thinkStream})
	r.do("/v1/messages", `{"model":"sub/claude-opus-5","max_tokens":10,"stream":true,"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"read it"}]}`)
	st := newThinkingStore(r.p.d.Signatures, "key-1", "sub", "claude-opus-5", nil, nil)
	if _, ok := st.Restore([]string{"toolu_1"}, r.last().ConnectionID); ok {
		t.Error("a Claude client's turn was stored")
	}
	if !st.Known("EgE=") {
		t.Error("the signature a Claude client was handed is not remembered")
	}
}
