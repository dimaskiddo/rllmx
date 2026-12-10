package handler

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/gateway/guardrail"
	"github.com/dimaskiddo/rllmx/internal/gateway/pipeline"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
)

func guardrailRig(t *testing.T) *mgmtRig {
	t.Helper()
	m := newMgmtRig(t)
	m.settingsRoutes(&Settings{DB: func() *repository.Store { return m.st.Store }, Auth: m.auth})
	g := &Guardrails{Allow: guardrail.Allow{Providers: []string{"ollama-local"}}}
	m.guard.Handle(m.router, server.ClassAlwaysProtected, http.MethodGet, "/api/guardrails", g.Detectors)
	m.guard.Handle(m.router, server.ClassAlwaysProtected, http.MethodPost, "/api/guardrails/test", g.Test)
	return m
}

func TestTheGuardrailSettingIsValidatedByTheGuardrailPackageAndStoredOnlyWhenItCompiles(t *testing.T) {
	m := guardrailRig(t)
	code, out, _ := m.call(http.MethodGet, "/api/settings", "", true)
	if code != 200 || gjson.Parse(guardJSON(out["guardrails"])).Get("mode").String() != "detect" {
		t.Fatalf("default: %d %v", code, out["guardrails"])
	}
	good := `{"guardrails":{"mode":"mask","detectors":{"email":{"action":"redact"},"ipv4":{"enabled":true}},"rules":[{"name":"acme","kind":"regex","pattern":"ACME-[0-9]{4}","action":"block"}]}}`
	if code, _, raw := m.call(http.MethodPatch, "/api/settings", good, true); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	_, out, _ = m.call(http.MethodGet, "/api/settings", "", true)
	if got := gjson.Parse(guardJSON(out["guardrails"])).Get("rules.0.name").String(); got != "acme" {
		t.Errorf("not stored: %v", out["guardrails"])
	}
	for name, bad := range map[string]string{
		"unknown mode":     `{"guardrails":{"mode":"nuke"}}`,
		"invalid re2":      `{"guardrails":{"rules":[{"name":"a","kind":"regex","pattern":"(secret-pattern"}]}}`,
		"empty match":      `{"guardrails":{"rules":[{"name":"a","kind":"regex","pattern":"a*"}]}}`,
		"unknown field":    `{"guardrails":{"enabled":true}}`,
		"unknown detector": `{"guardrails":{"detectors":{"nope":{}}}}`,
		"not an object":    `{"guardrails":"on"}`,
	} {
		code, _, raw := m.call(http.MethodPatch, "/api/settings", bad, true)
		if code != 400 {
			t.Errorf("%s: %d %s", name, code, raw)
		}
		if strings.Contains(raw, "secret-pattern") {
			t.Errorf("%s: the error repeats the pattern: %s", name, raw)
		}
	}
	_, out, _ = m.call(http.MethodGet, "/api/settings", "", true)
	if got := gjson.Parse(guardJSON(out["guardrails"])).Get("mode").String(); got != "mask" {
		t.Errorf("a refused write changed the stored policy: %v", out["guardrails"])
	}
}

func TestTheDryRunAnswersWhatTheModeWouldSend(t *testing.T) {
	m := guardrailRig(t)
	secret := "ghp_" + strings.Repeat("a1", 20)
	mail := "user" + "@" + "mail.example.com"
	sample := "token " + secret + " mail " + mail + " ok"
	tests := []struct {
		mode    string
		want    string
		hits    int64
		blocked bool
	}{
		{"redact", "token [REDACTED:GITHUB_TOKEN] mail [REDACTED:EMAIL] ok", 2, false},
		{"detect", sample, 2, false},
		{"mask", "token <<RLLMX_SECRET_1>> mail <<RLLMX_SECRET_2>> ok", 2, false},
		{"block", sample, 2, true},
		{"off", sample, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.mode, func(t *testing.T) {
			body := `{"text":"` + sample + `","config":{"mode":"` + tt.mode + `"}}`
			code, out, raw := m.call(http.MethodPost, "/api/guardrails/test", body, true)
			if code != 200 {
				t.Fatalf("%d %s", code, raw)
			}
			if got := out["output"]; got != tt.want {
				t.Errorf("output = %v, want %q", got, tt.want)
			}
			if n := gjson.Get(raw, "findings.#").Int(); n != tt.hits {
				t.Errorf("findings = %d: %s", n, raw)
			}
			if got := gjson.Get(raw, "blocked").Bool(); got != tt.blocked {
				t.Errorf("blocked = %v", got)
			}
		})
	}
}

func TestTheDryRunRefusesABadSampleOrConfig(t *testing.T) {
	m := guardrailRig(t)
	for name, body := range map[string]string{
		"no text":    `{"config":{"mode":"redact"}}`,
		"bad config": `{"text":"x","config":{"mode":"nuke"}}`,
		"too large":  `{"text":"` + strings.Repeat("a", maxGuardrailTest+1) + `"}`,
		"not json":   `nope`,
	} {
		if code, _, raw := m.call(http.MethodPost, "/api/guardrails/test", body, true); code != 400 && code != 422 {
			t.Errorf("%s: %d %s", name, code, raw)
		}
	}
}

func TestTheDetectorListNamesTheBuiltInsAndTheOperatorsExemptions(t *testing.T) {
	m := guardrailRig(t)
	code, _, raw := m.call(http.MethodGet, "/api/guardrails", "", true)
	if code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	if gjson.Get(raw, "allow.providers.0").String() != "ollama-local" || !gjson.Get(raw, `detectors.#(id=="payment_card")`).Exists() {
		t.Errorf("%s", raw)
	}
	if gjson.Get(raw, `detectors.#(id=="ipv4").defaultOn`).Bool() {
		t.Error("ipv4 is on by default")
	}
	for _, d := range gjson.Get(raw, "detectors").Array() {
		id := d.Get("id").String()
		if own := d.Get("ownAction").Bool(); own != (id == "ipv4" || id == "ipv6") {
			t.Errorf("%s ownAction = %v", id, own)
		}
	}
}

func TestTheGuardrailRoutesNeedASessionEvenWhenLoginIsOptional(t *testing.T) {
	m := guardrailRig(t)
	for _, req := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/guardrails", ""},
		{http.MethodPost, "/api/guardrails/test", `{"text":"x"}`},
	} {
		if code, _, _ := m.call(req.method, req.path, req.body, false); code != 401 {
			t.Errorf("%s %s without a session: %d", req.method, req.path, code)
		}
	}
}

func guardJSON(v any) string {
	b, _ := codec.Marshal(v)
	return string(b)
}

// guardChatRig is the chat handler over a pipeline whose guardrail is on, so the
// stream and the error leave through the real handler and its writers.
func guardChatRig(t *testing.T, mode string, steps ...tests.Reply) *chatRig {
	t.Helper()
	return newChatRigWith(t, 1<<20, func(d *pipeline.Deps) {
		d.Settings = tests.Settings{JSON: `{"guardrails":{"mode":"` + mode + `"}}`}
		d.Guard = &pipeline.Guardrail{Engine: &guardrail.Engine{}}
	}, steps...)
}

func guardSplit(text string) []string {
	var out []string
	for i := 0; i < len(text); i++ {
		out = append(out, `data: {"id":"chatcmpl-abc12345","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":{"content":"`+
			strings.ReplaceAll(text[i:i+1], `"`, `\"`)+`"}}]}`+"\n\n")
	}
	return append(out, `data: {"id":"chatcmpl-abc12345","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\n", "data: [DONE]\n\n")
}

func TestAMaskedSecretComesBackWholeOverARealSSEResponse(t *testing.T) {
	secret := "ghp_" + strings.Repeat("a1", 20)
	r := guardChatRig(t, "mask", tests.Reply{ContentType: "text/event-stream", Chunks: guardSplit("you sent <<RLLMX_SECRET_1>> ok")})
	rec := r.post(context.Background(), `{"model":"`+chatModel+`","stream":true,"messages":[{"role":"user","content":"token `+secret+`"}]}`, nil)
	body := rec.Body.String()
	if rec.Code != 200 || strings.Contains(body, "RLLMX") || !strings.Contains(body, secret) || strings.Count(body, "data: [DONE]") != 1 {
		t.Fatalf("%d %s", rec.Code, body)
	}
	if strings.Contains(string(r.up.Calls()[0].Body), secret) {
		t.Fatal("the secret reached the upstream")
	}
}

func TestAMaskedSecretComesBackWholeOverARealNDJSONResponse(t *testing.T) {
	secret := "ghp_" + strings.Repeat("a1", 20)
	r := guardChatRig(t, "mask", tests.Reply{ContentType: "text/event-stream", Chunks: guardSplit("you sent <<RLLMX_SECRET_1>> ok")})
	rec := r.postTo(context.Background(), "/v1/api/chat", `{"model":"`+chatModel+`","messages":[{"role":"user","content":"token `+secret+`"}]}`, nil)
	body := rec.Body.String()
	if rec.Code != 200 || strings.Contains(body, "RLLMX") || !strings.Contains(body, secret) {
		t.Fatalf("%d %s", rec.Code, body)
	}
	for _, line := range strings.Split(strings.TrimSpace(body), "\n") {
		if !gjson.Valid(line) {
			t.Fatalf("a line is not JSON: %q", line)
		}
	}
}

func TestABlockedRequestIsARealClientErrorThatNamesNoSecret(t *testing.T) {
	secret := "ghp_" + strings.Repeat("a1", 20)
	r := guardChatRig(t, "block", tests.Reply{ContentType: "application/json", Body: chatReply})
	for path, key := range map[string]string{
		"/v1/chat/completions": "error.type", "/v1/messages": "error.type", "/v1/responses": "error.type", "/v1/api/chat": "error",
	} {
		body := `{"model":"` + chatModel + `","max_tokens":9,"messages":[{"role":"user","content":"token ` + secret + `"}]}`
		if path == "/v1/responses" {
			body = `{"model":"` + chatModel + `","input":"token ` + secret + `"}`
		}
		rec := r.postTo(context.Background(), path, body, nil)
		if rec.Code != 400 || strings.Contains(rec.Body.String(), secret) || !gjson.Get(rec.Body.String(), key).Exists() {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
	}
	if len(r.up.Calls()) != 0 {
		t.Fatalf("%d upstream calls for blocked requests", len(r.up.Calls()))
	}
}

func TestTheDryRunWithNoSettingsPostedIsTheDefaultModeWhichOnlyDetects(t *testing.T) {
	m := guardrailRig(t)
	mail := "user" + "@" + "mail.example.com"
	code, out, raw := m.call(http.MethodPost, "/api/guardrails/test", `{"text":"mail `+mail+` ok"}`, true)
	if code != 200 || out["output"] != "mail "+mail+" ok" || gjson.Get(raw, "findings.0.action").String() != "detect" {
		t.Fatalf("%d %s", code, raw)
	}
}
