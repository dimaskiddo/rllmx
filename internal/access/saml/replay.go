package saml

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/cache"
)

// The replay set's limits: it holds assertion ids until they could no longer be
// valid, and never more than a flood could fill.
const (
	maxReplay     = 100000
	maxReplayLife = 24 * time.Hour
)

// Replay remembers assertion ids that have been used, so a captured response
// cannot be presented twice. The in-process set is the floor. When Shared
// reaches a store other instances read, each id is also claimed there with one
// atomic add, so a response captured on one instance cannot be presented to
// another. A sign-in still has to finish on the instance that started it,
// because its pending state is in that process.
type Replay struct {
	// Shared is the cache the claim is made in. Nil, or a cache that reaches
	// only this process's memory, leaves the set in-process.
	Shared *cache.Cache

	mu      sync.Mutex
	entries map[string]time.Time
	Now     func() time.Time
}

// NewReplay builds an empty set.
func NewReplay() *Replay {
	return &Replay{entries: map[string]time.Time{}, Now: time.Now}
}

// Take records an assertion id until until, and reports whether it was new.
// false means the id has already been used and the response is a replay.
func (r *Replay) Take(id string, until, now time.Time) bool {
	if until.After(now.Add(maxReplayLife)) {
		until = now.Add(maxReplayLife)
	}
	if r.Shared != nil && r.Shared.Shared() {
		sum := sha256.Sum256([]byte(id))
		if !r.Shared.Add(cache.Limiter, "saml:"+hex.EncodeToString(sum[:]), []byte("1"), until.Sub(now)) {
			return false
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if wasUsed, ok := r.entries[id]; ok {
		// An entry whose assertion can no longer be valid is not a replay: the
		// window it protected has closed.
		if now.Before(wasUsed) {
			return false
		}
		delete(r.entries, id)
	}
	if len(r.entries) >= maxReplay {
		// Everything is live, which means a burst or an attacker. Refusing this
		// sign-in is safer than forgetting another id and opening a replay window
		// for it.
		r.dropExpired(now)
		if len(r.entries) >= maxReplay {
			return false
		}
	}
	r.entries[id] = until
	return true
}

// Len reports how many ids are remembered, for a test.
func (r *Replay) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.entries)
}

// dropExpired removes ids whose assertion can no longer be valid. Called under
// the lock.
func (r *Replay) dropExpired(now time.Time) {
	for id, until := range r.entries {
		if now.After(until) {
			delete(r.entries, id)
		}
	}
}
