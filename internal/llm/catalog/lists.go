package catalog

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/cache"
	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

const (
	// ListTTL is how long a provider's descriptive list is kept.
	ListTTL = 10 * time.Minute
	// PartialTTL is how long a list that missed one of its sources, or no list at
	// all, is kept, so the missing half is asked for again soon and a provider
	// that is down is not asked on every listing.
	PartialTTL = 30 * time.Second
	// listReadTimeout bounds each read of one source.
	listReadTimeout = 5 * time.Second
)

// Listed reads a provider's model ids for one account, to show them. Unlike a
// Fetcher it never decides what a request may name: a provider that serves any
// id keeps serving it whatever the list says. partial says a source of the list
// could not be read, so the ids are what the others gave.
type Listed func(ctx context.Context, conn repository.Connection) (ids []string, partial bool, err error)

// HasList reports a provider whose models are described by a live list.
func (g *Guard) HasList(provider string) bool {
	if g == nil {
		return false
	}
	_, ok := g.Lists[provider]
	return ok
}

// listedLive reads a provider's descriptive list through the cache.
func (g *Guard) listedLive(ctx context.Context, provider string, conn repository.Connection) ([]string, bool) {
	read, ok := g.Lists[provider]
	if !ok {
		return nil, false
	}
	var partial bool
	load := func(ctx context.Context) ([]byte, error) {
		ids, p, err := read(ctx, conn)
		if err != nil {
			return nil, err
		}
		partial = p
		return encode(ids), nil
	}
	if g.Cache == nil {
		ids, _, err := read(ctx, conn)
		return ids, err == nil && len(ids) > 0
	}
	key := dialect.HashKey("catalog-list", provider, conn.ID)
	raw, err := g.Cache.Load(ctx, cache.Connections, key, ListTTL, load)
	if err != nil {
		// A client that left says nothing about the provider.
		if ctx.Err() == nil {
			g.Cache.Set(cache.Connections, key, nil, PartialTTL)
		}
		return nil, false
	}
	if partial {
		g.Cache.Set(cache.Connections, key, raw, PartialTTL)
	}
	ids := decode(raw)
	return ids, len(ids) > 0
}

// Lists builds the descriptive list readers from the registry and the shared
// HTTP client.
func Lists(reg *upstream.Registry, client *http.Client) map[string]Listed {
	out := map[string]Listed{}
	if reg == nil || client == nil {
		return out
	}
	for _, id := range []string{"minimax", "minimax-cn"} {
		if e, ok := reg.ByID(id); ok {
			out[id] = miniMaxLister(client, corpus(e))
		}
	}
	return out
}

// miniMaxLister reads the two lists MiniMax keeps: the OpenAI-style one with a
// bearer key and the Anthropic-style one with the key in x-api-key. The ids of
// both are joined, so a model only one of them names is still listed.
func miniMaxLister(client *http.Client, origin string) Listed {
	return func(ctx context.Context, conn repository.Connection) ([]string, bool, error) {
		key := credential(conn)
		if key == "" {
			return nil, false, ErrNoCatalog
		}
		sources := []struct {
			path  string
			token string
			extra map[string]string
		}{
			{"/v1/models", key, nil},
			{"/anthropic/v1/models", "", map[string]string{"x-api-key": key, "anthropic-version": "2023-06-01"}},
		}
		lists := make([][]string, len(sources))
		var wg sync.WaitGroup
		for i, s := range sources {
			wg.Go(func() {
				rctx, cancel := context.WithTimeout(ctx, listReadTimeout)
				defer cancel()
				if raw, err := readGet(rctx, client, joinURL(origin, s.path), s.token, s.extra); err == nil {
					lists[i] = idsOf(raw)
				}
			})
		}
		wg.Wait()
		var ids []string
		seen := map[string]struct{}{}
		partial := false
		for _, l := range lists {
			if len(l) == 0 {
				partial = true
				continue
			}
			for _, id := range l {
				if _, dup := seen[id]; !dup {
					seen[id] = struct{}{}
					ids = append(ids, id)
				}
			}
		}
		if len(ids) == 0 {
			return nil, false, ErrNoCatalog
		}
		return ids, partial, nil
	}
}
