package claude

import (
	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

// turnThinking collects the replayable blocks of one turn, grouped by the call
// each preceded.
type turnThinking struct {
	segs     []translate.ThinkingSegment
	held     []translate.ThinkingBlock
	blocks   int
	redacted bool
}

// add takes a thinking or redacted_thinking block. One with no proof is left
// out, because no upstream accepts it back.
func (t *turnThinking) add(b gjson.Result) {
	kind, sig, data := b.Get("type").String(), b.Get("signature").String(), b.Get("data").String()
	switch {
	case kind == "thinking" && sig != "":
		t.held = append(t.held, translate.ThinkingBlock{Type: kind, Text: b.Get("thinking").String(), Signature: sig})
	case kind == "redacted_thinking" && data != "":
		t.held = append(t.held, translate.ThinkingBlock{Type: kind, Data: data})
		t.redacted = true
	default:
		return
	}
	t.blocks++
}

// call closes the blocks that preceded a tool call.
func (t *turnThinking) call(id string) {
	if len(t.held) == 0 {
		return
	}
	t.segs = append(t.segs, translate.ThinkingSegment{ToolUseID: id, Blocks: t.held})
	t.held = nil
}

// segments is nil when the hub's one reasoning text and signature say it all.
func (t *turnThinking) segments() []translate.ThinkingSegment {
	t.call("")
	if t.blocks < 2 && !t.redacted {
		return nil
	}
	return t.segs
}

func claudeThinking(blocks []translate.ThinkingBlock) []claudeBlock {
	out := make([]claudeBlock, 0, len(blocks))
	for _, b := range blocks {
		text := b.Text
		out = append(out, claudeBlock{Type: b.Type, Thinking: thinkingText(b, &text), Signature: b.Signature, Data: b.Data})
	}
	return out
}

// layThinking places the blocks a turn arrived with: head opens the turn, and
// byCall sits before the call it names, except first, which is in head.
// ponytail: blocks between two text parts move ahead of the text; keep a part
// index if a wire ever interleaves them without a call.
func layThinking(m translate.Message) (byCall map[string][]claudeBlock, first string, head []claudeBlock) {
	byCall = map[string][]claudeBlock{}
	var loose []claudeBlock
	for _, seg := range m.Thinking {
		if seg.ToolUseID != "" && hasCall(m, seg.ToolUseID) {
			byCall[seg.ToolUseID] = claudeThinking(seg.Blocks)
			continue
		}
		loose = append(loose, claudeThinking(seg.Blocks)...)
	}
	if len(m.ToolCalls) > 0 && len(byCall[m.ToolCalls[0].ID]) > 0 {
		first = m.ToolCalls[0].ID
		head = append(head, byCall[first]...)
	}
	return byCall, first, append(head, loose...)
}
