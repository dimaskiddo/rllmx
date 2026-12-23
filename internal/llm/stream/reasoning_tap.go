package stream

import (
	"strings"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

// reasoningTap follows the reasoning of a Chat Completions stream the pump forwards
// as it came. The reasoning heard before the first tool call of a turn is handed
// over as one block when that call opens; the stream itself is never changed.
type reasoningTap struct {
	text strings.Builder
	seen map[int64]bool
}

func (t *reasoningTap) see(data []byte, emit func(translate.ThinkingBlock), call func(string)) {
	d := gjson.GetBytes(data, "choices.0.delta")
	if !d.IsObject() {
		return
	}
	for _, k := range [...]string{"reasoning_content", "reasoning"} {
		if v := d.Get(k); v.Type == gjson.String && v.String() != "" {
			t.text.WriteString(v.String())
			break
		}
	}
	for _, tc := range d.Get("tool_calls").Array() {
		id, idx := tc.Get("id").String(), tc.Get("index").Int()
		if id == "" || t.seen[idx] {
			continue
		}
		if t.seen == nil {
			t.seen = map[int64]bool{}
		}
		t.seen[idx] = true
		if emit != nil && t.text.Len() > 0 {
			emit(translate.ThinkingBlock{Type: "reasoning", Text: t.text.String()})
			t.text.Reset()
		}
		if call != nil {
			call(id)
		}
	}
}
