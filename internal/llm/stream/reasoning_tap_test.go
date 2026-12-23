package stream

import (
	"context"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

func TestAPassedThroughChatStreamHandsTheReasoningBeforeEachCallToTheObserver(t *testing.T) {
	ev := func(data string) string { return "data: " + data + "\n\n" }
	body := ev(`{"id":"chatcmpl-abc12345","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"think "}}]}`) +
		ev(`{"id":"chatcmpl-abc12345","choices":[{"index":0,"delta":{"reasoning":"hard"}}]}`) +
		ev(`{"id":"chatcmpl-abc12345","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"x","arguments":""}}]}}]}`) +
		ev(`{"id":"chatcmpl-abc12345","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{}"}}]}}]}`) +
		ev(`{"id":"chatcmpl-abc12345","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_2","type":"function","function":{"name":"y","arguments":"{}"}}]}}]}`) +
		ev(`{"id":"chatcmpl-abc12345","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`) +
		"data: [DONE]\n\n"
	var got []translate.ThinkingBlock
	var order []string
	c := &fakeClient{}
	j := job(sseBody(body), "openai", "openai", c)
	j.OnThinking = func(b translate.ThinkingBlock) { got = append(got, b); order = append(order, "think") }
	j.OnToolUse = func(id string) { order = append(order, "call:"+id) }
	if res := Run(context.Background(), j); res.Err != nil {
		t.Fatal(res.Err)
	}
	if len(got) != 1 || got[0].Type != "reasoning" || got[0].Text != "think hard" {
		t.Fatalf("%+v", got)
	}
	if want := []string{"think", "call:call_1", "call:call_2"}; len(order) != 3 || order[0] != want[0] || order[1] != want[1] || order[2] != want[2] {
		t.Fatalf("order %v", order)
	}
	plain := &fakeClient{}
	if res := Run(context.Background(), job(sseBody(body), "openai", "openai", plain)); res.Err != nil {
		t.Fatal(res.Err)
	}
	if c.text() != plain.text() {
		t.Error("the observer changed the client's stream")
	}
}
