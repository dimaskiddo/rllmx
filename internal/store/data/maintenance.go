package data

import (
	"context"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/store/analytics"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// Crons are the validated schedules, one per group of jobs.
type Crons struct {
	// Housekeeping times the upkeep of both stores, the conditional vacuum
	// included.
	Housekeeping string
	Retention    string
}

// MainJobs is the upkeep of the configuration database: one nightly optimize
// and the full vacuum, which rewrites the whole file and so runs only when
// enough pages are free. The jobs are declared before the store is open, so
// they ask for it when they run; with no store yet they do nothing.
func MainJobs(store func() *repository.Store, c Crons, sqlite bool) []Job {
	// PostgreSQL keeps its own statistics: autovacuum analyzes and vacuums, and
	// two instances on one database would only repeat the work.
	if !sqlite {
		return nil
	}
	on := func(do func(context.Context, *repository.Store) error) func(context.Context) error {
		return func(ctx context.Context) error {
			s := store()
			if s == nil {
				return nil
			}
			return do(ctx, s)
		}
	}
	// The vacuum runs at the hour and the optimize a quarter later, so the
	// rebuild never shares the file with the statistics pass. Optimize is the
	// whole statistics step: it runs a bounded analyze only on a table whose
	// planner statistics are stale, and a bare ANALYZE beside it would rewrite
	// them every night and drop the fuller histograms a limited scan skips.
	return []Job{
		{Name: "housekeeping", Cron: c.Housekeeping, Offset: 15 * time.Minute, Run: on(func(ctx context.Context, s *repository.Store) error {
			return s.Optimize(ctx)
		})},
		{Name: "vacuum", Cron: c.Housekeeping, SkipStartup: true, Run: on(func(ctx context.Context, s *repository.Store) error {
			fragmented, err := s.Fragmented(ctx)
			if err != nil || !fragmented {
				return err
			}
			return s.Vacuum(ctx)
		})},
	}
}

// AnalyticsJobs is the upkeep of the usage store: the statistics pass on its
// own file in the upkeep window, and the retention prune in its own window.
// Retention is read on every run, from ANALYTICS_RETENTION_DAYS. An SQLite file
// also returns free pages, but only once they are worth the write: a normal
// prune frees a day of rows that the next day's inserts reuse.
func AnalyticsJobs(store func() *analytics.Store, retention func() int, c Crons, l redactor.Log, sqlite bool) []Job {
	on := func(do func(context.Context, *analytics.Store) error) func(context.Context) error {
		return func(ctx context.Context) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			s := store()
			if s == nil {
				return nil
			}
			return do(ctx, s)
		}
	}
	days := func() int {
		if retention == nil {
			return 0
		}
		return retention()
	}
	var jobs []Job
	if sqlite {
		jobs = append(jobs, Job{Name: "analytics-housekeeping", Cron: c.Housekeeping, Offset: 30 * time.Minute, Run: on(func(ctx context.Context, s *analytics.Store) error {
			return s.Optimize(ctx)
		})})
	}
	return append(jobs, Job{Name: "analytics-prune", Cron: c.Retention, Offset: 9 * time.Minute, SkipStartup: true, Run: on(func(ctx context.Context, s *analytics.Store) error {
		d := days()
		n, err := s.Prune(ctx, time.Now(), d)
		if err != nil {
			return err
		}
		if n > 0 && l != nil {
			l.Infof("maintenance analytics-prune deleted=%d retention_days=%d", n, d)
		}
		fragmented, err := s.Fragmented(ctx)
		if err != nil || !fragmented {
			return err
		}
		return s.IncrementalVacuum(ctx, analytics.VacuumPages)
	})})
}
