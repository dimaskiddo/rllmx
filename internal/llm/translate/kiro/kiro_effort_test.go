package kiro

import (
	"encoding/json"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

func TestKiroEffortShapesTheThinkingFieldPerModelFamily(t *testing.T) {
	withEffort := map[string]json.RawMessage{"output_config": json.RawMessage(`{"effort":"high"}`)}
	for name, tc := range map[string]struct {
		model  string
		think  translate.Thinking
		extra  map[string]json.RawMessage
		budget func(string) int
		path   string
		want   string
	}{
		"gpt keeps a named level":      {"gpt-5.6-sol", translate.Thinking{Mode: "level", Level: "high"}, nil, nil, "reasoning.effort", "high"},
		"gpt max becomes xhigh":        {"gpt-5.6-sol", translate.Thinking{Mode: "level", Level: "max"}, nil, nil, "reasoning.effort", "xhigh"},
		"gpt unknown level is nil":     {"gpt-5.6-sol", translate.Thinking{Mode: "level", Level: "minimal"}, nil, nil, "", ""},
		"claude uses the level budget": {"claude-opus-4.8", translate.Thinking{Mode: "level", Level: "high"}, nil, func(string) int { return 8000 }, "thinking.budget_tokens", "8000"},
		"claude without a budget":      {"claude-opus-4.8", translate.Thinking{Mode: "level", Level: "high"}, nil, nil, "thinking.budget_tokens", "16000"},
		"claude budget is capped":      {"claude-opus-4.8", translate.Thinking{Mode: "level", Level: "high"}, nil, func(string) int { return 99999 }, "thinking.budget_tokens", "32000"},
		"native effort stays adaptive": {"claude-opus-4.8", translate.Thinking{Mode: "level", Level: "high"}, withEffort, nil, "thinking.type", "adaptive"},
		"legacy model drops xhigh":     {"claude-sonnet-4.5", translate.Thinking{Mode: "level", Level: "xhigh"}, withEffort, nil, "output_config.effort", "high"},
		"newer model keeps xhigh":      {"claude-opus-4.8", translate.Thinking{Mode: "level", Level: "xhigh"}, withEffort, nil, "output_config.effort", "xhigh"},
		"a budget request is left":     {"claude-opus-4.8", translate.Thinking{Mode: "budget", Level: "high", Budget: 4000}, nil, nil, "", ""},
		"thinking off is left":         {"claude-opus-4.8", translate.Thinking{Mode: "none", Level: "high"}, nil, nil, "", ""},
		"no level is left":             {"claude-opus-4.8", translate.Thinking{Mode: "auto"}, nil, nil, "", ""},
		"another family is left":       {"deepseek-3.2", translate.Thinking{Mode: "level", Level: "high"}, nil, nil, "", ""},
	} {
		r := &translate.Request{Thinking: tc.think, Extra: tc.extra}
		c := translate.NewCtx("openai", "kiro")
		c.BudgetOf = tc.budget
		got := kiroEffort(r, c, tc.model)
		if tc.path == "" {
			if got != nil {
				t.Errorf("%s: %v, want nil", name, got)
			}
			continue
		}
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if v := gjson.GetBytes(raw, tc.path).String(); v != tc.want {
			t.Errorf("%s: %s = %q, want %q (%s)", name, tc.path, v, tc.want, raw)
		}
	}
}
