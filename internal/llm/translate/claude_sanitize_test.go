package translate

import (
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

func TestSanitizeClaude(t *testing.T) {
	canOff := upstream.Capability{ThinkingCanOff: true}
	locked := upstream.Capability{ThinkingCanOff: false}
	relaxed := upstream.Capability{ThinkingCanOff: true, RelaxToolChoice: true}
	cases := []struct {
		name string
		body string
		caps upstream.Capability
		want map[string]string // path -> raw, "" meaning absent
	}{
		{"forced choice with thinking drops thinking and effort", `{"tool_choice":{"type":"any"},"thinking":{"type":"enabled","budget_tokens":1},"output_config":{"effort":"high"}}`, canOff,
			map[string]string{"thinking": "", "output_config": "", "tool_choice.type": `"any"`}},
		{"effort drops but the rest of output_config stays", `{"tool_choice":{"type":"tool","name":"a"},"thinking":{"type":"adaptive"},"output_config":{"effort":"high","format":{"type":"json_schema"}}}`, canOff,
			map[string]string{"thinking": "", "output_config.effort": "", "output_config.format.type": `"json_schema"`}},
		{"a model that cannot turn thinking off falls to auto and keeps the parallel switch", `{"tool_choice":{"type":"any","disable_parallel_tool_use":true},"thinking":{"type":"adaptive"}}`, locked,
			map[string]string{"tool_choice.type": `"auto"`, "tool_choice.disable_parallel_tool_use": "true", "thinking.type": `"adaptive"`}},
		{"a model that refuses a forced choice is relaxed even with thinking off", `{"tool_choice":{"type":"tool","name":"a"}}`, relaxed,
			map[string]string{"tool_choice.type": `"auto"`, "tool_choice.name": ""}},
		{"a string any counts as forced", `{"tool_choice":"any","thinking":{"type":"enabled"}}`, locked,
			map[string]string{"tool_choice.type": `"auto"`}},
		{"a forced choice with no thinking is left alone", `{"tool_choice":{"type":"tool","name":"a"}}`, canOff,
			map[string]string{"tool_choice.type": `"tool"`, "tool_choice.name": `"a"`}},
		{"auto is not forced", `{"tool_choice":{"type":"auto"},"thinking":{"type":"enabled"}}`, canOff,
			map[string]string{"thinking.type": `"enabled"`}},
		{"top_k always goes", `{"top_k":5,"messages":[]}`, canOff, map[string]string{"top_k": "", "messages": "[]"}},
		{"low top_p goes while thinking is on", `{"top_p":0.9,"thinking":{"type":"enabled"}}`, canOff, map[string]string{"top_p": ""}},
		{"a high top_p stays while thinking is on", `{"top_p":0.97,"thinking":{"type":"enabled"}}`, canOff, map[string]string{"top_p": "0.97"}},
		{"top_p stays with thinking off", `{"top_p":0.5}`, canOff, map[string]string{"top_p": "0.5"}},
		{"top_p beside temperature goes", `{"top_p":0.99,"temperature":0.2}`, canOff, map[string]string{"top_p": "", "temperature": "0.2"}},
		{"a non number top_p goes while thinking is on", `{"top_p":"x","thinking":{"type":"adaptive"}}`, canOff, map[string]string{"top_p": ""}},
	}
	for _, tc := range cases {
		out := SanitizeClaude([]byte(tc.body), tc.caps)
		for path, want := range tc.want {
			got := gjson.GetBytes(out, path)
			if want == "" && got.Exists() || want != "" && got.Raw != want {
				t.Errorf("%s: %s = %q, want %q (%s)", tc.name, path, got.Raw, want, out)
			}
		}
	}
	for _, in := range []string{``, `[]`, `nope`} {
		if got := string(SanitizeClaude([]byte(in), canOff)); got != in {
			t.Errorf("%q came back as %q", in, got)
		}
	}
}

func FuzzSanitizeClaude(f *testing.F) {
	for _, s := range []string{`{}`, `{"top_k":1,"top_p":0.1,"tool_choice":"any","thinking":{"type":"enabled"}}`, `[]`, ``} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		out := SanitizeClaude([]byte(s), upstream.Capability{})
		if gjson.Valid(s) && IsObject([]byte(s)) && !gjson.ValidBytes(out) {
			t.Fatalf("invalid JSON out for %q: %s", s, out)
		}
		if gjson.GetBytes(out, "top_k").Exists() {
			t.Fatalf("top_k survived %q", s)
		}
	})
}
