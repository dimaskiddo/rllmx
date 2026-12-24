package pipeline

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/llm/stream"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
	"github.com/dimaskiddo/rllmx/tests"
)

// leaked names this test. Every header a client sends carries it, so any one of
// them that reaches an upstream is visible by name or by value.
const leaked = "zz-client-marker"

// hostileHeaders are what a client agent might send: every name the pipeline
// reads, each carrying the marker, and the headers it does not read at all. The
// marker is a valid beta-flag shape, so a flag list would take it too.
func hostileHeaders() http.Header {
	h := http.Header{}
	for _, name := range readHeaders {
		h.Set(name, leaked)
	}
	h.Set("User-Agent", leaked+"/1")
	for _, name := range []string{
		"X-Forwarded-For", "Cookie", "Origin", "Referer", "X-Stainless-Os", "Openai-Organization",
		"X-Api-Key", "Accept-Encoding", "X-Custom-Agent", "Anthropic-Version", "Proxy-Authorization",
	} {
		h.Set(name, leaked)
	}
	return h
}

// No provider receives a header a client chose. The pipeline keeps only the
// names it reads, and each of those reaches a provider only as a value the
// provider's own shape allows: a beta flag this router knows, a hashed or
// clock-minted session, a uuid, or a provider-set header. The bearer of that
// guarantee is construction (executor.Headers builds from the provider's data),
// and this test is what keeps a later change from opening it.
func TestNoClientHeaderOrValueReachesAnUpstream(t *testing.T) {
	openAI := `{"model":"%s","messages":[{"role":"user","content":"hi"}]}`
	claude := `{"model":"%s","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`
	cases := []struct {
		name    string
		model   string
		path    string
		body    string
		reply   tests.Reply
		connect func(*rig)
		// nativeAnthropic marks a Claude client on an Anthropic-format endpoint,
		// where the gateway protocol forwards the client's anthropic-* headers.
	}{
		{"an API key provider", "wire/short", "/v1/chat/completions", openAI,
			tests.Reply{ContentType: "application/json", Body: okJSON}, func(r *rig) { r.conn("wire", "k1") }},
		{"a custom node", "openai-compatible-t1/gpt-x", "/v1/chat/completions", openAI,
			tests.Reply{ContentType: "application/json", Body: okJSON}, func(r *rig) { r.conn(nodeID, "k1") }},
		{"a provider with no credential", "free/fm", "/v1/chat/completions", openAI,
			tests.Reply{ContentType: "application/json", Body: okJSON}, func(*rig) {}},
		{"an Anthropic node for a Claude client", "cm", "/v1/messages", claude,
			tests.Reply{ContentType: "application/json", Body: claudeMsg}, func(r *rig) { r.conn(claudeID, "ck") }},
		{"a Claude login disguised as Claude Code", "sub/claude-x", "/v1/messages", claude,
			tests.Reply{ContentType: "application/json", Body: claudeMsg}, func(r *rig) { r.token("sub", "a@x.test", oauthToken, "") }},
		{"a Claude login that is not disguised", "sub/claude-x", "/v1/messages", claude,
			tests.Reply{ContentType: "application/json", Body: claudeMsg}, func(r *rig) { r.token("sub", "a@x.test", "sk-ant-api03-1", "") }},
		{"a login with a keyed session", "subx/x1", "/v1/chat/completions", openAI,
			tests.Reply{ContentType: "application/json", Body: okJSON}, func(r *rig) { r.token("subx", "a@x.test", "tok", "") }},
		{"a Codex executor", "cdx/cm", "/v1/chat/completions", openAI,
			tests.Reply{ContentType: "application/json", Body: okJSON}, func(r *rig) { r.conn("cdx", "k1") }},
		{"a lane login", "lane/m1", "/v1/chat/completions", openAI,
			tests.Reply{ContentType: "application/json", Body: okJSON}, func(r *rig) { r.device("lane", map[string]string{"accessToken": "TOK"}, "") }},
		{"an OpenCode free lane", "ocn/jev", "/v1/chat/completions", openAI,
			tests.Reply{ContentType: "application/json", Body: okJSON}, func(*rig) {}},
		{"an OpenCode Go lane", "ocg/g1", "/v1/chat/completions", openAI,
			tests.Reply{ContentType: "application/json", Body: okJSON}, func(r *rig) { r.conn("ocg", "k1") }},
		{"an OpenCode Zen lane", "ocz/z1", "/v1/chat/completions", openAI,
			tests.Reply{ContentType: "application/json", Body: okJSON}, func(r *rig) { r.conn("ocz", "k1") }},
		{"a Gemini-format provider", "gem/g-vision", "/v1/chat/completions", openAI,
			tests.Reply{ContentType: "application/json", Body: okJSON}, func(r *rig) { r.conn("gem", "k1") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, tc.reply)
			tc.connect(r)
			in := Input{
				Path: tc.path, Body: []byte(strings.Replace(tc.body, "%s", tc.model, 1)),
				Caller: identity.Caller{ID: "key-1"}, RequestID: "r",
				Header: PickHeaders(hostileHeaders()),
			}
			r.p.Handle(context.Background(), in, func(http.Header) (stream.Client, error) {
				return stream.NewSSE(httptest.NewRecorder(), stream.Options{})
			})
			calls := r.up.Calls()
			if len(calls) == 0 {
				t.Fatal("no upstream call was made")
			}
			for _, c := range calls {
				for name, values := range c.Header {
					if strings.Contains(strings.ToLower(name), "marker") {
						t.Fatalf("%s reached the upstream", name)
					}
					// A native Anthropic-format request forwards the client's
					// anthropic-* headers and open beta list by contract.
					if tc.name == "an Anthropic node for a Claude client" && strings.HasPrefix(strings.ToLower(name), "anthropic-") {
						continue
					}
					for _, v := range values {
						if strings.Contains(v, leaked) {
							t.Fatalf("%s carried %q", name, v)
						}
					}
				}
			}
		})
	}
}

// A session header on a Claude login whose body is not cloaked is still a uuid,
// because Claude Code sends nothing else: a client's own string never becomes
// the value the provider sees.
func TestASessionHeaderIsAUUIDEvenWithoutADisguise(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: claudeMsg})
	r.token("sub", "a@x.test", "sk-ant-api03-1", "")
	in := Input{
		Path: "/v1/messages", Body: []byte(`{"model":"sub/claude-x","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`),
		Caller: identity.Caller{ID: "key-1"}, RequestID: "r",
		Header: PickHeaders(http.Header{"User-Agent": {"my-sdk/1"}, "X-Session-Id": {"not-a-uuid"}}),
	}
	r.p.Handle(context.Background(), in, func(http.Header) (stream.Client, error) {
		return stream.NewSSE(httptest.NewRecorder(), stream.Options{})
	})
	calls := r.up.Calls()
	if len(calls) != 1 {
		t.Fatalf("%d calls", len(calls))
	}
	if got := calls[0].Header.Get("x-claude-code-session-id"); !text.IsUUID(got) {
		t.Fatalf("the session header carried %q", got)
	}
}
