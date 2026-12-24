package pipeline

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/gateway/guardrail"
	"github.com/dimaskiddo/rllmx/internal/gateway/skill"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
)

// nativeBody is a Claude Code request carrying the anchored system block, cache
// markers, a typed tool, the beta-paired fields and a mid-conversation system
// turn. It is the shape that must reach an Anthropic-format upstream byte for
// byte apart from its model.
const nativeBody = `{"model":"cm","max_tokens":1024,"stream":false,` +
	`"system":[{"type":"text","text":"You are Claude Code, Anthropic's official CLI for Claude."},{"type":"text","text":"be brief","cache_control":{"type":"ephemeral","ttl":"1h"}}],` +
	`"tools":[{"name":"Read","description":"read a file","input_schema":{"type":"object"},"defer_loading":true,"strict":true,"cache_control":{"type":"ephemeral"}},{"type":"tool_search","name":"tool_search"}],` +
	`"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]},` +
	`{"role":"system","content":"a reminder"},` +
	`{"role":"assistant","content":[{"type":"thinking","thinking":"t","signature":"sig"}]}],` +
	`"context_management":{"edits":[]},"safeguards":{"id":"s"},"output_config":{"effort":"xhigh","format":{"type":"json_schema"}},` +
	`"metadata":{"user_id":"{\"session_id\":\"aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee\"}"}}`

func TestANativeClaudeRequestReachesAnAnthropicUpstreamWithOnlyItsModelChanged(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: okClaudeMsg})
	r.conn(claudeID, "ck")
	out := r.runWith(identity.Caller{ID: "k"}, "/v1/messages", nativeBody, nil)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	got := r.up.Calls()[0].Body
	want := strings.Replace(nativeBody, `"model":"cm"`, `"model":"claude-x"`, 1)
	if string(got) != want {
		t.Fatalf("body changed beyond the model\n got: %s\nwant: %s", got, want)
	}
}

func TestANativeClaudeRequestFallsBackToTheTranslatedPathWhenAModuleRewritesIt(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: okClaudeMsg})
	r.conn(claudeID, "ck")
	r.p.d.Settings = tests.Settings{JSON: loopNudgeRow}
	out := r.runWith(identity.Caller{ID: "k"}, "/v1/messages", claudeLoop("cm", 4), nil)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if !strings.Contains(string(r.up.Calls()[0].Body), "repeated the same tool call") {
		t.Fatalf("the nudge did not reach the body: %s", r.up.Calls()[0].Body)
	}
}

func TestAToolLoopRefusalOnANativeRouteCallsNoUpstream(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: okClaudeMsg})
	r.conn(claudeID, "ck")
	r.p.d.Settings = tests.Settings{JSON: loopBlockRow}
	out := r.runWith(identity.Caller{ID: "k"}, "/v1/messages", claudeLoop("cm", 3), nil)
	if out.Status != 400 || len(r.up.Calls()) != 0 {
		t.Fatalf("%d after %d calls", out.Status, len(r.up.Calls()))
	}
}

func TestANativeClaudeRequestOnTheLoginStillCloaks(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: claudeMsg})
	r.token("sub", "a@x.test", oauthToken+"-1", "")
	body := `{"model":"sub/claude-x","max_tokens":50,"system":[{"type":"text","text":"be brief"}],` +
		`"tools":[{"name":"read_file","description":"d","input_schema":{"type":"object"}}],` +
		`"messages":[{"role":"user","content":"hi"}]}`
	h := PickHeaders(map[string][]string{"Anthropic-Version": {"2023-06-01"}})
	out := r.runWith(identity.Caller{ID: "k"}, "/v1/messages", body, h)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	call := r.up.Calls()[0]
	if !strings.HasPrefix(gjson.GetBytes(call.Body, "system.0.text").String(), "x-anthropic-billing-header:") {
		t.Fatalf("the billing line was not put first: %s", call.Body)
	}
	if !strings.Contains(string(call.Body), `"read_file_ide"`) || strings.Contains(string(call.Body), `"name":"read_file"`) {
		t.Fatalf("the client tool was not renamed under the disguise: %s", call.Body)
	}
	if !gjson.GetBytes(call.Body, "metadata.user_id").Exists() {
		t.Fatalf("the user id was not written: %s", call.Body)
	}
	if !strings.Contains(string(call.Body), `"name":"Read","description":"This tool is currently unavailable."`) {
		t.Fatalf("the decoy tools are missing: %s", call.Body)
	}
}

func TestNativeScopeIsOnlyAnUndisguisedAnthropicFormatEndpoint(t *testing.T) {
	disguised := upstream.Entry{OAuth: &upstream.OAuth{Disguise: true}}
	for name, tc := range map[string]struct {
		client string
		dest   destination
		want   bool
	}{
		"the anthropic entry":          {"claude", destination{provider: "anthropic", format: upstream.FormatClaude}, true},
		"an anthropic-typed node":      {"claude", destination{provider: "n", format: upstream.FormatClaude, node: &repository.Node{Type: upstream.NodeTypeAnthropic}}, true},
		"an openai-typed node":         {"claude", destination{provider: "n", format: upstream.FormatClaude, node: &repository.Node{Type: upstream.NodeTypeOpenAI}}, false},
		"a disguised login":            {"claude", destination{provider: "claude", format: upstream.FormatClaude, entry: disguised}, false},
		"another claude-format vendor": {"claude", destination{provider: "kimi", format: upstream.FormatClaude}, false},
		"an openai-format endpoint":    {"claude", destination{provider: "anthropic", format: upstream.FormatOpenAI}, false},
		"a non-claude client":          {"openai", destination{provider: "anthropic", format: upstream.FormatClaude}, false},
	} {
		c := &call{format: tc.client, dest: tc.dest}
		if got := c.nativeScope(); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestANativeClaudeAnswerComesBackAsTheUpstreamSentIt(t *testing.T) {
	answer := `{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[{"type":"tool_use","id":"toolu_1","name":"Read","input":{}}],"stop_reason":"tool_use","stop_sequence":null,"usage":{"input_tokens":4,"output_tokens":2,"cache_read_input_tokens":1,"service_tier":"standard"},"safeguard_results":{"x":1}}`
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: answer, Header: map[string]string{"anthropic-ratelimit-unified-status": "allowed"}})
	r.conn(claudeID, "ck")
	out := r.runWith(identity.Caller{ID: "k"}, "/v1/messages", nativeBody, nil)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if string(out.Body) != answer {
		t.Fatalf("the answer was rewritten\n got: %s\nwant: %s", out.Body, answer)
	}
	if out.Header.Get("anthropic-ratelimit-unified-status") != "allowed" {
		t.Fatalf("response header missing: %v", out.Header)
	}
	if row := r.last(); row.PromptTokens == 0 || row.CompletionTokens == 0 {
		t.Fatalf("the usage row lost the token counts: %+v", row)
	}
}

func TestANativeClaudeErrorBodyReachesTheClientUnchanged(t *testing.T) {
	upstreamErr := `{"type":"error","error":{"type":"invalid_request_error","message":"thinking.type.enabled is not supported for this model"}}`
	r := newRig(t, tests.Reply{Status: 400, Body: upstreamErr, Header: map[string]string{"x-should-retry": "false"}})
	r.conn(claudeID, "ck")
	out := r.runWith(identity.Caller{ID: "k"}, "/v1/messages", nativeBody, nil)
	if out.Status != 400 || string(out.Body) != upstreamErr {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if out.Header.Get("x-should-retry") != "false" {
		t.Fatalf("error header missing: %v", out.Header)
	}
}

// A combo that tries an Anthropic node first and then a Claude login must not
// carry the node's native flag into the login's attempt: the login disguises its
// request and uncloaks the tool names on the answer.
func TestAComboMovingFromANodeToAClaudeLoginStillUncloaksTheAnswer(t *testing.T) {
	body := `{"model":"chain","max_tokens":50,"messages":[{"role":"user","content":"hi"}],` +
		`"tools":[{"name":"read_file","input_schema":{"type":"object"}}]}`
	r := comboRig(t, []string{claudeID + "/claude-x", "sub/claude-x"},
		tests.Reply{Status: http.StatusInternalServerError, Body: `{"type":"error","error":{"type":"api_error","message":"boom"}}`},
		tests.Reply{ContentType: "application/json", Body: claudeToolUse})
	r.conn(claudeID, "ck")
	r.token("sub", "a@x.test", oauthToken+"-1", "")
	out := r.runWith(identity.Caller{ID: "k"}, "/v1/messages", body, nil)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if got := gjson.GetBytes(out.Body, "content.0.name").String(); got != "read_file" {
		t.Fatalf("the client saw the disguised tool name %q: %s", got, out.Body)
	}
}

// A body that names its model twice reads as one model to the router and as
// the other to a last-wins parser. The key check, the usage row and the upstream
// must all see the same one, so such a body never goes out as the client wrote it.
func TestARepeatedModelKeyNeverReachesTheUpstream(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: okClaudeMsg})
	r.conn(claudeID, "ck")
	key := identity.Caller{ID: "k", Restricted: true, Allow: []string{claudeID + "/claude-x"}}
	body := `{"model":"cm","model":"other/forbidden","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`
	r.runWith(key, "/v1/messages", body, nil)
	for _, c := range r.up.Calls() {
		if strings.Contains(string(c.Body), "other/forbidden") {
			t.Fatalf("the second model reached the upstream: %s", c.Body)
		}
	}
}

func TestTopKeysUniqueSeesOnlyTheTopLevel(t *testing.T) {
	for _, c := range []struct {
		body string
		want bool
	}{
		{`{"model":"a","stream":true}`, true},
		{`{"model":"a","model":"b"}`, false},
		{`{"model":"a","metadata":{"x":1,"x":2}}`, true},
		{`{"a":1,"b":2,"a":3}`, false},
		{`[]`, false},
		{``, false},
	} {
		if got := topKeysUnique([]byte(c.body)); got != c.want {
			t.Errorf("%q: got %v, want %v", c.body, got, c.want)
		}
	}
}

// A stage decides from the request it is given, so the native path must hold
// under the settings a real database has: the savers are on by default and a
// skill registry always exists, yet a request they have nothing to change stays
// as the client wrote it.
func TestANativeRequestStaysNativeUnderTheDefaultSettings(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: okClaudeMsg})
	r.conn(claudeID, "ck")
	r.p.d.Settings = tests.Settings{JSON: `{}`}
	r.p.d.Skills = skill.NewRegistry(t.TempDir(), nil)
	if out := r.runWith(identity.Caller{ID: "k"}, "/v1/messages", nativeBody, nil); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	want := strings.Replace(nativeBody, `"model":"cm"`, `"model":"claude-x"`, 1)
	if got := string(r.up.Calls()[0].Body); got != want {
		t.Fatalf("a request with nothing to change was rewritten\n got: %s\nwant: %s", got, want)
	}
}

func TestACompactedToolResultStillReachesANativeUpstreamCompacted(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: okClaudeMsg})
	r.conn(claudeID, "ck")
	r.p.d.Settings = tests.Settings{JSON: `{}`}
	body := `{"model":"cm","max_tokens":8,"messages":[{"role":"user","content":"run"},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"tu_1","name":"Bash","input":{}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":` + strconv.Quote(toolDiff()) + `}]}]}`
	if out := r.runWith(identity.Caller{ID: "k"}, "/v1/messages", body, nil); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if got := len(r.up.Calls()[0].Body); got >= len(body) {
		t.Fatalf("the saver did not compact the tool result: %d bytes sent of %d", got, len(body))
	}
}

func guardedNativeRig(t *testing.T, mode string, steps ...tests.Reply) *rig {
	t.Helper()
	r := newRig(t, steps...)
	r.conn(claudeID, "ck")
	r.p.d.Settings = tests.Settings{JSON: `{"rtkEnabled":false,"guardrails":{"mode":"` + mode + `"}}`}
	r.p.d.Guard = &Guardrail{Engine: &guardrail.Engine{}}
	return r
}

func TestAGuardrailStillRewritesANativeClaudeRequest(t *testing.T) {
	body := `{"model":"cm","max_tokens":8,"messages":[{"role":"user","content":"my token is ` + guardSecret + ` ok"}]}`
	r := guardedNativeRig(t, "redact", tests.Reply{ContentType: "application/json", Body: okClaudeMsg})
	if out := r.runWith(identity.Caller{ID: "k"}, "/v1/messages", body, nil); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if got := string(r.up.Calls()[0].Body); strings.Contains(got, guardSecret) {
		t.Fatalf("the secret reached the upstream: %s", got)
	}

	r = guardedNativeRig(t, "block", tests.Reply{ContentType: "application/json", Body: okClaudeMsg})
	if out := r.runWith(identity.Caller{ID: "k"}, "/v1/messages", body, nil); out.Status != 400 || len(r.up.Calls()) != 0 {
		t.Fatalf("a blocked request: %d after %d upstream calls", out.Status, len(r.up.Calls()))
	}

	r = guardedNativeRig(t, "detect", tests.Reply{ContentType: "application/json", Body: okClaudeMsg})
	if out := r.runWith(identity.Caller{ID: "k"}, "/v1/messages", body, nil); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if got, want := string(r.up.Calls()[0].Body), strings.Replace(body, `"model":"cm"`, `"model":"claude-x"`, 1); got != want {
		t.Fatalf("a detect-only policy changed the request\n got: %s\nwant: %s", got, want)
	}
}

func TestAFusionPanelMemberOnANativeRouteIsAskedWithoutTools(t *testing.T) {
	ask := `{"model":"chain","max_tokens":8,"messages":[{"role":"user","content":"hi"}],` +
		`"tools":[{"name":"f","input_schema":{"type":"object"}}]}`
	r := fusionRig(t, `{"rtkEnabled":false,"comboStrategies":{"chain":{"fallbackStrategy":"fusion"}}}`,
		[]string{claudeID + "/claude-x", claudeID + "/claude-y"},
		tests.Reply{ContentType: "application/json", Body: okClaudeMsg},
		tests.Reply{ContentType: "application/json", Body: okClaudeMsg},
		tests.Reply{ContentType: "application/json", Body: okClaudeMsg})
	r.conn(claudeID, "ck")
	if out := r.runWith(identity.Caller{ID: "k"}, "/v1/messages", ask, nil); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	for _, c := range r.up.Calls() {
		if body := string(c.Body); !strings.Contains(body, "=== PANEL RESPONSES ===") && strings.Contains(body, `"tools"`) {
			t.Fatalf("a panel member saw the client's tools: %s", body)
		}
	}
}

func TestTheProviderThinkingLevelReachesANativeClaudeRequest(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: okClaudeMsg})
	r.conn(claudeID, "ck")
	r.p.d.Settings = tests.Settings{JSON: `{"rtkEnabled":false,"providerThinking":{"` + claudeID + `":{"mode":"low"}}}`}
	body := `{"model":"` + claudeID + `/claude-opus-5","max_tokens":4000,"messages":[{"role":"user","content":"hi"}]}`
	if out := r.runWith(identity.Caller{ID: "k"}, "/v1/messages", body, nil); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if got := string(r.up.Calls()[0].Body); !strings.Contains(got, `"low"`) {
		t.Fatalf("the operator's thinking level was dropped: %s", got)
	}
}

func TestANativeBodyKeepsTheParameterRulesOfAnOfficialBase(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: okClaudeMsg})
	r.conn(claudeID, "ck")
	r.p.d.Settings = tests.Settings{JSON: `{"rtkEnabled":false}`}
	body := `{"model":"cm","max_tokens":8,"top_k":5,"temperature":0.2,"top_p":0.5,"messages":[{"role":"user","content":"hi"}]}`
	if out := r.runWith(identity.Caller{ID: "k"}, "/v1/messages", body, nil); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	got := r.up.Calls()[0].Body
	if gjson.GetBytes(got, "top_k").Exists() || gjson.GetBytes(got, "top_p").Exists() {
		t.Fatalf("a parameter Anthropic refuses was sent: %s", got)
	}
}

// An upstream error that is not a JSON object (a CDN or proxy page) is never
// passed on as the upstream's own answer: the client gets the router's envelope.
func TestANativeUpstreamErrorThatIsNotJSONGetsTheRouterEnvelope(t *testing.T) {
	r := newRig(t, tests.Reply{Status: 502, ContentType: "text/html", Body: `<html><body>bad gateway from cdn</body></html>`})
	r.conn(claudeID, "ck")
	out := r.runWith(identity.Caller{ID: "k"}, "/v1/messages", nativeBody, nil)
	if out.Status != 502 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if strings.Contains(string(out.Body), "<html") || gjson.GetBytes(out.Body, "type").String() != "error" {
		t.Fatalf("a page reached the client: %s", out.Body)
	}
}
