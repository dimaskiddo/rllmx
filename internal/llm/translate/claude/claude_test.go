package claude

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

func cctx() *translate.Ctx {
	c := translate.NewCtx(translate.FormatClaude, translate.FormatClaude)
	c.Caps = upstream.Capability{Tools: true, Vision: true, MaxOutput: 64000, ThinkingCanOff: true}
	c.BudgetOf = func(l string) int { return map[string]int{"low": 2048, "high": 24576}[l] }
	return c
}

func claudeOut(t *testing.T, body string) map[string]any {
	t.Helper()
	c := ClaudeCodec{}
	req, err := c.ReadRequest([]byte(body), cctx())
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.WriteRequest(req, cctx())
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return m
}

// stripMarkers renders a decoded value without any cache_control field.
func stripMarkers(v any) string {
	var strip func(any) any
	strip = func(x any) any {
		switch t := x.(type) {
		case map[string]any:
			out := map[string]any{}
			for k, c := range t {
				if k != "cache_control" {
					out[k] = strip(c)
				}
			}
			return out
		case []any:
			out := make([]any, len(t))
			for i, c := range t {
				out[i] = strip(c)
			}
			return out
		}
		return x
	}
	b, _ := json.Marshal(strip(v))
	return string(b)
}

func countMarkers(v any) int {
	n := 0
	switch x := v.(type) {
	case map[string]any:
		if _, ok := x["cache_control"]; ok {
			n++
		}
		for _, c := range x {
			n += countMarkers(c)
		}
	case []any:
		for _, c := range x {
			n += countMarkers(c)
		}
	}
	return n
}

const agentLoop = `{"model":"claude-opus-5","max_tokens":1000,
"system":[{"type":"text","text":"be careful","cache_control":{"type":"ephemeral"}}],
"tools":[{"name":"read","description":"r","input_schema":{"type":"object"},"cache_control":{"type":"ephemeral"}},{"name":"write","description":"w","input_schema":{"type":"object"},"cache_control":{"type":"ephemeral"}}],
"messages":[
 {"role":"user","content":[{"type":"text","text":"fix it","cache_control":{"type":"ephemeral"}}]},
 {"role":"assistant","content":[{"type":"text","text":"reading"},{"type":"tool_use","id":"t1","name":"read","input":{"p":"a"},"cache_control":{"type":"ephemeral"}}]},
 {"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"file","cache_control":{"type":"ephemeral"}}]},
 {"role":"assistant","content":[{"type":"tool_use","id":"t2","name":"write","input":{"p":"b"},"cache_control":{"type":"ephemeral"}}]},
 {"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","content":"done","cache_control":{"type":"ephemeral"}}]}
]}`

func TestAtMostFourCacheMarkersAreEverSent(t *testing.T) {
	out := claudeOut(t, agentLoop)
	if n := countMarkers(out); n > 4 || n == 0 {
		t.Fatalf("%d markers", n)
	}
}

func TestClientCacheMarkersAreNeverKept(t *testing.T) {
	body := `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":[{"type":"text","text":"a","cache_control":{"type":"ephemeral","ttl":"1h"}},{"type":"text","text":"b","cache_control":{"type":"ephemeral"}}]}]}`
	out := claudeOut(t, body)
	// the client sent two; the only marker left is the one we place on the last block
	if n := countMarkers(out); n != 1 {
		t.Fatalf("%d markers: %v", n, out)
	}
	blocks := out["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if _, ok := blocks[0].(map[string]any)["cache_control"]; ok {
		t.Error("a client marker survived on the first block")
	}
}

func TestSystemAndToolGetTheLongTTLAndAssistantGetsTheShortOne(t *testing.T) {
	out := claudeOut(t, agentLoop)
	sys := out["system"].([]any)
	if cc := sys[len(sys)-1].(map[string]any)["cache_control"].(map[string]any); cc["ttl"] != "1h" {
		t.Errorf("system: %v", cc)
	}
	tools := out["tools"].([]any)
	if cc := tools[len(tools)-1].(map[string]any)["cache_control"].(map[string]any); cc["ttl"] != "1h" {
		t.Errorf("last tool: %v", cc)
	}
	if _, ok := tools[0].(map[string]any)["cache_control"]; ok {
		t.Error("a tool before the last was marked")
	}
	// the last assistant block carries a five-minute marker
	found := false
	for _, m := range out["messages"].([]any) {
		mm := m.(map[string]any)
		if mm["role"] != "assistant" {
			continue
		}
		for _, b := range mm["content"].([]any) {
			if cc, ok := b.(map[string]any)["cache_control"].(map[string]any); ok {
				found = true
				if _, hasTTL := cc["ttl"]; hasTTL {
					t.Errorf("the assistant marker has a ttl: %v", cc)
				}
			}
		}
	}
	if !found {
		t.Error("no assistant marker")
	}
}

func TestAConversationWithNoAssistantTurnMarksItsLastMessage(t *testing.T) {
	out := claudeOut(t, `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`)
	blocks := out["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if _, ok := blocks[len(blocks)-1].(map[string]any)["cache_control"]; !ok {
		t.Fatalf("%v", out)
	}
}

func TestAToolWithDeferredLoadingIsNeverMarked(t *testing.T) {
	body := `{"model":"m","max_tokens":10,"tools":[{"name":"a","description":"x","input_schema":{"type":"object"}},{"type":"custom_server_tool","name":"b","defer_loading":true}],"messages":[{"role":"user","content":"x"}]}`
	out := claudeOut(t, body)
	tools := out["tools"].([]any)
	if _, ok := tools[1].(map[string]any)["cache_control"]; ok {
		t.Error("a defer_loading tool was marked")
	}
	if _, ok := tools[0].(map[string]any)["cache_control"]; !ok {
		t.Error("the last markable tool was not marked")
	}
}

// A tool-call conversation grows by appending. Everything before the new turn
// must encode to the same bytes, or the upstream cannot read its cache.
func TestThePrefixOfAGrowingConversationIsByteStable(t *testing.T) {
	c := ClaudeCodec{}
	base := func(extra string) []byte {
		body := `{"model":"claude-opus-5","max_tokens":100,"system":"sys","tools":[{"name":"f","description":"d","input_schema":{"type":"object"}}],"messages":[
		{"role":"user","content":"start"},
		{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"f","input":{"x":1}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"r"}]}` + extra + `]}`
		req, err := c.ReadRequest([]byte(body), cctx())
		if err != nil {
			t.Fatal(err)
		}
		out, _ := c.WriteRequest(req, cctx())
		return out
	}
	short := base("")
	long := base(`,{"role":"assistant","content":[{"type":"tool_use","id":"b","name":"f","input":{"x":2}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"b","content":"r2"}]}`)
	var a, b struct {
		System json.RawMessage   `json:"system"`
		Tools  json.RawMessage   `json:"tools"`
		Msgs   []json.RawMessage `json:"messages"`
	}
	_ = json.Unmarshal(short, &a)
	_ = json.Unmarshal(long, &b)
	if !bytes.Equal(a.System, b.System) || !bytes.Equal(a.Tools, b.Tools) {
		t.Fatalf("system or tools changed between turns:\n%s\n%s", a.System, b.System)
	}
	// A marker moves to the newest assistant turn, so the marked message differs
	// by that one field. Everything else about the shared prefix is identical.
	strip := func(raw json.RawMessage) string {
		var v any
		_ = json.Unmarshal(raw, &v)
		return stripMarkers(v)
	}
	for i := 0; i < 3; i++ {
		if strip(a.Msgs[i]) != strip(b.Msgs[i]) {
			t.Errorf("message %d changed apart from its marker:\n%s\n%s", i, a.Msgs[i], b.Msgs[i])
		}
	}
	if !bytes.Equal(base(""), short) {
		t.Fatal("the same request encoded twice differently")
	}
}

func TestMaxTokensDefaultsWhenTheClientSentNone(t *testing.T) {
	out := claudeOut(t, `{"model":"m","messages":[{"role":"user","content":"x"}]}`)
	if out["max_tokens"] == nil || out["max_tokens"].(float64) <= 0 {
		t.Fatalf("%v", out["max_tokens"])
	}
}

func TestHistoryRepair(t *testing.T) {
	body := `{"model":"m","max_tokens":10,"messages":[
	 {"role":"assistant","content":"I speak first"},
	 {"role":"user","content":"a"},{"role":"user","content":"b"},
	 {"role":"assistant","content":[{"type":"text","text":"x"},{"type":"tool_use","id":"t","name":"f","input":{}},{"type":"text","text":"after the call"}]},
	 {"role":"user","content":[{"type":"text","text":"note"},{"type":"tool_result","tool_use_id":"t","content":"r"}]},
	 {"role":"assistant","content":[{"type":"thinking","thinking":"unsigned"},{"type":"text","text":"ok"}]}
	]}`
	out := claudeOut(t, body)
	msgs := out["messages"].([]any)
	if msgs[0].(map[string]any)["role"] != "user" {
		t.Errorf("the conversation opens on %v", msgs[0].(map[string]any)["role"])
	}
	for i := 1; i < len(msgs); i++ {
		if msgs[i].(map[string]any)["role"] == msgs[i-1].(map[string]any)["role"] {
			t.Errorf("messages %d and %d share a role", i-1, i)
		}
	}
	raw, _ := json.Marshal(out)
	// The hub keeps text and calls apart, so the writer emits the text first and
	// nothing ever follows a tool_use inside one assistant turn.
	for _, m := range msgs {
		mm := m.(map[string]any)
		if mm["role"] != "assistant" {
			continue
		}
		seenCall := false
		for _, b := range mm["content"].([]any) {
			typ := b.(map[string]any)["type"]
			if seenCall && typ == "text" {
				t.Errorf("text follows a tool_use: %v", mm["content"])
			}
			if typ == "tool_use" {
				seenCall = true
			}
		}
	}
	if strings.Contains(string(raw), "unsigned") {
		t.Error("an unsigned thinking block survived")
	}
	// the merged user turn puts the tool result first
	for _, m := range msgs {
		mm := m.(map[string]any)
		if mm["role"] != "user" {
			continue
		}
		blocks := mm["content"].([]any)
		for i, b := range blocks {
			if b.(map[string]any)["type"] == "tool_result" && i != 0 {
				t.Errorf("a tool_result is not first: %v", blocks)
			}
		}
	}
}

func TestASignedThinkingBlockIsKept(t *testing.T) {
	body := `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"q"},{"role":"assistant","content":[{"type":"thinking","thinking":"hmm","signature":"sig123"},{"type":"text","text":"a"}]},{"role":"user","content":"more"}]}`
	raw, _ := json.Marshal(claudeOut(t, body))
	if !strings.Contains(string(raw), "sig123") {
		t.Fatalf("%s", raw)
	}
}

// Anthropic rejects a thinking signature it did not issue, so a block carrying a
// foreign one is left out before the body reaches its own API. A gateway that
// only speaks the wire keeps what the client handed it.
func TestAForeignThinkingSignatureNeverReachesAnthropicsAPI(t *testing.T) {
	req := &translate.Request{Model: "m", Messages: []translate.Message{
		{Role: translate.RoleUser, Content: translate.TextPart("q")},
		{Role: translate.RoleAssistant, Reasoning: "hmm", ReasoningSignature: "sig123", Content: translate.TextPart("a")},
		{Role: translate.RoleUser, Content: translate.TextPart("more")},
	}}
	official := cctx()
	official.Official = true
	out, err := ClaudeCodec{}.WriteRequest(req, official)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), `"type":"thinking"`) {
		t.Errorf("a foreign signature reached Anthropic: %s", out)
	}

	req.Messages[1].ReasoningSignature = b64([]byte{0x12, 0x01})
	if out, _ = (ClaudeCodec{}).WriteRequest(req, official); !strings.Contains(string(out), req.Messages[1].ReasoningSignature) {
		t.Errorf("an Anthropic signature was dropped for Anthropic: %s", out)
	}

	req.Messages[1].ReasoningSignature = "sig123"
	if out, _ = (ClaudeCodec{}).WriteRequest(req, cctx()); !strings.Contains(string(out), "sig123") {
		t.Errorf("a gateway's own signature was dropped: %s", out)
	}
}

// A thinking block in the client's answer is a block the client will replay, so
// only the Claude wire can hand one over: another wire's reasoning has no
// signature Anthropic signed.
func TestAClaudeAnswerCarriesNoReasoningFromAnotherWire(t *testing.T) {
	resp := &translate.Response{ID: "msg_1", Message: translate.Message{
		Reasoning: "hmm", ReasoningSignature: b64([]byte{0x12, 0x01}), Content: translate.TextPart("hi"),
	}}
	for name, tc := range map[string]struct {
		c    *translate.Ctx
		want bool
	}{
		"from a Claude wire": {cctx(), true},
		"from another wire":  {translate.NewCtx(translate.FormatClaude, translate.FormatOpenAI), false},
	} {
		out, err := ClaudeCodec{}.WriteResponse(resp, tc.c)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(out), `"type":"thinking"`); got != tc.want {
			t.Errorf("%s: thinking block present=%v, want %v: %s", name, got, tc.want, out)
		}
	}
}

func TestAClaudeStreamHidesReasoningFromAnotherWire(t *testing.T) {
	var out strings.Builder
	w := ClaudeCodec{}.NewStreamWriter(translate.NewCtx(translate.FormatClaude, translate.FormatOpenAI))
	for _, f := range w.Write(translate.Chunk{ID: "chatcmpl-1", Model: "m", Reasoning: "hmm", Signature: b64([]byte{0x12, 0x01})}) {
		out.Write(f.Data)
	}
	for _, f := range w.Write(translate.Chunk{Text: "hi"}) {
		out.Write(f.Data)
	}
	for _, f := range w.Close() {
		out.Write(f.Data)
	}
	if strings.Contains(out.String(), `"thinking"`) {
		t.Errorf("another wire's reasoning reached the client: %s", out.String())
	}
	for _, want := range []string{"message_start", "text_delta", "message_stop"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the stream lost %q: %s", want, out.String())
		}
	}
}

func TestToolResultImagesGoToTheUserTurnOnTheWayIn(t *testing.T) {
	body := `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":[{"type":"text","text":"shot"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAA"}}]}]}]}`
	req, err := claudeCodec(t).ReadRequest([]byte(body), cctx())
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Messages) != 2 || req.Messages[0].Role != translate.RoleTool || req.Messages[0].Text() != "shot" {
		t.Fatalf("%+v", req.Messages)
	}
	user := req.Messages[1]
	if user.Role != translate.RoleUser || !strings.Contains(user.Text(), "[Image from tool result t]") {
		t.Fatalf("%+v", user)
	}
	hasImage := false
	for _, p := range user.Content {
		if p.Type == translate.PartImage && p.Data == "AAA" {
			hasImage = true
		}
	}
	if !hasImage {
		t.Fatalf("the image vanished: %+v", user.Content)
	}
}

func TestBillingHeaderLineIsRemovedFromSystem(t *testing.T) {
	body := `{"model":"m","max_tokens":1,"system":[{"type":"text","text":"x-anthropic-billing-header: cch=abc\nreal instructions"},{"type":"text","text":"more"}],"messages":[{"role":"user","content":"x"}]}`
	req, _ := claudeCodec(t).ReadRequest([]byte(body), cctx())
	if got := req.Messages[0].Text(); got != "real instructions\nmore" {
		t.Fatalf("%q", got)
	}
}

func TestAMidConversationSystemTurnBecomesAUserInstruction(t *testing.T) {
	body := `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":"a"},{"role":"system","content":"be terse"},{"role":"user","content":"b"}]}`
	req, _ := claudeCodec(t).ReadRequest([]byte(body), cctx())
	var found bool
	for _, m := range req.Messages {
		if m.Role == translate.RoleUser && strings.Contains(m.Text(), "<instructions>") && strings.Contains(m.Text(), "be terse") {
			found = true
		}
		if m.Role == translate.RoleSystem {
			t.Error("a system turn survived mid-conversation")
		}
	}
	if !found {
		t.Fatalf("%+v", req.Messages)
	}
}

func TestThinkingFieldsRoundTrip(t *testing.T) {
	for body, want := range map[string]translate.Thinking{
		`{"model":"m","max_tokens":9,"thinking":{"type":"enabled","budget_tokens":4096},"messages":[]}`: {Mode: "budget", Budget: 4096},
		`{"model":"m","max_tokens":9,"thinking":{"type":"disabled"},"messages":[]}`:                     {Mode: "none"},
		`{"model":"m","max_tokens":9,"thinking":{"type":"adaptive"},"messages":[]}`:                     {Mode: "auto"},
	} {
		req, _ := claudeCodec(t).ReadRequest([]byte(body), cctx())
		if req.Thinking != want {
			t.Errorf("%s: %+v, want %+v", body, req.Thinking, want)
		}
	}
	c := cctx()
	c.Caps.ThinkingOffType = "disabled_by_model"
	req := &translate.Request{Model: "m", Messages: []translate.Message{{Role: translate.RoleUser, Content: translate.TextPart("x")}}, Thinking: translate.Thinking{Mode: "none"}}
	out, _ := claudeCodec(t).WriteRequest(req, c)
	if !strings.Contains(string(out), "disabled_by_model") {
		t.Errorf("the model's own off type was not used: %s", out)
	}
}

func TestAdaptiveThinkingCarriesTheLevelInOutputConfig(t *testing.T) {
	c := cctx()
	c.Caps.ThinkingFormat = "claude-adaptive"
	out, _ := claudeCodec(t).WriteRequest(&translate.Request{Model: "m", Messages: []translate.Message{{Role: translate.RoleUser, Content: translate.TextPart("x")}}, Thinking: translate.Thinking{Mode: "level", Level: "high"}}, c)
	if !strings.Contains(string(out), `"type":"adaptive"`) || !strings.Contains(string(out), `"effort":"high"`) {
		t.Fatalf("%s", out)
	}
	c.Caps.ThinkingFormat = "claude-budget"
	out, _ = claudeCodec(t).WriteRequest(&translate.Request{Model: "m", Messages: []translate.Message{{Role: translate.RoleUser, Content: translate.TextPart("x")}}, Thinking: translate.Thinking{Mode: "level", Level: "high"}}, c)
	if !strings.Contains(string(out), `"budget_tokens":24576`) {
		t.Fatalf("%s", out)
	}
}

func TestForcedToolChoiceIsRelaxedWhileThinking(t *testing.T) {
	c := cctx()
	c.Caps.RelaxToolChoice = true
	r := &translate.Request{Model: "m", Messages: []translate.Message{{Role: translate.RoleUser, Content: translate.TextPart("x")}}, ToolChoice: &translate.ToolChoice{Mode: "tool", Name: "f"}, Thinking: translate.Thinking{Mode: "budget", Budget: 2000}}
	out, _ := claudeCodec(t).WriteRequest(r, c)
	if !strings.Contains(string(out), `"tool_choice":{"type":"auto"}`) {
		t.Errorf("not relaxed: %s", out)
	}
	r.Thinking = translate.Thinking{}
	out, _ = claudeCodec(t).WriteRequest(r, c)
	if !strings.Contains(string(out), `"type":"tool"`) {
		t.Errorf("relaxed with no thinking: %s", out)
	}
}

func TestOutputConfigFollowsTheCapabilityRowAndContextManagementTheTransportQuirk(t *testing.T) {
	body := `{"model":"m","max_tokens":9,"messages":[{"role":"user","content":"x"}],"output_config":{"format":"x"},"context_management":{"edits":[]}}`
	c := cctx()
	c.Caps.DropOutputConfig = true
	req, _ := claudeCodec(t).ReadRequest([]byte(body), c)
	out, _ := claudeCodec(t).WriteRequest(req, c)
	if strings.Contains(string(out), "output_config") || strings.Contains(string(out), "context_management") {
		t.Errorf("both should go: %s", out)
	}
	c.Caps.DropOutputConfig = false
	c.Entry.Transport.Quirks.KeepContextManagement = true
	out, _ = claudeCodec(t).WriteRequest(req, c)
	if !strings.Contains(string(out), "context_management") {
		t.Errorf("the provider's quirk should keep it: %s", out)
	}
}

func TestServerToolTypesAreFilteredOutsideAnthropic(t *testing.T) {
	body := `{"model":"m","max_tokens":9,"tools":[{"name":"f","input_schema":{"type":"object"}},{"type":"web_search_20250305","name":"web_search"}],"messages":[{"role":"user","content":"x"}]}`
	c := cctx()
	req, _ := claudeCodec(t).ReadRequest([]byte(body), c)
	out, _ := claudeCodec(t).WriteRequest(req, c)
	if !strings.Contains(string(out), "web_search") {
		t.Fatalf("a server tool was dropped for Anthropic: %s", out)
	}
	c.Caps.ClaudeToolTypes = []string{"custom"}
	out, _ = claudeCodec(t).WriteRequest(req, c)
	if strings.Contains(string(out), "web_search") {
		t.Errorf("a server tool reached a provider that does not list it: %s", out)
	}
}

func TestResponseRoundTripAndUsage(t *testing.T) {
	in := `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5","content":[{"type":"thinking","thinking":"hm","signature":"s"},{"type":"text","text":"hi"},{"type":"tool_use","id":"tu","name":"f","input":{"a":1}}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":3,"cache_creation_input_tokens":2}}`
	c := ClaudeCodec{}
	resp, err := c.ReadResponse([]byte(in), cctx())
	if err != nil {
		t.Fatal(err)
	}
	if resp.FinishReason != translate.FinishToolCalls {
		t.Errorf("a stop after a tool call: %q", resp.FinishReason)
	}
	if resp.Usage.Prompt != 15 || resp.Usage.Cached != 3 || resp.Usage.CacheWrite != 2 || resp.Usage.Completion != 5 {
		t.Errorf("usage %+v: the prompt is the input plus the cache counts", resp.Usage)
	}
	out, _ := c.WriteResponse(resp, cctx())
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	u := m["usage"].(map[string]any)
	if u["input_tokens"].(float64) != 10 || u["cache_read_input_tokens"].(float64) != 3 {
		t.Errorf("usage out %v", u)
	}
	if m["stop_reason"] != "tool_use" || m["type"] != "message" {
		t.Errorf("%v", m)
	}
}

func TestOpenAIToClaudeToOpenAIKeepsTheConversation(t *testing.T) {
	in := `{"model":"claude-opus-5","messages":[{"role":"system","content":"sys"},{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{\"a\":1}"}}]},{"role":"tool","tool_call_id":"c1","content":"res"},{"role":"user","content":"thanks"}],"tools":[{"type":"function","function":{"name":"f","description":"d","parameters":{"type":"object"}}}],"max_tokens":100}`
	cl, req, err := translate.Convert(translate.FormatOpenAI, translate.FormatClaude, []byte(in), cctx())
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Messages) != 5 {
		t.Fatalf("hub: %d messages", len(req.Messages))
	}
	back, _, err := translate.Convert(translate.FormatClaude, translate.FormatOpenAI, cl, cctx())
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(back, &m)
	msgs := m["messages"].([]any)
	roles := []string{}
	for _, x := range msgs {
		roles = append(roles, x.(map[string]any)["role"].(string))
	}
	want := []string{"system", "user", "assistant", "tool", "user"}
	if strings.Join(roles, ",") != strings.Join(want, ",") {
		t.Fatalf("roles %v, want %v", roles, want)
	}
	call := msgs[2].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)
	if call["id"] != "c1" || call["function"].(map[string]any)["arguments"] != `{"a":1}` {
		t.Errorf("tool call %v", call)
	}
}

func TestClaudeBadBodiesAreRefused(t *testing.T) {
	for _, in := range []string{``, `nope`, `[]`, `{"messages":"x"}`, `{"messages":[3]}`} {
		if _, err := (ClaudeCodec{}).ReadRequest([]byte(in), cctx()); err == nil {
			t.Errorf("%q was accepted", in)
		}
	}
}

// parallelResults is an agent loop whose last turn answers many calls at once:
// the case where the budget of four markers is actually reached.
func parallelResults(n int) string {
	var results []string
	for i := 0; i < n; i++ {
		results = append(results, fmt.Sprintf(`{"type":"tool_result","tool_use_id":"t%d","content":"r%d","cache_control":{"type":"ephemeral"}}`, i, i))
	}
	var calls []string
	for i := 0; i < n; i++ {
		calls = append(calls, fmt.Sprintf(`{"type":"tool_use","id":"t%d","name":"f","input":{}}`, i))
	}
	return `{"model":"claude-opus-5","max_tokens":100,"system":"sys","tools":[{"name":"f","description":"d","input_schema":{"type":"object"}}],"messages":[
	 {"role":"user","content":"go"},
	 {"role":"assistant","content":[` + strings.Join(calls, ",") + `]},
	 {"role":"user","content":[` + strings.Join(results, ",") + `]}]}`
}

func TestTheMarkerBudgetHoldsWhenManyToolResultsEndTheConversation(t *testing.T) {
	for _, n := range []int{1, 2, 3, 6, 20} {
		out := claudeOut(t, parallelResults(n))
		if got := countMarkers(out); got > maxCacheMarkers {
			t.Errorf("%d parallel results: %d markers, the limit is %d", n, got, maxCacheMarkers)
		}
	}
	// With room left, the final results are marked so the next turn can read them.
	out := claudeOut(t, parallelResults(6))
	last := out["messages"].([]any)
	results := last[len(last)-1].(map[string]any)["content"].([]any)
	marked := 0
	for _, r := range results {
		if _, ok := r.(map[string]any)["cache_control"]; ok {
			marked++
		}
	}
	if marked == 0 {
		t.Error("the final tool results carry no marker: the next turn cannot read them from the cache")
	}
	if got := countMarkers(out); got != maxCacheMarkers {
		t.Errorf("with room for four, %d were translate.Set", got)
	}
}

func TestOnlyTheFinalUserTurnsResultsAreMarkedNotEarlierOnes(t *testing.T) {
	body := `{"model":"m","max_tokens":10,"messages":[
	 {"role":"user","content":"go"},
	 {"role":"assistant","content":[{"type":"tool_use","id":"a","name":"f","input":{}}]},
	 {"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"old"}]},
	 {"role":"assistant","content":[{"type":"tool_use","id":"b","name":"f","input":{}}]},
	 {"role":"user","content":[{"type":"tool_result","tool_use_id":"b","content":"new"}]}]}`
	out := claudeOut(t, body)
	msgs := out["messages"].([]any)
	oldResult := msgs[2].(map[string]any)["content"].([]any)[0].(map[string]any)
	if _, ok := oldResult["cache_control"]; ok {
		t.Error("an earlier tool result carries a marker: it would move on the next turn and break the cache")
	}
}

func TestAClientMarkerOnAToolDefinitionNeverSurvivesWhereWeDidNotPutOne(t *testing.T) {
	body := `{"model":"m","max_tokens":10,"tools":[{"type":"web_search_20250305","name":"web_search","cache_control":{"type":"ephemeral","ttl":"1h"}},{"name":"f","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":"x"}]}`
	out := claudeOut(t, body)
	tools := out["tools"].([]any)
	if _, ok := tools[0].(map[string]any)["cache_control"]; ok {
		t.Error("a client marker on a raw tool survived")
	}
}

func TestAToolResultAlwaysCarriesIsError(t *testing.T) {
	in := `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"go"},` +
		`{"role":"assistant","content":null,"tool_calls":[` +
		`{"id":"c1","type":"function","function":{"name":"f","arguments":"{}"}},` +
		`{"id":"c2","type":"function","function":{"name":"f","arguments":"{}"}}]},` +
		`{"role":"tool","tool_call_id":"c1","content":"boom","is_error":true},` +
		`{"role":"tool","tool_call_id":"c2","content":"ok"}]}`
	out, req, err := translate.Convert(translate.FormatOpenAI, translate.FormatClaude, []byte(in), cctx())
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Messages) != 4 || !req.Messages[2].Error || req.Messages[3].Error {
		t.Fatalf("hub: %+v", req.Messages)
	}
	body := string(out)
	if !strings.Contains(body, `"is_error":true`) || !strings.Contains(body, `"is_error":false`) {
		t.Fatalf("%s", body)
	}
	// A Claude client's own is_error survives the hub and is written again.
	claudeIn := `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"go"},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"c1","name":"f","input":{}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":"boom","is_error":true}]}]}`
	_, hub, err := translate.Convert(translate.FormatClaude, translate.FormatClaude, []byte(claudeIn), cctx())
	if err != nil {
		t.Fatal(err)
	}
	if len(hub.Messages) != 3 || !hub.Messages[2].Error {
		t.Fatalf("read: %+v", hub.Messages)
	}
}

// Claude Code leads its system prompt with a billing line meant for Anthropic's
// own gateway. A client that reaches this router in OpenAI form passes it on as
// system text, and an upstream that is not Anthropic's would read it as prompt.
func TestTheBillingLineIsDroppedFromASystemMessageWrittenToClaude(t *testing.T) {
	req := &translate.Request{Model: "m", Messages: []translate.Message{
		{Role: translate.RoleSystem, Content: translate.TextPart("x-anthropic-billing-header: cc_version=2.1;\nBe brief.")},
		{Role: translate.RoleSystem, Content: translate.TextPart("X-Anthropic-Billing-Header: cc=1;")},
		{Role: translate.RoleUser, Content: translate.TextPart("hi")},
	}}
	out, err := ClaudeCodec{}.WriteRequest(req, cctx())
	if err != nil {
		t.Fatal(err)
	}
	raw := string(out)
	if strings.Contains(strings.ToLower(raw), "billing-header") {
		t.Fatalf("the billing line reached the upstream: %s", raw)
	}
	if !strings.Contains(raw, "Be brief.") {
		t.Fatalf("the real prompt was lost with it: %s", raw)
	}
}

func TestAThinkingDecisionOwnsTheEffortButKeepsTheOtherOutputConfigKeys(t *testing.T) {
	body := `{"model":"m","max_tokens":9,"messages":[{"role":"user","content":"x"}],"output_config":{"effort":"high","format":{"type":"json"}}}`
	for name, format := range map[string]string{"adaptive": "claude-adaptive", "budget": ""} {
		c := cctx()
		c.Caps.ThinkingFormat = format
		req, err := claudeCodec(t).ReadRequest([]byte(body), c)
		if err != nil {
			t.Fatal(err)
		}
		req.Thinking = translate.Thinking{Mode: "level", Level: "low"}
		out, err := claudeCodec(t).WriteRequest(req, c)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(out, &m); err != nil {
			t.Fatal(err)
		}
		cfg, _ := m["output_config"].(map[string]any)
		if _, ok := cfg["format"]; !ok {
			t.Errorf("%s: the client's format key was lost: %s", name, out)
		}
		if name == "adaptive" && cfg["effort"] != "low" {
			t.Errorf("%s: effort %v, want low: %s", name, cfg["effort"], out)
		}
		if name == "budget" && cfg["effort"] != nil {
			t.Errorf("%s: the client's effort rode along: %s", name, out)
		}
	}
}

func TestAMidConversationSystemTurnStaysASystemTurnOnlyWhereAnthropicTakesIt(t *testing.T) {
	const tools = `"tools":[{"name":"a","input_schema":{"type":"object"}}]`
	body := func(system, extra string) string {
		return `{"model":"m","max_tokens":9,` + system + extra + `"messages":[{"role":"user","content":"a"},{"role":"system","content":"be terse"},{"role":"user","content":"b"}]}`
	}
	roles := func(b, provider, model string) []string {
		c := cctx()
		c.Provider, c.Model = provider, model
		req, err := ClaudeCodec{}.ReadRequest([]byte(b), c)
		if err != nil {
			t.Fatal(err)
		}
		out, err := ClaudeCodec{}.WriteRequest(req, c)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range gjson.GetBytes(out, "messages").Array() {
			got = append(got, m.Get("role").String())
		}
		return got
	}
	system := `"system":"s",`
	cases := []struct {
		name, body, provider, model string
		want                        string
	}{
		{"kept", body(system, tools+","), "claude", "claude-opus-5", "user,system,user"},
		{"sonnet 5.5", body(system, tools+","), "claude", "claude-sonnet-5-5", "user,system,user"},
		{"another provider folds it", body(system, tools+","), "other", "claude-opus-5", "user"},
		{"a model that does not take it", body(system, tools+","), "claude", "claude-haiku-4-5", "user"},
		{"no tools", body(system, ""), "claude", "claude-opus-5", "user"},
		{"no top level system", body("", tools+","), "claude", "claude-opus-5", "user"},
	}
	for _, tc := range cases {
		got := strings.Join(roles(tc.body, tc.provider, tc.model), ",")
		if tc.want == "user" {
			if strings.Contains(got, "system") {
				t.Errorf("%s: roles %s must hold no system turn", tc.name, got)
			}
			continue
		}
		if got != tc.want {
			t.Errorf("%s: roles %s, want %s", tc.name, got, tc.want)
		}
	}
	lead := `{"model":"m","max_tokens":9,"system":"s",` + tools + `,"messages":[{"role":"system","content":"first"},{"role":"user","content":"a"}]}`
	if got := strings.Join(roles(lead, "claude", "claude-opus-5"), ","); strings.Contains(got, "system") {
		t.Errorf("a leading system turn is not mid-conversation: %s", got)
	}
}

func toolTurn(sig string) *translate.Request {
	return &translate.Request{
		Model:    "m",
		Thinking: translate.Thinking{Mode: "level", Level: "high"},
		Messages: []translate.Message{
			{Role: translate.RoleUser, Content: translate.TextPart("run it")},
			{Role: translate.RoleAssistant, Reasoning: "hmm", ReasoningSignature: sig,
				ToolCalls: []translate.ToolCall{{ID: "toolu_1", Name: "run", Arguments: "{}"}}},
			{Role: translate.RoleTool, ToolCallID: "toolu_1", Content: translate.TextPart("done")},
		},
	}
}

// Anthropic needs the thinking block back inside a tool-use turn. A block it did
// not sign is dropped, and its turn is then sent with thinking off, which the
// API accepts, rather than with a block the router made up.
func TestAToolTurnThatLostItsThinkingIsSentWithThinkingOff(t *testing.T) {
	official := cctx()
	official.Official = true
	adaptive := cctx()
	adaptive.Official = true
	adaptive.Caps.ThinkingFormat = "claude-adaptive"

	for name, c := range map[string]*translate.Ctx{"budget": official, "adaptive": adaptive} {
		out, err := ClaudeCodec{}.WriteRequest(toolTurn("foreign"), c)
		if err != nil {
			t.Fatal(err)
		}
		if got := gjson.GetBytes(out, "thinking.type").String(); got != "disabled" {
			t.Errorf("%s: thinking.type = %q, want disabled: %s", name, got, out)
		}
		if gjson.GetBytes(out, "output_config.effort").Exists() || strings.Contains(string(out), `"type":"thinking"`) {
			t.Errorf("%s: effort or a thinking block was sent: %s", name, out)
		}
		if !c.ThinkingOff {
			t.Errorf("%s: the writer did not say it switched thinking off", name)
		}
	}

	// A signature Anthropic could have issued keeps thinking on.
	kept := cctx()
	kept.Official = true
	out, _ := ClaudeCodec{}.WriteRequest(toolTurn(b64([]byte{0x12, 0x01})), kept)
	if gjson.GetBytes(out, "thinking.type").String() != "enabled" || kept.ThinkingOff {
		t.Errorf("a signed tool turn lost thinking: %s", out)
	}

	// A gateway that only speaks the wire keeps its own rule, even for a block
	// with no signature at all.
	for name, sig := range map[string]string{"foreign": "foreign", "unsigned": ""} {
		gw := cctx()
		if out, _ = (ClaudeCodec{}).WriteRequest(toolTurn(sig), gw); gjson.GetBytes(out, "thinking.type").String() != "enabled" || gw.ThinkingOff {
			t.Errorf("%s: a gateway had thinking turned off: %s", name, out)
		}
	}

	// A turn with no tool use needs no thinking block, so thinking stays on.
	plain := toolTurn("foreign")
	plain.Messages[1] = translate.Message{Role: translate.RoleAssistant, Reasoning: "hmm", ReasoningSignature: "foreign", Content: translate.TextPart("a")}
	plain.Messages = append(plain.Messages[:2], translate.Message{Role: translate.RoleUser, Content: translate.TextPart("more")})
	keep := cctx()
	keep.Official = true
	if out, _ = (ClaudeCodec{}).WriteRequest(plain, keep); gjson.GetBytes(out, "thinking.type").String() != "enabled" || keep.ThinkingOff {
		t.Errorf("a turn without a tool call lost thinking: %s", out)
	}
}

// A tool turn that kept one of its thinking blocks still starts with a signed
// one, which is all Anthropic asks, so thinking stays on.
func TestAToolTurnThatKeptAThinkingBlockKeepsThinkingOn(t *testing.T) {
	blocks := []claudeBlock{
		{Type: "thinking", Thinking: "a", Signature: b64([]byte{0x12, 0x01})},
		{Type: "thinking", Thinking: "b", Signature: "foreign"},
		{Type: "tool_use", ID: "toolu_1", Name: "run"},
	}
	_, lost := repairClaudeHistory([]claudeMessage{
		{Role: "user", Content: []claudeBlock{{Type: "text", Text: "go"}}},
		{Role: "assistant", Content: blocks},
	}, true)
	if lost {
		t.Error("a turn that still holds a signed thinking block was reported as having lost its thinking")
	}
}
