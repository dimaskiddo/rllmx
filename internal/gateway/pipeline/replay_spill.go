package pipeline

import (
	"context"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/cache"
)

// replayWarmTTL is how long an entry read back from the table stays in memory,
// so one tool loop reads the table once.
const replayWarmTTL = time.Hour

// ReplayTable is the saved copy of what an upstream signed or reasoned. Enqueue
// never blocks; Delete is immediate.
type ReplayTable interface {
	Get(ctx context.Context, key string) ([]byte, bool, error)
	Delete(ctx context.Context, key string) error
	Enqueue(key string, val []byte) bool
}

// spillLoader reads memory first and the table on a miss, and saves what it
// stores. Only the replay groups spill; the context is the request's, and the
// wrapper lives as long as that request.
type spillLoader struct {
	Loader
	ctx context.Context
	tbl ReplayTable
}

func spillKey(g cache.Group, key string) (string, bool) {
	switch g {
	case cache.Thinking, cache.ToolCalls:
		return string(g) + ":" + key, true
	}
	return "", false
}

func (s spillLoader) Get(g cache.Group, key string) ([]byte, bool) {
	if v, ok := s.Loader.Get(g, key); ok {
		return v, true
	}
	tk, ok := spillKey(g, key)
	if !ok {
		return nil, false
	}
	v, found, err := s.tbl.Get(s.ctx, tk)
	if err != nil || !found {
		return nil, false
	}
	s.Loader.Set(g, key, v, replayWarmTTL)
	return v, true
}

func (s spillLoader) Set(g cache.Group, key string, val []byte, ttl time.Duration) {
	s.Loader.Set(g, key, val, ttl)
	if tk, ok := spillKey(g, key); ok {
		s.tbl.Enqueue(tk, val)
	}
}

func (s spillLoader) Delete(g cache.Group, key string) {
	s.Loader.Delete(g, key)
	if tk, ok := spillKey(g, key); ok {
		_ = s.tbl.Delete(s.ctx, tk)
	}
}

// replays is the loader the signature and thinking stores use for this request:
// the cache alone, or the cache backed by the saved table.
func (c *call) replays(ctx context.Context) Loader {
	l := c.p.d.Signatures
	if l == nil || c.p.d.ReplayTable == nil {
		return l
	}
	return spillLoader{Loader: l, ctx: ctx, tbl: c.p.d.ReplayTable}
}
