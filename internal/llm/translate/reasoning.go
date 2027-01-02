package translate

import (
	"strings"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// ReasoningText reads reasoning under the names OpenAI-compatible providers
// use: reasoning_content, a string reasoning alias, reasoning_details[] or
// Mistral thinking content parts.
func ReasoningText(v gjson.Result) string {
	if s := v.Get("reasoning_content"); s.Type == gjson.String && s.String() != "" {
		return s.String()
	}
	if s := v.Get("reasoning"); s.Type == gjson.String && s.String() != "" {
		return s.String()
	}
	if details := v.Get("reasoning_details"); details.IsArray() {
		var b strings.Builder
		for _, d := range details.Array() {
			switch {
			case d.Type == gjson.String:
				b.WriteString(d.String())
			case d.Get("text").Type == gjson.String:
				b.WriteString(d.Get("text").String())
			case d.Get("content").Type == gjson.String:
				b.WriteString(d.Get("content").String())
			}
		}
		if b.Len() > 0 {
			return b.String()
		}
	}
	if content := v.Get("content"); content.IsArray() {
		var b strings.Builder
		for _, part := range content.Array() {
			if part.Get("type").String() != "thinking" {
				continue
			}
			thinking := part.Get("thinking")
			switch {
			case thinking.Type == gjson.String:
				b.WriteString(thinking.String())
			case thinking.IsArray():
				for _, p := range thinking.Array() {
					if p.Type == gjson.String {
						b.WriteString(p.String())
					} else if t := p.Get("text"); t.Type == gjson.String {
						b.WriteString(t.String())
					}
				}
			}
		}
		if b.Len() > 0 {
			return b.String()
		}
	}
	return ""
}

// reasoningPlaceholder satisfies an upstream that demands reasoning text on
// every assistant turn of a thinking conversation. A client in OpenAI format
// never sends any.
const reasoningPlaceholder = " "

// ReasoningScope is the injection scope for this request: the provider's own
// setting, else the one the model family needs.
func ReasoningScope(c *Ctx) string {
	if s := c.Entry.Transport.ReasoningInject; s != "" {
		return s
	}
	return upstream.ModelReasoningScope(c.Model)
}

// InjectReasoning puts the placeholder on an assistant message that has no
// reasoning text. "toolCalls" limits it to turns that called a tool.
func InjectReasoning(w Obj, m Message, scope string) {
	if scope == "" || m.Role != RoleAssistant || m.Reasoning != "" {
		return
	}
	if scope == upstream.ReasoningToolCalls && len(m.ToolCalls) == 0 {
		return
	}
	w["reasoning_content"] = reasoningPlaceholder
}
