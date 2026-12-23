package claude

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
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

// A stream with two signed thinking blocks, read and written back as Claude
// events, keeps two blocks: a signature covers the block it sealed, and two joined
// under one block would be refused when the client replays it.
func TestTwoSignedBlocksOfAStreamAreWrittenAsTwoBlocks(t *testing.T) {
	r := ClaudeCodec{}.NewStreamReader(translate.NewCtx(translate.FormatClaude, translate.FormatClaude))
	w := ClaudeCodec{}.NewStreamWriter(translate.NewCtx(translate.FormatClaude, translate.FormatClaude))
	var out []translate.Frame
	feed := func(event, data string) {
		for _, ch := range r.Read(event, []byte(data)) {
			out = append(out, w.Write(ch)...)
		}
	}
	feed("message_start", `{"type":"message_start","message":{"id":"m","model":"claude-opus-5"}}`)
	for i, sig := range []string{"S1", "S2"} {
		idx := strconv.Itoa(i)
		feed("content_block_start", `{"type":"content_block_start","index":`+idx+`,"content_block":{"type":"thinking","thinking":""}}`)
		feed("content_block_delta", `{"type":"content_block_delta","index":`+idx+`,"delta":{"type":"thinking_delta","thinking":"t`+idx+`"}}`)
		feed("content_block_delta", `{"type":"content_block_delta","index":`+idx+`,"delta":{"type":"signature_delta","signature":"`+sig+`"}}`)
		feed("content_block_stop", `{"type":"content_block_stop","index":`+idx+`}`)
	}
	out = append(out, w.Close()...)
	var sigs []string
	starts := 0
	for _, f := range out {
		d := gjson.ParseBytes(f.Data)
		if d.Get("type").String() == "content_block_start" && d.Get("content_block.type").String() == "thinking" {
			starts++
		}
		if d.Get("delta.type").String() == "signature_delta" {
			sigs = append(sigs, d.Get("delta.signature").String())
		}
	}
	if starts != 2 || strings.Join(sigs, ",") != "S1,S2" {
		t.Fatalf("%d thinking blocks, signatures %v", starts, sigs)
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
		{Type: "thinking", Thinking: ptr("a"), Signature: b64([]byte{0x12, 0x01})},
		{Type: "thinking", Thinking: ptr("b"), Signature: "foreign"},
		{Type: "tool_use", ID: "toolu_1", Name: "run"},
	}
	official := cctx()
	official.Official = true
	_, lost := repairClaudeHistory([]claudeMessage{
		{Role: "user", Content: []claudeBlock{{Type: "text", Text: "go"}}},
		{Role: "assistant", Content: blocks},
	}, official)
	if lost {
		t.Error("a turn that still holds a signed thinking block was reported as having lost its thinking")
	}
}

// The newest models stream no thinking text, only a signature. Anthropic accepts
// such a block back, so on its own API a genuine signature keeps it and a thinking
// request that held it stays on; a block with nothing at all, or a signature it
// never issued, is still left out.
func TestASignedThinkingBlockWithNoTextIsKeptOnAnthropicsAPI(t *testing.T) {
	good := b64([]byte{0x12, 0x01})
	official := cctx()
	official.Official = true
	out, err := ClaudeCodec{}.WriteRequest(toolTurnBlank(good), official)
	if err != nil {
		t.Fatal(err)
	}
	if got := gjson.GetBytes(out, "messages.1.content.0.signature").String(); got != good {
		t.Errorf("the signed block with no text was dropped: %s", out)
	}
	if gjson.GetBytes(out, "messages.1.content.0.thinking").Type != gjson.String {
		t.Errorf("the block must carry its thinking field even when empty: %s", out)
	}
	if gjson.GetBytes(out, "thinking.type").String() != "enabled" || official.ThinkingOff {
		t.Errorf("a tool turn that kept its signed block lost thinking: %s", out)
	}

	for name, sig := range map[string]string{"unsigned": "", "foreign": "foreign"} {
		c := cctx()
		c.Official = true
		out, _ = ClaudeCodec{}.WriteRequest(toolTurnBlank(sig), c)
		if strings.Contains(string(out), `"type":"thinking"`) {
			t.Errorf("%s: a blank block that Anthropic could not accept was sent: %s", name, out)
		}
	}

	// Off Anthropic's own API a blank block stays out even with a well-formed
	// signature: only the provider's own API is known to take one.
	for name, sig := range map[string]string{"foreign": "foreign", "genuine": good} {
		gw := cctx()
		out, _ = ClaudeCodec{}.WriteRequest(toolTurnBlank(sig), gw)
		if strings.Contains(string(out), `"type":"thinking"`) {
			t.Errorf("%s: a gateway was sent a blank block: %s", name, out)
		}
	}
}

func toolTurnBlank(sig string) *translate.Request {
	r := toolTurn(sig)
	r.Messages[1].Reasoning = ""
	return r
}

func TestAClaudeAnswerWithASignatureAndNoThinkingTextKeepsTheSignature(t *testing.T) {
	sig := b64([]byte{0x12, 0x01})
	body := `{"id":"m","type":"message","role":"assistant","model":"claude-opus-5","content":[{"type":"thinking","thinking":"","signature":"` + sig + `"},{"type":"tool_use","id":"t1","name":"run","input":{}}],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}`
	resp, err := ClaudeCodec{}.ReadResponse([]byte(body), cctx())
	if err != nil {
		t.Fatal(err)
	}
	if resp.Message.ReasoningSignature != sig || resp.Message.Reasoning != "" {
		t.Fatalf("the signature of a blank block was lost: %+v", resp.Message)
	}
	written, err := ClaudeCodec{}.WriteResponse(resp, cctx())
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(written, "content.0.signature").String() != sig {
		t.Errorf("a Claude client was not handed the block it must replay: %s", written)
	}

	// The same through a stream: a signature_delta with no thinking_delta.
	r := ClaudeCodec{}.NewStreamReader(cctx())
	r.Read("content_block_start", []byte(`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`))
	got := r.Read("content_block_delta", []byte(`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"`+sig+`"}}`))
	if len(got) != 1 || got[0].Signature != sig {
		t.Fatalf("a stream signature with no thinking text: %+v", got)
	}
}

// A client that replays a blank signed block through the Claude format gets it
// back out, signature included.
func TestAReplayedBlankSignedBlockSurvivesTheReader(t *testing.T) {
	sig := b64([]byte{0x12, 0x01})
	body := `{"model":"claude-opus-5","max_tokens":10,"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"q"},{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"` + sig + `"},{"type":"tool_use","id":"t1","name":"run","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}]}`
	req, err := ClaudeCodec{}.ReadRequest([]byte(body), cctx())
	if err != nil {
		t.Fatal(err)
	}
	official := cctx()
	official.Official = true
	out, err := ClaudeCodec{}.WriteRequest(req, official)
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(out, "messages.1.content.0.signature").String() != sig || official.ThinkingOff {
		t.Errorf("a replayed blank signed block was lost: %s", out)
	}
}

func ptr(s string) *string { return &s }

// Anthropic verifies a signature over the block it signed. Two signed blocks
// folded into one hub message would go back as one block holding both texts under
// the last signature, which no block ever carried, so neither survives.
func TestTwoSignedThinkingBlocksOfOneTurnAreNeverFusedUnderOneSignature(t *testing.T) {
	a, b := b64([]byte{0x12, 0x01}), b64([]byte{0x12, 0x02})
	body := `{"model":"claude-opus-5","max_tokens":10,"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"q"},{"role":"assistant","content":[{"type":"thinking","thinking":"one","signature":"` + a + `"},{"type":"thinking","thinking":"two","signature":"` + b + `"},{"type":"tool_use","id":"t1","name":"run","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}]}`
	req, err := ClaudeCodec{}.ReadRequest([]byte(body), cctx())
	if err != nil {
		t.Fatal(err)
	}
	official := cctx()
	official.Official = true
	out, err := ClaudeCodec{}.WriteRequest(req, official)
	if err != nil {
		t.Fatal(err)
	}
	for _, th := range gjson.GetBytes(out, "messages.1.content").Array() {
		if th.Get("type").String() != "thinking" {
			continue
		}
		if th.Get("thinking").String() == "onetwo" || (th.Get("signature").String() == b && th.Get("thinking").String() != "two") {
			t.Fatalf("two blocks were fused under one signature: %s", out)
		}
	}
}

func recordBlocks(c *translate.Ctx) *[]translate.ThinkingBlock {
	var got []translate.ThinkingBlock
	c.OnThinking = func(b translate.ThinkingBlock) { got = append(got, b) }
	return &got
}

func TestEverySignedBlockOfAnAnswerIsHandedOverWhole(t *testing.T) {
	body := `{"id":"m","type":"message","role":"assistant","model":"claude-opus-5","content":[` +
		`{"type":"thinking","thinking":"one","signature":"SIG-1"},{"type":"redacted_thinking","data":"DATA"},` +
		`{"type":"thinking","thinking":"","signature":"SIG-2"},{"type":"thinking","thinking":"unsigned"},` +
		`{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
	c := cctx()
	got := recordBlocks(c)
	if _, err := (ClaudeCodec{}).ReadResponse([]byte(body), c); err != nil {
		t.Fatal(err)
	}
	want := []translate.ThinkingBlock{
		{Type: "thinking", Text: "one", Signature: "SIG-1"},
		{Type: "redacted_thinking", Data: "DATA"},
		{Type: "thinking", Signature: "SIG-2"},
	}
	if len(*got) != len(want) {
		t.Fatalf("%+v", *got)
	}
	for i := range want {
		if (*got)[i] != want[i] {
			t.Errorf("block %d: %+v, want %+v", i, (*got)[i], want[i])
		}
	}
}

func TestEverySignedBlockOfAStreamIsHandedOverOnceItCloses(t *testing.T) {
	c := cctx()
	got := recordBlocks(c)
	r := ClaudeCodec{}.NewStreamReader(c)
	read := func(event, data string) { r.Read(event, []byte(data)) }
	read("message_start", `{"type":"message_start","message":{"id":"m","model":"claude-opus-5"}}`)
	read("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`)
	read("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"he"}}`)
	read("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"llo"}}`)
	read("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"SI"}}`)
	read("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"G-1"}}`)
	if len(*got) != 0 {
		t.Fatalf("a block was reported before it closed: %+v", *got)
	}
	read("content_block_stop", `{"type":"content_block_stop","index":0}`)
	read("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"DATA"}}`)
	read("content_block_stop", `{"type":"content_block_stop","index":1}`)
	read("content_block_start", `{"type":"content_block_start","index":2,"content_block":{"type":"thinking","thinking":""}}`)
	read("content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"thinking_delta","thinking":"no signature"}}`)
	read("content_block_stop", `{"type":"content_block_stop","index":2}`)
	want := []translate.ThinkingBlock{
		{Type: "thinking", Text: "hello", Signature: "SIG-1"},
		{Type: "redacted_thinking", Data: "DATA"},
	}
	if len(*got) != len(want) || (*got)[0] != want[0] || (*got)[1] != want[1] {
		t.Fatalf("%+v", *got)
	}
}

func TestAReaderWithNoTapIsUnchanged(t *testing.T) {
	r := ClaudeCodec{}.NewStreamReader(cctx())
	r.Read("content_block_start", []byte(`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`))
	r.Read("content_block_delta", []byte(`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"S"}}`))
	r.Read("content_block_stop", []byte(`{"type":"content_block_stop","index":0}`))
}

func TestTheToolCallsOfAnAnswerAreHandedOverInOrder(t *testing.T) {
	body := `{"id":"m","type":"message","role":"assistant","model":"claude-opus-5","content":[` +
		`{"type":"thinking","thinking":"a","signature":"S1"},{"type":"tool_use","id":"toolu_1","name":"a","input":{}},` +
		`{"type":"thinking","thinking":"b","signature":"S2"},{"type":"tool_use","id":"toolu_2","name":"b","input":{}}],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}`
	c := cctx()
	var seen []string
	c.OnToolUse = func(id string) { seen = append(seen, id) }
	var order []string
	c.OnThinking = func(b translate.ThinkingBlock) { order = append(order, "think:"+b.Signature) }
	c.OnToolUse = func(id string) { order = append(order, "call:"+id) }
	if _, err := (ClaudeCodec{}).ReadResponse([]byte(body), c); err != nil {
		t.Fatal(err)
	}
	if strings.Join(order, ",") != "think:S1,call:toolu_1,think:S2,call:toolu_2" {
		t.Fatalf("%v (%v)", order, seen)
	}

	// The same through a stream.
	c2 := cctx()
	var got []string
	c2.OnThinking = func(b translate.ThinkingBlock) { got = append(got, "think:"+b.Signature) }
	c2.OnToolUse = func(id string) { got = append(got, "call:"+id) }
	r := ClaudeCodec{}.NewStreamReader(c2)
	read := func(event, data string) { r.Read(event, []byte(data)) }
	read("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`)
	read("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"S1"}}`)
	read("content_block_stop", `{"type":"content_block_stop","index":0}`)
	read("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"a"}}`)
	read("content_block_stop", `{"type":"content_block_stop","index":1}`)
	if strings.Join(got, ",") != "think:S1,call:toolu_1" {
		t.Fatalf("%v", got)
	}
}

// fakeThinking is a store that holds fixed segments and a set of issued
// signatures, for the writer's side of the contract.
type fakeThinking struct {
	segs   []translate.ThinkingSegment
	conn   string
	issued map[string]bool
	asked  [][]string
}

func (f *fakeThinking) Restore(ids []string, conn string) ([]translate.ThinkingSegment, bool) {
	f.asked = append(f.asked, ids)
	if f.segs == nil || conn == "" || conn != f.conn {
		return nil, false
	}
	out := make([]translate.ThinkingSegment, len(f.segs))
	for i, s := range f.segs {
		out[i] = translate.ThinkingSegment{ToolUseID: s.ToolUseID, Blocks: append([]translate.ThinkingBlock(nil), s.Blocks...)}
	}
	return out, true
}

func (f *fakeThinking) Known(sig string) bool { return f.issued[sig] }

func officialThinking(f *fakeThinking) *translate.Ctx {
	c := cctx()
	c.Official, c.Provider, c.Signed, c.Connection = true, "claude", f, "conn-1"
	return c
}

func unsignedToolTurn() *translate.Request {
	r := toolTurn("")
	r.Messages[1].Reasoning = ""
	return r
}

func TestAStoredTurnIsPutBackBeforeItsToolCallAndKeepsThinkingOn(t *testing.T) {
	f := &fakeThinking{conn: "conn-1", segs: []translate.ThinkingSegment{{ToolUseID: "toolu_1", Blocks: []translate.ThinkingBlock{
		{Type: "thinking", Text: "plan", Signature: b64([]byte{0x12, 0x01})}, {Type: "redacted_thinking", Data: "D"}}}}}
	c := officialThinking(f)
	out, err := ClaudeCodec{}.WriteRequest(unsignedToolTurn(), c)
	if err != nil {
		t.Fatal(err)
	}
	content := gjson.GetBytes(out, "messages.1.content").Array()
	if len(content) != 3 || content[0].Get("type").String() != "thinking" || content[1].Get("type").String() != "redacted_thinking" || content[2].Get("type").String() != "tool_use" {
		t.Fatalf("%s", out)
	}
	if content[0].Get("thinking").String() != "plan" || content[0].Get("signature").String() != b64([]byte{0x12, 0x01}) || content[1].Get("data").String() != "D" {
		t.Fatalf("a block is not what was stored: %s", out)
	}
	if gjson.GetBytes(out, "thinking.type").String() != "enabled" || c.ThinkingOff {
		t.Fatalf("thinking was turned off though the turn was restored: %s", out)
	}
	if len(c.Restored) != 1 || c.Restored[0] != "toolu_1" {
		t.Errorf("the writer did not say what it restored: %v", c.Restored)
	}
}

func TestTwoToolCallsGetEachTheirOwnBlocksInFrontOfThem(t *testing.T) {
	f := &fakeThinking{conn: "conn-1", segs: []translate.ThinkingSegment{
		{ToolUseID: "toolu_1", Blocks: []translate.ThinkingBlock{{Type: "thinking", Text: "a", Signature: b64([]byte{0x12, 0x01})}}},
		{ToolUseID: "toolu_2", Blocks: []translate.ThinkingBlock{{Type: "thinking", Text: "b", Signature: b64([]byte{0x12, 0x02})}}},
	}}
	r := unsignedToolTurn()
	r.Messages[1].ToolCalls = append(r.Messages[1].ToolCalls, translate.ToolCall{ID: "toolu_2", Name: "run", Arguments: "{}"})
	r.Messages = append(r.Messages, translate.Message{Role: translate.RoleTool, ToolCallID: "toolu_2", Content: translate.TextPart("done2")})
	out, err := ClaudeCodec{}.WriteRequest(r, officialThinking(f))
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, b := range gjson.GetBytes(out, "messages.1.content").Array() {
		kinds = append(kinds, b.Get("type").String()+":"+b.Get("id").String()+b.Get("thinking").String())
	}
	if strings.Join(kinds, ",") != "thinking:a,tool_use:toolu_1,thinking:b,tool_use:toolu_2" {
		t.Fatalf("%v: %s", kinds, out)
	}
}

// Anthropic wants a thinking-enabled assistant turn to open with its thinking, and
// an OpenAI client sends the turn's text back beside its tool calls: the restored
// blocks go in front of that text, not after it.
func TestRestoredThinkingOpensATurnThatAlsoCarriesText(t *testing.T) {
	f := &fakeThinking{conn: "conn-1", segs: []translate.ThinkingSegment{
		{ToolUseID: "toolu_1", Blocks: []translate.ThinkingBlock{{Type: "thinking", Text: "a", Signature: b64([]byte{0x12, 0x01})}}},
		{ToolUseID: "toolu_2", Blocks: []translate.ThinkingBlock{{Type: "thinking", Text: "b", Signature: b64([]byte{0x12, 0x02})}}},
	}}
	r := unsignedToolTurn()
	r.Messages[1].Content = translate.TextPart("let me run both")
	r.Messages[1].ToolCalls = append(r.Messages[1].ToolCalls, translate.ToolCall{ID: "toolu_2", Name: "run", Arguments: "{}"})
	r.Messages = append(r.Messages, translate.Message{Role: translate.RoleTool, ToolCallID: "toolu_2", Content: translate.TextPart("done2")})
	out, err := ClaudeCodec{}.WriteRequest(r, officialThinking(f))
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, b := range gjson.GetBytes(out, "messages.1.content").Array() {
		kinds = append(kinds, b.Get("type").String())
	}
	if strings.Join(kinds, ",") != "thinking,text,tool_use,thinking,tool_use" {
		t.Fatalf("%v: %s", kinds, out)
	}
}

// A caller that passes no context still reads an answer that calls a tool.
func TestAnAnswerWithAToolCallIsReadWithNoContext(t *testing.T) {
	body := []byte(`{"id":"m","type":"message","role":"assistant","model":"c","content":[{"type":"thinking","thinking":"t","signature":"` + b64([]byte{0x12, 0x01}) + `"},` +
		`{"type":"tool_use","id":"toolu_1","name":"run","input":{}}],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}`)
	resp, err := ClaudeCodec{}.ReadResponse(body, nil)
	if err != nil || len(resp.Message.ToolCalls) != 1 {
		t.Fatalf("%+v %v", resp, err)
	}
}

func TestNothingIsRestoredWhereItCouldBeRefusedOrIsNotNeeded(t *testing.T) {
	blocks := []translate.ThinkingSegment{{ToolUseID: "toolu_1", Blocks: []translate.ThinkingBlock{{Type: "thinking", Text: "p", Signature: b64([]byte{0x12, 0x01})}}}}
	for name, tc := range map[string]struct {
		c   func() *translate.Ctx
		req func() *translate.Request
	}{
		"another account": {func() *translate.Ctx {
			c := officialThinking(&fakeThinking{conn: "conn-1", segs: blocks})
			c.Connection = "conn-2"
			return c
		}, unsignedToolTurn},
		"no account yet": {func() *translate.Ctx {
			c := officialThinking(&fakeThinking{conn: "conn-1", segs: blocks})
			c.Connection = ""
			return c
		}, unsignedToolTurn},
		"a gateway": {func() *translate.Ctx {
			c := officialThinking(&fakeThinking{conn: "conn-1", segs: blocks})
			c.Official = false
			return c
		}, unsignedToolTurn},
		"thinking off": {func() *translate.Ctx { return officialThinking(&fakeThinking{conn: "conn-1", segs: blocks}) }, func() *translate.Request {
			r := unsignedToolTurn()
			r.Thinking = translate.Thinking{Mode: "none"}
			return r
		}},
		"no thinking asked": {func() *translate.Ctx { return officialThinking(&fakeThinking{conn: "conn-1", segs: blocks}) }, func() *translate.Request {
			r := unsignedToolTurn()
			r.Thinking = translate.Thinking{}
			return r
		}},
		"no store": {func() *translate.Ctx { c := officialThinking(nil); c.Signed = nil; return c }, unsignedToolTurn},
	} {
		out, err := ClaudeCodec{}.WriteRequest(tc.req(), tc.c())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.Contains(string(out), `"type":"thinking"`) {
			t.Errorf("%s: a block was restored: %s", name, out)
		}
	}
}

func TestAClientsOwnSignedBlockIsNeverReplacedByAStoredOne(t *testing.T) {
	good := b64([]byte{0x12, 0x07})
	f := &fakeThinking{conn: "conn-1", segs: []translate.ThinkingSegment{{ToolUseID: "toolu_1", Blocks: []translate.ThinkingBlock{{Type: "thinking", Text: "stored", Signature: b64([]byte{0x12, 0x01})}}}}}
	c := officialThinking(f)
	out, err := ClaudeCodec{}.WriteRequest(toolTurn(good), c)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "stored") || gjson.GetBytes(out, "messages.1.content.0.signature").String() != good || len(c.Restored) != 0 {
		t.Fatalf("the client's own block was replaced: %s", out)
	}
}

func TestAStoredTurnWithNoToolCallInThisMessageIsLeftAlone(t *testing.T) {
	f := &fakeThinking{conn: "conn-1", segs: []translate.ThinkingSegment{{ToolUseID: "toolu_1", Blocks: []translate.ThinkingBlock{{Type: "thinking", Text: "p", Signature: b64([]byte{0x12, 0x01})}}}}}
	r := unsignedToolTurn()
	r.Messages[1].ToolCalls = nil
	r.Messages[1].Content = translate.TextPart("plain answer")
	r.Messages = r.Messages[:2]
	r.Messages = append(r.Messages, translate.Message{Role: translate.RoleUser, Content: translate.TextPart("more")})
	out, _ := ClaudeCodec{}.WriteRequest(r, officialThinking(f))
	if strings.Contains(string(out), `"type":"thinking"`) || len(f.asked) != 0 {
		t.Fatalf("a message with no tool call asked the store: %v %s", f.asked, out)
	}
}

func TestASignatureTheUpstreamIssuedIsKeptWhateverItsFormat(t *testing.T) {
	odd := "ZZ-a-format-nobody-wrote-a-validator-for"
	f := &fakeThinking{issued: map[string]bool{odd: true}}
	c := officialThinking(f)
	out, err := ClaudeCodec{}.WriteRequest(toolTurn(odd), c)
	if err != nil {
		t.Fatal(err)
	}
	if gjson.GetBytes(out, "messages.1.content.0.signature").String() != odd || gjson.GetBytes(out, "thinking.type").String() != "enabled" || c.ThinkingOff {
		t.Fatalf("an issued signature was dropped: %s", out)
	}
	// One nobody issued and the validator does not know is still dropped.
	out, _ = ClaudeCodec{}.WriteRequest(toolTurn("ZZ-forged"), officialThinking(&fakeThinking{}))
	if strings.Contains(string(out), "ZZ-forged") {
		t.Fatalf("a forged signature reached Anthropic: %s", out)
	}
}

func TestADroppedSignatureIsReportedByItsFirstFourCharactersOnly(t *testing.T) {
	var warned []string
	c := officialThinking(&fakeThinking{})
	c.Warn = func(prefix string) { warned = append(warned, prefix) }
	ClaudeCodec{}.WriteRequest(toolTurn("QQQQ-forged"), c)
	ClaudeCodec{}.WriteRequest(toolTurn("cache#RRRR-forged"), c)
	ClaudeCodec{}.WriteRequest(toolTurn("ab"), c)
	if strings.Join(warned, "|") != "QQQQ|RRRR|ab" {
		t.Fatalf("%v", warned)
	}
	// A signature that is accepted, or any request off Anthropic's own API, is
	// never reported.
	warned = nil
	ClaudeCodec{}.WriteRequest(toolTurn(b64([]byte{0x12, 0x01})), c)
	gw := cctx()
	gw.Warn = c.Warn
	ClaudeCodec{}.WriteRequest(toolTurn("ZZZZ-forged"), gw)
	if len(warned) != 0 {
		t.Fatalf("%v", warned)
	}
}

// Whatever reasoning the client sent, with or without a signature, is its own.
// Only a message that carries none at all is given a stored block.
func TestAMessageThatCarriesAnyReasoningOfItsOwnAsksNothingOfTheStore(t *testing.T) {
	seg := []translate.ThinkingSegment{{ToolUseID: "toolu_1", Blocks: []translate.ThinkingBlock{{Type: "thinking", Text: "stored", Signature: b64([]byte{0x12, 0x01})}}}}
	for name, mutate := range map[string]func(*translate.Message){
		"text only":      func(m *translate.Message) { m.Reasoning = "client text" },
		"signature only": func(m *translate.Message) { m.ReasoningSignature = b64([]byte{0x12, 0x07}) },
	} {
		f := &fakeThinking{conn: "conn-1", segs: seg}
		r := unsignedToolTurn()
		mutate(&r.Messages[1])
		out, _ := ClaudeCodec{}.WriteRequest(r, officialThinking(f))
		if len(f.asked) != 0 || strings.Contains(string(out), "stored") {
			t.Errorf("%s: the store was consulted: %v %s", name, f.asked, out)
		}
	}
}

func TestABlockStoredForACallThisMessageDoesNotMakeIsNotUsed(t *testing.T) {
	f := &fakeThinking{conn: "conn-1", segs: []translate.ThinkingSegment{
		{ToolUseID: "toolu_1", Blocks: []translate.ThinkingBlock{{Type: "thinking", Text: "mine", Signature: b64([]byte{0x12, 0x01})}}},
		{ToolUseID: "toolu_elsewhere", Blocks: []translate.ThinkingBlock{{Type: "thinking", Text: "not mine", Signature: b64([]byte{0x12, 0x02})}}},
	}}
	c := officialThinking(f)
	out, _ := ClaudeCodec{}.WriteRequest(unsignedToolTurn(), c)
	if strings.Contains(string(out), "not mine") || !strings.Contains(string(out), "mine") {
		t.Fatalf("%s", out)
	}
	if len(c.Restored) != 1 || c.Restored[0] != "toolu_1" {
		t.Fatalf("%v", c.Restored)
	}
}

func TestNoAccountMeansTheStoreIsNeverAsked(t *testing.T) {
	f := &fakeThinking{conn: "", segs: []translate.ThinkingSegment{{ToolUseID: "toolu_1", Blocks: []translate.ThinkingBlock{{Type: "thinking", Text: "stored", Signature: b64([]byte{0x12, 0x01})}}}}}
	c := officialThinking(f)
	c.Connection = ""
	ClaudeCodec{}.WriteRequest(unsignedToolTurn(), c)
	if len(f.asked) != 0 {
		t.Fatalf("a store was asked with no account: %v", f.asked)
	}
}

// A client replaying its own history must get every block back where it was: a
// redacted one has no text, and two signed ones cannot share a signature.
func TestAClientsRedactedAndRepeatedThinkingBlocksAreReplayed(t *testing.T) {
	a, b := b64([]byte{0x12, 0x01}), b64([]byte{0x12, 0x02})
	signed := func(text, sig string) string {
		return `{"type":"thinking","thinking":"` + text + `","signature":"` + sig + `"}`
	}
	call := func(id string) string { return `{"type":"tool_use","id":"` + id + `","name":"run","input":{}}` }
	done := func(id string) string { return `{"type":"tool_result","tool_use_id":"` + id + `","content":"ok"}` }
	const redacted = `{"type":"redacted_thinking","data":"DATA"}`
	for name, tc := range map[string]struct{ turn, next string }{
		"redacted before a call":   {redacted + "," + call("t1"), done("t1")},
		"two signed around a call": {signed("one", a) + "," + call("t1") + "," + signed("two", b) + "," + call("t2"), done("t1") + "," + done("t2")},
		"redacted beside text":     {signed("one", a) + "," + redacted + `,{"type":"text","text":"hi"}`, `{"type":"text","text":"more"}`},
	} {
		body := `{"model":"claude-opus-5","max_tokens":4096,"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"q"},{"role":"assistant","content":[` + tc.turn + `]},{"role":"user","content":[` + tc.next + `]}]}`
		req, err := ClaudeCodec{}.ReadRequest([]byte(body), cctx())
		if err != nil {
			t.Fatal(err)
		}
		if lost := translate.Losses(req, translate.FormatClaude, translate.FormatClaude, upstream.Capability{}); len(lost) != 0 {
			t.Errorf("%s: reported as lost: %v", name, lost)
		}
		official := cctx()
		official.Official = true
		out, err := ClaudeCodec{}.WriteRequest(req, official)
		if err != nil {
			t.Fatal(err)
		}
		shape := func(blocks gjson.Result) (got []string) {
			for _, bl := range blocks.Array() {
				got = append(got, strings.Join([]string{bl.Get("type").String(), bl.Get("thinking").String(), bl.Get("signature").String(), bl.Get("data").String(), bl.Get("id").String()}, "|"))
			}
			return got
		}
		if got, want := shape(gjson.GetBytes(out, "messages.1.content")), shape(gjson.Get(body, "messages.1.content")); !slices.Equal(got, want) {
			t.Errorf("%s:\n got %q\nwant %q", name, got, want)
		}
		if got := gjson.GetBytes(out, "thinking.type").String(); got != "enabled" {
			t.Errorf("%s: thinking %q", name, got)
		}
	}
}

// A whole answer passes through the hub even between two Claude ends.
func TestAWholeAnswerKeepsItsRedactedAndRepeatedThinkingBlocks(t *testing.T) {
	a, b := b64([]byte{0x12, 0x01}), b64([]byte{0x12, 0x02})
	body := `{"id":"m1","type":"message","role":"assistant","model":"claude-opus-5","stop_reason":"tool_use","content":[` +
		`{"type":"thinking","thinking":"one","signature":"` + a + `"},{"type":"redacted_thinking","data":"DATA"},{"type":"tool_use","id":"t1","name":"run","input":{}},` +
		`{"type":"thinking","thinking":"two","signature":"` + b + `"},{"type":"tool_use","id":"t2","name":"run","input":{}}]}`
	c := translate.NewCtx(translate.FormatClaude, translate.FormatClaude)
	ans, err := ClaudeCodec{}.ReadResponse([]byte(body), c)
	if err != nil {
		t.Fatal(err)
	}
	out, err := ClaudeCodec{}.WriteResponse(ans, c)
	if err != nil {
		t.Fatal(err)
	}
	shape := func(blocks gjson.Result) (got []string) {
		for _, bl := range blocks.Array() {
			got = append(got, strings.Join([]string{bl.Get("type").String(), bl.Get("thinking").String(), bl.Get("signature").String(), bl.Get("data").String(), bl.Get("id").String()}, "|"))
		}
		return got
	}
	if got, want := shape(gjson.GetBytes(out, "content")), shape(gjson.Get(body, "content")); !slices.Equal(got, want) {
		t.Fatalf("\n got %q\nwant %q", got, want)
	}
}

// Opus 5.5 and Fable 5.x answer 400 to "disabled", so thinking off is asked for
// as the lowest effort, and a history that lost its block keeps thinking on.
func TestAModelThatCannotSwitchThinkingOffIsNeverSentDisabled(t *testing.T) {
	for name, tc := range map[string]struct {
		thinking translate.Thinking
		effort   string
	}{
		"asked off":               {translate.Thinking{Mode: "none"}, "low"},
		"tool turn without block": {translate.Thinking{Mode: "level", Level: "high"}, "high"},
	} {
		c := cctx()
		c.Official = true
		c.Caps.ThinkingCanOff, c.Caps.ThinkingFormat = false, "claude-adaptive"
		out, err := ClaudeCodec{}.WriteRequest(&translate.Request{Model: "claude-opus-5-5", Thinking: tc.thinking, Messages: []translate.Message{
			{Role: translate.RoleUser, Content: translate.TextPart("q")},
			{Role: translate.RoleAssistant, ToolCalls: []translate.ToolCall{{ID: "t1", Name: "run", Arguments: "{}"}}},
			{Role: translate.RoleTool, ToolCallID: "t1", Content: translate.TextPart("ok")},
		}}, c)
		if err != nil {
			t.Fatal(err)
		}
		if got := gjson.GetBytes(out, "thinking.type").String(); got == "disabled" {
			t.Errorf("%s: %s", name, out)
		}
		if got := gjson.GetBytes(out, "output_config.effort").String(); got != tc.effort || c.ThinkingOff {
			t.Errorf("%s: effort %q, off %v", name, got, c.ThinkingOff)
		}
	}
}

// A model that thinks adaptively refuses a token budget, so a budget is asked
// for as the effort it stands for.
func TestABudgetReachesAnAdaptiveModelAsAnEffort(t *testing.T) {
	for budget, want := range map[int]string{512: "low", 4096: "low", 8192: "medium", 24576: "high", 100000: "max"} {
		for _, levels := range [][]string{nil, {"low", "medium", "high", "max"}} {
			c := cctx()
			c.Caps.ThinkingFormat, c.Levels = "claude-adaptive", levels
			out, err := ClaudeCodec{}.WriteRequest(&translate.Request{Model: "m", Thinking: translate.Thinking{Mode: "budget", Budget: budget},
				Messages: []translate.Message{{Role: translate.RoleUser, Content: translate.TextPart("q")}}}, c)
			if err != nil {
				t.Fatal(err)
			}
			g := gjson.ParseBytes(out)
			if g.Get("thinking.type").String() != "adaptive" || g.Get("thinking.budget_tokens").Exists() || g.Get("output_config.effort").String() != want {
				t.Errorf("budget %d, levels %v: %s %s", budget, levels, g.Get("thinking").Raw, g.Get("output_config").Raw)
			}
		}
	}
}

// Sonnet 5.5 refuses "disabled", and its own off type takes no other field.
func TestAModelsOwnOffTypeGoesOutBare(t *testing.T) {
	c := cctx()
	c.Caps.ThinkingOffType, c.Caps.ThinkingFormat = "between_tools", "claude-adaptive"
	out, err := ClaudeCodec{}.WriteRequest(&translate.Request{Model: "claude-sonnet-5-5", Thinking: translate.Thinking{Mode: "none", Display: "summarized"},
		Messages: []translate.Message{{Role: translate.RoleUser, Content: translate.TextPart("q")}}}, c)
	if err != nil {
		t.Fatal(err)
	}
	if got := gjson.GetBytes(out, "thinking").Raw; got != `{"type":"between_tools"}` {
		t.Errorf("thinking %s", got)
	}
}
