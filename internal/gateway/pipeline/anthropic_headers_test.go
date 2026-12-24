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

const okClaudeMsg = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[{"type":"text","text":"hey"}],"stop_reason":"end_turn","usage":{"input_tokens":4,"output_tokens":2}}`

func TestTheAnthropicHeadersAreCopiedWithinBounds(t *testing.T) {
	in := http.Header{}
	in.Set("Anthropic-Version", "2023-06-01")
	in.Set("Anthropic-Workspace-Id", "ws-1")
	in.Set("Anthropic-Beta", "x")
	in.Set("Authorization", "Bearer secret")
	in.Set("X-Api-Key", "secret")
	in.Set("Anthropic-Bad", "line\nbreak")
	in.Set("Anthropic-Bad Name", "v")
	in.Set("Anthropic-Long", strings.Repeat("a", maxAnthropicHeaderBytes+1))
	got := anthropicHeaders(in)
	if got.Get("Anthropic-Version") != "2023-06-01" || got.Get("Anthropic-Workspace-Id") != "ws-1" {
		t.Fatalf("valid headers missing: %v", got)
	}
	if got.Get("Anthropic-Bad") != "" || got.Get("Anthropic-Bad Name") != "" || got.Get("Anthropic-Long") != "" || got.Get("Anthropic-Beta") != "" {
		t.Fatalf("invalid header copied: %v", got)
	}
	if len(got) != 2 {
		t.Fatalf("unexpected headers copied: %v", got)
	}
	flood := http.Header{}
	for i := 0; i < maxAnthropicHeaders+4; i++ {
		flood.Set("Anthropic-Extra-"+string(rune('a'+i)), "v")
	}
	if n := len(anthropicHeaders(flood)); n > maxAnthropicHeaders {
		t.Fatalf("more than %d headers copied: %d", maxAnthropicHeaders, n)
	}
}

func TestPickHeadersCarriesTheAnthropicHeaders(t *testing.T) {
	in := http.Header{}
	in.Set("Anthropic-Version", "2023-06-01")
	in.Set("Anthropic-Workspace-Id", "ws-1")
	out := PickHeaders(in)
	if out.Get("Anthropic-Version") != "2023-06-01" || out.Get("Anthropic-Workspace-Id") != "ws-1" {
		t.Fatalf("%v", out)
	}
}

func TestAnAPIKeyAnthropicRouteForwardsTheClientsOpenBetaListAndHeaders(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: okClaudeMsg})
	r.conn(claudeID, "ck")
	h := PickHeaders(http.Header{
		"Anthropic-Version":      {"2024-01-01"},
		"Anthropic-Workspace-Id": {"ws-9"},
		"Anthropic-Beta":         {"future-cap-2099-01-01,context-1m-2025-08-07"},
	})
	out := r.runWith(identity.Caller{ID: "k"}, "/v1/messages", `{"model":"cm","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`, h)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	call := r.up.Calls()[0]
	if call.Header.Get("anthropic-version") != "2024-01-01" {
		t.Errorf("version not forwarded: %q", call.Header.Get("anthropic-version"))
	}
	if call.Header.Get("anthropic-workspace-id") != "ws-9" {
		t.Errorf("workspace id not forwarded: %v", call.Header)
	}
	beta := call.Header.Get("anthropic-beta")
	for _, f := range []string{"future-cap-2099-01-01", "context-1m-2025-08-07"} {
		if !strings.Contains(beta, f) {
			t.Errorf("beta %s missing from %q", f, beta)
		}
	}
}

// A disguised login rebuilds its request for the tool's own wire, so it keeps
// the computed beta list and still drops a flag the router does not know.
func TestADisguisedClaudeLoginKeepsItsComputedBetaList(t *testing.T) {
	body := `{"model":"sub/claude-opus-5","max_tokens":9,"system":"be brief","messages":[{"role":"user","content":"hi"}]}`
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: okClaudeMsg})
	r.token("sub", "a@x.test", oauthToken+"-1", "")
	h := PickHeaders(http.Header{"Anthropic-Beta": {"future-cap-2099-01-01,context-1m-2025-08-07"}})
	if out := r.runWith(identity.Caller{ID: "k"}, "/v1/messages", body, h); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	beta := r.up.Calls()[0].Header.Get("anthropic-beta")
	for _, f := range []string{"context-1m-2025-08-07", "base-a", "oauth-2025-04-20"} {
		if !strings.Contains(beta, f) {
			t.Errorf("beta %s missing from %q", f, beta)
		}
	}
	if strings.Contains(beta, "future-cap-2099-01-01") {
		t.Errorf("an unknown client flag reached the disguised login: %q", beta)
	}
}

func TestAStreamOpensWithThePickedUpstreamHeaders(t *testing.T) {
	streamBody := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-x\",\"usage\":{\"input_tokens\":2}}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	r := newRig(t, tests.Reply{ContentType: "text/event-stream", Body: streamBody, Header: map[string]string{
		"x-should-retry":                     "false",
		"anthropic-ratelimit-unified-status": "allowed",
		"set-cookie":                         "x=1",
	}})
	r.conn(claudeID, "ck")
	rec := httptest.NewRecorder()
	open := func(h http.Header) (stream.Client, error) {
		for k, v := range h {
			rec.Header()[k] = v
		}
		return stream.NewSSE(rec, stream.Options{})
	}
	in := Input{Path: "/v1/messages", Body: []byte(`{"model":"cm","max_tokens":8,"stream":true,"messages":[{"role":"user","content":"hi"}]}`), Caller: identity.Caller{ID: "k"}}
	_ = r.p.Handle(context.Background(), in, open)
	h := rec.Header()
	if h.Get("x-should-retry") != "false" || h.Get("anthropic-ratelimit-unified-status") != "allowed" {
		t.Fatalf("stream headers missing: %v", h)
	}
	if h.Get("set-cookie") != "" {
		t.Fatalf("unlisted header forwarded")
	}
}

func TestAnUpstreamErrorCarriesThePickedUpstreamHeaders(t *testing.T) {
	r := newRig(t, tests.Reply{Status: 429, Body: `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`, Header: map[string]string{
		"retry-after":                        "7",
		"x-should-retry":                     "true",
		"anthropic-ratelimit-unified-status": "rejected",
		"anthropic-ratelimit-unified-reset":  "1790000000",
	}})
	r.conn(claudeID, "ck")
	out := r.runWith(identity.Caller{ID: "k"}, "/v1/messages", `{"model":"cm","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`, nil)
	if out.Status != 429 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if out.Header.Get("retry-after") != "7" || out.Header.Get("x-should-retry") != "true" || out.Header.Get("anthropic-ratelimit-unified-reset") != "1790000000" {
		t.Fatalf("error headers missing: %v", out.Header)
	}
}
