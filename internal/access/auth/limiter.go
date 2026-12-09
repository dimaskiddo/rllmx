package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/cache"
)

const (
	// FreeAttempts is how many failures a key may have before the first lock.
	FreeAttempts = 5
	// AccountAttempts is how many failures one account name may have, from any
	// mix of addresses, before it locks.
	AccountAttempts = 20
	// quietAfter is how long without a failure resets the whole history.
	quietAfter = time.Hour
	// maxEntries caps the in-process store. Past it the eldest entry goes, which
	// can free a locked address: the cap protects the process, and a Redis copy
	// still holds the lock where one is configured.
	maxEntries = 10000
)

// sharedPoll is how long one instance trusts what it read from the shared store
// for a key, so a request does not cost a round trip to Redis. A lock another
// instance sets is therefore enforced here within this long.
const sharedPoll = 2 * time.Second

// lockSteps is the escalation after each burst of FreeAttempts failures.
var lockSteps = [...]time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute}

// Limiter is the progressive login lockout. Its own in-process store is the
// floor, because the cache evicts across groups and a lock that silently
// vanished would hand out free guesses. When the cache reaches a store other
// instances read, each lock is copied there too, so a caller locked by one
// instance is locked on all of them. The failure count stays per instance: with
// N instances a caller gets up to N times FreeAttempts before the first lock.
type Limiter struct {
	// Shared is the cache the lock is copied to. Nil, or a cache that reaches
	// only this process's memory, leaves the limiter in-process.
	Shared *cache.Cache
	// Free is how many failures a key may have before the first lock; zero means
	// FreeAttempts.
	Free int

	mu      sync.Mutex
	entries map[string]*attempts
	polled  map[string]probe
}

// probe is the last answer the shared store gave for a key.
type probe struct{ at, until time.Time }

type attempts struct {
	fails     int
	level     int
	lockUntil time.Time
	lastFail  time.Time
}

// NewLimiter builds an empty limiter.
func NewLimiter() *Limiter {
	return &Limiter{entries: map[string]*attempts{}, polled: map[string]probe{}}
}

// Key normalises a client address for the limiter: an IPv6 address becomes its
// /64, because one host usually owns a whole prefix and rotating within it would
// otherwise buy a fresh budget per address.
func Key(addr string) string {
	addr = strings.TrimSpace(addr)
	host := addr
	if ap, err := netip.ParseAddrPort(addr); err == nil {
		host = ap.Addr().String()
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return addr
	}
	a = a.Unmap().WithZone("")
	if a.Is4() {
		return a.String()
	}
	prefix, err := a.Prefix(64)
	if err != nil {
		return a.String()
	}
	return prefix.String()
}

// Locked reports the remaining lock for a key, or zero when it may try.
func (l *Limiter) Locked(key string, now time.Time) time.Duration {
	return max(l.localLocked(key, now), l.sharedLocked(key, now))
}

func (l *Limiter) localLocked(key string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.live(key, now)
	if e == nil || e.lockUntil.IsZero() {
		return 0
	}
	if remaining := e.lockUntil.Sub(now); remaining > 0 {
		return remaining
	}
	return 0
}

// Fail records an attempt and returns how many tries are left before the next
// lock, and the lock that just started if this attempt triggered one.
func (l *Limiter) Fail(key string, now time.Time) (left int, locked time.Duration) {
	left, locked = l.failLocal(key, now)
	if locked > 0 {
		l.shareLock(key, now.Add(locked), now)
	}
	return left, locked
}

// Attempt is the check and the count in one step, taken before a password is
// compared: guesses sent in parallel each take a slot of the budget, so none of
// them sees the count of the others as still unspent. It returns the remaining
// lock, counting nothing, when the key is locked; otherwise it counts the try,
// which may start the next lock, and returns zero.
func (l *Limiter) Attempt(key string, now time.Time) time.Duration {
	if wait := l.sharedLocked(key, now); wait > 0 {
		return wait
	}
	l.mu.Lock()
	if e := l.live(key, now); e != nil && e.lockUntil.After(now) {
		wait := e.lockUntil.Sub(now)
		l.mu.Unlock()
		return wait
	}
	_, locked := l.count(key, now)
	l.mu.Unlock()
	if locked > 0 {
		l.shareLock(key, now.Add(locked), now)
	}
	return 0
}

func (l *Limiter) failLocal(key string, now time.Time) (left int, locked time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.count(key, now)
}

// count adds one failure to a key and starts the next lock when its free
// attempts are spent. The caller holds mu.
func (l *Limiter) count(key string, now time.Time) (left int, locked time.Duration) {
	free := FreeAttempts
	if l.Free > 0 {
		free = l.Free
	}
	e := l.live(key, now)
	if e == nil {
		e = &attempts{}
		l.entries[key] = e
		if len(l.entries) > maxEntries {
			l.evict()
		}
	}
	e.fails++
	e.lastFail = now
	if e.fails >= free {
		e.lockUntil = now.Add(lockSteps[min(e.level, len(lockSteps)-1)])
		e.level++
		e.fails = 0
		return 0, lockSteps[min(e.level-1, len(lockSteps)-1)]
	}
	return free - e.fails, 0
}

// Succeed clears the history for a key: a correct password wipes both the
// failure count and the escalation.
func (l *Limiter) Succeed(key string) {
	l.mu.Lock()
	delete(l.entries, key)
	delete(l.polled, key)
	l.mu.Unlock()
	if l.sharing() {
		l.Shared.Delete(cache.Limiter, sharedKey(key))
	}
}

func (l *Limiter) sharing() bool { return l.Shared != nil && l.Shared.Shared() }

// sharedKey names a caller in the shared store without writing its address
// there.
func sharedKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "login:" + hex.EncodeToString(sum[:])
}

// shareLock copies a lock to the shared store for as long as it lasts.
func (l *Limiter) shareLock(key string, until, now time.Time) {
	if !l.sharing() {
		return
	}
	l.Shared.Set(cache.Limiter, sharedKey(key), []byte(strconv.FormatInt(until.UnixNano(), 10)), until.Sub(now))
	l.mu.Lock()
	l.remember(key, probe{at: now, until: until})
	l.mu.Unlock()
}

// sharedLocked is the remaining lock another instance set, from the last read
// when it is recent enough.
func (l *Limiter) sharedLocked(key string, now time.Time) time.Duration {
	if !l.sharing() {
		return 0
	}
	l.mu.Lock()
	p, ok := l.polled[key]
	l.mu.Unlock()
	if !ok || now.Sub(p.at) >= sharedPoll {
		p = probe{at: now}
		if raw, hit := l.Shared.Get(cache.Limiter, sharedKey(key)); hit {
			if n, err := strconv.ParseInt(string(raw), 10, 64); err == nil {
				p.until = time.Unix(0, n)
			}
		}
		l.mu.Lock()
		l.remember(key, p)
		l.mu.Unlock()
	}
	return max(p.until.Sub(now), 0)
}

// remember keeps a read, dropping them all when the table is full: a read is
// cheap to repeat, and the cap bounds what a flood of addresses can hold.
func (l *Limiter) remember(key string, p probe) {
	if len(l.polled) >= maxEntries {
		clear(l.polled)
	}
	l.polled[key] = p
}

// live returns the entry while it still applies, dropping one whose quiet hour
// has passed and that is not currently locked.
func (l *Limiter) live(key string, now time.Time) *attempts {
	e, ok := l.entries[key]
	if !ok {
		return nil
	}
	locked := e.lockUntil.After(now)
	if !locked && now.Sub(e.lastFail) > quietAfter {
		delete(l.entries, key)
		return nil
	}
	return e
}

// evict drops the entry that has been idle longest. The map is small enough at
// the cap for the linear scan to cost nothing next to a bcrypt comparison.
func (l *Limiter) evict() {
	var oldest string
	var when time.Time
	for k, e := range l.entries {
		if oldest == "" || e.lastFail.Before(when) {
			oldest, when = k, e.lastFail
		}
	}
	delete(l.entries, oldest)
}
