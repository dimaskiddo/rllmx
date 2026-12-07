package translate

import (
	"testing"

	"github.com/tidwall/gjson"
)

func TestTheOneHourCacheWriteIsReadFromEveryClaudeShape(t *testing.T) {
	for name, body := range map[string]string{
		"nested":  `{"input_tokens":5,"cache_creation_input_tokens":100,"cache_creation":{"ephemeral_1h_input_tokens":40,"ephemeral_5m_input_tokens":60},"output_tokens":2}`,
		"flat":    `{"input_tokens":5,"cache_creation_input_tokens":100,"cache_creation_1h_input_tokens":40,"output_tokens":2}`,
		"neither": `{"input_tokens":5,"cache_creation_input_tokens":100,"output_tokens":2}`,
	} {
		u := ReadClaudeUsage(gjson.Parse(body))
		want := int64(40)
		if name == "neither" {
			want = 0
		}
		if u.CacheWrite != 100 || u.CacheWrite1h != want || u.Prompt != 105 {
			t.Errorf("%s: %+v", name, u)
		}
	}
}

func TestTheOneHourShareNeverExceedsTheWritesAndSurvivesTheMerge(t *testing.T) {
	u := ReadClaudeUsage(gjson.Parse(`{"input_tokens":1,"cache_creation_input_tokens":10,"cache_creation":{"ephemeral_1h_input_tokens":99}}`))
	if u.CacheWrite1h != 10 {
		t.Fatalf("the hour share was not cut back to the writes: %+v", u)
	}
	start := ReadClaudeUsage(gjson.Parse(`{"input_tokens":1,"cache_creation_input_tokens":50,"cache_creation":{"ephemeral_1h_input_tokens":30}}`))
	delta := ReadClaudeUsage(gjson.Parse(`{"output_tokens":9}`))
	if m := MergeUsage(start, delta); m.CacheWrite1h != 30 || m.Completion != 9 {
		t.Fatalf("a delta without cache counts lost the start's: %+v", m)
	}
	if n := NormalizeUsage(Usage{Prompt: 10, CacheWrite: 4, CacheWrite1h: -3}); n.CacheWrite1h != 0 {
		t.Fatalf("a negative count survived: %+v", n)
	}
}
