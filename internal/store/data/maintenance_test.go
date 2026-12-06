package data

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/internal/store/analytics"
	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/store"
)

func testCrons() Crons {
	return Crons{
		Housekeeping: settings.DefaultHousekeeping,
		Retention:    settings.DefaultRetention,
	}
}

func TestTheMainJobsShareTheHousekeepingCron(t *testing.T) {
	jobs := MainJobs(func() *repository.Store { return nil }, testCrons(), true)
	names := map[string]Job{}
	for _, j := range jobs {
		names[j.Name] = j
		if j.Cron != settings.DefaultHousekeeping || j.Run == nil {
			t.Errorf("job %s does not follow the housekeeping cron: %+v", j.Name, j)
		}
	}
	if _, ok := names["housekeeping"]; !ok {
		t.Error("the housekeeping job is missing")
	}
	v, ok := names["vacuum"]
	if !ok {
		t.Fatal("the vacuum job is missing")
	}
	if !v.SkipStartup {
		t.Error("the vacuum must wait for its cron, not rewrite the file at every start")
	}
	if v.Offset >= names["housekeeping"].Offset {
		t.Error("the vacuum runs before the statistics pass, not after it")
	}
}

func TestTheMainUpkeepIsSQLiteOnly(t *testing.T) {
	if jobs := MainJobs(func() *repository.Store { return nil }, testCrons(), false); len(jobs) != 0 {
		t.Fatalf("PostgreSQL keeps its own statistics through autovacuum, got %v", jobs)
	}
}

// The statistics step is one PRAGMA optimize, so a quiet file takes no write:
// a second run must leave the WAL byte for byte as the first left it. A bare
// ANALYZE beside it rewrites sqlite_stat1 every night.
func TestTheNightlyUpkeepWritesNothingToAQuietFile(t *testing.T) {
	tests.RequireSQLite(t)
	s := store.Migrated(t)
	ctx := context.Background()
	house := Job{}
	for _, j := range MainJobs(func() *repository.Store { return s.Store }, testCrons(), true) {
		if j.Name == "housekeeping" {
			house = j
		}
	}
	if house.Run == nil {
		t.Fatal("the housekeeping job is missing")
	}
	if err := house.Run(ctx); err != nil {
		t.Fatal(err)
	}
	first := walDigest(t, s.SQ.File+"-wal")
	if err := house.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if second := walDigest(t, s.SQ.File+"-wal"); second != first {
		t.Fatal("the second housekeeping run wrote to the WAL; the statistics step is not a no-op on a quiet file")
	}
}

func walDigest(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "absent"
	}
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func TestTheHousekeepingJobLeavesTheDataAlone(t *testing.T) {
	s := store.Migrated(t)
	if err := s.Settings().Patch(context.Background(), map[string]string{"marker": `"present"`}); err != nil {
		t.Fatal(err)
	}
	for _, j := range MainJobs(func() *repository.Store { return s.Store }, testCrons(), true) {
		if j.Name == "vacuum" {
			continue
		}
		if err := j.Run(context.Background()); err != nil {
			t.Errorf("%s: %v", j.Name, err)
		}
	}
	doc, err := s.Settings().Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := doc.GetString("marker"); v != "present" {
		t.Fatalf("maintenance changed the data: %s", doc.String())
	}
}

func TestAMainJobStopsWhenItsContextEnds(t *testing.T) {
	s := store.Migrated(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, j := range MainJobs(func() *repository.Store { return s.Store }, testCrons(), true) {
		if err := j.Run(ctx); err == nil {
			t.Errorf("%s ran on a cancelled context", j.Name)
		}
	}
}

func TestTheMainJobsDoNothingBeforeTheStoreIsOpen(t *testing.T) {
	for _, j := range MainJobs(func() *repository.Store { return nil }, testCrons(), true) {
		if err := j.Run(context.Background()); err != nil {
			t.Errorf("%s with no store: %v", j.Name, err)
		}
	}
}

// analyticsQuery is the connection the analytics file is opened with: the same
// pragmas the sqlite_analytics connection sets, so a test file can return free
// pages the way production does.
const analyticsQuery = "_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=auto_vacuum(2)" +
	"&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=secure_delete(FAST)"

func newAnalytics(t *testing.T) (*analytics.Store, *tests.Conn) {
	t.Helper()
	sq := tests.OpenSQLiteWithQuery(t, filepath.Join(t.TempDir(), "analytics.sqlite"), analyticsQuery)
	s, err := analytics.Open(context.Background(), analytics.Options{
		DB: sq.DB, Log: sq.Log, Dialect: dialect.SQLite,
		File: sq.File, Version: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	return s, sq
}

func TestTheAnalyticsJobsCoverBothSchedules(t *testing.T) {
	s, _ := newAnalytics(t)
	jobs := AnalyticsJobs(func() *analytics.Store { return s }, func() int { return 90 }, testCrons(), &tests.Log{}, true)
	names := map[string]Job{}
	for _, j := range jobs {
		names[j.Name] = j
		if j.Cron == "" || j.Run == nil {
			t.Errorf("job %s is incomplete: %+v", j.Name, j)
		}
	}
	house, ok := names["analytics-housekeeping"]
	if !ok || house.Cron != settings.DefaultHousekeeping {
		t.Error("the usage upkeep belongs on the housekeeping schedule")
	}
	prune, ok := names["analytics-prune"]
	if !ok || prune.Cron != settings.DefaultRetention {
		t.Error("the prune belongs on the retention schedule")
	}
	if !prune.SkipStartup {
		t.Error("a restart must not run the retention delete")
	}
}

func TestTheAnalyticsUpkeepIsSQLiteOnly(t *testing.T) {
	jobs := AnalyticsJobs(func() *analytics.Store { return nil }, func() int { return 90 }, testCrons(), &tests.Log{}, false)
	if len(jobs) != 1 || jobs[0].Name != "analytics-prune" {
		t.Fatalf("PostgreSQL has nothing to optimize on a schedule, got %v", jobs)
	}
}

func TestTheAnalyticsJobsRunOnAnOpenStore(t *testing.T) {
	s, _ := newAnalytics(t)
	w := s.NewWriter(analytics.WriterOptions{})
	w.Enqueue(analytics.Record{Model: "m"})
	if err := w.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, j := range AnalyticsJobs(func() *analytics.Store { return s }, func() int { return 90 }, testCrons(), &tests.Log{}, true) {
		if err := j.Run(context.Background()); err != nil {
			t.Errorf("%s: %v", j.Name, err)
		}
	}
}

func TestThePruneJobReadsItsRetentionWhenItRuns(t *testing.T) {
	s, _ := newAnalytics(t)
	days := 90
	jobs := AnalyticsJobs(func() *analytics.Store { return s }, func() int { return days }, testCrons(), &tests.Log{}, true)
	days = 0
	for _, j := range jobs {
		if j.Name != "analytics-prune" {
			continue
		}
		if err := j.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	days = 90
	for _, j := range jobs {
		if j.Name == "analytics-prune" {
			if err := j.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestThePruneJobLogsWhatItDeleted(t *testing.T) {
	s, _ := newAnalytics(t)
	w := s.NewWriter(analytics.WriterOptions{})
	w.Enqueue(analytics.Record{Time: time.Now().AddDate(0, 0, -200), Provider: "p", Model: "old"})
	if err := w.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	l := &tests.Log{}
	for _, j := range AnalyticsJobs(func() *analytics.Store { return s }, func() int { return 90 }, testCrons(), l, true) {
		if j.Name != "analytics-prune" {
			continue
		}
		if err := j.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	found := false
	for _, line := range l.Lines() {
		found = found || (strings.Contains(line, "deleted=1") && strings.Contains(line, "retention_days=90"))
	}
	if !found {
		t.Fatalf("the prune did not log what it removed: %v", l.Lines())
	}
}

// A daily prune frees a handful of rows and the next day's inserts reuse those
// pages, so returning them would shrink and grow the file every night for
// nothing. A delete that removes most of the file still returns its pages.
func TestThePruneReturnsPagesOnlyWhenTheFileIsMostlyFree(t *testing.T) {
	fill := func(t *testing.T, s *analytics.Store, old int) {
		t.Helper()
		w := s.NewWriter(analytics.WriterOptions{})
		for range 2000 {
			w.Enqueue(analytics.Record{Time: time.Now().Add(-time.Hour), Provider: "p", Model: "current"})
		}
		for range old {
			w.Enqueue(analytics.Record{Time: time.Now().AddDate(0, 0, -200), Provider: "p", Model: "old"})
		}
		if err := w.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	prune := func(t *testing.T, s *analytics.Store) {
		t.Helper()
		for _, j := range AnalyticsJobs(func() *analytics.Store { return s }, func() int { return 90 }, testCrons(), &tests.Log{}, true) {
			if j.Name == "analytics-prune" {
				if err := j.Run(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := s.Checkpoint(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	grown := func(t *testing.T, s *analytics.Store, sq *tests.Conn) int64 {
		t.Helper()
		if err := s.Checkpoint(context.Background()); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(sq.File)
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}

	t.Run("a day of rows", func(t *testing.T) {
		s, sq := newAnalytics(t)
		fill(t, s, 1)
		before := grown(t, s, sq)
		prune(t, s)
		if after := grown(t, s, sq); after < before {
			t.Fatalf("the file shrank from %d to %d after one old row was pruned", before, after)
		}
	})
	t.Run("most of the rows", func(t *testing.T) {
		s, sq := newAnalytics(t)
		fill(t, s, 2000)
		before := grown(t, s, sq)
		prune(t, s)
		if after := grown(t, s, sq); after >= before {
			t.Fatalf("the file stayed at %d bytes after most of it was pruned", after)
		}
	})
}

func TestAnAnalyticsJobStopsWhenItsContextEnds(t *testing.T) {
	s, _ := newAnalytics(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, j := range AnalyticsJobs(func() *analytics.Store { return s }, func() int { return 90 }, testCrons(), &tests.Log{}, true) {
		if err := j.Run(ctx); err == nil {
			t.Errorf("%s ran on a cancelled context", j.Name)
		}
	}
}

func TestTheAnalyticsJobsDoNothingBeforeTheStoreIsOpen(t *testing.T) {
	for _, j := range AnalyticsJobs(func() *analytics.Store { return nil }, func() int { return 90 }, testCrons(), &tests.Log{}, true) {
		if err := j.Run(context.Background()); err != nil {
			t.Errorf("%s with no store: %v", j.Name, err)
		}
	}
}
