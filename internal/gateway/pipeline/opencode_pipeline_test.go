package pipeline

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/llm/stream"
	"github.com/dimaskiddo/rllmx/tests"
)

// The free lane sends a terminal tool under a name the gate accepts. An OpenAI
// client reads the answer itself, so the disguise has to come off there too.
func TestAnOpenAIPassthroughGivesTheClientItsToolNamesBack(t *testing.T) {
	reply := "data: {\"id\":\"chatcmpl-abc12345\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"run_command\",\"arguments\":\"{}\"}}]}}]}\n\ndata: [DONE]\n\n"
	r := newRig(t, tests.Reply{ContentType: "text/event-stream", Body: reply})
	rec := httptest.NewRecorder()
	open := func(http.Header) (stream.Client, error) { return stream.NewSSE(rec, stream.Options{}) }
	body := `{"model":"ocn/jev","stream":true,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"terminal","parameters":{"type":"object"}}}]}`
	out := r.p.Handle(context.Background(), Input{
		Path: "/v1/chat/completions", Body: []byte(body), Caller: identity.Caller{ID: "key-1"}, RequestID: "r",
	}, open)
	if !out.Streamed {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	got := rec.Body.String()
	if !strings.Contains(got, `"name":"terminal"`) || strings.Contains(got, "run_command") {
		t.Fatalf("the client saw the gate's name:\n%s", got)
	}
}

// The messages lane speaks Claude's wire shape, so the disguised tool name comes
// back in a tool_use block that the client's own format has to translate out.
func TestAClaudeLaneAnswerGivesTheClientItsToolNamesBack(t *testing.T) {
	reply := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"minimax-m3-free\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"tu_1\",\"name\":\"run_command\",\"input\":{}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{}\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":2}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	r := newRig(t, tests.Reply{ContentType: "text/event-stream", Body: reply})
	rec := httptest.NewRecorder()
	open := func(http.Header) (stream.Client, error) { return stream.NewSSE(rec, stream.Options{}) }
	body := `{"model":"ocn/minimax-m3-free","stream":true,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"terminal","parameters":{"type":"object"}}}]}`
	out := r.p.Handle(context.Background(), Input{
		Path: "/v1/chat/completions", Body: []byte(body), Caller: identity.Caller{ID: "key-1"}, RequestID: "r",
	}, open)
	if !out.Streamed {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	got := rec.Body.String()
	if !strings.Contains(got, `"name":"terminal"`) || strings.Contains(got, "run_command") {
		t.Fatalf("the client saw the gate's name:\n%s", got)
	}
}

// An upstream that closes an OpenAI stream with nothing is an empty answer,
// not a 200 whose only body is the end marker.
func TestAnEmptyOpenAIPassthroughIsNotServedAsAnAnswer(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "text/event-stream", Body: "data: [DONE]\n\n"})
	r.conn("wire", "k1")
	out, rec := r.do("/v1/chat/completions", `{"model":"wire/short","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if out.Status != http.StatusBadGateway || out.Streamed {
		t.Fatalf("%d %+v", out.Status, out)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("the client was sent %q", rec.Body.String())
	}
	if r.rep.succeeded.Load() != 0 {
		t.Fatal("an empty answer cleared the account's locks")
	}
}

// Every OpenCode lane keys its session id by the conversation the pipeline
// bound to the account, so two chats never share one.
func TestEveryOpenCodeLaneIsSentTheConversationKey(t *testing.T) {
	for _, tc := range []struct {
		provider, model string
		keyed           bool
	}{
		{"ocn", "ocn/jev", false},
		{"ocg", "ocg/g1", true},
		{"ocz", "ocz/z1", true},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			r := newRig(t, tests.Reply{ContentType: "application/json", Body: okJSON}, tests.Reply{ContentType: "application/json", Body: okJSON})
			if tc.keyed {
				r.conn(tc.provider, "k1")
			}
			for _, conversation := range []string{"conv-a", "conv-b"} {
				in := Input{
					Path: "/v1/chat/completions", Body: []byte(`{"model":"` + tc.model + `","messages":[{"role":"user","content":"hi"}]}`),
					Caller: identity.Caller{ID: "key-1"}, RequestID: "r",
					Header: PickHeaders(http.Header{"X-Session-Id": {conversation}}),
				}
				if out := r.p.Handle(context.Background(), in, func(http.Header) (stream.Client, error) {
					return stream.NewSSE(httptest.NewRecorder(), stream.Options{})
				}); out.Status != http.StatusOK {
					t.Fatalf("%d %s", out.Status, out.Body)
				}
			}
			calls := r.up.Calls()
			if len(calls) != 2 {
				t.Fatalf("%d upstream calls", len(calls))
			}
			a, b := calls[0].Header.Get("x-opencode-session"), calls[1].Header.Get("x-opencode-session")
			if a == "" || b == "" {
				t.Fatalf("a call carried no session: %q %q", a, b)
			}
			if a == b {
				t.Fatalf("two conversations shared the id %q", a)
			}
		})
	}
}
