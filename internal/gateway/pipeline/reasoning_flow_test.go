package pipeline

import (
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/platform/cache"
	"github.com/dimaskiddo/rllmx/tests"
)

func reasoningRig(t *testing.T, steps ...tests.Reply) *rig {
	t.Helper()
	r := newRig(t, steps...)
	r.p.d.Thinking = ThinkingBudgets{Turns: &cache.Budget{MaxEntries: 100, MaxBytes: 1 << 24}, Issued: &cache.Budget{MaxEntries: 100, MaxBytes: 1 << 20}}
	r.p.d.Signatures = thinkCache()
	return r
}

const reasoningTools = `"tools":[{"type":"function","function":{"name":"read_file","description":"d","parameters":{"type":"object","properties":{}}}}]`

const reasoningFirst = `{"model":"wire/short","messages":[{"role":"user","content":"read it"}],` + reasoningTools + `}`

const reasoningSecond = `{"model":"wire/short","messages":[{"role":"user","content":"read it"},` +
	`{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{}"}}]},` +
	`{"role":"tool","tool_call_id":"call_1","content":"ok"}],` + reasoningTools + `}`

const wireToolTurn = `{"id":"chatcmpl-abc12345","object":"chat.completion","created":1,"model":"short","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":null,` +
	`"reasoning_content":"I should read the file","tool_calls":[{"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{}"}}]}}],"usage":{"prompt_tokens":4,"completion_tokens":2,"total_tokens":6}}`

// An OpenAI client drops reasoning_content between turns, and DeepSeek-style
// upstreams refuse the tool turn without it, so the router sends back what the
// model said.
func TestAnOpenAIClientGetsTheReasoningItsUpstreamGaveBackOnTheToolTurn(t *testing.T) {
	r := reasoningRig(t,
		tests.Reply{ContentType: "application/json", Body: wireToolTurn},
		tests.Reply{ContentType: "application/json", Body: wireToolTurn},
	)
	r.conn("wire", "k1")
	if out, _ := r.do("/v1/chat/completions", reasoningFirst); out.Status != 200 {
		t.Fatalf("turn one: %d %s", out.Status, out.Body)
	}
	if out, _ := r.do("/v1/chat/completions", reasoningSecond); out.Status != 200 {
		t.Fatalf("turn two: %d %s", out.Status, out.Body)
	}
	sent := r.up.Calls()[1].Body
	if got := gjson.GetBytes(sent, "messages.1.reasoning_content").String(); got != "I should read the file" {
		t.Fatalf("the reasoning was not put back: %s", sent)
	}
}

func TestAnotherKeyNeverGetsTheReasoningOfAnotherBack(t *testing.T) {
	r := reasoningRig(t,
		tests.Reply{ContentType: "application/json", Body: wireToolTurn},
		tests.Reply{ContentType: "application/json", Body: wireToolTurn},
	)
	r.conn("wire", "k1")
	if out, _ := r.do("/v1/chat/completions", reasoningFirst); out.Status != 200 {
		t.Fatalf("turn one: %d %s", out.Status, out.Body)
	}
	out := r.runAs(identity.Caller{ID: "key-2", Name: "other"}, "/v1/chat/completions", reasoningSecond)
	if out.Status != 200 {
		t.Fatalf("turn two: %d %s", out.Status, out.Body)
	}
	if got := gjson.GetBytes(r.up.Calls()[1].Body, "messages.1.reasoning_content").String(); strings.Contains(got, "read the file") {
		t.Fatalf("another key was handed reasoning it never received: %s", got)
	}
}

const codexToolTurn = "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r1\",\"model\":\"cm\"}}\n\n" +
	"event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"reasoning\",\"summary\":[{\"type\":\"summary_text\",\"text\":\"plan\"}],\"encrypted_content\":\"gAAAA-enc-1\"}}\n\n" +
	"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"item\":{\"type\":\"function_call\",\"id\":\"fc_1\",\"call_id\":\"call_1\",\"name\":\"read_file\",\"arguments\":\"\"}}\n\n" +
	"event: response.function_call_arguments.delta\ndata: {\"type\":\"response.function_call_arguments.delta\",\"item_id\":\"fc_1\",\"delta\":\"{}\"}\n\n" +
	"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"model\":\"cm\",\"status\":\"completed\",\"usage\":{\"input_tokens\":4,\"output_tokens\":2,\"total_tokens\":6}}}\n\n"

// A Chat Completions client cannot carry Codex's encrypted reasoning item, so the
// router hands it back on the tool turn.
func TestACodexReasoningItemComesBackOnTheToolTurnOfAChatClient(t *testing.T) {
	r := reasoningRig(t,
		tests.Reply{ContentType: "text/event-stream", Body: codexToolTurn},
		tests.Reply{ContentType: "text/event-stream", Body: respStream},
	)
	r.conn("cdx", "k1")
	first := strings.Replace(reasoningFirst, "wire/short", "cdx/cm", 1)
	second := strings.Replace(reasoningSecond, "wire/short", "cdx/cm", 1)
	if out, _ := r.do("/v1/chat/completions", first); out.Status != 200 {
		t.Fatalf("turn one: %d %s", out.Status, out.Body)
	}
	if out, _ := r.do("/v1/chat/completions", second); out.Status != 200 {
		t.Fatalf("turn two: %d %s", out.Status, out.Body)
	}
	var enc string
	for _, it := range gjson.GetBytes(r.up.Calls()[1].Body, "input").Array() {
		if it.Get("type").String() == "reasoning" {
			enc = it.Get("encrypted_content").String()
		}
	}
	if enc != "gAAAA-enc-1" {
		t.Fatalf("the encrypted item was not sent back: %s", r.up.Calls()[1].Body)
	}
}

func TestACompactCallStoresNoReasoning(t *testing.T) {
	r := reasoningRig(t, tests.Reply{ContentType: "text/event-stream", Body: codexToolTurn})
	r.conn("cdx", "k1")
	e, _ := r.p.d.Registry.ByID("cdx")
	d := destination{format: translate.FormatResponses, entry: e}
	if !(&call{p: r.p}).thinkingTracked(d) {
		t.Fatal("a plain Codex call is not tracked")
	}
	if (&call{p: r.p, in: Input{Path: "/v1/responses/compact"}}).thinkingTracked(d) {
		t.Fatal("a compaction was tracked")
	}
	if (&call{p: r.p, in: Input{Body: []byte(`{"previous_response_id":"r0"}`)}}).thinkingTracked(d) {
		t.Fatal("a call that continues a server-held response was tracked")
	}
}
