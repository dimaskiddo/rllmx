package providers

import (
	"context"
	"errors"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// ErrPricingOverrides says the operator's price overrides could not be read. The
// table that comes with it holds the embedded and synced rates and prices
// requests until the overrides can be read.
var ErrPricingOverrides = errors.New("providers: the pricing overrides could not be read")

// PriceSource builds the price table once. The pipeline prices a request with
// it and the suggest route ranks on it, so both read the same numbers.
type PriceSource struct{ lazy[upstream.Table] }

// NewPriceSource returns a source over the embedded rates and the operator's
// overrides.
func NewPriceSource(app *App) *PriceSource {
	s := &PriceSource{}
	s.build = func(ctx context.Context) (*upstream.Table, error) { return buildPrices(app, ctx) }
	return s
}

// Get returns the table, building it if no earlier call did.
func (s *PriceSource) Get() (*upstream.Table, error) { return s.get() }

// Reset drops the built table. A pricing write calls it, then Get, so the next
// request prices with the new cards.
func (s *PriceSource) Reset() { s.reset() }

// priceReader prices each request from the source, so a reset reaches the
// pipeline instead of a table captured when the pipeline was built.
type priceReader struct{ src *PriceSource }

func (p priceReader) Cost(provider, model string, u upstream.Usage) (float64, bool) {
	// A table built without the operator's overrides still prices a request, at
	// the embedded rates; only no table at all is no price.
	t, _ := p.src.Get()
	if t == nil {
		return 0, false
	}
	return t.Cost(provider, model, u)
}

func buildPrices(app *App, ctx context.Context) (*upstream.Table, error) {
	h := app.HTTP()
	store := app.Data().Runner.Store()
	if store == nil {
		return nil, ErrStoreNotOpen
	}
	table, err := upstream.DefaultTable(h.Registry)
	if err != nil {
		return nil, err
	}
	return withOverrides(table.WithSynced(h.Capabilities.Overlay), func() (map[string]string, error) {
		return store.KV().List(ctx, repository.ScopePricing)
	}, app.Log.Warnf)
}

// withOverrides lays the operator's overrides over table. A failed read keeps
// the table as it stands, so the synced rates still price requests.
func withOverrides(table *upstream.Table, read func() (map[string]string, error), warn func(string, ...any)) (*upstream.Table, error) {
	raw, err := read()
	if err != nil {
		warn("pipeline: pricing overrides not read: %v", err)
		return table, ErrPricingOverrides
	}
	return table.WithOverrides(upstream.ParseOverrides(raw, warn)), nil
}
