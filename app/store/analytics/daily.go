package analytics

import (
	"context"
	"time"

	contractsdb "github.com/goravel/framework/contracts/database/db"
)

const dailyZoneKey = "dailyZone"

// zoneFingerprint names the server's zone by its offsets in winter and summer,
// which tells two zones apart without a name: the process clock is always
// called Local. It fits the integer a meta row holds.
func zoneFingerprint() int64 {
	_, jan := time.Date(2024, time.January, 1, 12, 0, 0, 0, time.Local).Zone()
	_, jul := time.Date(2024, time.July, 1, 12, 0, 0, 0, time.Local).Zone()
	return int64(jan/60)*100000 + int64(jul/60)
}

type usageRow struct {
	ID           int64   `db:"id"`
	TS           int64   `db:"ts"`
	Provider     string  `db:"provider"`
	Model        string  `db:"model"`
	ConnectionID string  `db:"connectionId"`
	APIKeyID     string  `db:"apiKeyId"`
	Endpoint     string  `db:"endpoint"`
	Status       int     `db:"status"`
	Prompt       int64   `db:"promptTokens"`
	Completion   int64   `db:"completionTokens"`
	Cached       int64   `db:"cachedTokens"`
	CacheWrite   int64   `db:"cacheWriteTokens"`
	Reasoning    int64   `db:"reasoningTokens"`
	Cost         float64 `db:"cost"`
}

const dailyReadBatch = 5000

// rebuildDailyFrom cuts the daily rollup again at local midnights from the local
// day that holds from: every request from that day's midnight on is read back
// and summed, and every daily row from the first of those days on is replaced.
// Days before it stay as they were, because their requests may already be
// pruned.
func (s *Store) rebuildDailyFrom(tx contractsdb.Tx, from int64) error {
	lo := dayBucket(time.UnixMilli(from))
	if err := tx.Statement(s.q(`DELETE FROM "rollupDaily" WHERE "bucket" >= ?`), lo); err != nil {
		return err
	}
	var rows []row
	var after int64
	for {
		var batch []usageRow
		err := tx.Select(&batch, s.q(`SELECT "id","ts","provider","model","connectionId","apiKeyId","endpoint","status","promptTokens","completionTokens","cachedTokens","cacheWriteTokens","reasoningTokens","cost" FROM "requests" WHERE "ts" >= ? AND "id" > ? ORDER BY "id" LIMIT ?`), lo, after, dailyReadBatch)
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			break
		}
		after = batch[len(batch)-1].ID
		for _, r := range batch {
			rows = append(rows, row{Record: Record{
				Time: time.UnixMilli(r.TS), Provider: r.Provider, Model: r.Model, ConnectionID: r.ConnectionID,
				APIKeyID: r.APIKeyID, Endpoint: r.Endpoint, Status: r.Status, PromptTokens: r.Prompt,
				CompletionTokens: r.Completion, CachedTokens: r.Cached, CacheWriteTokens: r.CacheWrite,
				ReasoningTokens: r.Reasoning, Cost: r.Cost,
			}})
		}
		// Fold a full batch at a time, so the rows read never pile up.
		if len(rows) >= dailyReadBatch*4 {
			if err := s.upsertDaily(tx, rows); err != nil {
				return err
			}
			rows = rows[:0]
		}
	}
	return s.upsertDaily(tx, rows)
}

func (s *Store) upsertDaily(tx contractsdb.Tx, rows []row) error {
	sums := aggregate(rows, dayBucket)
	sql := s.q(rollupUpsertSQL("rollupDaily"))
	for _, k := range sortedRollupKeys(sums) {
		v := sums[k]
		if err := tx.Statement(sql, k.bucket, k.provider, k.model, k.connectionID, k.apiKeyID, k.endpoint,
			v.requests, v.errors, v.prompt, v.completion, v.cached, v.cacheWrite, v.reasoning, v.cost); err != nil {
			return err
		}
	}
	return nil
}

// RebuildDailyForZone cuts the daily rollup at the server's local midnights when
// it was last cut in another zone, and reports whether it did. A database that
// was never cut by this version is rebuilt once. Days whose requests were pruned
// keep the buckets they had.
func (s *Store) RebuildDailyForZone(ctx context.Context) (bool, error) {
	fp := zoneFingerprint()
	rebuilt := false
	err := s.Tx(ctx, func(tx contractsdb.Tx) error {
		var have []int64
		if err := tx.Select(&have, s.q(`SELECT "value" FROM "meta" WHERE "key" = ?`), dailyZoneKey); err != nil {
			return err
		}
		if len(have) > 0 && have[0] == fp {
			return nil
		}
		var first []int64
		if err := tx.Select(&first, `SELECT COALESCE(MIN("ts"),0) FROM "requests"`); err != nil {
			return err
		}
		if len(first) > 0 && first[0] > 0 {
			if err := s.rebuildDailyFrom(tx, first[0]); err != nil {
				return err
			}
			rebuilt = true
		}
		return tx.Statement(s.q(`INSERT INTO "meta"("key","value") VALUES(?,?) ON CONFLICT("key") DO UPDATE SET "value" = excluded."value"`), dailyZoneKey, fp)
	})
	if err != nil {
		return false, err
	}
	return rebuilt, nil
}
