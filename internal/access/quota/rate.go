package quota

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/ttl"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// The most a rate field may hold; a larger number is a typo, not a limit.
const (
	maxRPM         = 1_000_000
	maxTPM         = 1_000_000_000
	maxConcurrency = 10_000
	maxQueueMS     = 300_000
)

// Rate is one key's admission limits. A zero field is not limited, and a zero
// QueueMS refuses at once what a limit would otherwise hold in line.
type Rate struct {
	RPM         int64 `json:"rpmLimit,omitempty"`
	TPM         int64 `json:"tpmLimit,omitempty"`
	Concurrency int64 `json:"concurrencyLimit,omitempty"`
	QueueMS     int64 `json:"queueTimeoutMs,omitempty"`
}

// Empty reports a rate that limits nothing.
func (r Rate) Empty() bool { return r.RPM == 0 && r.TPM == 0 && r.Concurrency == 0 }

// ValidateRate reads a rate from the dashboard. An unknown field, a fraction, a
// negative or an out-of-range number is refused by name rather than repaired.
func ValidateRate(raw gjson.Result) (Rate, error) {
	if !raw.IsObject() {
		return Rate{}, errors.New("rate: must be an object")
	}
	var r Rate
	for name := range raw.Map() {
		switch name {
		case "rpmLimit", "tpmLimit", "concurrencyLimit", "queueTimeoutMs":
		default:
			return Rate{}, errors.New("rate: unexpected field " + name)
		}
	}
	for _, f := range []struct {
		name string
		max  int64
		into *int64
	}{
		{"rpmLimit", maxRPM, &r.RPM}, {"tpmLimit", maxTPM, &r.TPM},
		{"concurrencyLimit", maxConcurrency, &r.Concurrency}, {"queueTimeoutMs", maxQueueMS, &r.QueueMS},
	} {
		v := raw.Get(f.name)
		if !v.Exists() {
			continue
		}
		if v.Type != gjson.Number || v.Float() != float64(v.Int()) || v.Int() < 0 || v.Int() > f.max {
			return Rate{}, fmt.Errorf("rate.%s: must be a whole number from 0 to %d", f.name, f.max)
		}
		*f.into = v.Int()
	}
	return r, nil
}

// ParseRate reads a stored rate.
func ParseRate(raw string) (Rate, error) { return ValidateRate(gjson.Parse(raw)) }

// Rates is the admission table over the kv scope, cached for a few seconds; a
// write drops the cache at once.
type Rates struct {
	DB    func() *repository.Store
	cache *ttl.Value[map[string]Rate]
}

// NewRates builds the admission table.
func NewRates(db func() *repository.Store, now func() time.Time) *Rates {
	if now == nil {
		now = time.Now
	}
	r := &Rates{DB: db}
	r.cache = ttl.New(cacheLife, now, r.load)
	return r
}

// All returns every key's rate.
func (r *Rates) All(ctx context.Context) (map[string]Rate, error) {
	return r.cache.Get(ctx, loadTimeout)
}

// Changed drops the cache, so the next request reads what was just written.
func (r *Rates) Changed() { r.cache.Drop() }

// Set stores one key's rate and drops the cache.
func (r *Rates) Set(ctx context.Context, keyID string, rate Rate) error {
	raw, err := codec.Marshal(rate)
	if err != nil {
		return err
	}
	if err := r.db().KV().Set(ctx, repository.ScopeKeyRates, keyID, string(raw)); err != nil {
		return err
	}
	r.Changed()
	return nil
}

// Delete removes a key's rate row.
func (r *Rates) Delete(ctx context.Context, keyID string) error {
	if err := r.db().KV().Delete(ctx, repository.ScopeKeyRates, keyID); err != nil {
		return err
	}
	r.Changed()
	return nil
}

func (r *Rates) db() *repository.Store {
	if r.DB == nil {
		return nil
	}
	return r.DB()
}

func (r *Rates) load(ctx context.Context) (map[string]Rate, error) {
	db := r.db()
	if db == nil {
		return nil, errors.New("quota: the store is not open")
	}
	rows, err := db.KV().List(ctx, repository.ScopeKeyRates)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Rate, len(rows))
	for id, raw := range rows {
		rate, err := ParseRate(raw)
		if err != nil {
			// An unreadable limit is not read as no limit: the request fails
			// closed, as an unreadable budget does.
			return nil, fmt.Errorf("quota: a stored rate cannot be read: %w", err)
		}
		if !rate.Empty() {
			out[id] = rate
		}
	}
	return out, nil
}
