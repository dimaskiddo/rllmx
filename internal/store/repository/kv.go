package repository

import (
	"context"
	"fmt"
	"strconv"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/document"
	"github.com/dimaskiddo/rllmx/internal/store/sqldb"
)

func (s *Store) kvGet(x sqldb.Conn, scope, key string) (string, bool, error) {
	var v []string
	if err := s.sel(x, &v, `SELECT "value" FROM "kv" WHERE "scope" = ? AND "key" = ?`, dialect.StripNUL(scope), dialect.StripNUL(key)); err != nil {
		return "", false, err
	}
	if len(v) == 0 {
		return "", false, nil
	}
	return v[0], true, nil
}

func (s *Store) kvPut(x sqldb.Conn, scope, key, value string) error {
	return s.stmt(x, `INSERT INTO "kv"("scope","key","value") VALUES(?,?,?) ON CONFLICT("scope","key") DO UPDATE SET "value"=excluded."value"`,
		dialect.StripNUL(scope), dialect.StripNUL(key), dialect.StripNUL(value))
}

// KV scope names shared with the configuration database.
const (
	ScopeModelAliases   = "modelAliases"
	ScopeDisabledModels = "disabledModels"
	ScopeCustomModels   = "customModels"
	ScopePricing        = "pricing"
	// ScopeProviderModels holds the last list of models a scheduled sync read
	// from a provider, keyed by provider id, in the reference's own shape.
	ScopeProviderModels = "providerModels"
)

// ScopeResponseCache is a Go-only scope: key = API key id, value
// {"enabled":true} when that key may use the response cache. A key with no row
// is off. A database written by the reference ignores it.
const ScopeResponseCache = "rllmResponseCache"

// ScopeKeyLimits is a Go-only scope: key = API key id, value is that key's
// budget ({"requests":{"day":1000},"tokens":{"month":…},"cost":{"total":…}}). A
// key with no row has no budget. A database written by the reference ignores it.
const ScopeKeyLimits = "rllmKeyLimits"

// ScopeKeyRates is a Go-only scope: key = API key id, value is that key's
// admission limits ({"rpmLimit":60,"tpmLimit":100000,"concurrencyLimit":2,
// "queueTimeoutMs":5000}). A key with no row is not limited. A database written
// by the reference ignores it.
const ScopeKeyRates = "rllmKeyRates"

// ScopeSkillKeys is a Go-only scope: key = skill id, value = the JSON array of
// settings keys that skill owned when it was last seen. A skill missing from
// the settings row cannot be found there once it is gone, so the next start
// deletes what this ledger recorded for it. A database written by the reference ignores it.
const ScopeSkillKeys = "rllmSkillKeys"

// KVRepo reads and writes the kv table.
type KVRepo struct{ s *Store }

// KV returns the key-value repository.
func (s *Store) KV() *KVRepo { return &KVRepo{s} }

type kvRow struct {
	Key   string `db:"key"`
	Value string `db:"value"`
}

// Get returns the stored text; ok is false for a key that was never set.
func (r *KVRepo) Get(ctx context.Context, scope, key string) (string, bool, error) {
	return r.s.kvGet(r.s.on(ctx), scope, key)
}

// List returns every value of a scope.
func (r *KVRepo) List(ctx context.Context, scope string) (map[string]string, error) {
	var rows []kvRow
	if err := r.s.sel(r.s.on(ctx), &rows, `SELECT "key" AS key, "value" AS value FROM "kv" WHERE "scope" = ?`, dialect.StripNUL(scope)); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for _, row := range rows {
		out[row.Key] = row.Value
	}
	return out, nil
}

// Set stores a JSON value.
func (r *KVRepo) Set(ctx context.Context, scope, key, value string) error {
	if !gjson.Valid(value) {
		return fmt.Errorf("repository: kv value for %s/%s is not valid JSON", scope, key)
	}
	return r.s.kvPut(r.s.on(ctx), scope, key, value)
}

// Delete removes one value. A missing row is not an error.
func (r *KVRepo) Delete(ctx context.Context, scope, key string) error {
	return r.s.stmt(r.s.on(ctx), `DELETE FROM "kv" WHERE "scope" = ? AND "key" = ?`, dialect.StripNUL(scope), dialect.StripNUL(key))
}

// DeleteScope removes every value of a scope in one statement.
func (r *KVRepo) DeleteScope(ctx context.Context, scope string) error {
	return r.s.stmt(r.s.on(ctx), `DELETE FROM "kv" WHERE "scope" = ?`, dialect.StripNUL(scope))
}

// Increment adds one to a counter value in one transaction and returns the new
// value. A missing or non-numeric value counts as zero.
func (r *KVRepo) Increment(ctx context.Context, scope, key string) (int64, error) {
	var next int64
	err := r.s.Tx(ctx, func(tx sqldb.Conn) error {
		v, _, err := r.s.kvGet(tx, scope, key)
		if err != nil {
			return err
		}
		cur, _ := strconv.ParseInt(v, 10, 64)
		next = cur + 1
		return r.s.kvPut(tx, scope, key, strconv.FormatInt(next, 10))
	})
	return next, err
}

func decodeStrings(raw string) []string {
	out := []string{}
	for _, v := range gjson.Parse(raw).Array() {
		if v.Type == gjson.String {
			out = append(out, v.String())
		}
	}
	return out
}

// StoredStrings reads a stored string array, keeping the string elements and
// skipping any other, so a row another writer filled still lists.
func StoredStrings(raw string) []string { return decodeStrings(raw) }

// StoredStringsValue writes a stored string array, the form StoredStrings reads.
func StoredStringsValue(list []string) string { return encodeStrings(list) }

func encodeStrings(list []string) string {
	b := []byte("[")
	for i, v := range list {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, document.Encode(dialect.StripNUL(v))...)
	}
	return string(append(b, ']'))
}

// DisabledModels lists the models switched off for a provider.
func (r *KVRepo) DisabledModels(ctx context.Context, provider string) ([]string, error) {
	raw, ok, err := r.Get(ctx, ScopeDisabledModels, provider)
	if err != nil || !ok {
		return []string{}, err
	}
	return decodeStrings(raw), nil
}

// ResponseCacheKeys is the response-cache switch of every key that has one, read
// once, for a list that would otherwise read a row per key. The same rule
// applies: anything but a JSON true is off.
func (r *KVRepo) ResponseCacheKeys(ctx context.Context) (map[string]bool, error) {
	rows, err := r.List(ctx, ScopeResponseCache)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(rows))
	for id, raw := range rows {
		out[id] = gjson.Get(raw, "enabled").Type == gjson.True
	}
	return out, nil
}

// ResponseCacheEnabled reports whether the API key may use the response cache.
// A missing row, a value that is not an object and anything but a JSON true are
// off, so a bad row can only switch the feature off.
func (r *KVRepo) ResponseCacheEnabled(ctx context.Context, keyID string) (bool, error) {
	raw, ok, err := r.Get(ctx, ScopeResponseCache, keyID)
	if err != nil || !ok {
		return false, err
	}
	v := gjson.Get(raw, "enabled")
	return v.Type == gjson.True, nil
}
