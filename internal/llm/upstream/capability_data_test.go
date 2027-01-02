package upstream

import (
	"slices"
	"testing"
)

func TestUpstageSolarCapabilities(t *testing.T) {
	c := caps(t)
	for _, model := range []string{"solar-mini-4-5", "solar-pro-4"} {
		got := c.For("upstage", model)
		if !got.Tools || !got.Reasoning || got.ThinkingFormat != "openai" || !got.ThinkingCanOff ||
			got.ContextWindow != 524288 || got.MaxOutput != 131072 {
			t.Errorf("%s: %+v", model, got)
		}
		levels := c.Levels("upstage", model, nil)
		for _, want := range []string{"none", "low", "high", "xhigh", "max"} {
			if !slices.Contains(levels, want) {
				t.Errorf("%s levels %v lack %q", model, levels, want)
			}
		}
	}
}

func TestUpstageDropsTheClientMetadataItsEndpointRefuses(t *testing.T) {
	rules := caps(t).ParamRules("upstage", "solar-pro-4")
	if len(rules) != 1 || !slices.Contains(rules[0].Drop, "client_metadata") {
		t.Fatalf("param rules: %+v", rules)
	}
	if other := caps(t).ParamRules("openai", "gpt-5"); len(other) != 0 {
		for _, r := range other {
			if slices.Contains(r.Drop, "client_metadata") {
				t.Fatalf("another provider drops client_metadata: %+v", r)
			}
		}
	}
}

func TestModelRowsAddedByTheCatalogSync(t *testing.T) {
	c := caps(t)
	for _, tc := range []struct {
		name            string
		provider, model string
		check           func(Capability) bool
	}{
		{"kimi k3.2 flash", "kimi", "k3.2-flash", func(x Capability) bool {
			return x.Vision && x.VideoInput && x.Reasoning && x.ThinkingFormat == "kimi" && x.ContextWindow == 1048576
		}},
		{"qwen4 on qwencloud", "qwencloud", "qwen4-35b-a3b", qwen4},
		{"qwen4 on alitp-intl", "alitp-intl", "qwen4-35b-a3b", qwen4},
		{"qwen4 on alims-intl", "alims-intl", "qwen4-35b-a3b", qwen4},
		{"nano banana 3", "antigravity", "gemini-nano-banana-3", nano},
		{"nano banana by pattern", "openrouter", "google/gemini-3-nano-banana-preview", nano},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := c.For(tc.provider, tc.model); !tc.check(got) {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func qwen4(x Capability) bool {
	return x.Vision && x.VideoInput && x.Reasoning && x.ThinkingFormat == "qwen" && x.ContextWindow == 1000000 && x.MaxOutput == 262144
}

func nano(x Capability) bool {
	return x.Vision && x.ImageOutput && x.Search && x.ContextWindow == 1048576
}

func TestTheResponsesThinkingFormatServesItsLevels(t *testing.T) {
	levels := caps(t).Levels("chatgpt", "gpt-6.3-astra", nil)
	for _, want := range []string{"low", "medium", "high", "xhigh"} {
		if !slices.Contains(levels, want) {
			t.Errorf("levels %v lack %q", levels, want)
		}
	}
}

func TestUpstageSolarPrices(t *testing.T) {
	table, err := DefaultTable(shipped(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		model                          string
		input, output, cached, thought float64
	}{
		{"solar-mini-4-5", 0.1, 0.4, 0.01, 0.4},
		{"solar-pro-4", 0.3, 1.2, 0.06, 1.2},
	} {
		r, ok := table.Lookup("upstage", tc.model)
		if !ok || r.Input != tc.input || r.Output != tc.output || r.Cached != tc.cached || r.Reasoning != tc.thought {
			t.Errorf("%s: %+v %v", tc.model, r, ok)
		}
	}
}
