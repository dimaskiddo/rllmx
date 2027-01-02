package translate_test

import (
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/routing"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

func convert(t *testing.T, from, to, body string) []byte {
	t.Helper()
	out, _, err := translate.Convert(from, to, []byte(body), translate.NewCtx(from, to))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAChatEffortReachesAResponsesUpstreamAsAReasoningObject(t *testing.T) {
	for _, effort := range []string{"low", "medium", "high", "xhigh"} {
		t.Run(effort, func(t *testing.T) {
			out := convert(t, translate.FormatOpenAI, translate.FormatResponses,
				`{"model":"gpt-6.3-astra","messages":[{"role":"user","content":"hello"}],"reasoning_effort":"`+effort+`"}`)
			if got := gjson.GetBytes(out, "reasoning.effort").String(); got != effort {
				t.Errorf("effort %q in %s", got, out)
			}
			if got := gjson.GetBytes(out, "reasoning.summary").String(); got != "auto" {
				t.Errorf("summary %q in %s", got, out)
			}
			if gjson.GetBytes(out, "reasoning_effort").Exists() {
				t.Errorf("the chat field went to a Responses upstream: %s", out)
			}
		})
	}
}

func TestAChatCallWithNoEffortAsksForNoReasoningEffort(t *testing.T) {
	out := convert(t, translate.FormatOpenAI, translate.FormatResponses,
		`{"model":"gpt-6.3-astra","messages":[{"role":"user","content":"hello"}]}`)
	if gjson.GetBytes(out, "reasoning.effort").Exists() {
		t.Fatalf("an effort was invented: %s", out)
	}
}

func TestAMaxEffortClampsToTheHighestLevelAResponsesModelServes(t *testing.T) {
	served := []string{"low", "medium", "high", "xhigh"}
	got := translate.ResolveThinking(routing.Thinking{}, translate.Thinking{},
		translate.Thinking{Mode: "level", Level: "max"}, translate.ModelThinking{},
		upstream.Capability{Reasoning: true}, served)
	if got.Level != "xhigh" {
		t.Fatalf("max mapped to %q", got.Level)
	}
}

func TestAResponsesClientKeepsItsSummaryAndInventsNoEffort(t *testing.T) {
	out := convert(t, translate.FormatResponses, translate.FormatResponses,
		`{"model":"m","input":[{"type":"message","role":"user","content":"hello"}],"reasoning":{"summary":"concise"}}`)
	if gjson.GetBytes(out, "reasoning.summary").String() != "concise" || gjson.GetBytes(out, "reasoning.effort").Exists() {
		t.Fatalf("reasoning changed: %s", out)
	}
}

func TestAChatToChatCallKeepsItsEffortUntouched(t *testing.T) {
	out := convert(t, translate.FormatOpenAI, translate.FormatOpenAI,
		`{"model":"m","messages":[{"role":"user","content":"hello"}],"reasoning_effort":"high"}`)
	if gjson.GetBytes(out, "reasoning_effort").String() != "high" || gjson.GetBytes(out, "reasoning").Exists() {
		t.Fatalf("a chat upstream got a Responses shape: %s", out)
	}
}

func TestAResponsesClientKeepsItsSummaryBesideItsEffort(t *testing.T) {
	out := convert(t, translate.FormatResponses, translate.FormatResponses,
		`{"model":"m","input":[{"type":"message","role":"user","content":"hello"}],"reasoning":{"effort":"high","summary":"concise"}}`)
	if gjson.GetBytes(out, "reasoning.effort").String() != "high" || gjson.GetBytes(out, "reasoning.summary").String() != "concise" {
		t.Fatalf("reasoning changed: %s", out)
	}
}
