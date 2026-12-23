package handler

import (
	"strings"
	"testing"
)

func TestPromptConfigRuleBoundsEveryField(t *testing.T) {
	pair := `{"user":"u","assistant":"a"}`
	preset := func(name, system, pairs string) string {
		return `{"name":"` + name + `","system":"` + system + `","pairs":[` + pairs + `]}`
	}
	cfg := func(active string, presets ...string) string {
		return `{"active":"` + active + `","presets":[` + strings.Join(presets, ",") + `]}`
	}
	many := func(n int, s string) string { return strings.TrimSuffix(strings.Repeat(s+",", n), ",") }
	cases := []struct {
		name, in, why string
	}{
		{"ok", cfg("a", preset("a", "sys", pair)), ""},
		{"empty", cfg(""), ""},
		{"active missing", cfg("b", preset("a", "s", "")), "active preset"},
		{"repeated name", cfg("a", preset("a", "s", ""), preset("A", "s", "")), "repeated"},
		{"padded name", cfg("a", preset(" a", "s", "")), "invalid preset name"},
		{"incomplete pair", cfg("a", preset("a", "s", `{"user":"u","assistant":" "}`)), "incomplete"},
		{"too many pairs", cfg("a", preset("a", "s", many(maxPromptPairs+1, pair))), "too many example pairs"},
		{"too long text", cfg("a", preset("a", strings.Repeat("x", maxPromptText+1), "")), "too long"},
		{"control character", cfg("a", preset("a", `a\u0001b`, "")), "control"},
		{"not an object", `[1]`, "object"},
	}
	for _, c := range cases {
		_, why := promptConfigRule([]byte(c.in))
		if (c.why == "") != (why == "") || !strings.Contains(why, c.why) {
			t.Errorf("%s: got %q, want %q", c.name, why, c.why)
		}
	}
	var presets []string
	for i := 0; i <= maxPromptPresets; i++ {
		presets = append(presets, preset("p"+strings.Repeat("x", i), "s", ""))
	}
	if _, why := promptConfigRule([]byte(cfg("p", presets...))); !strings.Contains(why, "too many presets") {
		t.Errorf("too many presets: %q", why)
	}
	if _, why := promptConfigRule([]byte(`{"active":"` + strings.Repeat("a", maxPromptConfig) + `"}`)); !strings.Contains(why, "too large") {
		t.Errorf("oversized: %q", why)
	}
}
