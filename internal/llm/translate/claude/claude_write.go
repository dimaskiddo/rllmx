package claude

import (
	"cmp"
	"maps"
	"regexp"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
)

// cacheMarker is a prompt-cache marker on a block. TTL is empty for the
// five-minute default.
type cacheMarker struct {
	Type string `json:"type"`
	TTL  string `json:"ttl,omitempty"`
}

func fiveMinutes() *cacheMarker { return &cacheMarker{Type: "ephemeral"} }
func oneHour() *cacheMarker     { return &cacheMarker{Type: "ephemeral", TTL: "1h"} }

// maxCacheMarkers is how many markers Anthropic accepts in one request.
const maxCacheMarkers = 4

// claudeBlock is one content block of a Messages request.
type claudeBlock struct {
	Type      string           `json:"type"`
	Text      string           `json:"text,omitempty"`
	Source    *claudeSource    `json:"source,omitempty"`
	ID        string           `json:"id,omitempty"`
	Name      string           `json:"name,omitempty"`
	Input     codec.RawMessage `json:"input,omitempty"`
	ToolUseID string           `json:"tool_use_id,omitempty"`
	Content   any              `json:"content,omitempty"`
	// IsError is always written on a tool_result: the Zed wire 400s without it.
	IsError *bool `json:"is_error,omitempty"`
	// Thinking is a pointer so a block with no text still writes the field: the
	// newest models sign a block that holds none, and the signature covers the
	// block as Anthropic wrote it.
	Thinking  *string `json:"thinking,omitempty"`
	Signature string  `json:"signature,omitempty"`
	// Data is the payload of a redacted thinking block.
	Data         string       `json:"data,omitempty"`
	CacheControl *cacheMarker `json:"cache_control,omitempty"`
}

type claudeSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
}

type claudeMessage struct {
	Role    string        `json:"role"`
	Content []claudeBlock `json:"content"`
}

// WriteRequest writes the hub as a Messages body, prepared for an Anthropic
// upstream: client cache markers are gone, at most four of ours are translate.Set, the
// history is repaired and a thinking block is signed or dropped.
func (ClaudeCodec) WriteRequest(r *translate.Request, c *translate.Ctx) ([]byte, error) {
	system, rest := splitSystem(r.Messages)
	keepMid := keepMidSystem(system, rest, len(r.Tools) > 0, c)
	msgs := claudeMessages(rest, c, keepMid, r.Thinking)
	msgs, lostThinking := repairClaudeHistory(msgs, c)

	var tools []claudeTool
	for _, t := range r.Tools {
		if len(t.Raw) > 0 {
			tools = append(tools, claudeTool{raw: t.Raw})
			continue
		}
		schema := t.Parameters
		if len(schema) == 0 {
			schema = codec.RawMessage(`{"type":"object","properties":{}}`)
		}
		tools = append(tools, claudeTool{Name: t.Name, Description: t.Description, InputSchema: schema})
	}
	if c.Entry.Transport.Quirks.RequireClaudeToolType {
		tools = typeTools(tools)
	}
	// Outside Anthropic, only the tool types the provider lists are sent.
	if len(c.Caps.ClaudeToolTypes) > 0 {
		tools = filterToolTypes(tools, c.Caps.ClaudeToolTypes)
	}

	sys := claudeSystem(system, r.Params.ResponseFormat)
	markCaches(sys, tools, msgs)

	o := translate.Obj{"model": r.Model, "messages": msgsToAny(msgs)}
	if r.Params.MaxTokens != nil {
		o["max_tokens"] = *r.Params.MaxTokens
	} else {
		o["max_tokens"] = defaultClaudeMaxTokens(c)
	}
	if len(sys) > 0 {
		o["system"] = sys
	}
	if len(tools) > 0 {
		o["tools"] = tools
	}
	if tc := r.ToolChoice; tc != nil {
		if v := claudeToolChoice(tc, c, r.Thinking); v != nil {
			o["tool_choice"] = v
		}
	}
	if r.Stream {
		o["stream"] = true
	}
	p := r.Params
	if p.Temperature != nil {
		o["temperature"] = *p.Temperature
	}
	if p.TopP != nil {
		o["top_p"] = *p.TopP
	}
	if p.TopK != nil {
		o["top_k"] = *p.TopK
	}
	if len(p.Stop) > 0 {
		o["stop_sequences"] = p.Stop
	}
	if p.User != "" {
		o["metadata"] = translate.Obj{"user_id": p.User}
	}
	applyClaudeThinking(o, r, c)
	if c.Official && lostThinking {
		thinkingOff(o, c)
	}
	extra := map[string]codec.RawMessage{}
	for k, v := range r.Extra {
		extra[k] = v
	}
	if c.Caps.DropOutputConfig {
		delete(extra, "output_config")
	} else if r.Thinking.Set() && !c.ThinkingOff {
		mergeOutputConfig(o, extra)
	}
	if !c.Entry.Transport.Quirks.KeepContextManagement {
		delete(extra, "context_management")
	}
	return codec.Marshal(translate.WithExtra(o, extra))
}

func defaultClaudeMaxTokens(c *translate.Ctx) int {
	if c.Caps.MaxOutput > 0 {
		return min(c.Caps.MaxOutput, 64000)
	}
	return 64000
}

type claudeTool struct {
	Type         string           `json:"type,omitempty"`
	Name         string           `json:"name,omitempty"`
	Description  string           `json:"description,omitempty"`
	InputSchema  codec.RawMessage `json:"input_schema,omitempty"`
	CacheControl *cacheMarker     `json:"cache_control,omitempty"`
	raw          codec.RawMessage
}

func (t claudeTool) MarshalJSON() ([]byte, error) {
	if len(t.raw) > 0 {
		var m map[string]codec.RawMessage
		if codec.Unmarshal(t.raw, &m) == nil {
			// A client marker never survives.
			delete(m, "cache_control")
			if t.CacheControl != nil {
				b, _ := codec.Marshal(t.CacheControl)
				m["cache_control"] = b
			}
			return codec.Marshal(translate.SortedRaw(m))
		}
		return t.raw, nil
	}
	type plain claudeTool
	return codec.Marshal(plain(t))
}

// toolHasDeferLoading reports a tool that declares deferred loading, which
// Anthropic refuses together with a cache marker.
func (t claudeTool) deferLoading() bool {
	if len(t.raw) == 0 {
		return false
	}
	var m struct {
		Defer bool `json:"defer_loading"`
	}
	return codec.Unmarshal(t.raw, &m) == nil && m.Defer
}

func (t claudeTool) toolType() string {
	if len(t.raw) == 0 {
		return "custom"
	}
	var m struct {
		Type string `json:"type"`
	}
	_ = codec.Unmarshal(t.raw, &m)
	if m.Type == "" {
		return "custom"
	}
	return m.Type
}

func filterToolTypes(tools []claudeTool, allowed []string) []claudeTool {
	ok := make(map[string]bool, len(allowed))
	for _, a := range allowed {
		ok[a] = true
	}
	out := tools[:0:0]
	for _, t := range tools {
		if ok[t.toolType()] {
			out = append(out, t)
		}
	}
	return out
}

// typeTools gives every tool that has no type the type "custom", for gateways
// that refuse a typeless tool.
func typeTools(tools []claudeTool) []claudeTool {
	for i, t := range tools {
		if len(t.raw) == 0 {
			tools[i].Type = "custom"
		}
	}
	return tools
}

func splitSystem(msgs []translate.Message) (system []string, rest []translate.Message) {
	for _, m := range msgs {
		if m.Role == translate.RoleSystem {
			if t := strings.TrimSpace(stripBilling(m.Text())); t != "" {
				system = append(system, stripBilling(m.Text()))
			}
			continue
		}
		rest = append(rest, m)
	}
	return system, rest
}

func claudeSystem(parts []string, responseFormat codec.RawMessage) []claudeBlock {
	parts = append([]string{}, parts...)
	if len(responseFormat) > 0 {
		var rf struct {
			Type       string `json:"type"`
			JSONSchema struct {
				Schema codec.RawMessage `json:"schema"`
			} `json:"json_schema"`
		}
		if codec.Unmarshal(responseFormat, &rf) == nil {
			switch {
			case rf.Type == "json_schema" && len(rf.JSONSchema.Schema) > 0:
				parts = append(parts, "You must respond with valid JSON that strictly follows this JSON schema:\n```json\n"+string(rf.JSONSchema.Schema)+"\n```\nRespond ONLY with the JSON object, no other text.")
			case rf.Type == "json_object":
				parts = append(parts, "You must respond with valid JSON. Respond ONLY with a JSON object, no other text.")
			}
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return []claudeBlock{{Type: "text", Text: strings.Join(parts, "\n")}}
}

func claudeToolChoice(tc *translate.ToolChoice, c *translate.Ctx, th translate.Thinking) any {
	// An upstream that thinks refuses a forced tool choice; it is relaxed to auto.
	forced := tc.Mode == "required" || tc.Mode == "tool"
	if forced && c.Caps.RelaxToolChoice && th.Set() && th.Mode != "none" {
		return translate.Obj{"type": "auto"}
	}
	switch tc.Mode {
	case "auto":
		return translate.Obj{"type": "auto"}
	case "required":
		return translate.Obj{"type": "any"}
	case "none":
		return translate.Obj{"type": "none"}
	case "tool":
		return translate.Obj{"type": "tool", "name": tc.Name}
	}
	return nil
}

// mergeOutputConfig keeps the client's output_config keys other than effort once
// the hub holds a thinking decision: the decision owns the effort, and a stale
// one from the client must not ride along or hide the keys beside it.
func mergeOutputConfig(o translate.Obj, extra map[string]codec.RawMessage) {
	raw, ok := extra["output_config"]
	if !ok {
		return
	}
	delete(extra, "output_config")
	cfg := gjson.ParseBytes(raw)
	if !cfg.IsObject() {
		return
	}
	merged := translate.Obj{}
	if own, ok := o["output_config"].(translate.Obj); ok {
		maps.Copy(merged, own)
	}
	cfg.ForEach(func(k, v gjson.Result) bool {
		if _, taken := merged[k.String()]; !taken && k.String() != "effort" {
			merged[k.String()] = codec.RawMessage(v.Raw)
		}
		return true
	})
	if len(merged) > 0 {
		o["output_config"] = merged
	}
}

// thinkingOff switches thinking off for a request whose history holds a tool
// turn that lost its thinking block. Anthropic needs that block back inside a
// tool-use turn, so the request goes out the way it documents as valid, with
// the model's own off type, instead of with a block the router invented.
func thinkingOff(o translate.Obj, c *translate.Ctx) {
	t, ok := o["thinking"].(translate.Obj)
	// A model with no way to switch thinking off keeps it: "disabled" is refused.
	if !ok || t["type"] == "disabled" || t["type"] == c.Caps.ThinkingOffType || alwaysThinks(c) {
		return
	}
	typ := "disabled"
	if c.Caps.ThinkingOffType != "" {
		typ = c.Caps.ThinkingOffType
	}
	o["thinking"] = translate.Obj{"type": typ}
	delete(o, "output_config")
	c.ThinkingOff = true
}

// alwaysThinks reports a model that takes no request to stop thinking.
func alwaysThinks(c *translate.Ctx) bool {
	return !c.Caps.ThinkingCanOff && c.Caps.ThinkingOffType == ""
}

func applyClaudeThinking(o translate.Obj, r *translate.Request, c *translate.Ctx) {
	th := r.Thinking
	if !th.Set() {
		return
	}
	switch th.Mode {
	case "none":
		if alwaysThinks(c) && c.Caps.ThinkingFormat == "claude-adaptive" {
			o["output_config"] = translate.Obj{"effort": "low"}
			return
		}
		// A rejected "disabled" type is replaced by the model's own off type.
		typ := "disabled"
		if c.Caps.ThinkingOffType != "" {
			typ = c.Caps.ThinkingOffType
		}
		o["thinking"] = translate.Obj{"type": typ}
	case "budget":
		if c.Caps.ThinkingFormat != "claude-adaptive" {
			o["thinking"] = translate.Obj{"type": "enabled", "budget_tokens": th.Budget}
			break
		}
		// An adaptive model refuses a token budget, and Claude has no "minimal".
		effort := cmp.Or(translate.BudgetLevel(th.Budget), "medium")
		if effort == "minimal" {
			effort = "low"
		}
		o["thinking"] = translate.Obj{"type": "adaptive"}
		o["output_config"] = translate.Obj{"effort": translate.ClampLevel(effort, c.Levels)}
	case "level":
		if c.Caps.ThinkingFormat == "claude-adaptive" {
			o["thinking"] = translate.Obj{"type": "adaptive"}
			o["output_config"] = translate.Obj{"effort": th.Level}
		} else {
			o["thinking"] = translate.Obj{"type": "enabled", "budget_tokens": c.Budget(th.Level)}
		}
	case "auto":
		o["thinking"] = translate.Obj{"type": "adaptive"}
	}
	if t, ok := o["thinking"].(translate.Obj); ok && th.Display != "" && t["type"] != "disabled" && t["type"] != c.Caps.ThinkingOffType {
		t["display"] = th.Display
	}
}

// claudeMessages turns hub turns into Claude turns. A tool result is its own
// user message directly after the call; other content of one role is merged.
func claudeMessages(msgs []translate.Message, c *translate.Ctx, keepMid bool, th translate.Thinking) []claudeMessage {
	var out []claudeMessage
	var role string
	var cur []claudeBlock
	flush := func() {
		if role != "" && len(cur) > 0 {
			out = append(out, claudeMessage{Role: role, Content: cur})
		}
		cur = nil
	}
	for _, m := range msgs {
		if keepMid && m.MidSystem != "" {
			flush()
			role = ""
			out = append(out, claudeMessage{Role: "system", Content: []claudeBlock{{Type: "text", Text: m.MidSystem}}})
			continue
		}
		newRole := "assistant"
		if m.Role == translate.RoleUser || m.Role == translate.RoleTool {
			newRole = "user"
		}
		blocks := claudeBlocks(m, c, th)
		if m.Role == translate.RoleTool {
			flush()
			role = ""
			out = append(out, claudeMessage{Role: "user", Content: blocks})
			continue
		}
		if role != newRole {
			flush()
			role = newRole
		}
		cur = append(cur, blocks...)
		if len(m.ToolCalls) > 0 {
			flush()
			role = ""
		}
	}
	flush()
	return out
}

// midSystemModel is the models that accept a system turn after the conversation
// started, behind the mid-conversation-system beta.
var midSystemModel = regexp.MustCompile(`^claude-(opus|fable|sonnet-5-[56]|haiku-5-5)`)

// keepMidSystem reports whether a system turn that came mid-conversation is sent
// as one instead of a user instruction: only on the provider's own login, for a
// model that takes it, with a system prompt and tools in the request and a user
// turn before the first such turn, which is the one shape Anthropic accepts.
func keepMidSystem(system []string, rest []translate.Message, hasTools bool, c *translate.Ctx) bool {
	if c.Provider != "claude" || !hasTools || len(system) == 0 {
		return false
	}
	model := strings.ToLower(c.Model)
	if i := strings.LastIndexByte(model, '/'); i >= 0 {
		model = model[i+1:]
	}
	if !midSystemModel.MatchString(model) {
		return false
	}
	sawUser := false
	for _, m := range rest {
		if m.MidSystem != "" {
			return sawUser
		}
		if m.Role == translate.RoleUser && m.MidSystem == "" {
			sawUser = true
		}
	}
	return false
}

func claudeBlocks(m translate.Message, c *translate.Ctx, th translate.Thinking) []claudeBlock {
	if m.Role == translate.RoleTool {
		content := m.Text()
		var inner []claudeBlock
		for _, p := range m.Content {
			if p.Type == translate.PartImage {
				inner = append(inner, claudeBlock{Type: "image", Source: imageSource(p)})
			}
		}
		b := claudeBlock{Type: "tool_result", ToolUseID: m.ToolCallID, IsError: &m.Error}
		if len(inner) > 0 {
			blocks := []any{}
			if content != "" {
				blocks = append(blocks, claudeBlock{Type: "text", Text: content})
			}
			for _, i := range inner {
				blocks = append(blocks, i)
			}
			b.Content = blocks
		} else {
			b.Content = content
		}
		return []claudeBlock{b}
	}
	var blocks []claudeBlock
	if m.Role == translate.RoleAssistant && len(m.Thinking) == 0 && (m.Reasoning != "" || m.ReasoningSignature != "") {
		blocks = append(blocks, claudeBlock{Type: "thinking", Thinking: &m.Reasoning, Signature: m.ReasoningSignature})
	}
	restored, first := restoredThinking(m, c, th)
	head := restored[first]
	if len(m.Thinking) > 0 {
		restored, first, head = layThinking(m)
	}
	// A thinking turn opens with its thinking, so the blocks that came before the
	// first call go ahead of the text the client sent back beside it.
	blocks = append(blocks, head...)
	for _, p := range m.Content {
		switch p.Type {
		case translate.PartText:
			if strings.TrimSpace(p.Text) != "" {
				blocks = append(blocks, claudeBlock{Type: "text", Text: p.Text})
			}
		case translate.PartImage:
			if src := imageSource(p); src != nil {
				blocks = append(blocks, claudeBlock{Type: "image", Source: src})
			}
		case translate.PartFile:
			if p.Data != "" {
				blocks = append(blocks, claudeBlock{Type: "document", Source: &claudeSource{Type: "base64", MediaType: p.MediaType, Data: p.Data}})
			}
		}
	}
	for _, tc := range m.ToolCalls {
		input := codec.RawMessage(tc.Arguments)
		if !codec.Valid(input) || len(input) == 0 {
			input = codec.RawMessage("{}")
		}
		if tc.ID != first {
			blocks = append(blocks, restored[tc.ID]...)
		}
		blocks = append(blocks, claudeBlock{Type: "tool_use", ID: tc.ID, Name: tc.Name, Input: input})
	}
	return blocks
}

// restoredThinking puts back the signed blocks the upstream issued ahead of the
// tool calls of an assistant turn whose client could not send them (it read the
// reasoning as text). It does so only where Anthropic will take them: on its own
// API, with thinking asked for, for the account they were issued to, and never
// over a block the client did send, which is its own to get right. The result
// maps a tool call id to the blocks to place before it, and names the first call
// that has any, whose blocks open the turn.
func restoredThinking(m translate.Message, c *translate.Ctx, th translate.Thinking) (map[string][]claudeBlock, string) {
	if m.Role != translate.RoleAssistant || len(m.ToolCalls) == 0 || m.ReasoningSignature != "" || m.Reasoning != "" || len(m.Thinking) > 0 ||
		!c.Official || c.Signed == nil || c.Connection == "" || !thinkingAsked(th) {
		return nil, ""
	}
	ids := make([]string, 0, len(m.ToolCalls))
	for _, tc := range m.ToolCalls {
		ids = append(ids, tc.ID)
	}
	segs, ok := c.Signed.Restore(ids, c.Connection)
	if !ok {
		return nil, ""
	}
	out := map[string][]claudeBlock{}
	first := ""
	for _, seg := range segs {
		blocks := claudeThinking(seg.Blocks)
		if len(blocks) > 0 && hasCall(m, seg.ToolUseID) {
			out[seg.ToolUseID] = blocks
			c.Restored = append(c.Restored, seg.ToolUseID)
		}
	}
	for _, tc := range m.ToolCalls {
		if len(out[tc.ID]) > 0 {
			first = tc.ID
			break
		}
	}
	return out, first
}

func thinkingText(b translate.ThinkingBlock, text *string) *string {
	if b.Type != "thinking" {
		return nil
	}
	return text
}

func hasCall(m translate.Message, id string) bool {
	for _, tc := range m.ToolCalls {
		if tc.ID == id {
			return true
		}
	}
	return false
}

// thinkingAsked reports a request that asked for thinking: replaying a block
// into a request that did not is not something Claude emitted.
func thinkingAsked(th translate.Thinking) bool {
	switch th.Mode {
	case "level", "budget", "auto":
		return true
	}
	return false
}

// imageSource is an image as Claude reads it: inline base64 or a URL. A data
// URI is split into its media type and data.
func imageSource(p translate.Part) *claudeSource {
	if p.Data != "" {
		return &claudeSource{Type: "base64", MediaType: p.MediaType, Data: p.Data}
	}
	if media, data, ok := translate.SplitDataURI(p.URL); ok {
		return &claudeSource{Type: "base64", MediaType: media, Data: data}
	}
	if strings.HasPrefix(p.URL, "data:") {
		return nil
	}
	if p.URL != "" {
		return &claudeSource{Type: "url", URL: p.URL}
	}
	return nil
}

func msgsToAny(msgs []claudeMessage) []any {
	out := make([]any, len(msgs))
	for i, m := range msgs {
		out[i] = m
	}
	return out
}

// markCaches sets prompt-cache markers. The last system block and the last
// cacheable tool get one hour, the last assistant block five minutes, and the
// final tool results of an agent loop five minutes while fewer than four are
// translate.Set. A conversation with no assistant turn yet marks its last message. Client
// markers were never read, so at most four are ever sent and an unchanged
// prefix stays byte-identical from one turn to the next.
func markCaches(system []claudeBlock, tools []claudeTool, msgs []claudeMessage) {
	n := 0
	if len(system) > 0 {
		system[len(system)-1].CacheControl = oneHour()
		n++
	}
	for i := len(tools) - 1; i >= 0; i-- {
		if tools[i].deferLoading() {
			continue
		}
		tools[i].CacheControl = oneHour()
		n++
		break
	}
	markLastAssistant := func() bool {
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Role != "assistant" {
				continue
			}
			for j := len(msgs[i].Content) - 1; j >= 0; j-- {
				switch msgs[i].Content[j].Type {
				case "text", "tool_use", "tool_result", "image":
					msgs[i].Content[j].CacheControl = fiveMinutes()
					return true
				}
			}
		}
		return false
	}
	if markLastAssistant() {
		n++
	} else if len(msgs) > 0 {
		last := &msgs[len(msgs)-1]
		for j := len(last.Content) - 1; j >= 0; j-- {
			if t := last.Content[j].Type; t == "text" || t == "tool_result" || t == "image" {
				last.Content[j].CacheControl = fiveMinutes()
				n++
				break
			}
		}
	}
	// The results at the end of an agent loop are what the next turn extends.
	if len(msgs) == 0 || msgs[len(msgs)-1].Role != "user" {
		return
	}
	last := msgs[len(msgs)-1].Content
	for j := len(last) - 1; j >= 0 && n < maxCacheMarkers; j-- {
		if last[j].Type == "tool_result" && last[j].CacheControl == nil {
			last[j].CacheControl = fiveMinutes()
			n++
		}
	}
}

// repairClaudeHistory fixes what Anthropic rejects: turns that merely repeat a
// role are merged with tool results first, and the conversation must end on a
// user turn. A thinking block is kept only with a signature, and on Anthropic's
// own API only with one it could have issued, so a foreign or unsigned one is
// dropped. Empty messages go. It also reports a tool turn that lost every
// thinking block, which Anthropic cannot accept with thinking on.
func repairClaudeHistory(msgs []claudeMessage, c *translate.Ctx) ([]claudeMessage, bool) {
	official := c.Official
	var out []claudeMessage
	lost := false
	for _, m := range msgs {
		blocks := m.Content[:0:0]
		dropped, kept := false, false
		for _, b := range m.Content {
			kept = kept || b.Type == "redacted_thinking"
			if b.Type == "thinking" {
				// Anthropic takes a block with no text when its signature is one it
				// issued, so only its own API can vouch for a blank one.
				blank := b.Thinking == nil || strings.TrimSpace(*b.Thinking) == ""
				genuine := official && (claudeSignature(b.Signature) || c.Vouches(b.Signature))
				if b.Signature == "" || (blank && !genuine) || (official && !genuine) {
					if official && b.Signature != "" {
						c.NoteDropped(b.Signature)
					}
					dropped = true
					continue
				}
				kept = true
			}
			blocks = append(blocks, b)
		}
		if dropped && !kept && m.Role == "assistant" && hasToolUse(blocks) {
			lost = true
		}
		if len(blocks) == 0 {
			continue
		}
		// Text after a tool_use in one assistant turn is not accepted.
		blocks = textBeforeToolUse(blocks)
		m.Content = blocks
		if n := len(out); n > 0 && out[n-1].Role == m.Role {
			out[n-1].Content = mergeBlocks(out[n-1].Content, m.Content)
			continue
		}
		out = append(out, m)
	}
	// A trailing assistant turn is a prefill and stays. A conversation must not
	// open on an assistant turn though.
	if len(out) > 0 && out[0].Role != "user" {
		out = append([]claudeMessage{{Role: "user", Content: []claudeBlock{{Type: "text", Text: "..."}}}}, out...)
	}
	return out, lost
}

// hasToolUse reports a tool call among the blocks of one turn.
func hasToolUse(blocks []claudeBlock) bool {
	for _, b := range blocks {
		if b.Type == "tool_use" {
			return true
		}
	}
	return false
}

// textBeforeToolUse drops text that follows a tool_use in an assistant turn.
func textBeforeToolUse(blocks []claudeBlock) []claudeBlock {
	seen := false
	out := blocks[:0:0]
	for _, b := range blocks {
		if seen && b.Type == "text" {
			continue
		}
		if b.Type == "tool_use" {
			seen = true
		}
		out = append(out, b)
	}
	return out
}

// mergeBlocks joins two turns of one role, tool results first.
func mergeBlocks(a, b []claudeBlock) []claudeBlock {
	all := append(append([]claudeBlock{}, a...), b...)
	var results, rest []claudeBlock
	for _, x := range all {
		if x.Type == "tool_result" {
			results = append(results, x)
		} else {
			rest = append(rest, x)
		}
	}
	return append(results, rest...)
}

// WriteResponse writes the hub answer as a Messages body.
func (ClaudeCodec) WriteResponse(r *translate.Response, c *translate.Ctx) ([]byte, error) {
	var blocks []any
	// A Claude-wire upstream signs its reasoning; another wire's reasoning has no
	// signature Anthropic signed, so a block built from it would be replayed by
	// the client and dropped, and it names a model the client did not choose.
	byCall, first, head := layThinking(r.Message)
	for _, b := range head {
		blocks = append(blocks, b)
	}
	if len(r.Message.Thinking) == 0 && (r.Message.Reasoning != "" || r.Message.ReasoningSignature != "") && c.TargetFormat == translate.FormatClaude {
		blocks = append(blocks, translate.Obj{"type": "thinking", "thinking": r.Message.Reasoning, "signature": r.Message.ReasoningSignature})
	}
	for _, p := range r.Message.Content {
		if p.Type == translate.PartText {
			blocks = append(blocks, translate.Obj{"type": "text", "text": p.Text})
		}
	}
	for _, tc := range r.Message.ToolCalls {
		if tc.ID != first {
			for _, b := range byCall[tc.ID] {
				blocks = append(blocks, b)
			}
		}
		input := codec.RawMessage(tc.Arguments)
		if !codec.Valid(input) || len(input) == 0 {
			input = codec.RawMessage("{}")
		}
		blocks = append(blocks, translate.Obj{"type": "tool_use", "id": tc.ID, "name": tc.Name, "input": input})
	}
	if len(blocks) == 0 {
		blocks = []any{translate.Obj{"type": "text", "text": ""}}
	}
	usage := translate.Obj{
		"input_tokens":  r.Usage.Prompt - r.Usage.Cached - r.Usage.CacheWrite,
		"output_tokens": r.Usage.Completion,
	}
	if r.Usage.Cached > 0 {
		usage["cache_read_input_tokens"] = r.Usage.Cached
	}
	if r.Usage.CacheWrite > 0 {
		usage["cache_creation_input_tokens"] = r.Usage.CacheWrite
	}
	o := translate.Obj{
		"id": r.ID, "type": "message", "role": "assistant", "model": r.Model, "content": blocks,
		"stop_reason": translate.FinishToClaude(r.FinishReason), "stop_sequence": nil, "usage": usage,
	}
	return codec.Marshal(translate.WithExtra(o, r.Extra))
}
