package pipeline

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/gateway/plan"
	"github.com/dimaskiddo/rllmx/internal/gateway/skill"
	"github.com/dimaskiddo/rllmx/internal/llm/stream"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
)

func TestClientTool(t *testing.T) {
	h := func(kv ...string) http.Header {
		out := http.Header{}
		for i := 0; i < len(kv); i += 2 {
			out.Set(kv[i], kv[i+1])
		}
		return out
	}
	cases := []struct {
		name string
		hdr  http.Header
		ua   string
		want string
	}{
		{"claude code agent", nil, "claude-cli/2.1.0 (external, cli)", ClientClaude},
		{"claude code lower", nil, "Claude-Code/1", ClientClaude},
		{"x-app cli", h("X-App", "cli"), "node", ClientClaude},
		{"x-app other", h("X-App", "web"), "node", ""},
		{"codex tui", nil, "codex-tui/1", ClientCodex},
		{"codex rust", nil, "codex_cli_rs/0.1", ClientCodex},
		{"codex desktop", nil, "Codex Desktop 3", ClientCodex},
		{"originator", h("Originator", "codex_vscode"), "x", ClientCodex},
		{"originator prefix only", h("Originator", "not_codex_"), "x", ""},
		{"gemini", nil, "gemini-cli/1", ClientGemini},
		{"copilot agent", nil, "GitHubCopilotChat/1", ClientCopilot},
		{"copilot intent", h("Openai-Intent", "conversation-panel"), "x", ClientCopilot},
		{"copilot initiator", h("X-Initiator", "user"), "x", ClientCopilot},
		{"deepseek", nil, "deepseek-tui", ClientDeepSeek},
		{"copilot wins over claude", h("X-Initiator", "user"), "claude-cli", ClientCopilot},
		{"curl", nil, "curl/8", ""},
		{"nothing", nil, "", ""},
		{"agent from the header when none given", h("User-Agent", "claude-cli/1"), "", ClientClaude},
	}
	for _, tc := range cases {
		if got := clientTool(tc.hdr, tc.ua); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestOnlyTheHeadersThePipelineReadsAreKept(t *testing.T) {
	in := http.Header{}
	for _, k := range []string{"Authorization", "Cookie", "X-Forwarded-For", "X-Api-Key", "Content-Length"} {
		in.Set(k, "secret")
	}
	in.Set("User-Agent", "ua")
	in.Set("Anthropic-Beta", "a,b")
	in.Add("Anthropic-Beta", "c")
	in.Set("X-9router-Auto-Plan", "off")
	out := PickHeaders(in)
	if len(out) != 3 || out.Get("User-Agent") != "ua" || len(out.Values("Anthropic-Beta")) != 2 || out.Get("X-9router-Auto-Plan") != "off" {
		t.Fatalf("%v", out)
	}
}

func TestTheBetaListFollowsTheModelTheBodyAndTheCredential(t *testing.T) {
	b := &upstream.Beta{Base: []string{betaClaudeCode, "interleaved", "count", "ctxmgmt"}}
	plain := []byte(`{}`)
	first := betaInput{OAuth: true, FirstParty: true}
	cases := []struct {
		name   string
		model  string
		body   []byte
		in     betaInput
		has    []string
		hasNot []string
	}{
		{"base and the login flag", "claude-haiku-5-5", plain, betaInput{OAuth: true}, []string{betaClaudeCode, "interleaved", "count", "ctxmgmt", betaOAuth, betaExtendedCache}, []string{betaAdvancedToolUse, betaEffort, betaInlineTools}},
		{"an API key has no login flag", "claude-haiku-5-5", plain, betaInput{}, []string{betaClaudeCode}, []string{betaOAuth, betaExtendedCache}},
		{"opus first party", "claude-opus-5", plain, first, []string{betaAdvancedToolUse, betaEffort, betaInlineTools, betaAdvisorTool, betaMidToolChanges}, []string{betaPerTurnControl}},
		{"opus on another host", "claude-opus-5", plain, betaInput{OAuth: true}, []string{betaAdvancedToolUse, betaEffort}, []string{betaInlineTools, betaAdvisorTool, betaMidToolChanges}},
		{"sonnet 5 has no tool changes", "claude-sonnet-5", plain, first, []string{betaAdvancedToolUse, betaInlineTools}, []string{betaMidToolChanges}},
		{"sonnet 5.5 has none either", "claude-sonnet-5-5", plain, first, []string{betaEffort}, []string{betaMidToolChanges}},
		{"opus 5.5 takes per turn control", "claude-opus-5-5", plain, first, []string{betaPerTurnControl}, nil},
		{"a prefix does not make a model", "my-claude-opus", plain, first, nil, []string{betaAdvancedToolUse, betaEffort}},
		{"a 1m suffix", "claude-opus-5[1m]", plain, first, []string{betaContext1M}, nil},
		{"structured output", "claude-haiku-5-5", []byte(`{"output_config":{"format":{"type":"json_schema"}}}`), first, []string{betaStructuredOutputs}, nil},
		{"fast mode", "claude-haiku-5-5", []byte(`{"speed":"fast"}`), first, []string{betaFastMode}, nil},
		{"no fast mode without it", "claude-haiku-5-5", plain, first, nil, []string{betaFastMode, betaStructuredOutputs}},
		{"an hour cache without a login", "claude-haiku-5-5", []byte(`{"system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral","ttl":"1h"}}]}`), betaInput{}, []string{betaExtendedCache}, nil},
		{"a mid conversation system turn", "claude-haiku-5-5", []byte(`{"messages":[{"role":"user","content":"a"},{"role":"system","content":"b"}]}`), betaInput{}, []string{betaMidSystem, betaMidToolChanges}, nil},
		{"a leading system turn needs no beta", "claude-haiku-5-5", []byte(`{"messages":[{"role":"system","content":"b"},{"role":"user","content":"a"}]}`), betaInput{}, nil, []string{betaMidSystem}},
		{"a tool search tool", "claude-haiku-5-5", []byte(`{"tools":[{"type":"tool_search_tool_regex_20251119","name":"tool_search_tool_regex"}]}`), first, []string{betaAdvancedToolUse}, nil},
		{"thinking updates unless disabled", "claude-haiku-5-5", []byte(`{"thinking":{"type":"enabled","display":"updates"}}`), first, []string{betaThinkingDisplay}, nil},
		{"disabled thinking asks for no display flag", "claude-haiku-5-5", []byte(`{"thinking":{"type":"disabled","display":"updates"}}`), first, nil, []string{betaThinkingDisplay}},
	}
	for _, tc := range cases {
		got := strings.Split(betaList(b, tc.model, tc.body, tc.in), ",")
		for _, f := range tc.has {
			if !slices.Contains(got, f) {
				t.Errorf("%s: %v lacks %s", tc.name, got, f)
			}
		}
		for _, f := range tc.hasNot {
			if slices.Contains(got, f) {
				t.Errorf("%s: %v has %s", tc.name, got, f)
			}
		}
		if len(slices.Compact(slices.Sorted(slices.Values(got)))) != len(got) {
			t.Errorf("%s: a flag repeats: %v", tc.name, got)
		}
	}
	if got := betaList(nil, "m", plain, betaInput{Client: []string{"x", "x"}}); got != "x" {
		t.Errorf("no provider list: %q", got)
	}
}

func TestANonNativeClientKeepsOnlyTheBetaFlagsThisRouterKnows(t *testing.T) {
	b := &upstream.Beta{Base: []string{betaClaudeCode}}
	client := []string{betaTiming, "zz-unknown"}
	got := betaList(b, "claude-haiku-5-5", []byte(`{}`), betaInput{OAuth: true, Client: client})
	if !strings.Contains(got, betaTiming) || strings.Contains(got, "zz-unknown") {
		t.Fatalf("%q", got)
	}
	if native := betaList(b, "claude-haiku-5-5", []byte(`{}`), betaInput{OAuth: true, Native: true, Client: client}); !strings.Contains(native, "zz-unknown") {
		t.Fatalf("a native client keeps its own list: %q", native)
	}
}

func TestAConfirmedNativeClientKeepsItsOwnBetaListMinusRedactionWhenItAsksForSummaries(t *testing.T) {
	b := &upstream.Beta{Base: []string{betaClaudeCode}}
	client := []string{betaClaudeCode, betaRedactThinking, "mine"}
	got := betaList(b, "claude-haiku-5-5", []byte(`{"thinking":{"type":"enabled","display":"summarized"}}`), betaInput{OAuth: true, Native: true, Client: client})
	if strings.Contains(got, betaRedactThinking) || !strings.HasPrefix(got, betaClaudeCode+","+betaOAuth+",") || !strings.Contains(got, "mine") {
		t.Fatalf("%q", got)
	}
	if got := betaList(b, "claude-haiku-5-5", []byte(`{}`), betaInput{OAuth: true, Native: true, Client: client}); !strings.Contains(got, betaRedactThinking) {
		t.Fatalf("a native client that asks for redaction lost it: %q", got)
	}
	if got := betaList(b, "claude-haiku-5-5", []byte(`{}`), betaInput{OAuth: true, Client: client}); !strings.Contains(got, betaRedactThinking) {
		t.Fatalf("a flag the table does not know is forwarded: %q", got)
	}
}

func TestOnlyAConfirmedClaudeCodeRequestIsNative(t *testing.T) {
	good := http.Header{"User-Agent": {"claude-cli/2.1.337 (external, cli)"}, "X-App": {"cli"}, "Anthropic-Beta": {betaClaudeCode}}
	uid := `{"metadata":{"user_id":"{\"device_id\":\"d\",\"account_uuid\":\"a\",\"session_id\":\"s\"}"}}`
	billing := `{"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=1; cch=1;"}]}`
	cases := []struct {
		name string
		h    http.Header
		body string
		want bool
	}{
		{"all signals", good, uid, true},
		{"a billing line stands in for the user id", good, billing, true},
		{"no user id and no billing", good, `{}`, false},
		{"no x-app", http.Header{"User-Agent": good["User-Agent"], "Anthropic-Beta": good["Anthropic-Beta"]}, uid, false},
		{"a non native entry point", http.Header{"User-Agent": {"claude-cli/2.1.337 (external, mcp)"}, "X-App": {"cli"}, "Anthropic-Beta": good["Anthropic-Beta"]}, uid, false},
		{"another agent", http.Header{"User-Agent": {"my-sdk/1"}, "X-App": {"cli"}, "Anthropic-Beta": good["Anthropic-Beta"]}, uid, false},
		{"neither beta nor billing", http.Header{"User-Agent": good["User-Agent"], "X-App": {"cli"}}, uid, false},
	}
	for _, tc := range cases {
		if got := confirmedClaudeCode(tc.h, []byte(tc.body)); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestClientBetaFlagsAreCheckedAndBounded(t *testing.T) {
	h := http.Header{}
	h.Add("Anthropic-Beta", "good-flag, other.flag ,BAD,has space,with\r\nnewline,x\x00y")
	got := clientFlags(h)
	if len(got) != 2 || got[0] != "good-flag" || got[1] != "other.flag" {
		t.Fatalf("%q", got)
	}
	long := http.Header{}
	long.Set("Anthropic-Beta", strings.Repeat("a,", 1100))
	if len(clientFlags(long)) != 0 {
		t.Fatal("a header over 2 KiB was read")
	}
	many := http.Header{}
	var b strings.Builder
	for i := range 80 {
		b.WriteString("f")
		b.WriteString(string(rune('a' + i%26)))
		b.WriteString(string(rune('a' + i/26)))
		b.WriteString(",")
	}
	many.Set("Anthropic-Beta", b.String())
	if n := len(clientFlags(many)); n != maxClientBeta {
		t.Fatalf("%d flags kept, want %d", n, maxClientBeta)
	}
}

const oauthToken = "sk-ant-oat01-secret-token"

func (r *rig) subCall(client http.Header, body string) (Output, *httptest.ResponseRecorder) {
	r.t.Helper()
	rec := httptest.NewRecorder()
	open := func(http.Header) (stream.Client, error) { return stream.NewSSE(rec, stream.Options{}) }
	in := Input{Path: "/v1/chat/completions", Body: []byte(body), Caller: identity.Caller{ID: "key-1", Name: "ci"}, RequestID: "rid-1", Header: client}
	return r.p.Handle(context.Background(), in, open), rec
}

func (r *rig) token(provider, email, token string, psd string) repository.Connection {
	r.t.Helper()
	c, err := r.st.Connections().Create(context.Background(), repository.ConnInput{
		Provider: provider, AuthType: "oauth", Email: email, PSD: psd,
		Fields: map[string]string{"accessToken": `"` + token + `"`, "refreshToken": `"rt"`, "testStatus": `"active"`},
	}, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	return c
}

const toolsBody = `{"model":"sub/claude-x","messages":[` +
	`{"role":"user","content":"hi"},` +
	`{"role":"assistant","content":null,"tool_calls":[{"id":"t1","type":"function","function":{"name":"read_file","arguments":"{}"}}]},` +
	`{"role":"tool","tool_call_id":"t1","content":"ok"}],` +
	`"tools":[{"type":"function","function":{"name":"read_file","description":"d","parameters":{"type":"object","properties":{}}}}]}`

const claudeToolUse = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[{"type":"tool_use","id":"tu_1","name":"read_file_ide","input":{"p":1}}],"stop_reason":"tool_use","usage":{"input_tokens":4,"output_tokens":2}}`

func TestARequestFromAnotherClientIsDisguisedAndTheToolNameComesBack(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: claudeToolUse})
	r.token("sub", "a@x.test", oauthToken, "")
	out, _ := r.do2(toolsBody)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	call := r.up.Calls()[0]
	body := call.Body
	if !strings.HasPrefix(gjson.GetBytes(body, "system.0.text").String(), "x-anthropic-billing-header:") {
		t.Fatalf("no billing block: %s", body)
	}
	if gjson.GetBytes(body, "metadata.user_id").String() == "" {
		t.Fatalf("no user id: %s", body)
	}
	if gjson.GetBytes(body, "tools.0.name").String() != "read_file_ide" || len(gjson.GetBytes(body, "tools").Array()) != 21 {
		t.Fatalf("tools: %s", gjson.GetBytes(body, "tools.#.name").Raw)
	}
	if gjson.GetBytes(body, "messages.1.content.#(type==\"tool_use\").name").String() != "read_file_ide" {
		t.Fatalf("history: %s", gjson.GetBytes(body, "messages").Raw)
	}
	if got := gjson.GetBytes(out.Body, "choices.0.message.tool_calls.0.function.name").String(); got != "read_file" {
		t.Fatalf("the client got %q, want read_file: %s", got, out.Body)
	}
}

func (r *rig) do2(body string) (Output, *httptest.ResponseRecorder) {
	r.t.Helper()
	return r.subCall(http.Header{"User-Agent": {"my-sdk/1"}}, body)
}

func TestTheHeadersOfAClaudeLogin(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: claudeMsg})
	r.token("sub", "a@x.test", oauthToken, "")
	client := http.Header{"User-Agent": {"my-sdk/1"}, "Anthropic-Beta": {betaTiming + ", other"}, "Authorization": {"Bearer router-key"}, "X-Api-Key": {"nope"}}
	if out, _ := r.subCall(PickHeaders(client), subBody); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	call := r.up.Calls()[0]
	want := map[string]string{
		"Authorization": "Bearer " + oauthToken, "User-Agent": "claude-cli/9.9.9 (external, sdk-cli)", "X-App": "cli",
	}
	for k, v := range want {
		if got := call.Header.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	beta := strings.Split(call.Header.Get("Anthropic-Beta"), ",")
	for _, f := range []string{"base-a", "redact-y", betaOAuth, betaExtendedCache, betaTiming} {
		if !slices.Contains(beta, f) {
			t.Errorf("beta %v lacks %s", beta, f)
		}
	}
	if slices.Contains(beta, "other") {
		t.Errorf("a flag the table does not know was forwarded: %v", beta)
	}
	if call.Header.Get("Accept") != "" && call.Header.Get("Accept") == "text/event-stream" {
		t.Error("the tool's Accept was replaced")
	}
	if call.Header.Get("X-Stainless-Arch") == "" || call.Header.Get("X-Stainless-Os") == "" {
		t.Errorf("the host's platform headers are missing: %v", call.Header)
	}
	if call.Header.Get("X-Api-Key") != "" {
		t.Error("the client's x-api-key reached the upstream")
	}
	if call.Query != "beta=true" {
		t.Errorf("query = %q", call.Query)
	}
	if sid := call.Header.Get("x-claude-code-session-id"); sid != gjson.Get(gjson.GetBytes(call.Body, "metadata.user_id").String(), "session_id").String() || sid == "" {
		t.Errorf("session header %q does not agree with the body's user id", sid)
	}
}

func TestHeavyBetaFlagsFollowTheModel(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: claudeMsg})
	r.token("sub", "a@x.test", oauthToken, "")
	r.subCall(nil, `{"model":"sub/claude-opus-5","messages":[{"role":"user","content":"hi"}]}`)
	r.subCall(nil, subBody)
	calls := r.up.Calls()
	if got := calls[0].Header.Get("Anthropic-Beta"); !strings.Contains(got, betaEffort) || !strings.Contains(got, betaInlineTools) {
		t.Errorf("opus: %q", got)
	}
	if got := calls[1].Header.Get("Anthropic-Beta"); strings.Contains(got, betaEffort) {
		t.Errorf("other: %q", got)
	}
}

func TestAClaudeCodeClientsToolsAreNeverRenamed(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: claudeToolUse})
	r.token("sub", "a@x.test", oauthToken, "")
	out, _ := r.subCall(PickHeaders(http.Header{"User-Agent": {"claude-cli/2.1.0 (external, cli)"}}), toolsBody)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	body := r.up.Calls()[0].Body
	if gjson.GetBytes(body, "tools.0.name").String() != "read_file" || len(gjson.GetBytes(body, "tools").Array()) != 1 {
		t.Fatalf("a Claude Code client's tools were renamed or given decoys: %s", body)
	}
}

// A native client's request is not renamed, but its billing line, its user id
// and its checksum are rebuilt from the connection, so a token renewal does not
// make the account look like a new machine.
func TestAClaudeCodeClientIsRebuiltOnTheConnectionNotTheTokenAndKeepsItsRequestIDs(t *testing.T) {
	const sess = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: claudeMsg}, tests.Reply{ContentType: "application/json", Body: claudeMsg})
	conn := r.token("sub", "a@x.test", oauthToken+"-1", "")
	const own = "x-anthropic-billing-header: cc_version=2.1.1.abc; cc_entrypoint=sdk-cli; cch=12345;"
	uid, _ := sjson.Set("", "x", `{"device_id":"theirs","account_uuid":"theirs","session_id":"`+sess+`"}`)
	body := `{"model":"sub/claude-x","max_tokens":50,"metadata":{"user_id":` + gjson.Get(uid, "x").Raw + `},` +
		`"system":[{"type":"text","text":"` + own + `"},{"type":"text","text":"You are Claude Code."}],"messages":[{"role":"user","content":"hello there"}]}`
	header := PickHeaders(http.Header{
		"User-Agent": {"claude-cli/2.1.337 (external, cli)"}, "X-App": {"cli"}, "Anthropic-Beta": {betaClaudeCode},
		"X-Client-Request-Id": {"req-1"}, "X-Claude-Code-Agent-Id": {"agent-1"},
	})
	send := func() Output {
		rec := httptest.NewRecorder()
		in := Input{Path: "/v1/messages", Body: []byte(body), Caller: identity.Caller{ID: "key-1"}, RequestID: "r", Header: header}
		return r.p.Handle(context.Background(), in, func(http.Header) (stream.Client, error) { return stream.NewSSE(rec, stream.Options{}) })
	}
	if out := send(); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if _, err := r.st.Connections().Update(context.Background(), conn.ID, repository.ConnPatch{Fields: map[string]string{"accessToken": `"` + oauthToken + `-2"`}}); err != nil {
		t.Fatal(err)
	}
	if out := send(); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	calls := r.up.Calls()
	first, second := calls[0], calls[1]
	line := gjson.GetBytes(first.Body, "system.0.text").String()
	if !strings.HasPrefix(line, "x-anthropic-billing-header:") || strings.Contains(string(first.Body), "cc_version=2.1.1") || !strings.Contains(line, "cc_entrypoint=cli;") {
		t.Fatalf("the client's billing line was not rebuilt: %s", first.Body)
	}
	if gjson.GetBytes(first.Body, "system.1.text").String() != "You are Claude Code." || gjson.GetBytes(first.Body, "tools").Exists() {
		t.Fatalf("a native request must keep its system and its tools: %s", first.Body)
	}
	uid1, uid2 := gjson.GetBytes(first.Body, "metadata.user_id").String(), gjson.GetBytes(second.Body, "metadata.user_id").String()
	if uid1 == "" || uid1 != uid2 || strings.Contains(uid1, "theirs") || gjson.Get(uid1, "session_id").String() != sess {
		t.Fatalf("the identity changed with the token or kept the client's: %s | %s", uid1, uid2)
	}
	if first.Header.Get("X-Client-Request-Id") != "req-1" || first.Header.Get("X-Claude-Code-Agent-Id") != "agent-1" {
		t.Fatalf("a confirmed client's request ids must pass: %v", first.Header)
	}
}

func TestARequestIDFromAnUnconfirmedClientDoesNotPass(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: claudeMsg})
	r.token("sub", "a@x.test", oauthToken, "")
	h := PickHeaders(http.Header{"User-Agent": {"my-sdk/1"}, "X-Client-Request-Id": {"req-1"}, "X-Claude-Code-Agent-Id": {"agent-1"}})
	if out, _ := r.subCall(h, subBody); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	call := r.up.Calls()[0]
	if call.Header.Get("X-Client-Request-Id") != "" || call.Header.Get("X-Claude-Code-Agent-Id") != "" {
		t.Fatalf("%v", call.Header)
	}
}

func TestAnotherBaseNeverGetsTheFingerprint(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: claudeMsg})
	r.p.d.Official = func(string) bool { return false }
	r.token("sub", "a@x.test", oauthToken, "")
	if out, _ := r.do2(toolsBody); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	call := r.up.Calls()[0]
	if strings.Contains(string(call.Body), "x-anthropic-billing-header") || gjson.GetBytes(call.Body, "metadata").Exists() {
		t.Fatalf("a mimic host got the fingerprint: %s", call.Body)
	}
	if gjson.GetBytes(call.Body, "tools.0.name").String() != "read_file_ide" {
		t.Fatalf("the tools are still cloaked: %s", call.Body)
	}
}

func TestAnAPIKeyIsNeverDisguisedAndKeepsItsHeaders(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: claudeMsg})
	if _, err := r.st.Connections().Create(context.Background(), repository.ConnInput{
		Provider: "sub", AuthType: "apikey", Name: "k", Fields: map[string]string{"apiKey": `"sk-ant-oat01-looks-like-a-login"`},
	}, nil); err != nil {
		t.Fatal(err)
	}
	r.do2(toolsBody)
	call := r.up.Calls()[0]
	if gjson.GetBytes(call.Body, "tools.0.name").String() != "read_file" || gjson.GetBytes(call.Body, "system").Exists() {
		t.Fatalf("a key was disguised: %s", call.Body)
	}
	if call.Query != "" || call.Header.Get("Anthropic-Beta") != "" || call.Header.Get("X-App") != "" {
		t.Fatalf("a key got a login's address or headers: %q %v", call.Query, call.Header)
	}
}

func TestATokenThatIsNotAClaudeLoginTokenIsNotDisguised(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: claudeMsg})
	r.token("sub", "a@x.test", "some-other-token", "")
	r.do2(toolsBody)
	call := r.up.Calls()[0]
	if gjson.GetBytes(call.Body, "tools.0.name").String() != "read_file" {
		t.Fatalf("%s", call.Body)
	}
	if call.Header.Get("Authorization") != "Bearer some-other-token" || call.Header.Get("User-Agent") != "claude-cli/9.9.9 (external, sdk-cli)" {
		t.Fatalf("the headers still apply: %v", call.Header)
	}
}

func TestAnUncloakedAttemptNeverStripsASuffix(t *testing.T) {
	reply := `{"id":"msg_1","type":"message","role":"assistant","model":"claude-x","content":[{"type":"tool_use","id":"tu_1","name":"real_ide","input":{}}],"stop_reason":"tool_use","usage":{"input_tokens":4,"output_tokens":2}}`
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: reply})
	r.token("sub", "a@x.test", "some-other-token", "")
	out, _ := r.do2(toolsBody)
	if got := gjson.GetBytes(out.Body, "choices.0.message.tool_calls.0.function.name").String(); got != "real_ide" {
		t.Fatalf("a name was changed on an attempt that renamed nothing: %q", got)
	}
}

const toolStream = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-x\",\"usage\":{\"input_tokens\":3}}}\n\n" +
	"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"tu_1\",\"name\":\"read_file_ide\"}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{}\"}}\n\n" +
	"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":2}}\n\n" +
	"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

func TestTheToolNameComesBackOnATranslatedStreamAndOnAPassthroughStream(t *testing.T) {
	for _, tc := range []struct {
		name, path, body, want string
	}{
		{"translated to OpenAI", "/v1/chat/completions", strings.Replace(toolsBody, `"model":"sub/claude-x"`, `"model":"sub/claude-x","stream":true`, 1), `"name":"read_file"`},
		{"passthrough to a Claude client", "/v1/messages", `{"model":"sub/claude-x","max_tokens":50,"stream":true,"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"read_file","input_schema":{"type":"object"}}]}`, `"name":"read_file"`},
	} {
		r := newRig(t, tests.Reply{ContentType: "text/event-stream", Body: toolStream})
		r.token("sub", "a@x.test", oauthToken, "")
		rec := httptest.NewRecorder()
		open := func(http.Header) (stream.Client, error) { return stream.NewSSE(rec, stream.Options{}) }
		in := Input{Path: tc.path, Body: []byte(tc.body), Caller: identity.Caller{ID: "key-1"}, RequestID: "r", Header: PickHeaders(http.Header{"User-Agent": {"sdk/1"}})}
		out := r.p.Handle(context.Background(), in, open)
		if !out.Streamed {
			t.Fatalf("%s: %d %s", tc.name, out.Status, out.Body)
		}
		got := rec.Body.String()
		if !strings.Contains(got, tc.want) || strings.Contains(got, "_ide") {
			t.Errorf("%s: the client saw the disguised name:\n%s", tc.name, got)
		}
		if gjson.GetBytes(r.up.Calls()[0].Body, "tools.0.name").String() != "read_file_ide" {
			t.Errorf("%s: the upstream was not disguised", tc.name)
		}
	}
}

func TestAPassthroughStreamIsForwardedUntouchedWhenNothingWasRenamed(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "text/event-stream", Body: toolStream})
	r.token("sub", "a@x.test", "some-other-token", "")
	rec := httptest.NewRecorder()
	open := func(http.Header) (stream.Client, error) { return stream.NewSSE(rec, stream.Options{}) }
	body := `{"model":"sub/claude-x","max_tokens":50,"stream":true,"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"read_file","input_schema":{"type":"object"}}]}`
	out := r.p.Handle(context.Background(), Input{Path: "/v1/messages", Body: []byte(body), Caller: identity.Caller{ID: "key-1"}, RequestID: "r"}, open)
	if !out.Streamed || !strings.Contains(rec.Body.String(), `"name":"read_file_ide"`) {
		t.Fatalf("an undisguised stream was rewritten:\n%s", rec.Body.String())
	}
}

func TestEachAttemptRebuildsTheDisguiseSoNoMapCrossesAccounts(t *testing.T) {
	r := newRig(t, tests.Reply{Status: 429, Body: `{"error":{"message":"limit"}}`, Header: map[string]string{"anthropic-ratelimit-unified-5h-status": "rejected"}}, tests.Reply{ContentType: "application/json", Body: claudeToolUse})
	r.token("sub", "a@x.test", oauthToken+"-1", "")
	r.token("sub", "b@x.test", oauthToken+"-2", "")
	out, _ := r.do2(toolsBody)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	calls := r.up.Calls()
	if len(calls) != 2 {
		t.Fatalf("%d calls", len(calls))
	}
	d1 := gjson.Get(gjson.GetBytes(calls[0].Body, "metadata.user_id").String(), "device_id").String()
	d2 := gjson.Get(gjson.GetBytes(calls[1].Body, "metadata.user_id").String(), "device_id").String()
	if d1 == "" || d1 == d2 {
		t.Fatalf("the two accounts must not share a device id: %q %q", d1, d2)
	}
	if got := gjson.GetBytes(out.Body, "choices.0.message.tool_calls.0.function.name").String(); got != "read_file" {
		t.Fatalf("restored name %q", got)
	}
}

func TestACodexLoginSendsItsIdentityAccountAndAKeyedSession(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: okJSON})
	r.token("subx", "a@x.test", "codex-token", `{"chatgptAccountId":"acct-9"}`)
	client := PickHeaders(http.Header{"Session-Id": {"client-chosen-session"}})
	if out, _ := r.subCall(client, `{"model":"subx/x1","messages":[{"role":"user","content":"hi"}]}`); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	call := r.up.Calls()[0]
	for k, v := range map[string]string{
		"Authorization": "Bearer codex-token", "Originator": "codex_cli_rs", "User-Agent": "codex_cli_rs/9.9.9",
		"Version": "9.9.9", "Chatgpt-Account-Id": "acct-9",
	} {
		if got := call.Header.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	sid := call.Header.Get("Session_id")
	if sid == "" || sid == "client-chosen-session" || strings.Contains(sid, "client") {
		t.Fatalf("the session header is %q: a client's value must never reach the upstream as it is", sid)
	}
}

func TestTheCodexAccountHeaderTakesTheFirstFieldThatIsSet(t *testing.T) {
	for _, tc := range []struct{ psd, want string }{
		{`{"workspaceId":"w","chatgptAccountId":"c","accountId":"a"}`, "w"},
		{`{"chatgptAccountId":"c","accountId":"a"}`, "c"},
		{`{"accountId":"a"}`, "a"},
		{``, ""},
	} {
		r := newRig(t, tests.Reply{ContentType: "application/json", Body: okJSON})
		r.token("subx", "a@x.test", "t", tc.psd)
		r.subCall(nil, `{"model":"subx/x1","messages":[{"role":"user","content":"hi"}]}`)
		if got := r.up.Calls()[0].Header.Get("ChatGPT-Account-ID"); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.psd, got, tc.want)
		}
	}
}

func TestTheSessionHeaderIsStablePerConversationAndAccount(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: okJSON})
	r.token("subx", "a@x.test", "t", `{"accountId":"a"}`)
	body := `{"model":"subx/x1","messages":[{"role":"user","content":"hi"}]}`
	h1 := PickHeaders(http.Header{"Session-Id": {"conv-1"}})
	h2 := PickHeaders(http.Header{"Session-Id": {"conv-2"}})
	r.subCall(h1, body)
	r.subCall(h1, body)
	r.subCall(h2, body)
	calls := r.up.Calls()
	a, b, c := calls[0].Header.Get("Session_id"), calls[1].Header.Get("Session_id"), calls[2].Header.Get("Session_id")
	if a != b || a == c {
		t.Fatalf("session ids %q %q %q", a, b, c)
	}
}

func TestTheClientToolIsPartOfTheCacheKey(t *testing.T) {
	r := newCacheRig(t, tests.Reply{ContentType: "application/json", Body: okJSON})
	a := r.use(chatBody)
	a.Header = PickHeaders(http.Header{"User-Agent": {"claude-cli/2"}})
	b := r.use(chatBody)
	b.Header = PickHeaders(http.Header{"User-Agent": {"curl/8"}})
	r.send(a)
	if out, _ := r.send(a); out.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("the same client missed: %v", out.Header)
	}
	if out, _ := r.send(b); out.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("another client shared the entry: %v", out.Header)
	}
}

func TestEveryBypassSwitchSurvivesPickHeaders(t *testing.T) {
	in := http.Header{}
	names := []string{saverBypassHeader, skill.BypassLocal, skill.BypassECC, plan.BypassHeader}
	for _, n := range names {
		in.Set(n, "off")
	}
	in.Set("Cookie", "session=1")
	got := PickHeaders(in)
	for _, n := range names {
		if got.Get(n) != "off" {
			t.Errorf("%s was dropped, so the client's bypass never reaches the pipeline", n)
		}
	}
	if got.Get("Cookie") != "" {
		t.Error("a header the pipeline does not read was kept")
	}
}

func TestOnlyTheProvidersOwnHostIsOfficial(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://api.anthropic.com/v1/messages?beta=true": true,
		"https://api.anthropic.com:443/v1/messages":       true,
		"http://api.anthropic.com/v1/messages":            false,
		"https://api.anthropic.com:8443/v1/messages":      false,
		"https://api.anthropic.com.evil.test/v1/messages": false,
		"https://evil.test/api.anthropic.com":             false,
		"https://user@api.anthropic.com.evil.test/":       false,
		"https://127.0.0.1:9/v1/messages":                 false,
		"":                                                false,
		"://bad":                                          false,
	} {
		if got := officialAnthropic(raw); got != want {
			t.Errorf("officialAnthropic(%q) = %v, want %v", raw, got, want)
		}
	}
}

func (r *rig) lockedUntil(id string) time.Time {
	r.t.Helper()
	c, ok, err := r.st.Connections().Get(context.Background(), id)
	if err != nil || !ok {
		r.t.Fatalf("connection %s: %v %v", id, ok, err)
	}
	var latest time.Time
	for k, v := range gjson.Parse(c.Data).Map() {
		if !strings.HasPrefix(k, "modelLock_") || v.Type != gjson.String {
			continue
		}
		if at, err := time.Parse(time.RFC3339Nano, v.String()); err == nil && at.After(latest) {
			latest = at
		}
	}
	return latest
}

func TestAClaudeQuotaRejectionLocksTheAccountForItsWindowAndAnotherAnswers(t *testing.T) {
	reset := time.Now().Add(72 * time.Hour).Unix()
	r := newRig(t,
		tests.Reply{Status: 429, ContentType: "application/json", Body: `{"error":{"message":"limit"}}`, Header: map[string]string{
			"anthropic-ratelimit-unified-7d-status": "rejected", "anthropic-ratelimit-unified-7d-reset": strconv.FormatInt(reset, 10),
		}},
		tests.Reply{ContentType: "application/json", Body: claudeMsg})
	one := r.token("sub", "a@x.test", oauthToken+"-1", "")
	r.token("sub", "b@x.test", oauthToken+"-2", "")
	if out, _ := r.do2(subBody); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	got := r.lockedUntil(one.ID)
	if want := time.Unix(reset, 0); got.Before(want.Add(-time.Minute)) || got.After(want.Add(time.Minute)) {
		t.Fatalf("locked until %v, want the 7d reset %v (not the 30 minute cap)", got, want)
	}
}

func TestAClaudeQuotaRejectionLocksEveryModelOfTheAccount(t *testing.T) {
	reset := time.Now().Add(72 * time.Hour).Unix()
	r := newRig(t,
		tests.Reply{Status: 429, ContentType: "application/json", Body: `{"error":{"message":"limit"}}`, Header: map[string]string{
			"anthropic-ratelimit-unified-7d-status": "rejected", "anthropic-ratelimit-unified-7d-reset": strconv.FormatInt(reset, 10),
		}})
	one := r.token("sub", "a@x.test", oauthToken, "")
	r.do2(subBody)
	c, _, _ := r.st.Connections().Get(context.Background(), one.ID)
	if !gjson.Get(c.Data, "modelLock___all").Exists() {
		t.Fatalf("the lock covers one model only: %s", c.Data)
	}
}

func TestAClaudeNetworkFailureTriesTheNextAccountAndLocksNone(t *testing.T) {
	// The executor tries a dropped call again in place, so the first account has
	// to drop through every repeat before the loop moves on.
	const drops = 5
	steps := make([]tests.Reply, 0, drops+1)
	for range drops {
		steps = append(steps, tests.Reply{Abort: true})
	}
	r := newRig(t, append(steps,
		tests.Reply{ContentType: "application/json", Body: claudeMsg})...)
	one := r.token("sub", "a@x.test", oauthToken+"-1", "")
	r.token("sub", "b@x.test", oauthToken+"-2", "")
	out, _ := r.do2(subBody)
	if out.Status != 200 {
		t.Fatalf("a reset on one login ended the request: %d %s", out.Status, out.Body)
	}
	if !r.lockedUntil(one.ID).IsZero() {
		t.Fatalf("a network failure locked the account until %v", r.lockedUntil(one.ID))
	}
	calls := r.up.Calls()
	if last := calls[len(calls)-1]; last.Header.Get("Authorization") != "Bearer "+oauthToken+"-2" {
		t.Fatalf("the answer did not come from the second account: %d calls", len(calls))
	}
	failed := 0
	for _, rec := range r.hlt.all() {
		if !rec.ok {
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("an unreachable provider reached its breaker %d times, want once: %+v", failed, r.hlt.all())
	}
}

func TestAClaudeRefusalOfOneRequestLocksNoAccount(t *testing.T) {
	r := newRig(t, tests.Reply{Status: 429, ContentType: "application/json", Body: `{"error":{"message":"fast request rejected: credits are required"}}`})
	one := r.token("sub", "a@x.test", oauthToken, "")
	out, _ := r.do2(subBody)
	if out.Status != 429 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if !r.lockedUntil(one.ID).IsZero() {
		t.Fatalf("a refused request locked the account until %v", r.lockedUntil(one.ID))
	}
}

func TestOneWalkOfTheBodyFindsEveryFactTheBetaListReads(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want bodyFacts
	}{
		"nothing": {`{"messages":[{"role":"user","content":"hi"}]}`, bodyFacts{}},
		"a system turn after the first user turn": {`{"messages":[{"role":"user","content":"a"},{"role":"system","content":"b"}]}`, bodyFacts{midSystem: true}},
		"a system turn before any user turn":      {`{"messages":[{"role":"system","content":"b"},{"role":"user","content":"a"}]}`, bodyFacts{}},
		"output_config on a message":              {`{"messages":[{"role":"user","content":"a","output_config":{}}]}`, bodyFacts{outputConfig: true}},
		"clear_at on a message":                   {`{"messages":[{"role":"user","content":"a","clear_at":5}]}`, bodyFacts{clearAt: true}},
		"clear_at on a block":                     {`{"messages":[{"role":"user","content":[{"type":"text","clear_at":1}]}]}`, bodyFacts{clearAt: true}},
		"a null clear_at on a block":              {`{"messages":[{"role":"user","content":[{"type":"text","clear_at":null}]}]}`, bodyFacts{}},
		"a null clear_at on a message":            {`{"messages":[{"role":"user","content":"a","clear_at":null}]}`, bodyFacts{}},
		"a five minute ttl on a content block":    {`{"messages":[{"role":"user","content":[{"cache_control":{"ttl":"5m"}}]}]}`, bodyFacts{}},
		"an hour ttl on a system block":           {`{"system":[{"cache_control":{"ttl":"1h"}}],"messages":[]}`, bodyFacts{hourTTL: true}},
		"an hour ttl on a tool":                   {`{"tools":[{"cache_control":{"ttl":"1h"}}],"messages":[]}`, bodyFacts{hourTTL: true}},
		"an hour ttl on a content block":          {`{"messages":[{"role":"user","content":[{"cache_control":{"ttl":"1h"}}]}]}`, bodyFacts{hourTTL: true}},
		"a five minute ttl":                       {`{"system":[{"cache_control":{"ttl":"5m"}}],"messages":[]}`, bodyFacts{}},
		"a string system prompt":                  {`{"system":"be brief","messages":[]}`, bodyFacts{}},
	} {
		if got := readBody([]byte(tc.body)); got != tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

// A client that sends the account lock's own name as a model must not be able to
// lock the account it lands on: the request is refused before any account is
// tried, and nothing is stored.
func TestAModelNamedLikeTheAccountLockIsRefusedAndLocksNothing(t *testing.T) {
	r := newRig(t, tests.Reply{Status: 429, ContentType: "application/json", Body: `{"error":{"message":"rate limit"}}`})
	one := r.token("sub", "a@x.test", oauthToken, "")
	out, _ := r.do2(`{"model":"sub/__all","messages":[{"role":"user","content":"hi"}]}`)
	if out.Status != 400 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if !r.lockedUntil(one.ID).IsZero() {
		t.Fatalf("the account was locked until %v", r.lockedUntil(one.ID))
	}
	if n := len(r.up.Calls()); n != 0 {
		t.Fatalf("the upstream was called %d times", n)
	}
}

func TestAResponsesPassthroughEventGetsTheClientsToolNameBack(t *testing.T) {
	c := &call{tctx: translate.NewCtx(translate.FormatResponses, translate.FormatResponses), dest: destination{format: translate.FormatResponses}}
	c.tctx.ToolName = func(n string) string {
		if n == "run_command" {
			return "terminal"
		}
		return n
	}
	restore := c.restoreEvent()
	added := string(restore("", []byte(`{"type":"response.output_item.added","item":{"type":"function_call","name":"run_command"}}`)))
	done := string(restore("", []byte(`{"type":"response.completed","response":{"output":[{"type":"message"},{"type":"function_call","name":"run_command"}]}}`)))
	for _, got := range []string{added, done} {
		if strings.Contains(got, "run_command") || !strings.Contains(got, `"name":"terminal"`) {
			t.Errorf("the client saw the upstream's name: %s", got)
		}
	}
	other := `{"type":"response.output_text.delta","delta":"run_command"}`
	if got := string(restore("", []byte(other))); got != other {
		t.Errorf("a text delta was rewritten: %s", got)
	}
}
