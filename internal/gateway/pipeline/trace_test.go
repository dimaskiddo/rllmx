package pipeline

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/llm/routing"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
)

// recTracer records every span the pipeline opens, so a test sees the tree and
// every attribute without the SDK.
type recTracer struct {
	mu    sync.Mutex
	spans []*recSpan
	seq   int
	// seen holds the trace context a request arrived with.
	seen http.Header
}

type recSpan struct {
	name, parent string
	id           int
	attrs        map[string]any
	failed       string
	ended        bool
	t            *recTracer
}

type ctxKey struct{}

func (t *recTracer) Start(ctx context.Context, name string, attrs ...Attr) (context.Context, Span) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.seq++
	s := &recSpan{name: name, id: t.seq, attrs: map[string]any{}, t: t}
	if p, ok := ctx.Value(ctxKey{}).(*recSpan); ok {
		s.parent = p.name
	}
	for _, a := range attrs {
		s.attrs[a.Key] = a.Value
	}
	t.spans = append(t.spans, s)
	return context.WithValue(ctx, ctxKey{}, s), s
}

func (t *recTracer) Extract(ctx context.Context, h http.Header) context.Context {
	t.mu.Lock()
	t.seen = h.Clone()
	t.mu.Unlock()
	return ctx
}

func (t *recTracer) Inject(ctx context.Context, h http.Header) {
	if s, ok := ctx.Value(ctxKey{}).(*recSpan); ok {
		h.Set("Traceparent", "00-00000000000000000000000000000001-"+strings.Repeat("0", 15)+string(rune('0'+s.id%10))+"-01")
	}
}

func (s *recSpan) Set(attrs ...Attr) {
	s.t.mu.Lock()
	defer s.t.mu.Unlock()
	for _, a := range attrs {
		s.attrs[a.Key] = a.Value
	}
}
func (s *recSpan) Fail(class string) { s.t.mu.Lock(); s.failed = class; s.t.mu.Unlock() }
func (s *recSpan) End()              { s.t.mu.Lock(); s.ended = true; s.t.mu.Unlock() }

func (t *recTracer) names() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []string
	for _, s := range t.spans {
		out = append(out, s.name)
	}
	return out
}

func (t *recTracer) find(name string) []*recSpan {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []*recSpan
	for _, s := range t.spans {
		if s.name == name {
			out = append(out, s)
		}
	}
	return out
}

func tracedRig(t *testing.T, row string) (*rig, *recTracer) {
	t.Helper()
	r := switchRig(t, row)
	tr := &recTracer{}
	r.p.d.Tracer = tr
	return r, tr
}

func TestAPlainRequestIsOneTreeUnderOneRoot(t *testing.T) {
	r, tr := tracedRig(t, `{}`)
	body := `{"model":"free/fm","messages":[{"role":"user","content":"hi"}]}`
	if out := r.runWith(identity.Caller{ID: "k"}, chatPath, body, nil); out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	for _, want := range []string{"rllmx.request", "rules", "auto_plan", "auto_switch", "resolve", "translate", "attempt", "upstream"} {
		if !slices.Contains(tr.names(), want) {
			t.Errorf("no %q span in %v", want, tr.names())
		}
	}
	roots := tr.find("rllmx.request")
	if len(roots) != 1 || roots[0].parent != "" {
		t.Fatalf("roots: %+v", roots)
	}
	for _, s := range tr.spans {
		if s.name != "rllmx.request" && s.parent == "" {
			t.Errorf("span %q is outside the request's tree", s.name)
		}
		if !s.ended {
			t.Errorf("span %q was never ended", s.name)
		}
	}
	root := roots[0]
	if root.attrs[attrProvider] != "free" || root.attrs[attrStatusClass] != "2xx" || root.attrs[attrClientFormat] != "openai" {
		t.Errorf("root attributes: %v", root.attrs)
	}
	if up := tr.find("upstream"); len(up) != 1 || up[0].parent != "attempt" || up[0].attrs[attrStatusClass] != "2xx" {
		t.Errorf("upstream: %+v", up)
	}
}

func TestAComboFallThroughShowsEachMemberUnderTheRequest(t *testing.T) {
	r, tr := tracedRig(t, `{}`)
	r.p.d.Resolver = &routing.Resolver{Registry: r.p.d.Registry, Snapshot: routing.NewSnapshot(source{
		combos:       []string{"mix"},
		comboMembers: []repository.Combo{{Name: "mix", Models: []string{"free/fm", "wire/short"}}},
	}, nil)}
	body := `{"model":"mix","messages":[{"role":"user","content":"hi"}]}`
	if out := r.runWith(identity.Caller{ID: "k"}, chatPath, body, nil); out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	members := tr.find("combo.member")
	if len(members) == 0 || members[0].parent != "resolve" {
		t.Fatalf("members: %d, parent %q", len(members), func() string {
			if len(members) == 0 {
				return ""
			}
			return members[0].parent
		}())
	}
	if members[0].attrs[attrProvider] != "free" || members[0].attrs[attrModel] != "fm" {
		t.Errorf("%v", members[0].attrs)
	}
	if root := tr.find("rllmx.request")[0]; root.attrs[attrCombo] != "mix" {
		t.Errorf("the root does not name the combo: %v", root.attrs)
	}
}

func TestAnAutoSwitchIsMarkedOnTheRoot(t *testing.T) {
	r, tr := tracedRig(t, taskRule)
	r.runWith(identity.Caller{ID: "k"}, chatPath, taskBody("free/fm", 1, 100), nil)
	root := tr.find("rllmx.request")[0]
	if root.attrs[attrSwitched] != true || root.attrs[attrProvider] != "wire" {
		t.Fatalf("%v", root.attrs)
	}
}

func TestEverySpanKeyIsOneTheTracerAllowsAndNoSpanCarriesTheRequest(t *testing.T) {
	r, tr := tracedRig(t, `{}`)
	const secret = "TRACEPROBEPROMPT"
	body := `{"model":"free/fm","messages":[{"role":"user","content":"` + secret + `"}]}`
	r.runWith(identity.Caller{ID: "key-secret-id", Name: "my-key-name"}, chatPath, body, http.Header{"Authorization": {"Bearer sk-probe-123"}})
	allowed := AttrKeys()
	for _, s := range tr.spans {
		for k, v := range s.attrs {
			if !slices.Contains(allowed, k) {
				t.Errorf("span %q carries the key %q", s.name, k)
			}
			text, _ := v.(string)
			for _, leak := range []string{secret, "sk-probe-123", "key-secret-id", "my-key-name", "k1", "/v1/chat/completions"} {
				if strings.Contains(text, leak) {
					t.Errorf("span %q attribute %q carries %q", s.name, k, leak)
				}
			}
		}
		if strings.Contains(s.failed, secret) {
			t.Errorf("a failure description carries the request: %q", s.failed)
		}
	}
}

func TestAFailedRequestMarksItsSpansWithAClassAndNeverAMessage(t *testing.T) {
	r, tr := tracedRig(t, `{}`)
	r.runWith(identity.Caller{ID: "k"}, chatPath, `{"model":"nope/unknown","messages":[{"role":"user","content":"hi"}]}`, nil)
	root := tr.find("rllmx.request")[0]
	if root.attrs[attrStatusClass] == "2xx" {
		t.Fatalf("%v", root.attrs)
	}
}

func TestTracingOffOpensNoSpanAndChangesNothing(t *testing.T) {
	r := switchRig(t, `{}`)
	if r.p.d.Tracer != nil {
		t.Fatal("the rig traces by default")
	}
	body := `{"model":"free/fm","messages":[{"role":"user","content":"hi"}]}`
	if out := r.runWith(identity.Caller{ID: "k"}, chatPath, body, nil); out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
}

func TestAnInboundTraceContextReachesTheTracer(t *testing.T) {
	r, tr := tracedRig(t, `{}`)
	h := http.Header{"Traceparent": {"00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"}}
	r.runWith(identity.Caller{ID: "k"}, chatPath, `{"model":"free/fm","messages":[{"role":"user","content":"hi"}]}`, PickHeaders(h))
	if tr.seen.Get("Traceparent") == "" {
		t.Fatal("the client's trace context was dropped before the tracer saw it")
	}
}

func TestTheTraceContextGoesUpstreamOnlyWhenAskedAndNeverToADisguisedClient(t *testing.T) {
	body := `{"model":"free/fm","messages":[{"role":"user","content":"hi"}]}`
	off, _ := tracedRig(t, `{}`)
	off.runWith(identity.Caller{ID: "k"}, chatPath, body, nil)
	if got := off.up.Calls()[0].Header.Get("Traceparent"); got != "" {
		t.Errorf("propagation is off and the upstream got %q", got)
	}
	on, _ := tracedRig(t, `{}`)
	on.p.d.TracePropagate = true
	on.runWith(identity.Caller{ID: "k"}, chatPath, body, nil)
	if got := on.up.Calls()[0].Header.Get("Traceparent"); !strings.HasPrefix(got, "00-") {
		t.Errorf("propagation is on and the upstream got %q", got)
	}
}

func TestAnOverrideCannotReplaceTheTraceHeaders(t *testing.T) {
	r, _ := tracedRig(t, `{}`)
	r.p.d.TracePropagate = true
	r.p.d.Overrides = fixedOverrides{"Traceparent": "00-evil-evil-01", "Tracestate": "evil=1"}
	r.runWith(identity.Caller{ID: "k"}, chatPath, `{"model":"free/fm","messages":[{"role":"user","content":"hi"}]}`, nil)
	h := r.up.Calls()[0].Header
	if strings.Contains(h.Get("Traceparent"), "evil") || strings.Contains(h.Get("Tracestate"), "evil") {
		t.Fatalf("an operator override replaced the trace context: %v", h)
	}
}

func TestTheRouterOwnCallsAreNotTraced(t *testing.T) {
	r, tr := tracedRig(t, `{}`)
	r.handle(Input{Path: chatPath, Body: []byte(`{"model":"free/fm","messages":[{"role":"user","content":"hi"}]}`), Caller: identity.Caller{ID: "k"}, RequestID: "r", Internal: true})
	if len(tr.find("rllmx.request")) != 0 {
		t.Fatal("an internal call opened a request span of its own")
	}
}

type fixedOverrides map[string]string

func (f fixedOverrides) Headers(context.Context, string) map[string]string { return f }

// A request shaped to look like Claude Code's own must carry exactly the
// headers that client does, so no trace context goes with it, even when the
// operator asked for propagation.
func TestADisguisedClaudeRequestNeverCarriesATraceContext(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: claudeToolUse})
	tr := &recTracer{}
	r.p.d.Tracer, r.p.d.TracePropagate = tr, true
	r.token("sub", "a@x.test", oauthToken, "")
	if out, _ := r.do2(toolsBody); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	call := r.up.Calls()[0]
	if !strings.HasPrefix(gjson.GetBytes(call.Body, "system.0.text").String(), "x-anthropic-billing-header:") {
		t.Fatalf("the request was not disguised, so this test proves nothing: %s", call.Body)
	}
	if call.Header.Get("Traceparent") != "" || call.Header.Get("Tracestate") != "" {
		t.Fatalf("a disguised request carries a trace context: %v", call.Header)
	}
	if len(tr.find("upstream")) == 0 {
		t.Fatal("the request was not traced locally")
	}
}

func TestTheUpstreamSpanClassNamesTheCauseNotAlwaysTheNetwork(t *testing.T) {
	cancelled, stop := context.WithCancel(context.Background())
	stop()
	for name, tc := range map[string]struct {
		ctx  context.Context
		err  error
		want string
	}{
		"transport":   {context.Background(), errors.New("dial"), "network"},
		"no account":  {context.Background(), executor.ErrBadAccount, "auth"},
		"no key":      {context.Background(), executor.ErrNoCredential, "auth"},
		"local write": {context.Background(), translate.ErrBadBody, "unknown"},
		"client gone": {cancelled, context.Canceled, "client_closed"},
	} {
		if got := executeClass(tc.ctx, tc.err); got != tc.want {
			t.Errorf("%s: class %q, want %q", name, got, tc.want)
		}
	}
}

// dump is every span name and attribute, for a test that looks for text that
// must not be there.
func (t *recTracer) dump() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var b strings.Builder
	for _, s := range t.spans {
		b.WriteString(s.name + " " + s.failed)
		for k, v := range s.attrs {
			b.WriteString(" " + k + "=" + fmt.Sprint(v))
		}
		b.WriteByte('\n')
	}
	return b.String()
}
