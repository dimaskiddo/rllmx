package pipeline

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/gateway/guardrail"
	"github.com/dimaskiddo/rllmx/internal/gateway/metrics"
	"github.com/dimaskiddo/rllmx/internal/llm/routing"
	"github.com/dimaskiddo/rllmx/internal/llm/stream"
	"github.com/dimaskiddo/rllmx/internal/store/document"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
)

// guardSecret is a GitHub-shaped token; it must never reach an upstream, a log,
// a counter, a span or a refusal once a guardrail covers it.
var guardSecret = "ghp_" + strings.Repeat("a1", 20)

func guardRow(mode string) string {
	return `{"guardrails":{"mode":"` + mode + `"}}`
}

func guardRig(t *testing.T, row string, steps ...tests.Reply) *rig {
	t.Helper()
	r := newRig(t, steps...)
	r.conn("wire", "k1")
	r.p.d.Settings = tests.Settings{JSON: row}
	reg := metrics.New(nil)
	var ids []string
	for _, d := range guardrail.DetectorIDs() {
		ids = append(ids, d.ID)
	}
	reg.GuardrailRules(ids)
	r.p.d.Guard = &Guardrail{Engine: &guardrail.Engine{}, Meter: reg}
	return r
}

var guardFormats = []struct {
	name, path string
	body       func(secret string) string
}{
	{"openai", "/v1/chat/completions", func(s string) string {
		return `{"model":"wire/short","messages":[{"role":"system","content":"be brief"},{"role":"user","content":"my token is ` + s + ` ok"}]}`
	}},
	{"claude", "/v1/messages", func(s string) string {
		return `{"model":"wire/short","max_tokens":50,"system":"be brief","messages":[{"role":"user","content":[{"type":"text","text":"my token is ` + s + ` ok"}]}]}`
	}},
	{"responses", "/v1/responses", func(s string) string {
		return `{"model":"wire/short","instructions":"be brief","input":[{"type":"message","role":"user","content":"my token is ` + s + ` ok"}]}`
	}},
	{"gemini", "/v1beta/models/wire/short:generateContent", func(s string) string {
		return `{"contents":[{"role":"user","parts":[{"text":"my token is ` + s + ` ok"}]}]}`
	}},
	{"ollama", "/v1/api/chat", func(s string) string {
		return `{"model":"wire/short","stream":false,"messages":[{"role":"user","content":"my token is ` + s + ` ok"}]}`
	}},
}

func TestRedactKeepsASecretFromEveryClientFormatAwayFromTheUpstream(t *testing.T) {
	for _, f := range guardFormats {
		t.Run(f.name, func(t *testing.T) {
			r := guardRig(t, guardRow("redact"), tests.Reply{ContentType: "application/json", Body: okJSON})
			out := r.runWith(identity.Caller{ID: "k"}, f.path, f.body(guardSecret), nil)
			if out.Status != 200 {
				t.Fatalf("%d %s", out.Status, out.Body)
			}
			calls := r.up.Calls()
			if len(calls) != 1 {
				t.Fatalf("%d upstream calls", len(calls))
			}
			if got := string(calls[0].Body); strings.Contains(got, guardSecret) || !strings.Contains(got, "[REDACTED:GITHUB_TOKEN]") {
				t.Fatalf("upstream body: %s", got)
			}
			if row := r.last(); !strings.Contains(row.Savers, "guardrail") {
				t.Errorf("the usage row does not say a guardrail acted: %+v", row)
			}
			for _, line := range r.log.Lines() {
				if strings.Contains(line, guardSecret) {
					t.Fatalf("a log line carries the secret: %s", line)
				}
			}
		})
	}
}

func TestRedactCoversAToolResultAndToolArguments(t *testing.T) {
	r := guardRig(t, guardRow("redact"), tests.Reply{ContentType: "application/json", Body: okJSON})
	body := `{"model":"wire/short","messages":[{"role":"user","content":"go"},` +
		`{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"run","arguments":"{\"k\":\"` + guardSecret + `\"}"}}]},` +
		`{"role":"tool","tool_call_id":"c1","content":"out ` + guardSecret + `"}]}`
	if out := r.runWith(identity.Caller{ID: "k"}, "/v1/chat/completions", body, nil); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if got := string(r.up.Calls()[0].Body); strings.Contains(got, guardSecret) {
		t.Fatalf("a secret reached the upstream: %s", got)
	}
}

func TestOffAndDetectSendTheRequestAsItIs(t *testing.T) {
	for _, row := range []string{`{}`, guardRow("off"), guardRow("detect")} {
		r := guardRig(t, row, tests.Reply{ContentType: "application/json", Body: okJSON})
		if out := r.runWith(identity.Caller{ID: "k"}, "/v1/chat/completions", guardFormats[0].body(guardSecret), nil); out.Status != 200 {
			t.Fatalf("%s: %d %s", row, out.Status, out.Body)
		}
		if !strings.Contains(string(r.up.Calls()[0].Body), guardSecret) {
			t.Errorf("%s changed the request", row)
		}
	}
	r := guardRig(t, guardRow("detect"), tests.Reply{ContentType: "application/json", Body: okJSON})
	r.runWith(identity.Caller{ID: "k"}, "/v1/chat/completions", guardFormats[0].body(guardSecret), nil)
	var b strings.Builder
	r.p.d.Guard.Meter.(*metrics.Registry).Write(&b, metrics.Info{})
	if !strings.Contains(b.String(), `rllmx_guardrail_findings_total{rule="github_token",action="detect"} 1`) {
		t.Errorf("detect was not counted")
	}
}

func TestBlockRefusesInTheClientsFormatWithNoUpstreamCallAndNamesNoSecret(t *testing.T) {
	for _, f := range guardFormats {
		t.Run(f.name, func(t *testing.T) {
			r := guardRig(t, guardRow("block"), tests.Reply{ContentType: "application/json", Body: okJSON})
			tr := &recTracer{}
			r.p.d.Tracer = tr
			out := r.runWith(identity.Caller{ID: "k"}, f.path, f.body(guardSecret), nil)
			if out.Status != http.StatusBadRequest {
				t.Fatalf("%d %s", out.Status, out.Body)
			}
			if n := len(r.up.Calls()); n != 0 {
				t.Fatalf("%d upstream calls for a blocked request", n)
			}
			if body := string(out.Body); strings.Contains(body, guardSecret) || !strings.Contains(body, "a secret") {
				t.Errorf("refusal: %s", body)
			}
			if row := r.last(); row.ErrorClass != "guardrail" || row.Status != 400 {
				t.Errorf("row: %+v", row)
			}
			var m strings.Builder
			r.p.d.Guard.Meter.(*metrics.Registry).Write(&m, metrics.Info{})
			for _, leak := range []string{m.String(), strings.Join(r.log.Lines(), "\n"), tr.dump()} {
				if strings.Contains(leak, guardSecret) {
					t.Fatalf("the secret leaked: %s", leak)
				}
			}
			if !strings.Contains(m.String(), `rllmx_guardrail_refusals_total{reason="block"} 1`) {
				t.Errorf("the block refusal was not counted")
			}
		})
	}
}

func TestMaskRoundTripsThroughANonStreamingAnswer(t *testing.T) {
	for _, f := range guardFormats {
		t.Run(f.name, func(t *testing.T) {
			r := guardRig(t, guardRow("mask"), tests.Reply{ContentType: "application/json",
				Body: strings.Replace(okJSON, `"hello"`, `"you sent <<RLLMX_SECRET_1>> yes"`, 1)})
			out := r.runWith(identity.Caller{ID: "k"}, f.path, f.body(guardSecret), nil)
			if out.Status != 200 {
				t.Fatalf("%d %s", out.Status, out.Body)
			}
			up := gjson.GetBytes(r.up.Calls()[0].Body, "messages.#.content").Raw
			up = strings.NewReplacer(`\u003c`, "<", `\u003e`, ">").Replace(up)
			if strings.Contains(up, guardSecret) || !strings.Contains(up, "<<RLLMX_SECRET_1>>") {
				t.Fatalf("upstream body: %s", up)
			}
			if body := string(out.Body); !strings.Contains(body, guardSecret) || strings.Contains(body, "RLLMX") {
				t.Fatalf("the client's answer: %s", body)
			}
		})
	}
}

// splitStream is an OpenAI stream that sends text one byte per chunk.
func splitStream(text string) []string {
	var out []string
	for i := 0; i < len(text); i++ {
		out = append(out, `data: {"id":"chatcmpl-abc12345","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":{"content":`+
			guardQuote(text[i:i+1])+`}}]}`+"\n\n")
	}
	return append(out,
		`data: {"id":"chatcmpl-abc12345","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\n",
		"data: [DONE]\n\n")
}

func guardQuote(s string) string {
	return `"` + strings.NewReplacer(`"`, `\"`, `\`, `\\`).Replace(s) + `"`
}

func TestMaskRestoresAPlaceholderSplitByteByByteOnAStreamForEveryClient(t *testing.T) {
	text := "you sent <<RLLMX_SECRET_1>> ok"
	for _, f := range guardFormats[:3] {
		t.Run(f.name, func(t *testing.T) {
			r := guardRig(t, guardRow("mask"), tests.Reply{ContentType: "text/event-stream", Chunks: splitStream(text)})
			rec := httptest.NewRecorder()
			open := func(http.Header) (stream.Client, error) { return stream.NewSSE(rec, stream.Options{}) }
			body := strings.Replace(f.body(guardSecret), `{"model"`, `{"stream":true,"model"`, 1)
			out := r.p.Handle(context.Background(), Input{Path: f.path, Body: []byte(body), Caller: identity.Caller{ID: "k"}, RequestID: "rid"}, open)
			if out.Status != 200 && out.Status != 0 {
				t.Fatalf("%d %s", out.Status, out.Body)
			}
			got := rec.Body.String()
			if strings.Contains(got, "RLLMX") || strings.Contains(got, "<<") {
				t.Fatalf("a placeholder reached the client:\n%s", got)
			}
			if !strings.Contains(got, guardSecret) {
				t.Fatalf("the secret was not restored:\n%s", got)
			}
			if strings.Contains(string(r.up.Calls()[0].Body), guardSecret) {
				t.Fatal("the secret reached the upstream")
			}
		})
	}
}

func TestMaskRestoresOnAnNDJSONOllamaStream(t *testing.T) {
	r := guardRig(t, guardRow("mask"), tests.Reply{ContentType: "text/event-stream", Chunks: splitStream("you sent <<RLLMX_SECRET_1>> ok")})
	r.conn("forced", "k2")
	rec := httptest.NewRecorder()
	open := func(http.Header) (stream.Client, error) { return stream.NewNDJSON(rec, stream.Options{}) }
	body := `{"model":"forced/fm","messages":[{"role":"user","content":"my token is ` + guardSecret + ` ok"}]}`
	r.p.Handle(context.Background(), Input{Path: "/v1/api/chat", Body: []byte(body), Caller: identity.Caller{ID: "k"}, RequestID: "rid"}, open)
	got := rec.Body.String()
	if strings.Contains(got, "RLLMX") || !strings.Contains(got, guardSecret) {
		t.Fatalf("ndjson:\n%s", got)
	}
}

func TestAnEnvironmentExemptProviderGetsTheRequestAsItIs(t *testing.T) {
	r := guardRig(t, guardRow("block"), tests.Reply{ContentType: "application/json", Body: okJSON})
	r.p.d.Guard.Allow = guardrail.Allow{Providers: []string{"wire"}}
	out := r.runWith(identity.Caller{ID: "k"}, "/v1/chat/completions", guardFormats[0].body(guardSecret), nil)
	if out.Status != 200 || !strings.Contains(string(r.up.Calls()[0].Body), guardSecret) {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if !strings.Contains(strings.Join(r.log.Lines(), "\n"), "GUARD exempt") {
		t.Error("the route line does not say the destination was exempt")
	}
}

func TestAHostInTheAllowListExemptsAndAnotherHostDoesNot(t *testing.T) {
	r := guardRig(t, guardRow("block"), tests.Reply{ContentType: "application/json", Body: okJSON})
	r.p.d.Guard.Allow = guardrail.Allow{Hosts: []string{"other.example"}}
	if out := r.runWith(identity.Caller{ID: "k"}, "/v1/chat/completions", guardFormats[0].body(guardSecret), nil); out.Status != 400 {
		t.Fatalf("an unrelated host exempted the request: %d", out.Status)
	}
	r = guardRig(t, guardRow("block"), tests.Reply{ContentType: "application/json", Body: okJSON})
	r.p.d.Guard.Allow = guardrail.Allow{Nets: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	if out := r.runWith(identity.Caller{ID: "k"}, "/v1/chat/completions", guardFormats[0].body(guardSecret), nil); out.Status != 200 {
		t.Fatalf("the loopback range did not exempt: %d %s", out.Status, out.Body)
	}
}

func TestACleanRequestIsUntouchedUnderEveryEnforcingMode(t *testing.T) {
	for _, mode := range []string{"redact", "mask", "block"} {
		r := guardRig(t, guardRow(mode), tests.Reply{ContentType: "application/json", Body: okJSON})
		clean := `{"model":"wire/short","messages":[{"role":"user","content":"sort a list in go, see 1.26.10 and 123e4567-e89b-12d3-a456-426614174000"}]}`
		if out := r.runWith(identity.Caller{ID: "k"}, "/v1/chat/completions", clean, nil); out.Status != 200 {
			t.Fatalf("%s: %d %s", mode, out.Status, out.Body)
		}
		if !strings.Contains(string(r.up.Calls()[0].Body), "123e4567-e89b-12d3-a456-426614174000") {
			t.Errorf("%s changed a clean request", mode)
		}
	}
}

func TestAComboMemberThatIsExemptAnswersWhenTheFirstIsBlocked(t *testing.T) {
	r := guardRig(t, guardRow("block"), tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("forced", "k1")
	r.p.d.Guard.Allow = guardrail.Allow{Providers: []string{"forced"}}
	r.p.d.Resolver = &routing.Resolver{Registry: r.p.d.Registry, Snapshot: routing.NewSnapshot(source{
		combos:       []string{"mycombo"},
		comboMembers: []repository.Combo{{Name: "mycombo", Models: []string{"wire/short", "forced/fm"}}},
	}, nil)}
	body := `{"model":"mycombo","messages":[{"role":"user","content":"token ` + guardSecret + `"}]}`
	out := r.runWith(identity.Caller{ID: "k"}, "/v1/chat/completions", body, nil)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	for _, c := range r.up.Calls() {
		if !strings.Contains(c.Path, "/chat/completions") {
			continue
		}
		if !strings.Contains(string(c.Body), guardSecret) {
			t.Errorf("only the exempt member may be called, and it gets the request as it is: %s", c.Body)
		}
	}
	if n := len(r.up.Calls()); n != 1 {
		t.Fatalf("%d upstream calls, want only the exempt member's", n)
	}
}

func TestAComboWithNoExemptMemberAnswersTheBlock(t *testing.T) {
	r := guardRig(t, guardRow("block"), tests.Reply{ContentType: "application/json", Body: okJSON})
	r.p.d.Resolver = &routing.Resolver{Registry: r.p.d.Registry, Snapshot: routing.NewSnapshot(source{
		combos:       []string{"mycombo"},
		comboMembers: []repository.Combo{{Name: "mycombo", Models: []string{"wire/short"}}},
	}, nil)}
	body := `{"model":"mycombo","messages":[{"role":"user","content":"token ` + guardSecret + `"}]}`
	out := r.runWith(identity.Caller{ID: "k"}, "/v1/chat/completions", body, nil)
	if out.Status != 400 || len(r.up.Calls()) != 0 || strings.Contains(string(out.Body), guardSecret) {
		t.Fatalf("%d %s calls=%d", out.Status, out.Body, len(r.up.Calls()))
	}
}

func TestAMaskedRequestNeverReadsOrWritesTheResponseCache(t *testing.T) {
	r := guardRig(t, guardRow("mask"), tests.Reply{ContentType: "application/json", Body: okJSON})
	c := &call{p: r.p, guard: guardState{policy: mustPolicy(t, `{"mode":"mask"}`)}}
	c.guard.found = guardrail.Findings{{Rule: "email", Action: guardrail.Mask, Count: 1}}
	if !c.guardHolds() {
		t.Fatal("a request with findings under an enforcing policy is not held out of the cache")
	}
	c.guard.found = nil
	if c.guardHolds() {
		t.Fatal("a clean request is held out of the cache")
	}
}

type failingSettings struct{}

func (failingSettings) Effective(context.Context) (document.Doc, error) {
	return document.Doc{}, errors.New("store down")
}

func TestAnUnreadablePolicyFailsClosedUntilOneHasLoaded(t *testing.T) {
	r := guardRig(t, guardRow("redact"), tests.Reply{ContentType: "application/json", Body: okJSON}, tests.Reply{ContentType: "application/json", Body: okJSON})
	r.p.d.Settings = failingSettings{}
	out := r.runWith(identity.Caller{ID: "k"}, "/v1/chat/completions", guardFormats[0].body(guardSecret), nil)
	if out.Status != http.StatusServiceUnavailable || len(r.up.Calls()) != 0 {
		t.Fatalf("no policy ever loaded: %d %s", out.Status, out.Body)
	}
	r.p.d.Settings = tests.Settings{JSON: guardRow("redact")}
	if out := r.runWith(identity.Caller{ID: "k"}, "/v1/chat/completions", guardFormats[0].body(guardSecret), nil); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	r.p.d.Settings = failingSettings{}
	out = r.runWith(identity.Caller{ID: "k"}, "/v1/chat/completions", guardFormats[0].body(guardSecret), nil)
	if out.Status != 200 {
		t.Fatalf("a read failure after a good load must keep the last policy: %d %s", out.Status, out.Body)
	}
	if got := string(r.up.Calls()[len(r.up.Calls())-1].Body); strings.Contains(got, guardSecret) {
		t.Fatalf("the last policy was not applied: %s", got)
	}
}

func TestARequestOverTheScanLimitIsRefusedByAnEnforcingModeButNotByDetect(t *testing.T) {
	big := strings.Repeat("word ", 500000)
	body := `{"model":"wire/short","messages":[{"role":"user","content":"` + big + `"}]}`
	r := guardRig(t, guardRow("redact"), tests.Reply{ContentType: "application/json", Body: okJSON})
	if out := r.runWith(identity.Caller{ID: "k"}, "/v1/chat/completions", body, nil); out.Status != 400 || len(r.up.Calls()) != 0 {
		t.Fatalf("%d", out.Status)
	}
	r = guardRig(t, guardRow("detect"), tests.Reply{ContentType: "application/json", Body: okJSON})
	if out := r.runWith(identity.Caller{ID: "k"}, "/v1/chat/completions", body, nil); out.Status != 200 {
		t.Fatalf("detect: %d", out.Status)
	}
}

func TestAMatchInAFieldTheHubCannotRewriteIsRefused(t *testing.T) {
	r := guardRig(t, guardRow("redact"), tests.Reply{ContentType: "application/json", Body: okJSON})
	body := `{"model":"wire/short","metadata":{"k":"` + guardSecret + `"},"messages":[{"role":"user","content":"hi"}]}`
	out := r.runWith(identity.Caller{ID: "k"}, "/v1/chat/completions", body, nil)
	if out.Status != 400 || len(r.up.Calls()) != 0 || strings.Contains(string(out.Body), guardSecret) {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
}

func TestAnInternalCallIsCheckedLikeAnyOther(t *testing.T) {
	r := guardRig(t, guardRow("redact"), tests.Reply{ContentType: "application/json", Body: okJSON})
	in := Input{Path: "/v1/chat/completions", Body: []byte(guardFormats[0].body(guardSecret)), Caller: identity.Caller{ID: "k"}, RequestID: "r", Internal: true}
	if out := r.handle(in); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if strings.Contains(string(r.up.Calls()[0].Body), guardSecret) {
		t.Fatal("an internal call carried the secret upstream")
	}
}

func mustPolicy(t *testing.T, doc string) *guardrail.Policy {
	t.Helper()
	p, err := guardrail.Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAnExemptDestinationTakesARequestWhoseSecretSitsInAFieldTheHubCannotRewrite(t *testing.T) {
	r := guardRig(t, guardRow("redact"), tests.Reply{ContentType: "application/json", Body: okJSON})
	r.p.d.Guard.Allow = guardrail.Allow{Providers: []string{"wire"}}
	body := `{"model":"wire/short","metadata":{"k":"` + guardSecret + `"},"messages":[{"role":"user","content":"hi"}]}`
	if out := r.runWith(identity.Caller{ID: "k"}, "/v1/chat/completions", body, nil); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
}

func guardCount(r *rig) string {
	var b strings.Builder
	r.p.d.Guard.Meter.(*metrics.Registry).Write(&b, metrics.Info{})
	return b.String()
}

func TestAFusionPanelCountsWhatTheRequestHeldOnce(t *testing.T) {
	ok := tests.Reply{ContentType: "application/json", Body: okJSON}
	r := fusionRig(t, `{"guardrails":{"mode":"redact"},"comboStrategies":{"chain":{"fallbackStrategy":"fusion","judgeModel":"wire/short"}}}`,
		[]string{"forced/fm", "wire/short"}, ok, ok, ok)
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	reg := metrics.New(nil)
	reg.GuardrailRules([]string{"github_token"})
	r.p.d.Guard = &Guardrail{Engine: &guardrail.Engine{}, Meter: reg}
	body := `{"model":"chain","messages":[{"role":"user","content":"my token is ` + guardSecret + ` ok"}]}`
	if out, _ := r.do("/v1/chat/completions", body); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	var b strings.Builder
	reg.Write(&b, metrics.Info{})
	if !strings.Contains(b.String(), `rllmx_guardrail_findings_total{rule="github_token",action="redact"} 1`) {
		t.Errorf("the panel and the judge counted the request's finding more than once:\n%s", b.String())
	}
}

func TestADetectOnlyPolicyIsScannedOncePerRequest(t *testing.T) {
	r := guardRig(t, guardRow("detect"), tests.Reply{ContentType: "application/json", Body: okJSON})
	out := r.runWith(identity.Caller{ID: "k"}, "/v1/chat/completions", guardFormats[0].body(guardSecret), nil)
	if out.Status != 200 || !strings.Contains(guardCount(r), `rllmx_guardrail_findings_total{rule="github_token",action="detect"} 1`) {
		t.Fatalf("%d %s", out.Status, guardCount(r))
	}
	if !strings.Contains(strings.Join(r.log.Lines(), "\n"), "GUARD github_token:detect×1") {
		t.Errorf("the route line lost the finding: %v", r.log.Lines())
	}
}

func TestABadPolicyIsLoggedOnceAndTheLastGoodOneStays(t *testing.T) {
	ok := tests.Reply{ContentType: "application/json", Body: okJSON}
	r := guardRig(t, guardRow("redact"), ok, ok, ok)
	if out := r.runWith(identity.Caller{ID: "k"}, "/v1/chat/completions", guardFormats[0].body(guardSecret), nil); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	r.p.d.Settings = tests.Settings{JSON: `{"guardrails":{"mode":"nonsense"}}`}
	for i := 1; i <= 2; i++ {
		out := r.runWith(identity.Caller{ID: "k"}, "/v1/chat/completions", guardFormats[0].body(guardSecret), nil)
		if out.Status != 200 || strings.Contains(string(r.up.Calls()[i].Body), guardSecret) {
			t.Fatalf("the last good policy was not kept: %d %s", out.Status, r.up.Calls()[i].Body)
		}
	}
	if n := strings.Count(strings.Join(r.log.Lines(), "\n"), "guardrail settings do not compile"); n != 1 {
		t.Errorf("the failure was logged %d times: %v", n, r.log.Lines())
	}
}
