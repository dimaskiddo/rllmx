package google

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"sync"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	// refusalBase is the first block on an exact request Antigravity refused with
	// no reset hint; it doubles on each repeat inside refusalWindow.
	refusalBase = 2 * time.Minute
	// refusalMax is the longest a block lasts, a hint from the provider included.
	refusalMax = 30 * time.Minute
	// refusalWindow is how long after a block ended a repeat still counts as the
	// same run and doubles the next one.
	refusalWindow = time.Hour
	// refusalEntries bounds the memory.
	refusalEntries = 500

	// refusalMarker is in the body of a local replay, so the executor can tell its
	// own answer from the provider's.
	refusalMarker = "the router is not resending it to Antigravity"
)

type refusal struct {
	until   time.Time
	strikes int
	seq     uint64
}

// Refusals remembers the exact requests Antigravity refused with a detail-free
// 429, so that sending the same body again is answered here instead of reaching
// the provider, which flags an account that hammers it. It is bounded and holds
// only a hash of the request, never its text.
type Refusals struct {
	mu   sync.Mutex
	seen map[string]refusal
	seq  uint64
}

// NewRefusals returns an empty memory.
func NewRefusals() *Refusals { return &Refusals{seen: map[string]refusal{}} }

// Fingerprint names "the same request to the same account": the connection, the
// model and the content that decides the answer. Per-call ids (the request id,
// the session, the project) are left out, so a client retry of one body maps to
// one key.
func Fingerprint(account string, body []byte) string {
	h := sha256.New()
	write := func(s string) {
		h.Write([]byte(strconv.Itoa(len(s))))
		h.Write([]byte{':'})
		h.Write([]byte(s))
	}
	write(account)
	write(gjson.GetBytes(body, "model").Raw)
	for _, path := range []string{"systemInstruction", "contents", "tools", "toolConfig", "generationConfig"} {
		write(gjson.GetBytes(body, "request."+path).Raw)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Remember records a refusal of key. hint is the delay the provider stated, or
// zero; without one the block starts at two minutes and doubles on a repeat
// within the hour, up to thirty minutes.
func (r *Refusals) Remember(key string, hint time.Duration, now time.Time) {
	if r == nil || key == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	strikes := 1
	if prev, ok := r.seen[key]; ok && prev.until.Add(refusalWindow).After(now) {
		strikes = prev.strikes + 1
	}
	block := min(refusalBase<<min(strikes-1, 8), refusalMax)
	if hint > 0 {
		block = min(hint, refusalMax)
	}
	r.seq++
	r.seen[key] = refusal{until: now.Add(block), strikes: strikes, seq: r.seq}
	r.prune(now)
}

// Active reports the block on key, or false when the request may go upstream.
func (r *Refusals) Active(key string, now time.Time) (left time.Duration, strikes int, ok bool) {
	if r == nil || key == "" {
		return 0, 0, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	e, found := r.seen[key]
	if !found || !e.until.After(now) {
		return 0, 0, false
	}
	return e.until.Sub(now), e.strikes, true
}

// prune drops entries whose run is over and, past the bound, the oldest.
func (r *Refusals) prune(now time.Time) {
	for k, e := range r.seen {
		if e.until.Add(refusalWindow).Before(now) {
			delete(r.seen, k)
		}
	}
	for len(r.seen) > refusalEntries {
		var oldest string
		var low uint64
		for k, e := range r.seen {
			if oldest == "" || e.seq < low {
				oldest, low = k, e.seq
			}
		}
		delete(r.seen, oldest)
	}
}

// replayBody is the answer to a blocked re-send. It is a request-scoped 400, as
// a refused prompt is: the provider has already refused this exact request, and
// waiting or locking the account cannot change that.
func replayBody(left time.Duration, strikes int) ([]byte, string) {
	secs := max(1, int((left+time.Second-1)/time.Second))
	msg := "Antigravity refused this exact request and " + refusalMarker +
		" for another " + strconv.Itoa(secs) + "s (repeat " + strconv.Itoa(strikes) + "), so that it does not hammer the provider. " +
		"This is not your quota: the provider refuses the request content itself. Change the request or use another provider."
	body, _ := sjson.SetBytes([]byte(`{"error":{"code":400,"status":"INVALID_ARGUMENT"}}`), "error.message", msg)
	return body, strconv.Itoa(secs)
}
