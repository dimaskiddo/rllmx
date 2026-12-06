package tests

import (
	"errors"
	"strings"
	"sync"
	"time"
)

// ErrCacheDown is what a CacheStore returns while it is switched off.
var ErrCacheDown = errors.New("cache store is down")

// CacheStore is a cache.Store kept in a map, with a switch that makes every
// call fail, the way a stopped Redis does.
type CacheStore struct {
	mu   sync.Mutex
	data map[string]any
	ttl  map[string]time.Duration
	down bool
	// panics makes every call panic, as the Redis driver does when it was built
	// with no client because the first connection failed.
	panics bool
	// Calls counts the calls made, by method name.
	Calls map[string]int
}

// NewCacheStore returns an empty, working store.
func NewCacheStore() *CacheStore {
	return &CacheStore{data: map[string]any{}, ttl: map[string]time.Duration{}, Calls: map[string]int{}}
}

// SetDown switches failures on or off.
func (s *CacheStore) SetDown(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down = down
}

// SetPanics makes every call panic, or stops that.
func (s *CacheStore) SetPanics(panics bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.panics = panics
}

// Keys returns the stored keys that start with prefix.
func (s *CacheStore) Keys(prefix string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for k := range s.data {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	return out
}

// TTL returns the lifetime a key was stored with.
func (s *CacheStore) TTL(key string) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ttl[key]
}

func (s *CacheStore) call(name string) {
	s.Calls[name]++
	if s.panics {
		panic("runtime error: invalid memory address or nil pointer dereference")
	}
}

func (s *CacheStore) Put(key string, value any, t time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.call("Put")
	if s.down {
		return ErrCacheDown
	}
	s.data[key], s.ttl[key] = value, t
	return nil
}

func (s *CacheStore) Add(key string, value any, t time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.call("Add")
	if s.down {
		return false
	}
	if _, ok := s.data[key]; ok {
		return false
	}
	s.data[key], s.ttl[key] = value, t
	return true
}

func (s *CacheStore) Get(key string) any {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.call("Get")
	if v, ok := s.data[key]; ok && !s.down {
		return v
	}
	return nil
}

func (s *CacheStore) Has(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.call("Has")
	_, ok := s.data[key]
	return ok && !s.down
}

func (s *CacheStore) Forget(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.call("Forget")
	if s.down {
		return false
	}
	delete(s.data, key)
	return true
}

func (s *CacheStore) Increment(key string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.call("Increment")
	if s.down {
		return 0, ErrCacheDown
	}
	cur, _ := s.data[key].(int64)
	s.data[key] = cur + 1
	return cur + 1, nil
}

func (s *CacheStore) GetInt64(key string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.call("GetInt64")
	if v, ok := s.data[key].(int64); ok && !s.down {
		return v
	}
	return 0
}

// Cache is the fake over named stores. As a Store it reads and writes
// the shared one, so a caller may pass it wherever the grouped cache takes a
// shared store and still inspect both by name.
type Cache struct {
	def    *CacheStore
	stores map[string]*CacheStore
}

// NewCache returns a cache whose default store and the stores named "memory"
// and "redis" are separate CacheStores.
func NewCache() *Cache {
	def := NewCacheStore()
	return &Cache{def: def, stores: map[string]*CacheStore{"memory": def, "redis": NewCacheStore()}}
}

// StoreNamed returns a store for assertions.
func (c *Cache) StoreNamed(name string) *CacheStore { return c.stores[name] }

// Store returns the named store, or nil for a name that was never set up.
func (c *Cache) Store(name string) *CacheStore { return c.stores[name] }

func (c *Cache) Get(key string) any                           { return c.redis().Get(key) }
func (c *Cache) Put(key string, v any, t time.Duration) error { return c.redis().Put(key, v, t) }
func (c *Cache) Add(key string, v any, t time.Duration) bool  { return c.redis().Add(key, v, t) }
func (c *Cache) Has(key string) bool                          { return c.redis().Has(key) }
func (c *Cache) Forget(key string) bool                       { return c.redis().Forget(key) }
func (c *Cache) Increment(key string) (int64, error)          { return c.redis().Increment(key) }
func (c *Cache) GetInt64(key string) int64                    { return c.redis().GetInt64(key) }

func (c *Cache) redis() *CacheStore { return c.stores["redis"] }
