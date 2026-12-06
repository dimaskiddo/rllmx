package analytics

import (
	"context"
	"testing"
	"time"
)

// inZone runs a test with the server clock in another zone, as a host outside
// UTC would.
func inZone(t *testing.T, name string, secs int) {
	t.Helper()
	prev := time.Local
	time.Local = time.FixedZone(name, secs)
	t.Cleanup(func() { time.Local = prev })
}

func dailyBuckets(t *testing.T, s *testStore) map[int64]int64 {
	t.Helper()
	var rows []struct {
		Bucket   int64 `db:"bucket"`
		Requests int64 `db:"requests"`
	}
	if err := s.db.Select(&rows, `SELECT "bucket", SUM("requests") AS "requests" FROM "rollupDaily" GROUP BY "bucket"`); err != nil {
		t.Fatal(err)
	}
	out := map[int64]int64{}
	for _, r := range rows {
		out[r.Bucket] = r.Requests
	}
	return out
}

// An imported day lands on the local midnight a live write of the same instant
// would use, east and west of UTC.
func TestAnImportedDayIsCutAtLocalMidnightLikeALiveOne(t *testing.T) {
	for name, secs := range map[string]int{"east": 7 * 3600, "west": -5 * 3600} {
		t.Run(name, func(t *testing.T) {
			inZone(t, name, secs)
			src := buildLegacy(t, sampleRows(150), legacyKeys)
			s := newStore(t)
			if _, err := s.ImportUsage(context.Background(), src, ImportOptions{BatchSize: 25}); err != nil {
				t.Fatal(err)
			}
			want := map[int64]int64{}
			var times []struct {
				TS int64 `db:"ts"`
			}
			if err := s.db.Select(&times, `SELECT "ts" FROM "requests"`); err != nil {
				t.Fatal(err)
			}
			for _, r := range times {
				want[dayBucket(time.UnixMilli(r.TS))]++
			}
			got := dailyBuckets(t, s)
			if len(got) != len(want) {
				t.Fatalf("daily buckets %v, want %v", got, want)
			}
			for b, n := range want {
				if got[b] != n {
					t.Fatalf("bucket %d holds %d, want %d (%v)", b, got[b], n, got)
				}
			}
		})
	}
}

// Hourly rollups stay on UTC hours; only the daily table follows the zone.
func TestTheImportKeepsHourlyBucketsOnUTCHours(t *testing.T) {
	inZone(t, "east", 7*3600)
	src := buildLegacy(t, sampleRows(40), legacyKeys)
	s := newStore(t)
	if _, err := s.ImportUsage(context.Background(), src, ImportOptions{BatchSize: 25}); err != nil {
		t.Fatal(err)
	}
	var bad []int64
	if err := s.db.Select(&bad, `SELECT "bucket" FROM "rollupHourly" WHERE "bucket" % 3600000 <> 0`); err != nil {
		t.Fatal(err)
	}
	if len(bad) != 0 {
		t.Fatalf("hourly buckets off the hour: %v", bad)
	}
}

// A database whose daily rows were cut at the old zone is cut again at the
// current one, once, and the sums do not move.
func TestTheDailyRollupIsRebuiltOnceWhenTheZoneChanges(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	seed(t, s, 60, time.Date(2026, 3, 14, 10, 30, 0, 0, time.UTC), 37*time.Minute)

	before := dailyBuckets(t, s)
	var total int64
	for _, n := range before {
		total += n
	}

	inZone(t, "east", 7*3600)
	n, err := s.RebuildDailyForZone(ctx)
	if err != nil || !n {
		t.Fatalf("rebuilt=%v err=%v, want a rebuild after a zone change", n, err)
	}
	after := dailyBuckets(t, s)
	var sum int64
	for b, c := range after {
		if b != dayBucket(time.UnixMilli(b)) {
			t.Fatalf("bucket %d is not a local midnight", b)
		}
		sum += c
	}
	if sum != total {
		t.Fatalf("the rebuild moved the total: %d -> %d", total, sum)
	}
	if again, err := s.RebuildDailyForZone(ctx); err != nil || again {
		t.Fatalf("a second start rebuilt again (%v, %v)", again, err)
	}

	inZone(t, "west", -5*3600)
	if again, err := s.RebuildDailyForZone(ctx); err != nil || !again {
		t.Fatalf("a zone change did not rebuild (%v, %v)", again, err)
	}
}
