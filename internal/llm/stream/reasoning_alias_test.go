package stream

import (
	"context"
	"strings"
	"testing"
)

// chatStream joins delta objects into an OpenAI event stream.
func chatStream(deltas ...string) string {
	var b strings.Builder
	for _, d := range deltas {
		b.WriteString(`data: {"id":"chatcmpl-abc12345","choices":[{"delta":`)
		b.WriteString(d)
		b.WriteString("}]}\n\n")
	}
	b.WriteString("data: [DONE]\n\n")
	return b.String()
}

func passThrough(t *testing.T, body string, lift bool) string {
	t.Helper()
	c := &fakeClient{}
	j := job(sseBody(body), "openai", "openai", c)
	j.ReasoningAliasFields = lift
	if res := Run(context.Background(), j); res.Err != nil {
		t.Fatal(res.Err)
	}
	return c.text()
}

func TestPassThroughLiftsReasoningDetailsForAClientThatReadsOnlyReasoningContent(t *testing.T) {
	got := passThrough(t, chatStream(`{"reasoning_details":[{"text":"think"},{"content":"ing"}]}`), true)
	if !strings.Contains(got, `"reasoning_content":"thinking"`) {
		t.Fatalf("not lifted:\n%s", got)
	}
}

func TestPassThroughReplacesAnEmptyReasoningContentWithTheAlias(t *testing.T) {
	got := passThrough(t, chatStream(`{"reasoning_content":"","reasoning":"alias"}`), true)
	if !strings.Contains(got, `"reasoning_content":"alias"`) {
		t.Fatalf("not lifted:\n%s", got)
	}
}

func TestPassThroughNeverOverwritesAReasoningContentTheUpstreamSent(t *testing.T) {
	got := passThrough(t, chatStream(`{"reasoning_content":"kept","reasoning":"ignored","reasoning_details":[{"text":"also ignored"}]}`), true)
	if !strings.Contains(got, `"reasoning_content":"kept"`) || strings.Contains(got, `"reasoning_content":"ignored"`) || strings.Contains(got, `"reasoning_content":"also ignored"`) {
		t.Fatalf("the upstream's own field was replaced:\n%s", got)
	}
}

func TestPassThroughLeavesAnAnswerDeltaAloneWhenThereIsNoReasoning(t *testing.T) {
	got := passThrough(t, chatStream(`{"content":"hello"}`), true)
	if strings.Contains(got, "reasoning_content") || !strings.Contains(got, `"content":"hello"`) {
		t.Fatalf("a plain delta was changed:\n%s", got)
	}
}

func TestPassThroughLiftsNothingForAProviderWithoutTheQuirk(t *testing.T) {
	got := passThrough(t, chatStream(`{"reasoning":"think"}`, `{"reasoning_details":[{"text":"x"}]}`), false)
	if strings.Contains(got, "reasoning_content") {
		t.Fatalf("lifted without the quirk:\n%s", got)
	}
}
