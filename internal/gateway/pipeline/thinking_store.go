package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/platform/cache"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/store/dialect"
)

const (
	// thinkingTurnTTL is how long a turn's signed blocks wait for the tool result
	// that comes back to continue it.
	thinkingTurnTTL = time.Hour
	// thinkingIssuedTTL is how long a signature the upstream issued is recognised
	// whatever its format.
	thinkingIssuedTTL = 12 * time.Hour
	// maxThinkingTurnBytes bounds the blocks of one turn.
	maxThinkingTurnBytes = 2 << 20
)

// thinkingStore keeps what an upstream signed, in memory only. A client whose
// format carries reasoning as text (OpenAI, Responses, Gemini) cannot send a
// signed block back, so the blocks wait here under the tool calls that follow
// them; and every signature the upstream issued is remembered, so a format the
// router does not know yet is never taken for a forgery. Entries are keyed by
// the API key, so one key cannot read or guess another's, and a turn comes back
// only for the provider, model and account it was issued to, because Anthropic
// answers 400 to a block replayed anywhere else.
type thinkingStore struct {
	cache    Loader
	keyID    string
	provider string
	model    string
	conn     string
	turns    *cache.Budget
	issued   *cache.Budget
}

// newThinkingStore returns nil without a cache or an API key. A nil budget keeps
// the entries bounded only by their time to live. The account is set once the
// answer is accepted, because only then is it known.
func newThinkingStore(c Loader, keyID, provider, model string, turns, issued *cache.Budget) *thinkingStore {
	if c == nil || keyID == "" {
		return nil
	}
	return &thinkingStore{cache: c, keyID: keyID, provider: provider, model: normalizeModel(model), turns: turns, issued: issued}
}

var (
	suffixLevel = regexp.MustCompile(`\s*(\([^()]*\)|\[[^\[\]]*\])\s*$`)
	suffixDate  = regexp.MustCompile(`-\d{8}$`)
)

// normalizeModel is the model one signature belongs to: Anthropic echoes the
// dated snapshot while a request may carry the alias, a "(level)" suffix or a
// "[1m]" context suffix, and all of them name the same model.
func normalizeModel(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndexByte(m, '/'); i >= 0 {
		m = m[i+1:]
	}
	return suffixDate.ReplaceAllString(suffixLevel.ReplaceAllString(m, ""), "")
}

func (s *thinkingStore) turnKey(toolUseID string) string {
	return dialect.HashKey(s.keyID, s.provider, "turn", toolUseID)
}

func (s *thinkingStore) issuedKey(signature string) string {
	sum := sha256.Sum256([]byte(signature))
	return dialect.HashKey(s.keyID, s.provider, s.model, "issued", hex.EncodeToString(sum[:]))
}

// storedTurn is what a turn entry holds. Binding names the model and account the
// blocks were issued for.
type storedTurn struct {
	Model    string                      `json:"m"`
	Conn     string                      `json:"c"`
	Segments []translate.ThinkingSegment `json:"s"`
}

// replayable reports a block that can be sent back: a signed thinking block (its
// text may be empty) or a redacted one with its payload.
func replayable(b translate.ThinkingBlock) bool {
	switch b.Type {
	case "thinking":
		return b.Signature != ""
	case "redacted_thinking":
		return b.Data != ""
	case "reasoning":
		return b.Text != "" || b.Signature != ""
	}
	return false
}

func blocksSize(blocks []translate.ThinkingBlock) int {
	n := 0
	for _, b := range blocks {
		n += len(b.Text) + len(b.Signature) + len(b.Data)
	}
	return n
}

// RememberSegments stores a turn, one entry per tool call id. A turn with a block
// that cannot be replayed is not stored at all, because a restored turn missing one
// of its blocks is refused as surely as one with none. Each entry holds the whole
// turn, so a restore needs only one of them to survive the budget.
func (s *thinkingStore) RememberSegments(segs []translate.ThinkingSegment) {
	if s == nil || len(segs) == 0 {
		return
	}
	size := 0
	for _, seg := range segs {
		if seg.ToolUseID == "" {
			return
		}
		for _, b := range seg.Blocks {
			if !replayable(b) {
				return
			}
		}
		size += blocksSize(seg.Blocks)
	}
	if size == 0 || size > maxThinkingTurnBytes {
		return
	}
	raw, err := codec.Marshal(storedTurn{Model: s.model, Conn: s.conn, Segments: segs})
	if err != nil || len(raw) > cache.MaxValueBytes {
		return
	}
	for _, seg := range segs {
		if !s.turns.Reserve(len(raw), thinkingTurnTTL) {
			return
		}
		s.cache.Set(cache.Thinking, s.turnKey(seg.ToolUseID), raw, thinkingTurnTTL)
	}
}

// Restore returns copies of the segments stored for the first known tool call
// id, when the turn was issued for this provider, model and account.
func (s *thinkingStore) Restore(toolUseIDs []string, conn string) ([]translate.ThinkingSegment, bool) {
	if s == nil {
		return nil, false
	}
	for _, id := range toolUseIDs {
		raw, ok := s.cache.Get(cache.Thinking, s.turnKey(id))
		if !ok {
			continue
		}
		var t storedTurn
		if codec.Unmarshal(raw, &t) != nil || t.Model != s.model || t.Conn == "" || t.Conn != conn {
			return nil, false
		}
		return t.Segments, true
	}
	return nil, false
}

// Forget drops the turns that hold any of these tool call ids, after the
// upstream refused what was restored from them.
func (s *thinkingStore) Forget(toolUseIDs []string) {
	if s == nil {
		return
	}
	for _, id := range toolUseIDs {
		raw, ok := s.cache.Get(cache.Thinking, s.turnKey(id))
		if !ok {
			continue
		}
		var t storedTurn
		if codec.Unmarshal(raw, &t) == nil {
			for _, seg := range t.Segments {
				s.cache.Delete(cache.Thinking, s.turnKey(seg.ToolUseID))
			}
		}
		s.cache.Delete(cache.Thinking, s.turnKey(id))
	}
}

// Issued remembers a signature the upstream issued.
func (s *thinkingStore) Issued(signature string) {
	if s == nil || signature == "" || !s.issued.Reserve(len(signature), thinkingIssuedTTL) {
		return
	}
	s.cache.Set(cache.Thinking, s.issuedKey(signature), []byte{1}, thinkingIssuedTTL)
}

// Known reports a signature this key was issued for the provider and model.
func (s *thinkingStore) Known(signature string) bool {
	if s == nil || signature == "" {
		return false
	}
	_, ok := s.cache.Get(cache.Thinking, s.issuedKey(signature))
	return ok
}
