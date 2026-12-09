package responses

import (
	"strings"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

// ResponsesCodec joins the OpenAI Responses API to the hub.
type ResponsesCodec struct{}

func init() { translate.Register(ResponsesCodec{}) }

// Name is the format name.
func (ResponsesCodec) Name() string { return translate.FormatResponses }

// maxCallID is the longest call id the Responses API accepts.
const maxCallID = 64

var responsesKnown = translate.Set("model", "input", "instructions", "tools", "tool_choice", "stream", "max_output_tokens",
	"temperature", "top_p", "user", "reasoning", "store")

// ReadRequest reads a Responses body.
func (ResponsesCodec) ReadRequest(body []byte, c *translate.Ctx) (*translate.Request, error) {
	if !translate.ValidObject(body) {
		return nil, translate.ErrBadBody
	}
	g := gjson.ParseBytes(body)
	req := &translate.Request{Model: g.Get("model").String(), Stream: g.Get("stream").Bool()}

	if ins := g.Get("instructions").String(); ins != "" {
		req.Messages = append(req.Messages, translate.Message{Role: translate.RoleSystem, Content: translate.TextPart(ins)})
	}
	items, ok := responsesItems(g.Get("input"))
	if !ok {
		return nil, translate.ErrBadBody
	}

	var pending *translate.Message
	var reasoning, encrypted string
	flush := func() {
		if pending != nil {
			req.Messages = append(req.Messages, *pending)
			pending = nil
		}
	}
	attach := func(m *translate.Message) {
		if reasoning != "" {
			m.Reasoning = reasoning
		}
		if encrypted != "" {
			m.ReasoningSignature = encrypted
		}
		reasoning, encrypted = "", ""
	}
	var extraTools []gjson.Result

	for _, it := range items {
		typ := it.Get("type").String()
		if typ == "" && it.Get("role").Exists() {
			typ = "message"
		}
		switch typ {
		case "message":
			flush()
			m := translate.Message{Role: translate.Role(it.Get("role").String()), Content: readResponsesContent(it.Get("content"))}
			if m.Role == "developer" {
				m.Role = translate.RoleSystem
			}
			if m.Role == translate.RoleAssistant {
				attach(&m)
			} else {
				reasoning, encrypted = "", ""
			}
			req.Messages = append(req.Messages, m)
		case "function_call", "custom_tool_call":
			name := strings.TrimSpace(it.Get("name").String())
			if pending == nil {
				pending = &translate.Message{Role: translate.RoleAssistant}
				attach(pending)
			}
			if name == "" {
				continue
			}
			custom := typ == "custom_tool_call"
			args := it.Get("arguments")
			var text string
			if custom {
				c.CustomTools[name] = true
				in := it.Get("input")
				if in.Type == gjson.String {
					text = translate.MustJSON(map[string]string{"input": in.String()})
				} else {
					text = translate.MustJSON(map[string]string{"input": in.Raw})
				}
			} else {
				text = translate.ArgsText(args)
				if text == "" {
					text = "{}"
				}
			}
			pending.ToolCalls = append(pending.ToolCalls, translate.ToolCall{ID: it.Get("call_id").String(), Name: name, Arguments: text, Custom: custom})
		case "function_call_output", "custom_tool_call_output":
			flush()
			out := it.Get("output")
			text := out.String()
			if out.Type != gjson.String {
				text = out.Raw
			}
			req.Messages = append(req.Messages, translate.Message{Role: translate.RoleTool, ToolCallID: it.Get("call_id").String(), Content: translate.TextPart(text)})
		case "additional_tools":
			extraTools = append(extraTools, it.Get("tools").Array()...)
		case "reasoning":
			if txt := responsesReasoningText(it); txt != "" {
				if reasoning != "" {
					reasoning += "\n"
				}
				reasoning += txt
			}
			if e := it.Get("encrypted_content").String(); e != "" {
				encrypted = e
			}
		}
	}
	flush()

	for _, t := range append(g.Get("tools").Array(), extraTools...) {
		if tool, ok := readResponsesTool(t, c); ok {
			req.Tools = append(req.Tools, tool)
		}
	}
	req.ToolChoice = translate.ReadOpenAIToolChoice(g.Get("tool_choice"))
	if tc := g.Get("tool_choice"); tc.IsObject() && tc.Get("name").Exists() {
		req.ToolChoice = &translate.ToolChoice{Mode: "tool", Name: tc.Get("name").String()}
	}
	req.Params.MaxTokens = translate.IntPtr(g.Get("max_output_tokens"))
	req.Params.Temperature = translate.FloatPtr(g.Get("temperature"))
	req.Params.TopP = translate.FloatPtr(g.Get("top_p"))
	req.Params.User = g.Get("user").String()
	req.Params.ResponseFormat = responsesFormat(g.Get("text.format"))
	if e := g.Get("reasoning.effort").String(); e != "" {
		req.Thinking = translate.EffortToThinking(e)
	}
	req.Extra = translate.ExtraOf(body, responsesKnown)
	return req, nil
}

func MustJSON(v any) string {
	b, _ := codec.Marshal(v)
	return string(b)
}

// responsesItems normalizes `input`: a string is one user message and an array
// is its items. An empty input becomes a placeholder user turn, because an
// upstream refuses a request with no messages.
func responsesItems(in gjson.Result) ([]gjson.Result, bool) {
	switch {
	case !in.Exists() || in.Type == gjson.Null:
		return []gjson.Result{gjson.Parse(`{"type":"message","role":"user","content":"..."}`)}, true
	case in.Type == gjson.String:
		text := in.String()
		if strings.TrimSpace(text) == "" {
			text = "..."
		}
		return []gjson.Result{gjson.Parse(translate.MustJSON(map[string]string{"type": "message", "role": "user", "content": text}))}, true
	case in.IsArray():
		items := in.Array()
		if len(items) == 0 {
			return []gjson.Result{gjson.Parse(`{"type":"message","role":"user","content":"..."}`)}, true
		}
		return items, true
	}
	return nil, false
}

func readResponsesContent(c gjson.Result) []translate.Part {
	if c.Type == gjson.String {
		if c.String() == "" {
			return nil
		}
		return translate.TextPart(c.String())
	}
	var parts []translate.Part
	for _, p := range c.Array() {
		switch p.Get("type").String() {
		case "input_text", "output_text", "text":
			parts = append(parts, translate.Part{Type: translate.PartText, Text: p.Get("text").String()})
		case "input_image":
			u := p.Get("image_url").String()
			if u == "" {
				u = p.Get("file_id").String()
			}
			detail := p.Get("detail").String()
			if detail == "" {
				detail = "auto"
			}
			parts = append(parts, translate.Part{Type: translate.PartImage, URL: u, Detail: detail})
		case "input_file":
			parts = append(parts, translate.Part{Type: translate.PartFile, Data: p.Get("file_data").String(), Name: p.Get("filename").String(), URL: p.Get("file_id").String()})
		}
	}
	return parts
}

func responsesReasoningText(it gjson.Result) string {
	for _, field := range []string{"summary", "content"} {
		var texts []string
		for _, s := range it.Get(field).Array() {
			if t := s.Get("text").String(); t != "" {
				texts = append(texts, t)
			}
		}
		if len(texts) > 0 {
			return strings.Join(texts, "\n")
		}
	}
	return ""
}

// responsesFormat reads the structured-output request a Responses body carries
// under text.format as the hub's response_format, so a chat, Claude or Gemini
// upstream is asked for the same shape. The whole text object also stays in the
// body's extra fields, which keeps verbosity and the exact format for an
// upstream that speaks Responses.
func responsesFormat(f gjson.Result) codec.RawMessage {
	switch f.Get("type").String() {
	case "json_object":
		return codec.RawMessage(`{"type":"json_object"}`)
	case "json_schema":
		spec := translate.Obj{"name": f.Get("name").String(), "schema": codec.RawMessage(f.Get("schema").Raw)}
		if s := f.Get("strict"); s.Exists() {
			spec["strict"] = s.Bool()
		}
		return codec.RawMessage(translate.MustJSON(translate.Obj{"type": "json_schema", "json_schema": spec}))
	}
	return nil
}

// responsesTextFormat writes the hub's response_format as the Responses text
// format. A body that came in on the Responses wire keeps its own text object in
// the extra fields, which the merge never lets this override.
func responsesTextFormat(rf codec.RawMessage) any {
	g := gjson.ParseBytes(rf)
	switch g.Get("type").String() {
	case "json_object":
		return translate.Obj{"type": "json_object"}
	case "json_schema":
		f := translate.Obj{"type": "json_schema", "name": g.Get("json_schema.name").String(), "schema": codec.RawMessage(g.Get("json_schema.schema").Raw)}
		if s := g.Get("json_schema.strict"); s.Exists() {
			f["strict"] = s.Bool()
		}
		return f
	}
	return nil
}

// readResponsesTool reads a tool declaration. A hosted tool with no name cannot
// be a function on any other upstream and is dropped.
func readResponsesTool(t gjson.Result, c *translate.Ctx) (translate.Tool, bool) {
	if t.Get("function").Exists() {
		return translate.ReadOpenAITool(t), true
	}
	name := strings.TrimSpace(t.Get("name").String())
	if name == "" {
		return translate.Tool{}, false
	}
	if t.Get("type").String() == "custom" {
		c.CustomTools[name] = true
		hint := strings.TrimSpace(t.Get("format.syntax").String() + "\n" + t.Get("format.definition").String())
		desc := t.Get("description").String()
		if hint != "" {
			desc = strings.TrimSpace(desc + "\n" + hint)
		}
		return translate.Tool{Name: name, Description: desc, Custom: true,
			Parameters: codec.RawMessage(`{"type":"object","properties":{"input":{"type":"string"}},"required":["input"]}`)}, true
	}
	return translate.Tool{Name: name, Description: t.Get("description").String(), Parameters: codec.RawMessage(t.Get("parameters").Raw)}, true
}

// WriteRequest writes the hub as a Responses body. Chat messages become input
// items; the system turn becomes instructions; reasoning is carried back as a
// reasoning item so a store:false conversation keeps its continuity.
func (ResponsesCodec) WriteRequest(r *translate.Request, c *translate.Ctx) ([]byte, error) {
	o := translate.Obj{"model": r.Model, "store": false}
	system, items := responsesInput(r.Messages, c)
	if len(system) > 0 {
		o["instructions"] = strings.Join(system, "\n")
	}
	if len(items) == 0 {
		items = []any{translate.Obj{"type": "message", "role": "user", "content": []any{translate.Obj{"type": "input_text", "text": "..."}}}}
	}
	o["input"] = items
	if len(r.Tools) > 0 {
		o["tools"] = responsesTools(r.Tools, c)
	}
	if tc := r.ToolChoice; tc != nil {
		if tc.Mode == "tool" {
			o["tool_choice"] = translate.Obj{"type": "function", "name": tc.Name}
		} else {
			o["tool_choice"] = tc.Mode
		}
	}
	if r.Stream {
		o["stream"] = true
	}
	p := r.Params
	if p.MaxTokens != nil {
		o["max_output_tokens"] = *p.MaxTokens
	}
	if p.Temperature != nil {
		o["temperature"] = *p.Temperature
	}
	if p.TopP != nil {
		o["top_p"] = *p.TopP
	}
	if p.User != "" {
		o["user"] = p.User
	}
	if _, own := r.Extra["text"]; !own {
		if f := responsesTextFormat(p.ResponseFormat); f != nil {
			o["text"] = translate.Obj{"format": f}
		}
	}
	if r.Thinking.Set() && r.Thinking.Mode != "budget" {
		effort := r.Thinking.Level
		if r.Thinking.Mode == "none" {
			effort = "none"
		}
		if effort != "" {
			o["reasoning"] = translate.Obj{"effort": effort, "summary": "auto"}
			o["include"] = []string{"reasoning.encrypted_content"}
		}
	}
	return codec.Marshal(translate.WithExtra(o, r.Extra))
}

// responsesInput turns the conversation into the system text and the input
// items of a Responses body, in order.
func responsesInput(messages []translate.Message, c *translate.Ctx) (system []string, items []any) {
	for _, m := range messages {
		switch {
		case m.Role == translate.RoleSystem:
			if t := m.Text(); strings.TrimSpace(t) != "" {
				system = append(system, t)
			}
		case m.Role == translate.RoleTool:
			items = append(items, translate.Obj{"type": "function_call_output", "call_id": clampID(m.ToolCallID), "output": m.Text()})
		case m.Role == translate.RoleAssistant:
			if m.Reasoning != "" || m.ReasoningSignature != "" {
				items = append(items, reasoningItem(m))
			}
			if t := m.Text(); t != "" {
				items = append(items, translate.Obj{"type": "message", "role": "assistant", "content": []any{translate.Obj{"type": "output_text", "text": t}}})
			}
			for _, tc := range m.ToolCalls {
				if tc.Custom || c.CustomTools[tc.Name] {
					items = append(items, translate.Obj{"type": "custom_tool_call", "call_id": clampID(tc.ID), "name": tc.Name, "input": customInput(tc.Arguments)})
				} else {
					items = append(items, translate.Obj{"type": "function_call", "call_id": clampID(tc.ID), "name": tc.Name, "arguments": tc.Arguments})
				}
			}
		default:
			if content := responsesContent(m.Content); len(content) > 0 {
				items = append(items, translate.Obj{"type": "message", "role": string(m.Role), "content": content})
			}
		}
	}
	return system, items
}

func clampID(id string) string {
	return text.CutBytes(id, maxCallID)
}

func reasoningItem(m translate.Message) translate.Obj {
	it := translate.Obj{"type": "reasoning", "summary": []any{}}
	if m.Reasoning != "" {
		it["summary"] = []any{translate.Obj{"type": "summary_text", "text": m.Reasoning}}
	}
	if m.ReasoningSignature != "" {
		it["encrypted_content"] = m.ReasoningSignature
	}
	return it
}

// customInput reads the single `input` string a custom tool call carries.
func customInput(args string) string {
	if v := gjson.Get(args, "input"); v.Exists() {
		if v.Type == gjson.String {
			return v.String()
		}
		return v.Raw
	}
	return args
}

func responsesContent(parts []translate.Part) []any {
	var out []any
	for _, p := range parts {
		switch p.Type {
		case translate.PartText:
			if strings.TrimSpace(p.Text) != "" {
				out = append(out, translate.Obj{"type": "input_text", "text": p.Text})
			}
		case translate.PartImage:
			u := p.URL
			if u == "" && p.Data != "" {
				u = "data:" + p.MediaType + ";base64," + p.Data
			}
			img := translate.Obj{"type": "input_image", "image_url": u}
			if p.Detail != "" {
				img["detail"] = p.Detail
			}
			out = append(out, img)
		case translate.PartFile:
			f := translate.Obj{"type": "input_file"}
			if p.Data != "" {
				f["file_data"] = p.Data
			}
			if p.Name != "" {
				f["filename"] = p.Name
			}
			if p.URL != "" {
				f["file_id"] = p.URL
			}
			out = append(out, f)
		}
	}
	return out
}

func responsesTools(tools []translate.Tool, c *translate.Ctx) []any {
	out := make([]any, 0, len(tools))
	for _, t := range tools {
		if len(t.Raw) > 0 {
			out = append(out, t.Raw)
			continue
		}
		params := t.Parameters
		if len(params) == 0 {
			params = codec.RawMessage(`{"type":"object","properties":{}}`)
		}
		out = append(out, translate.Obj{"type": "function", "name": t.Name, "description": t.Description, "parameters": params})
	}
	return out
}

// ReadResponse reads a Responses answer.
func (ResponsesCodec) ReadResponse(body []byte, c *translate.Ctx) (*translate.Response, error) {
	if !translate.ValidObject(body) {
		return nil, translate.ErrBadBody
	}
	g := gjson.ParseBytes(body)
	resp := &translate.Response{ID: g.Get("id").String(), Model: g.Get("model").String(), Created: g.Get("created_at").Int()}
	msg := translate.Message{Role: translate.RoleAssistant}
	for _, it := range g.Get("output").Array() {
		switch it.Get("type").String() {
		case "message":
			for _, p := range it.Get("content").Array() {
				if t := p.Get("type").String(); t == "output_text" || t == "text" {
					msg.Content = append(msg.Content, translate.Part{Type: translate.PartText, Text: p.Get("text").String()})
				}
			}
		case "reasoning":
			if txt := responsesReasoningText(it); txt != "" {
				if msg.Reasoning != "" {
					msg.Reasoning += "\n"
				}
				msg.Reasoning += txt
			}
			if e := it.Get("encrypted_content").String(); e != "" {
				msg.ReasoningSignature = e
			}
		case "function_call":
			msg.ToolCalls = append(msg.ToolCalls, translate.ToolCall{ID: it.Get("call_id").String(), Name: c.RestoreTool(it.Get("name").String()), Arguments: translate.ArgsText(it.Get("arguments"))})
		case "custom_tool_call":
			msg.ToolCalls = append(msg.ToolCalls, translate.ToolCall{ID: it.Get("call_id").String(), Name: c.RestoreTool(it.Get("name").String()), Custom: true,
				Arguments: translate.MustJSON(map[string]string{"input": it.Get("input").String()})})
		}
	}
	resp.Message = msg
	finish := translate.FinishStop
	if g.Get("status").String() == "incomplete" {
		finish = translate.FinishLength
		if g.Get("incomplete_details.reason").String() == "content_filter" {
			finish = translate.FinishFilter
		}
	}
	resp.FinishReason = translate.FinishWithCalls(finish, len(msg.ToolCalls))
	resp.Usage = translate.ReadResponsesUsage(g.Get("usage"))
	resp.Extra = translate.ExtraOf(body, translate.Set("id", "object", "created_at", "model", "output", "status", "usage", "incomplete_details"))
	return resp, nil
}

// WriteResponse writes the hub answer as a Responses body.
func (ResponsesCodec) WriteResponse(r *translate.Response, c *translate.Ctx) ([]byte, error) {
	var output []any
	if r.Message.Reasoning != "" || r.Message.ReasoningSignature != "" {
		output = append(output, reasoningItem(r.Message))
	}
	if t := r.Message.Text(); t != "" || len(r.Message.ToolCalls) == 0 {
		output = append(output, translate.Obj{"type": "message", "role": "assistant", "status": "completed",
			"content": []any{translate.Obj{"type": "output_text", "text": t, "annotations": []any{}}}})
	}
	for _, tc := range r.Message.ToolCalls {
		if tc.Custom || c.CustomTools[tc.Name] {
			output = append(output, translate.Obj{"type": "custom_tool_call", "call_id": tc.ID, "name": tc.Name, "input": customInput(tc.Arguments), "status": "completed"})
		} else {
			output = append(output, translate.Obj{"type": "function_call", "call_id": tc.ID, "name": tc.Name, "arguments": tc.Arguments, "status": "completed"})
		}
	}
	status := "completed"
	o := translate.Obj{"id": r.ID, "object": "response", "created_at": r.Created, "model": r.Model, "status": status, "output": output}
	switch r.FinishReason {
	case translate.FinishLength:
		o["status"] = "incomplete"
		o["incomplete_details"] = translate.Obj{"reason": "max_output_tokens"}
	case translate.FinishFilter:
		o["status"] = "incomplete"
		o["incomplete_details"] = translate.Obj{"reason": "content_filter"}
	}
	u := translate.Obj{"input_tokens": r.Usage.Prompt, "output_tokens": r.Usage.Completion, "total_tokens": r.Usage.Prompt + r.Usage.Completion}
	if r.Usage.Cached > 0 {
		u["input_tokens_details"] = translate.Obj{"cached_tokens": r.Usage.Cached}
	}
	if r.Usage.Reasoning > 0 {
		u["output_tokens_details"] = translate.Obj{"reasoning_tokens": r.Usage.Reasoning}
	}
	o["usage"] = u
	return codec.Marshal(translate.WithExtra(o, r.Extra))
}
