package stream

import (
	"strings"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

// thinkingTap follows the thinking blocks of a Claude stream the pump forwards
// as it came, and hands each signed one over when it closes. It reads events
// and never edits one.
type thinkingTap struct {
	open map[int64]*openBlock
}

// openBlock is a block being read. The text and the signature arrive in many small
// pieces, so they are joined once, when the block closes.
type openBlock struct {
	kind string
	data string
	text strings.Builder
	sig  strings.Builder
}

func (t *thinkingTap) see(data []byte, emit func(translate.ThinkingBlock), call func(string)) {
	ev := gjson.ParseBytes(data)
	switch ev.Get("type").String() {
	case "content_block_start":
		block := ev.Get("content_block")
		kind := block.Get("type").String()
		if kind == "tool_use" && call != nil {
			call(block.Get("id").String())
			return
		}
		if emit == nil || (kind != "thinking" && kind != "redacted_thinking") {
			return
		}
		if t.open == nil {
			t.open = map[int64]*openBlock{}
		}
		blk := &openBlock{kind: kind, data: block.Get("data").String()}
		blk.text.WriteString(block.Get("thinking").String())
		t.open[ev.Get("index").Int()] = blk
	case "content_block_delta":
		blk := t.open[ev.Get("index").Int()]
		if blk == nil {
			return
		}
		delta := ev.Get("delta")
		switch delta.Get("type").String() {
		case "thinking_delta":
			blk.text.WriteString(delta.Get("thinking").String())
		case "signature_delta":
			blk.sig.WriteString(delta.Get("signature").String())
		}
	case "content_block_stop":
		idx := ev.Get("index").Int()
		blk := t.open[idx]
		if blk == nil {
			return
		}
		delete(t.open, idx)
		if blk.sig.Len() > 0 || blk.data != "" {
			emit(translate.ThinkingBlock{Type: blk.kind, Text: blk.text.String(), Signature: blk.sig.String(), Data: blk.data})
		}
	}
}
