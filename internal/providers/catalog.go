package providers

import (
	"context"
	"fmt"
	"time"

	"github.com/dimaskiddo/rllmx/internal/gateway/catalog"
	"github.com/dimaskiddo/rllmx/internal/llm/routing"
	"github.com/dimaskiddo/rllmx/internal/server/handler"
)

// CatalogSource builds the model catalog on first use, for the same reason the
// pipeline is: the stores are not open when the routes are declared.
type CatalogSource struct{ lazy[catalog.Catalog] }

// NewCatalogSource returns a source that reads the bound pieces from app.
func NewCatalogSource(app *App) *CatalogSource {
	return &CatalogSource{lazy[catalog.Catalog]{build: func(context.Context) (*catalog.Catalog, error) { return buildCatalog(app) }}}
}

// Get returns the catalog, building it if no earlier call did.
func (s *CatalogSource) Get() (*catalog.Catalog, error) { return s.get() }

// SnapshotSource builds the one routing snapshot every reader shares. A catalog
// write invalidates it, so the next request routes the new alias, combo or node
// rather than waiting out the snapshot's TTL.
type SnapshotSource struct{ lazy[routing.Snapshot] }

// NewSnapshotSource returns a source that reads the store through app.
func NewSnapshotSource(app *App) *SnapshotSource {
	return &SnapshotSource{lazy[routing.Snapshot]{build: func(context.Context) (*routing.Snapshot, error) { return buildSnapshot(app) }}}
}

// Get returns the snapshot, building it if no earlier call did.
func (s *SnapshotSource) Get() (*routing.Snapshot, error) { return s.get() }

// Invalidate drops what the snapshot holds. One that was never built holds
// nothing.
func (s *SnapshotSource) Invalidate() {
	if v := s.v.Load(); v != nil {
		v.Invalidate()
	}
}

func buildSnapshot(app *App) (*routing.Snapshot, error) {
	store := app.Data().Runner.Store()
	if store == nil {
		return nil, ErrStoreNotOpen
	}
	return routing.NewSnapshot(routing.NewRepositorySource(store), nil), nil
}

func buildCatalog(app *App) (*catalog.Catalog, error) {
	h := app.HTTP()
	store := app.Data().Runner.Store()
	if store == nil {
		return nil, ErrStoreNotOpen
	}
	snap, err := h.Snapshot.Get()
	if err != nil {
		return nil, err
	}
	resolver := &routing.Resolver{Registry: h.Registry, Snapshot: snap}
	c := &catalog.Catalog{
		Registry: h.Registry, Caps: h.Capabilities,
		Resolver: resolver, Combos: resolver,
		Conns: store.Connections(), Nodes: store.Nodes(), KV: store.KV(),
		Fetch: nodeFetch(h.Checker), Live: CatalogGuard(h, app), Log: app.Log, Created: time.Now().Unix(),
	}
	if ch := app.Cache(); ch != nil {
		c.Cache = ch
	}
	return c, nil
}

// nodeFetch asks a node for its model list through the checker's guarded client.
func nodeFetch(ck *handler.Checker) catalog.NodeFetch {
	if ck == nil {
		return nil
	}
	return func(ctx context.Context, nodeType, baseURL, key string) ([]catalog.Model, error) {
		list, out := ck.ListNodeModels(ctx, handler.Node{Type: nodeType, BaseURL: baseURL}, key)
		if out != handler.OutcomeValid {
			return nil, fmt.Errorf("node model list: %s", out.Message())
		}
		models := make([]catalog.Model, 0, len(list))
		for _, m := range list {
			models = append(models, catalog.Model{ID: m.ID, Name: m.Name, Source: "node"})
		}
		return models, nil
	}
}
