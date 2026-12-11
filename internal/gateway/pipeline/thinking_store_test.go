package pipeline

import (
	"strings"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/platform/cache"
)

func thinkCache() Loader {
	return cache.New(nil, cache.WithoutShared())
}

func blocks(sig string) []translate.ThinkingBlock {
	return []translate.ThinkingBlock{{Type: "thinking", Text: "hmm", Signature: sig}}
}

func newThinking(c Loader, key, model, conn string) *thinkingStore {
	st := newThinkingStore(c, key, "claude", model, &cache.Budget{MaxEntries: 8, MaxBytes: 16 << 20}, &cache.Budget{MaxEntries: 8, MaxBytes: 1 << 20})
	if st != nil {
		st.conn = conn
	}
	return st
}

// Remember stores blocks in front of the first of the tool calls, for a test that
// has no answer to read them from.
func (s *thinkingStore) Remember(blocks []translate.ThinkingBlock, toolUseIDs []string) {
	if len(toolUseIDs) == 0 || len(blocks) == 0 {
		return
	}
	segs := make([]translate.ThinkingSegment, 0, len(toolUseIDs))
	for i, id := range toolUseIDs {
		seg := translate.ThinkingSegment{ToolUseID: id}
		if i == 0 {
			seg.Blocks = blocks
		}
		segs = append(segs, seg)
	}
	s.RememberSegments(segs)
}

func TestATurnComesBackBeforeItsToolCall(t *testing.T) {
	c := thinkCache()
	w := newThinking(c, "key-1", "claude-opus-5-5-20260101", "conn-1")
	w.Remember([]translate.ThinkingBlock{{Type: "thinking", Text: "a", Signature: "S1"}}, []string{"toolu_1"})
	// The alias, the dated snapshot and a context suffix are one model.
	r := newThinking(c, "key-1", "Claude-Opus-5-5[1m]", "conn-1")
	segs, ok := r.Restore([]string{"toolu_x", "toolu_1"}, "conn-1")
	if !ok || len(segs) != 1 || segs[0].ToolUseID != "toolu_1" || segs[0].Blocks[0].Signature != "S1" {
		t.Fatalf("%+v %v", segs, ok)
	}
	// What comes back is a copy: editing it never edits the store.
	segs[0].Blocks[0].Signature = "tampered"
	again, _ := r.Restore([]string{"toolu_1"}, "conn-1")
	if again[0].Blocks[0].Signature != "S1" {
		t.Fatal("the store handed out its own slice")
	}
}

func TestOneTurnWithTwoToolCallsKeepsEachSegmentBeforeItsOwnCall(t *testing.T) {
	c := thinkCache()
	w := newThinking(c, "key-1", "claude-opus-5", "conn-1")
	w.RememberSegments([]translate.ThinkingSegment{
		{ToolUseID: "toolu_a", Blocks: blocks("SA")},
		{ToolUseID: "toolu_b", Blocks: blocks("SB")},
	})
	segs, ok := newThinking(c, "key-1", "claude-opus-5", "conn-1").Restore([]string{"toolu_b"}, "conn-1")
	if !ok || len(segs) != 2 || segs[0].ToolUseID != "toolu_a" || segs[1].ToolUseID != "toolu_b" {
		t.Fatalf("%+v", segs)
	}
}

func TestATurnIsRestoredOnlyToTheAccountModelAndKeyItWasIssuedFor(t *testing.T) {
	c := thinkCache()
	newThinking(c, "key-1", "claude-opus-5", "conn-1").Remember(blocks("S1"), []string{"toolu_1"})
	for name, s := range map[string]*thinkingStore{
		"another key":        newThinking(c, "key-2", "claude-opus-5", "conn-1"),
		"another model":      newThinking(c, "key-1", "claude-sonnet-5", "conn-1"),
		"another provider":   newThinkingStore(c, "key-1", "other", "claude-opus-5", nil, nil),
		"another connection": newThinking(c, "key-1", "claude-opus-5", "conn-1"),
	} {
		conn := "conn-1"
		if name == "another connection" {
			conn = "conn-2"
		}
		if segs, ok := s.Restore([]string{"toolu_1"}, conn); ok {
			t.Errorf("%s was handed %+v", name, segs)
		}
	}
}

func TestOnlyReplayableTurnsAreStored(t *testing.T) {
	c := thinkCache()
	for name, blk := range map[string][]translate.ThinkingBlock{
		"no blocks":         nil,
		"an unsigned block": {{Type: "thinking", Text: "x"}},
		"an empty redacted": {{Type: "redacted_thinking"}},
		"one good one bad":  {{Type: "thinking", Signature: "S"}, {Type: "thinking", Text: "x"}},
		"too large":         {{Type: "thinking", Text: strings.Repeat("x", maxThinkingTurnBytes+1), Signature: "S"}},
	} {
		w := newThinking(c, "key-1", "claude-opus-5", "conn-1")
		w.Remember(blk, []string{"toolu_" + name})
		if segs, ok := w.Restore([]string{"toolu_" + name}, "conn-1"); ok {
			t.Errorf("%s: stored %+v", name, segs)
		}
	}
	w := newThinking(c, "key-1", "claude-opus-5", "conn-1")
	w.Remember(blocks("S"), nil)
	w.Remember(blocks("S"), []string{""})
}

func TestARedactedAndAnEmptyTextBlockAreReplayable(t *testing.T) {
	c := thinkCache()
	w := newThinking(c, "key-1", "claude-opus-5", "conn-1")
	w.Remember([]translate.ThinkingBlock{{Type: "redacted_thinking", Data: "D"}, {Type: "thinking", Signature: "S"}}, []string{"toolu_1"})
	segs, ok := w.Restore([]string{"toolu_1"}, "conn-1")
	if !ok || len(segs[0].Blocks) != 2 || segs[0].Blocks[0].Data != "D" {
		t.Fatalf("%+v %v", segs, ok)
	}
}

func TestTheBudgetBoundsWhatIsKept(t *testing.T) {
	c := thinkCache()
	w := newThinkingStore(c, "key-1", "claude", "claude-opus-5", &cache.Budget{MaxEntries: 2, MaxBytes: 1 << 20}, &cache.Budget{MaxEntries: 2, MaxBytes: 1 << 20})
	w.conn = "conn-1"
	for _, id := range []string{"toolu_1", "toolu_2", "toolu_3"} {
		w.Remember(blocks("S-"+id), []string{id})
	}
	kept := 0
	for _, id := range []string{"toolu_1", "toolu_2", "toolu_3"} {
		if _, ok := w.Restore([]string{id}, "conn-1"); ok {
			kept++
		}
	}
	if kept != 2 {
		t.Fatalf("kept %d turns under a budget of 2", kept)
	}
	for _, sig := range []string{"A", "B", "C"} {
		w.Issued(sig)
	}
	known := 0
	for _, sig := range []string{"A", "B", "C"} {
		if w.Known(sig) {
			known++
		}
	}
	if known != 2 {
		t.Fatalf("knew %d signatures under a budget of 2", known)
	}
}

func TestAnIssuedSignatureIsKnownOnlyForItsKeyProviderAndModel(t *testing.T) {
	c := thinkCache()
	w := newThinking(c, "key-1", "claude-opus-5-20260101", "conn-1")
	w.Issued("SIG-X")
	for name, s := range map[string]*thinkingStore{
		"the same":      newThinking(c, "key-1", "claude-opus-5", "conn-1"),
		"other account": newThinking(c, "key-1", "claude-opus-5", "conn-2"),
	} {
		if !s.Known("SIG-X") {
			t.Errorf("%s: a signature the upstream issued is not known", name)
		}
	}
	for name, s := range map[string]*thinkingStore{
		"another key":      newThinking(c, "key-2", "claude-opus-5", "conn-1"),
		"another model":    newThinking(c, "key-1", "claude-sonnet-5", "conn-1"),
		"another provider": newThinkingStore(c, "key-1", "other", "claude-opus-5", nil, nil),
	} {
		if s.Known("SIG-X") {
			t.Errorf("%s knew a signature issued elsewhere", name)
		}
	}
	if w.Known("") || w.Known("never issued") {
		t.Error("an unissued signature is known")
	}
}

func TestTheBareToolIDAndTheBareSignatureAreNeverTheCacheKey(t *testing.T) {
	c := thinkCache()
	w := newThinking(c, "key-1", "claude-opus-5", "conn-1")
	w.Remember(blocks("SIG-RAW"), []string{"toolu_1"})
	w.Issued("SIG-RAW")
	for _, key := range []string{"toolu_1", "SIG-RAW"} {
		if _, ok := c.Get(cache.Thinking, key); ok {
			t.Errorf("%q is stored under its bare value", key)
		}
	}
}

func TestNoCacheOrNoKeyMeansNoThinkingStore(t *testing.T) {
	if newThinkingStore(nil, "key-1", "claude", "m", nil, nil) != nil || newThinkingStore(thinkCache(), "", "claude", "m", nil, nil) != nil {
		t.Error("a store without a cache or a key")
	}
	var none *thinkingStore
	none.Remember(blocks("S"), []string{"t"})
	none.Issued("S")
	if _, ok := none.Restore([]string{"t"}, "c"); ok || none.Known("S") {
		t.Error("a nil store answered")
	}
}

func TestTheThinkingTTLsAreTheReferencesOwn(t *testing.T) {
	if thinkingTurnTTL != time.Hour || thinkingIssuedTTL != 12*time.Hour {
		t.Fatalf("%v %v", thinkingTurnTTL, thinkingIssuedTTL)
	}
}

func TestATurnStoredWithNoAccountIsNeverRestored(t *testing.T) {
	c := thinkCache()
	newThinking(c, "key-1", "claude-opus-5", "").Remember(blocks("S1"), []string{"toolu_1"})
	if segs, ok := newThinking(c, "key-1", "claude-opus-5", "").Restore([]string{"toolu_1"}, ""); ok {
		t.Fatalf("a turn that names no account came back: %+v", segs)
	}
}

func TestATurnJustUnderTheCapIsStored(t *testing.T) {
	c := thinkCache()
	w := newThinking(c, "key-1", "claude-opus-5", "conn-1")
	w.Remember([]translate.ThinkingBlock{{Type: "thinking", Text: strings.Repeat("x", maxThinkingTurnBytes-1), Signature: "S"}}, []string{"toolu_edge"})
	if _, ok := w.Restore([]string{"toolu_edge"}, "conn-1"); !ok {
		t.Error("a turn under the cap was refused")
	}
}
