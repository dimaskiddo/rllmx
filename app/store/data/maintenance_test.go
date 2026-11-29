package data

import (
	"context"
	"strings"
	"testing"
	"time"

	"rllmx/app/platform/settings"
	"rllmx/app/store/analytics"
	"rllmx/app/store/dialect"
	"rllmx/app/store/repository"
	"rllmx/tests"
	"rllmx/tests/store"
)

func testCrons() Crons {
	return Crons{
		Housekeeping: settings.DefaultHousekeeping,
		Retention:    settings.DefaultRetention,
		Vacuum:       "@daily",
	}
}

func TestTheMainJobsFollowTheirCrons(t *testing.T) {
	jobs := MainJobs(func() *repository.Store { return nil }, testCrons(), true)
	names := map[string]Job{}
	for _, j := range jobs {
		names[j.Name] = j
	}
	for _, want := range []string{"optimize", "checkpoint", "analyze", "incremental-vacuum"} {
		j, ok := names[want]
		if !ok {
			t.Errorf("job %s missing", want)
			continue
		}
		if j.Cron != settings.DefaultHousekeeping || j.Offset <= 0 || j.BeforeServe || j.Run == nil {
			t.Errorf("job %s does not follow the housekeeping cron: %+v", want, j)
		}
	}
	if v, ok := names["vacuum"]; !ok || v.Cron != "@daily" || !v.BeforeServe || v.Offset <= 0 || v.Run == nil {
		t.Errorf("the vacuum job must run before serving, on its own cron, clear of the others: %+v", v)
	}
	if names["optimize"].Offset == names["checkpoint"].Offset {
		t.Error("the two jobs share a schedule but must not start together")
	}
}

func TestTheVacuumJobIsSQLiteOnly(t *testing.T) {
	for _, j := range MainJobs(func() *repository.Store { return nil }, testCrons(), false) {
		if j.Name == "vacuum" {
			t.Fatal("PostgreSQL has autovacuum and two instances would repeat the work")
		}
	}
}

func TestAnEmptyVacuumCronRegistersNoEvent(t *testing.T) {
	c := testCrons()
	c.Vacuum = ""
	for _, j := range MainJobs(func() *repository.Store { return nil }, c, true) {
		if j.Name == "vacuum" && j.Cron != "" {
			t.Fatalf("vacuum cron = %q", j.Cron)
		}
	}
}

func TestTheMainStoreJobsRunAndLeaveTheDataAlone(t *testing.T) {
	s := store.Migrated(t)
	if err := s.Settings().Patch(context.Background(), map[string]string{"marker": `"present"`}); err != nil {
		t.Fatal(err)
	}
	for _, j := range MainJobs(func() *repository.Store { return s.Store }, testCrons(), true) {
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

func newAnalytics(t *testing.T) *analytics.Store {
	t.Helper()
	sq := tests.NewSQLite(t)
	s, err := analytics.Open(context.Background(), analytics.Options{
		DB: sq.DB, Schema: sq.Schema, Log: sq.Log, Dialect: dialect.SQLite,
		File: sq.File, Version: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	return s
}

func TestTheAnalyticsJobsCoverBothSchedulesAndStartApart(t *testing.T) {
	s := newAnalytics(t)
	jobs := AnalyticsJobs(func() *analytics.Store { return s }, func() int { return 90 }, testCrons(), &tests.Log{})
	names := map[string]Job{}
	offsets := map[time.Duration]bool{}
	for _, j := range jobs {
		names[j.Name] = j
		if j.Cron == "" || j.Run == nil || j.Offset <= 0 {
			t.Errorf("job %s is incomplete: %+v", j.Name, j)
		}
		if offsets[j.Offset] {
			t.Errorf("two jobs start at the same offset: %s", j.Offset)
		}
		offsets[j.Offset] = true
	}
	for _, want := range []string{"analytics-optimize", "analytics-checkpoint", "analytics-prune", "analytics-analyze"} {
		if _, ok := names[want]; !ok {
			t.Errorf("job %s missing", want)
		}
	}
	if names["analytics-prune"].Cron != names["analytics-analyze"].Cron {
		t.Error("prune and analyze belong on the retention schedule")
	}
	if names["analytics-optimize"].Cron != settings.DefaultHousekeeping || names["analytics-checkpoint"].Cron != settings.DefaultHousekeeping {
		t.Error("optimize and checkpoint belong on the housekeeping schedule")
	}
}

func TestTheAnalyticsJobsRunOnAnOpenStore(t *testing.T) {
	s := newAnalytics(t)
	w := s.NewWriter(analytics.WriterOptions{})
	w.Enqueue(analytics.Record{Model: "m"})
	if err := w.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, j := range AnalyticsJobs(func() *analytics.Store { return s }, func() int { return 90 }, testCrons(), &tests.Log{}) {
		if err := j.Run(context.Background()); err != nil {
			t.Errorf("%s: %v", j.Name, err)
		}
	}
}

func TestThePruneJobReadsItsRetentionWhenItRuns(t *testing.T) {
	s := newAnalytics(t)
	days := 90
	jobs := AnalyticsJobs(func() *analytics.Store { return s }, func() int { return days }, testCrons(), &tests.Log{})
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
	s := newAnalytics(t)
	w := s.NewWriter(analytics.WriterOptions{})
	w.Enqueue(analytics.Record{Time: time.Now().AddDate(0, 0, -200), Provider: "p", Model: "old"})
	if err := w.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	l := &tests.Log{}
	for _, j := range AnalyticsJobs(func() *analytics.Store { return s }, func() int { return 90 }, testCrons(), l) {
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

func TestAnAnalyticsJobStopsWhenItsContextEnds(t *testing.T) {
	s := newAnalytics(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, j := range AnalyticsJobs(func() *analytics.Store { return s }, func() int { return 90 }, testCrons(), &tests.Log{}) {
		if err := j.Run(ctx); err == nil {
			t.Errorf("%s ran on a cancelled context", j.Name)
		}
	}
}

func TestTheAnalyticsJobsDoNothingBeforeTheStoreIsOpen(t *testing.T) {
	for _, j := range AnalyticsJobs(func() *analytics.Store { return nil }, func() int { return 90 }, testCrons(), &tests.Log{}) {
		if err := j.Run(context.Background()); err != nil {
			t.Errorf("%s with no store: %v", j.Name, err)
		}
	}
}
