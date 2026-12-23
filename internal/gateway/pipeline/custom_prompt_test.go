package pipeline

import (
	"slices"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/gateway/saver"
	"github.com/dimaskiddo/rllmx/internal/store/document"
)

func TestTheActivePresetReplacesTheLegacyPrompt(t *testing.T) {
	const preset = `{"active":"b","presets":[` +
		`{"name":"a","system":"from a","pairs":[]},` +
		`{"name":"b","system":"from b","pairs":[{"user":"u","assistant":"v"}]}]}`
	for name, tc := range map[string]struct {
		row   string
		text  string
		pairs []saver.Pair
	}{
		"no config":      {`{"customPromptEnabled":true,"customPrompt":"legacy"}`, "legacy", nil},
		"active preset":  {`{"customPromptEnabled":true,"customPrompt":"legacy","customPromptConfig":` + preset + `}`, "from b", []saver.Pair{{User: "u", Assistant: "v"}}},
		"unknown active": {`{"customPrompt":"legacy","customPromptConfig":{"active":"zz","presets":[{"name":"a","system":"from a"}]}}`, "legacy", nil},
		"unreadable":     {`{"customPrompt":"legacy","customPromptConfig":"nope"}`, "legacy", nil},
		"nothing at all": {`{}`, "", nil},
	} {
		got := customPromptOf(document.From(tc.row))
		if got.Text != tc.text || !slices.Equal(got.Pairs, tc.pairs) {
			t.Errorf("%s: %q %v, want %q %v", name, got.Text, got.Pairs, tc.text, tc.pairs)
		}
	}
	if !customPromptOf(document.From(`{"customPromptEnabled":true}`)).Enabled {
		t.Error("the switch was not read")
	}
}
