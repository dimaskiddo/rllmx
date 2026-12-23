package translate

import (
	"strings"
	"testing"
)

// A trim keeps every system message and the current turn, and drops the oldest
// turns first.
func TestATrimKeepsSystemAndTheCurrentTurn(t *testing.T) {
	body := strings.Repeat("x", 1600) // 400 tokens
	req := &Request{Messages: []Message{
		{Role: RoleSystem, Content: TextPart("sys")},
		{Role: RoleUser, Content: TextPart("oldest " + body)},
		{Role: RoleAssistant, Content: TextPart("a")},
		{Role: RoleUser, Content: TextPart("older " + body)},
		{Role: RoleAssistant, Content: TextPart("a")},
		{Role: RoleUser, Content: TextPart("now")},
	}}
	TrimHistory(req, 500)
	got := req.Messages
	if got[0].Role != RoleSystem || got[0].Text() != "sys" {
		t.Fatalf("the system message was dropped: %+v", got)
	}
	if last := got[len(got)-1]; last.Text() != "now" {
		t.Fatalf("the current turn was dropped: %+v", got)
	}
	kept := false
	for _, m := range got {
		kept = kept || strings.Contains(m.Text(), "older")
	}
	if !kept {
		t.Fatalf("the newest older turn did not survive: %+v", got)
	}
	if CountTokens(req) > 500 {
		t.Fatalf("the trim left %d tokens", CountTokens(req))
	}
}

// A request that fits is handed on untouched.
func TestATrimLeavesARequestThatFits(t *testing.T) {
	req := &Request{Messages: []Message{
		{Role: RoleSystem, Content: TextPart("sys")},
		{Role: RoleUser, Content: TextPart("hi")},
	}}
	before := len(req.Messages)
	TrimHistory(req, 1000)
	if len(req.Messages) != before {
		t.Fatalf("%d messages", len(req.Messages))
	}
}

// An upstream refuses a tool result whose call is gone, wherever the trim cuts.
func TestATrimNeverLeavesAToolResultWithoutItsCall(t *testing.T) {
	body := strings.Repeat("x", 1600) // 400 tokens
	call := func(id string) Message {
		return Message{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: id, Name: "f", Arguments: body}}}
	}
	result := func(id string) Message {
		return Message{Role: RoleTool, ToolCallID: id, Content: TextPart("r")}
	}
	msgs := []Message{
		{Role: RoleSystem, Content: TextPart("sys")},
		{Role: RoleUser, Content: TextPart(body)},
		call("c1"), result("c1"),
		{Role: RoleAssistant, Content: TextPart("a")},
		{Role: RoleUser, Content: TextPart(body)},
		call("c2"), result("c2"),
	}
	for budget := 50; budget <= 2000; budget += 50 {
		req := &Request{Messages: append([]Message(nil), msgs...)}
		TrimHistory(req, budget)
		called := map[string]bool{}
		for _, m := range req.Messages {
			for _, tc := range m.ToolCalls {
				called[tc.ID] = true
			}
			if m.Role == RoleTool && !called[m.ToolCallID] {
				t.Errorf("budget %d: the result of %s has no call", budget, m.ToolCallID)
			}
		}
		if last := req.Messages[len(req.Messages)-1]; last.ToolCallID != "c2" {
			t.Errorf("budget %d: the current turn was dropped", budget)
		}
	}
}
