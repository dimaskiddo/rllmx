// Package cache adds to a key-value store what the request path needs: keys
// that carry a group and a generation (a group can be purged whole), the rule
// that credential groups stay in process memory, a read-through load that runs
// once per key, and the fail-open behavior. The two stores are here too.
package cache

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
)

// Group names what a cached value is for. Only the groups listed as shared may
// use the configured shared store. Every other group, including one nobody has
// listed yet, stays in the process memory store, so a new group that holds a
// credential is safe by default.
type Group string

// The first group shares the configured store; the second never leaves the
// process, because it holds a credential or a value derived from one.
const (
	// Settings caches the secret-free projection of the settings row.
	Settings Group = "settings"
	// APIKeys caches key lookups, keyed by the hash of the key.
	APIKeys Group = "apikeys"
	// Models caches the model catalog.
	Models Group = "models"
	// Limiter caches rate-limit counters.
	Limiter Group = "limiter"
	// Response caches answers, and never crosses an API key.
	Response Group = "response"
	// ToolCalls caches tool-call state.
	ToolCalls Group = "toolcalls"

	// Thinking keeps the signed thinking blocks an upstream issued, which hold the
	// model's reasoning text and a signature tied to the account, so it never
	// leaves the process.
	Thinking Group = "thinking"

	// Connections caches connection rows, which carry credentials.
	Connections Group = "connections"
	// Refresh caches in-flight credential refreshes.
	Refresh Group = "refresh"
	// OAuth caches sign-in flow state.
	OAuth Group = "oauth"
	// Overrides caches header overrides, which may be credentials.
	Overrides Group = "overrides"
	// Discovery caches an identity provider's OpenID metadata. It holds no
	// credential and stays in memory, because a sign-in must finish on the
	// instance that started it.
	Discovery Group = "discovery"
	// Quota caches an account's quota reading and its refill list, which hold no
	// credential and are stale after five minutes anyway.
	Quota Group = "quota"
	// ClaudeAccount keeps the account uuid a Claude login reported. It is an
	// identifier tied to a credential, so it never leaves the process.
	ClaudeAccount Group = "claudeaccount"
)

func (g Group) shared() bool {
	switch g {
	case Settings, APIKeys, Models, Limiter, Response, ToolCalls:
		return true
	}
	return false
}

const (
	// MaxValueBytes and MaxKeyBytes bound what is stored.
	MaxValueBytes = 4 << 20
	MaxKeyBytes   = 4 << 10

	memoryName  = "memory"
	sharedName  = "redis"
	loadTimeout = 30 * time.Second
)

// ErrLoadPanic is returned when a loader panics.
var ErrLoadPanic = errors.New("cache: loader panicked")

// Option changes how a Cache picks its stores.
type Option func(*Cache)

// WithoutShared keeps the shared groups in memory too, for a process with no
// Redis configured.
func WithoutShared() Option { return func(c *Cache) { c.shared = nil } }

// WithMemory replaces the in-process store, for a caller that supplies its own
// rather than the one this package builds.
func WithMemory(s Store) Option { return func(c *Cache) { c.memory = s } }

// WithLog sets where the first failure of the shared store is reported, once.
// Without it a failure is silent.
func WithLog(l redactor.Log) Option { return func(c *Cache) { c.log = l } }

// Cache is the store seen through groups. No method returns an error: a cache
// failure is a miss, and a failed write is a no-op, so a request never fails
// because of the cache.
type Cache struct {
	memory Store
	shared Store
	log    redactor.Log

	loads  singleflight.Group
	warned atomic.Bool

	mu     sync.Mutex
	now    func() time.Time
	breaks map[string]breaker
}

// breaker skips a store that keeps failing. It is per store, so a stopped Redis
// does not stop the memory store.
type breaker struct {
	failures int
	until    time.Time
}

const (
	// breakerFailures is how many consecutive failures open a breaker.
	breakerFailures = 3
	// breakerCooldown is how long a store is left alone before one call may try
	// it again.
	breakerCooldown = 30 * time.Second
)

// New builds the grouped cache. The shared groups use shared when it is set and
// not WithoutShared, and stay in process memory otherwise; a nil shared store
// means the shared server did not answer, which the guard reports once and then
// fails open.
func New(shared Store, opts ...Option) *Cache {
	c := &Cache{memory: newMemory(), shared: shared, now: time.Now, breaks: map[string]breaker{}}
	for _, o := range opts {
		o(c)
	}
	return c
}

// Close releases the shared store's connections. The memory store holds nothing
// to release, and a cache with no shared store closes nothing.
func (c *Cache) Close() error {
	if closer, ok := c.shared.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}

func (c *Cache) store(g Group) Store {
	if c.storeName(g) == sharedName {
		return c.shared
	}
	return c.memory
}

func counterKey(g Group) string { return string(g) + ":gen" }

// generation is the number a purge raised. A failed read counts as zero, which
// can only serve a value from before a purge while the store that holds the
// counter also fails to answer; the value's own TTL bounds that.
func generation(st Store, g Group) int64 { return st.GetInt64(counterKey(g)) }

func valueKey(g Group, gen int64, key string) string {
	return string(g) + ":" + strconv.FormatInt(gen, 10) + ":" + key
}

func getAt(st Store, g Group, gen int64, key string) ([]byte, bool) {
	s, ok := st.Get(valueKey(g, gen, key)).(string)
	if !ok {
		return nil, false
	}
	return []byte(s), true
}

// setAt stores a copy of val. A non-positive ttl, an oversized value or an
// oversized key stores nothing and removes what was there.
func setAt(st Store, g Group, gen int64, key string, val []byte, ttl time.Duration) error {
	k := valueKey(g, gen, key)
	if ttl <= 0 || len(val) > MaxValueBytes || len(key) > MaxKeyBytes {
		st.Forget(k)
		return nil
	}
	return st.Put(k, string(val), ttl)
}

// guard runs fn and turns a panic into a failure. The Redis driver is built
// with no client when the first connection fails, and the cache keeps that
// driver, so every later call on it panics instead of returning an error. A
// failed write has no error to look at either, so the first failure of the
// process is reported once, without a value or the panic text.
func (c *Cache) guard(g Group, fn func(st Store)) {
	name := c.storeName(g)
	if !c.allow(name) {
		return
	}
	st := c.store(g)
	ok := true
	defer func() {
		if recover() != nil {
			ok = false
			c.failed("the store failed")
		}
		c.note(name, ok)
	}()
	fn(st)
}

// storeName is the store a group reads, for the breaker's book.
func (c *Cache) storeName(g Group) string {
	if c.shared != nil && g.shared() {
		return sharedName
	}
	return memoryName
}

// allow reports whether the store may be called now. A store whose breaker is
// open is left alone for the cooldown, so a stopped store costs no call.
func (c *Cache) allow(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.breaks[name]
	return !b.until.After(c.now())
}

// note records one call's outcome: a success closes the breaker, and the third
// failure in a row opens it.
func (c *Cache) note(name string, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.breaks[name]
	if ok {
		c.breaks[name] = breaker{}
		return
	}
	b.failures++
	if b.failures >= breakerFailures {
		b.failures = 0
		b.until = c.now().Add(breakerCooldown)
	}
	c.breaks[name] = b
}

func (c *Cache) failed(what string) {
	if c.log != nil && c.warned.CompareAndSwap(false, true) {
		c.log.Warnf("cache: %s; values are loaded again and writes are skipped until it answers", what)
	}
}

// Get returns a copy of the value, or false on a miss or any failure.
func (c *Cache) Get(g Group, key string) (val []byte, ok bool) {
	c.guard(g, func(st Store) { val, ok = getAt(st, g, generation(st, g), key) })
	return val, ok
}

// Set stores a copy of val for ttl.
func (c *Cache) Set(g Group, key string, val []byte, ttl time.Duration) {
	c.guard(g, func(st Store) {
		if setAt(st, g, generation(st, g), key, val, ttl) != nil {
			c.failed("a write failed")
		}
	})
}

// Add stores a copy of val for ttl only when the key holds nothing, and reports
// whether it did. The check and the write are one call on the store, so two
// instances sharing it cannot both win. A store that cannot answer, or a ttl
// that stores nothing, reports true: the cache never refuses what it could not
// check, and the caller keeps its own floor. The Redis driver answers false for
// a key that exists and for a call that failed alike, so a false is believed
// only when the key is really there.
func (c *Cache) Add(g Group, key string, val []byte, ttl time.Duration) (added bool) {
	added = true
	if ttl <= 0 || len(val) > MaxValueBytes || len(key) > MaxKeyBytes {
		return added
	}
	c.guard(g, func(st Store) {
		k := valueKey(g, generation(st, g), key)
		added = st.Add(k, string(val), ttl) || !st.Has(k)
	})
	return added
}

// Shared reports whether the shared groups reach a store other processes can
// read, as opposed to this process's memory.
func (c *Cache) Shared() bool { return c.storeName(Settings) == sharedName }

// Delete removes one value.
func (c *Cache) Delete(g Group, key string) {
	c.guard(g, func(st Store) { st.Forget(valueKey(g, generation(st, g), key)) })
}

// Purge makes every value of a group unreachable. The store has no purge by
// group, so this raises a counter that is part of every key; the old values
// expire by their TTL. The counter lives in the group's store, so every
// process sharing that store sees the purge.
func (c *Cache) Purge(g Group) {
	c.guard(g, func(st Store) { _, _ = st.Increment(counterKey(g)) })
}

// Load returns the cached value, or runs load and stores its result for ttl.
// Remember does not collapse concurrent loads, so this does: one
// load runs for every caller waiting on a key. It runs on a context detached
// from the callers, so one that leaves does not fail the rest. A load error is
// returned and never cached. A result loaded before a Purge is stored under
// the old generation, which nothing reads any more.
func (c *Cache) Load(ctx context.Context, g Group, key string, ttl time.Duration, load func(context.Context) ([]byte, error)) ([]byte, error) {
	var gen int64
	var hit []byte
	var found bool
	c.guard(g, func(st Store) {
		gen = generation(st, g)
		hit, found = getAt(st, g, gen, key)
	})
	if found {
		return hit, nil
	}
	flight := string(g) + "\x00" + strconv.FormatInt(gen, 10) + "\x00" + key
	ch := c.loads.DoChan(flight, func() (any, error) {
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), loadTimeout)
		defer cancel()
		v, err := safeLoad(lctx, load)
		if err != nil {
			return nil, err
		}
		c.guard(g, func(st Store) {
			if setAt(st, g, gen, key, v, ttl) != nil {
				c.failed("a write failed")
			}
		})
		return v, nil
	})
	select {
	case r := <-ch:
		if r.Err != nil {
			return nil, r.Err
		}
		return slices.Clone(r.Val.([]byte)), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func safeLoad(ctx context.Context, load func(context.Context) ([]byte, error)) (v []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			v, err = nil, fmt.Errorf("%w: %v", ErrLoadPanic, r)
		}
	}()
	return load(ctx)
}
