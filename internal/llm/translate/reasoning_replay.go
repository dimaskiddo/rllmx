package translate

import (
	"slices"
	"strings"
)

// Carries reports a block with something to hand back: a signature or a payload,
// or, for the reasoning of a non-Claude upstream (type "reasoning"), its text or
// the encrypted item it signed.
func (b ThinkingBlock) Carries() bool {
	if b.Type == "reasoning" {
		return b.Text != "" || b.Signature != ""
	}
	return b.Signature != "" || b.Data != ""
}

// Taps reports that the pipeline listens to the reasoning of an answer.
func (c *Ctx) Taps() bool { return c != nil && c.OnThinking != nil }

// TapTurn hands the tap the reasoning of a whole answer and the calls that
// followed it. A reader that sees the answer in one piece uses it; a stream
// reader taps as the pieces arrive.
func (c *Ctx) TapTurn(reasoning, signature string, calls []ToolCall) {
	if !c.Taps() || len(calls) == 0 {
		return
	}
	c.TapThinking(ThinkingBlock{Type: "reasoning", Text: reasoning, Signature: signature})
	for _, tc := range calls {
		c.ToolUse(tc.ID)
	}
}

// WithReasoning puts back the reasoning an upstream gave for the calls of an
// assistant turn the client sent without any, so an upstream that wants it back
// (DeepSeek's reasoning_content, a Responses upstream's encrypted item) gets what
// it said. A turn that carries reasoning of its own is left as it came.
func (c *Ctx) WithReasoning(m Message) Message {
	if c == nil || c.Signed == nil || c.Connection == "" || m.Role != RoleAssistant || len(m.ToolCalls) == 0 ||
		m.Reasoning != "" || m.ReasoningSignature != "" || len(m.Thinking) > 0 {
		return m
	}
	ids := make([]string, len(m.ToolCalls))
	for i, tc := range m.ToolCalls {
		ids[i] = tc.ID
	}
	segs, ok := c.Signed.Restore(ids, c.Connection)
	if !ok {
		return m
	}
	var texts []string
	for _, seg := range segs {
		for _, b := range seg.Blocks {
			if b.Type != "reasoning" {
				continue
			}
			if b.Text != "" {
				texts = append(texts, b.Text)
			}
			if b.Signature != "" {
				m.ReasoningSignature = b.Signature
			}
		}
	}
	if len(texts) == 0 && m.ReasoningSignature == "" {
		return m
	}
	m.Reasoning = strings.Join(texts, "\n")
	for _, seg := range segs {
		if slices.Contains(ids, seg.ToolUseID) {
			c.Restored = append(c.Restored, seg.ToolUseID)
		}
	}
	return m
}
