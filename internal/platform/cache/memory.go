package cache

import (
	"strconv"
	"sync"
	"time"
)

// Store is the small set of calls the grouped cache makes. Both stores
// implement it; a store that cannot answer reports a failure as a zero value,
// so a cache failure is a miss.
type Store interface {
	Get(key string) any
	Put(key string, value any, ttl time.Duration) error
	Add(key string, value any, ttl time.Duration) bool
	Has(key string) bool
	Forget(key string) bool
	Increment(key string) (int64, error)
	GetInt64(key string) int64
}

// sweepEvery bounds how often a write walks the memory store to drop expired
// entries, so an untouched process keeps nothing past its ttl.
const sweepEvery = time.Minute

type memoryEntry struct {
	value   any
	expires time.Time
}

// memoryStore holds the values of the groups that never leave the process.
// Expiry is checked on read, and a sweep on write drops what a read never
// touches, which is why a value that is written again cannot be removed by the
// earlier value's timer.
type memoryStore struct {
	mu     sync.Mutex
	values map[string]memoryEntry
	now    func() time.Time
	swept  time.Time
}

func newMemory() *memoryStore {
	return &memoryStore{values: map[string]memoryEntry{}, now: time.Now, swept: time.Now()}
}

func (m *memoryStore) live(key string) (any, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.values[key]
	if !ok {
		return nil, false
	}
	if !e.expires.IsZero() && !m.now().Before(e.expires) {
		delete(m.values, key)
		return nil, false
	}
	return e.value, true
}

func (m *memoryStore) Get(key string) any {
	v, _ := m.live(key)
	return v
}

func (m *memoryStore) Put(key string, value any, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := memoryEntry{value: value}
	if ttl > 0 {
		e.expires = m.now().Add(ttl)
	}
	m.values[key] = e
	m.sweep()
	return nil
}

// Add stores only when no live value is there, so two callers cannot both win.
func (m *memoryStore) Add(key string, value any, ttl time.Duration) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.values[key]; ok && (e.expires.IsZero() || m.now().Before(e.expires)) {
		return false
	}
	e := memoryEntry{value: value}
	if ttl > 0 {
		e.expires = m.now().Add(ttl)
	}
	m.values[key] = e
	m.sweep()
	return true
}

func (m *memoryStore) Has(key string) bool {
	_, ok := m.live(key)
	return ok
}

func (m *memoryStore) Forget(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.values, key)
	return true
}

// Increment raises a counter the way Redis does: an expired counter reads as
// zero, and the one that is raised keeps its expiry. The counter is the only
// value the store does arithmetic on, so it is kept as an int64 under the same
// lock.
func (m *memoryStore) Increment(key string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	var expires time.Time
	if e, ok := m.values[key]; ok && (e.expires.IsZero() || m.now().Before(e.expires)) {
		n, expires = toInt64(e.value), e.expires
	}
	n++
	m.values[key] = memoryEntry{value: n, expires: expires}
	return n, nil
}

func (m *memoryStore) GetInt64(key string) int64 {
	v, _ := m.live(key)
	return toInt64(v)
}

// sweep drops entries whose ttl has passed. It runs under the write lock the
// caller already holds.
func (m *memoryStore) sweep() {
	now := m.now()
	if now.Sub(m.swept) < sweepEvery {
		return
	}
	m.swept = now
	for k, e := range m.values {
		if !e.expires.IsZero() && !now.Before(e.expires) {
			delete(m.values, k)
		}
	}
}

func toInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case string:
		i, _ := strconv.ParseInt(n, 10, 64)
		return i
	}
	return 0
}
