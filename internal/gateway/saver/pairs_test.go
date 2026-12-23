package saver

import (
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

func say(role translate.Role, text string) translate.Message {
	return translate.Message{Role: role, Content: translate.TextPart(text)}
}

var examplePair = []Pair{{User: "ping", Assistant: "pong"}}

func TestPairsGoInAfterTheLeadingSystemTurns(t *testing.T) {
	r := requestWith(say(translate.RoleSystem, "be exact"), say(translate.RoleUser, "hi"))
	if n := injectPairs(r, examplePair); n != 1 {
		t.Fatalf("%d pairs added", n)
	}
	var got []string
	for _, m := range r.Messages {
		got = append(got, string(m.Role)+":"+m.Text())
	}
	want := []string{"system:be exact", "user:ping", "assistant:pong", "user:hi"}
	if len(got) != len(want) {
		t.Fatalf("%v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%v, want %v", got, want)
		}
	}
}

func TestPairsAreNotAddedTwiceOrToAToolOrAnEmptyList(t *testing.T) {
	r := requestWith(say(translate.RoleUser, "hi"))
	if injectPairs(r, examplePair) != 1 || injectPairs(r, examplePair) != 0 || len(r.Messages) != 3 {
		t.Fatalf("a second pass changed the conversation: %d messages", len(r.Messages))
	}
	tool := requestWith(say(translate.RoleSystem, "s"), toolMessage("result", false))
	if injectPairs(tool, examplePair) != 0 || len(tool.Messages) != 2 {
		t.Error("pairs went in front of a tool result")
	}
	plain := requestWith(say(translate.RoleUser, "hi"))
	if injectPairs(plain, nil) != 0 || len(plain.Messages) != 1 {
		t.Error("an empty list changed the conversation")
	}
}

func TestPairsGoIntoAConversationThatHasOnlySystemTurns(t *testing.T) {
	r := requestWith(say(translate.RoleSystem, "s"))
	if injectPairs(r, examplePair) != 1 || len(r.Messages) != 3 {
		t.Fatalf("%d messages", len(r.Messages))
	}
}
