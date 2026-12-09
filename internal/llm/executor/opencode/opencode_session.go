package opencode

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"sync"
	"time"
)

// The opencode session id's shape: "ses_", twelve hex of a descending time
// field, then fourteen base-62 characters. The upstream decodes the field and
// refuses a session whose time is not close to now or whose counter is not
// small, so the id must keep the real shape.
const (
	opencodeBase62     = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	opencodeTimeBits   = 1 << 36
	opencodeTimeHex    = 12
	opencodeRandomPart = 14
)

// NewSessionID is the session id a call outside the chat lanes carries, minted
// from the clock for the same reason the lanes mint theirs.
func NewSessionID(now time.Time) string { return mintSession(now) }

// mintSession builds an id the way the reference does: the time the call was
// made, the counter pinned to one, and fourteen random base-62 characters.
func mintSession(now time.Time) string {
	b := append([]byte("ses_"), descendTime(uint64(now.UnixMilli()), 1)...)
	var r [opencodeRandomPart]byte
	_, _ = rand.Read(r[:])
	for _, v := range r {
		b = append(b, opencodeBase62[int(v)%62])
	}
	return string(b)
}

// goSessionID is the Go lane's own id shape: the reference derives it from the
// scoped conversation instead of the clock, so the lane keeps one id per
// conversation across turns and restarts.
func goSessionID(key string) string {
	sum := sha256.Sum256([]byte("opencode-go\x00" + key))
	return "ses_" + hex.EncodeToString(sum[:16])
}

// descendTime is the time field: the low 48 bits of the complement of
// time<<12 plus the counter, in twelve lower-case hex digits.
func descendTime(time uint64, counter uint64) string {
	v := ^((time << 12) + counter)
	v &= (1 << 48) - 1
	h := strconv.FormatUint(v, 16)
	for len(h) < opencodeTimeHex {
		h = "0" + h
	}
	return h
}

// opencodeRequestID is the request id a free-lane call carries: the same shape
// under "msg_", from the clock, because the upstream reads it as "now".
func opencodeRequestID(now int64) string {
	value := uint64(now)*0x1000 + 1
	var b []byte
	b = append(b, "msg_"...)
	for i := 5; i >= 0; i-- {
		b = append(b, hexDigit(byte(value>>(8*uint(i)))&0xff)...)
	}
	for i := 0; i < opencodeRandomPart; i++ {
		b = append(b, '0')
	}
	return string(b)
}

func hexDigit(v byte) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[v>>4], digits[v&0xf]})
}

// sessionMemo holds one clock-minted id per conversation. The upstream reads
// the id's time field as when the session began, so the id is minted once and
// reused for the conversation instead of every call; a refused id is forgotten
// so the next turn asks for a fresh one.
type sessionMemo struct {
	mu      sync.Mutex
	entries map[string]memoEntry
}

type memoEntry struct {
	id string
	at time.Time
}

const (
	sessionSeedsMax = 4096
	sessionTTL      = 2 * time.Hour
)

func (s *sessionMemo) get(seed string, now time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.entries[seed]; ok && now.Sub(e.at) <= sessionTTL {
		e.at = now
		s.entries[seed] = e
		return e.id
	}
	if s.entries == nil {
		s.entries = make(map[string]memoEntry, 16)
	}
	if len(s.entries) >= sessionSeedsMax {
		s.expire(now)
	}
	id := mintSession(now)
	s.entries[seed] = memoEntry{id: id, at: now}
	return id
}

func (s *sessionMemo) forget(seed string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.entries, seed)
}

// expire drops entries past their life; a map still full afterwards is cleared
// rather than grown, which only costs a conversation its earlier id.
func (s *sessionMemo) expire(now time.Time) {
	for k, e := range s.entries {
		if now.Sub(e.at) > sessionTTL {
			delete(s.entries, k)
		}
	}
	if len(s.entries) >= sessionSeedsMax {
		s.entries = make(map[string]memoEntry, 16)
	}
}
