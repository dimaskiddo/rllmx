package data

import (
	"context"
	"time"

	"github.com/goravel/framework/contracts/log"

	"rllmx/app/store/analytics"
	"rllmx/app/store/repository"
)

// Crons are the validated schedules, one per group of jobs.
type Crons struct {
	Housekeeping string
	Retention    string
	// Vacuum schedules the full vacuum. The settings layer always supplies one;
	// an empty value would leave it to the start-up pass.
	Vacuum string
}

// MainJobs is the upkeep of the configuration database: optimize, checkpoint,
// refresh statistics and, on a file built incremental, return free pages, plus
// the daily full vacuum. The main file's auto_vacuum is never changed; the
// vacuum job rebuilds the file on its own cron, and it always runs once at
// start. Each job starts a little after the hour, the second one later than the
// first, because the Schedule facade has no jitter. The jobs are declared
// before the store is open, so they ask for it when they run; with no store yet
// they do nothing.
func MainJobs(store func() *repository.Store, c Crons, sqlite bool) []Job {
	on := func(do func(context.Context, *repository.Store) error) func(context.Context) error {
		return func(ctx context.Context) error {
			s := store()
			if s == nil {
				return nil
			}
			return do(ctx, s)
		}
	}
	jobs := []Job{
		{Name: "optimize", Cron: c.Housekeeping, Offset: 7 * time.Minute, Run: on(func(ctx context.Context, s *repository.Store) error {
			return s.Optimize(ctx)
		})},
		{Name: "checkpoint", Cron: c.Housekeeping, Offset: 19 * time.Minute, Run: on(func(ctx context.Context, s *repository.Store) error {
			return s.Checkpoint(ctx)
		})},
		{Name: "analyze", Cron: c.Housekeeping, Offset: 13 * time.Minute, Run: on(func(ctx context.Context, s *repository.Store) error {
			return s.Analyze(ctx)
		})},
		{Name: "incremental-vacuum", Cron: c.Housekeeping, Offset: 25 * time.Minute, Run: on(func(ctx context.Context, s *repository.Store) error {
			return s.IncrementalVacuum(ctx)
		})},
	}
	if sqlite {
		// PostgreSQL has autovacuum, and two instances on one database would
		// vacuum the same tables twice. The offset keeps the rebuild clear of
		// the housekeeping jobs of the same hour.
		jobs = append(jobs, Job{Name: "vacuum", Cron: c.Vacuum, Offset: 3 * time.Minute, BeforeServe: true, Run: on(func(ctx context.Context, s *repository.Store) error {
			return s.Vacuum(ctx)
		})})
	}
	return jobs
}

// AnalyticsJobs is the upkeep of the usage store: the same optimize and
// checkpoint on its own file, and the daily retention pass. Retention is read
// on every run, from ANALYTICS_RETENTION_DAYS.
func AnalyticsJobs(store func() *analytics.Store, retention func() int, c Crons, l log.Log) []Job {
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
	return []Job{
		{Name: "analytics-optimize", Cron: c.Housekeeping, Offset: 11 * time.Minute, Run: on(func(ctx context.Context, s *analytics.Store) error {
			return s.Optimize(ctx)
		})},
		{Name: "analytics-checkpoint", Cron: c.Housekeeping, Offset: 23 * time.Minute, Run: on(func(ctx context.Context, s *analytics.Store) error {
			return s.Checkpoint(ctx)
		})},
		{Name: "analytics-prune", Cron: c.Retention, Offset: 9 * time.Minute, Run: on(func(ctx context.Context, s *analytics.Store) error {
			d := days()
			n, err := s.Prune(ctx, time.Now(), d)
			if err != nil {
				return err
			}
			if n > 0 && l != nil {
				l.Infof("maintenance analytics-prune deleted=%d retention_days=%d", n, d)
			}
			return s.IncrementalVacuum(ctx, analytics.VacuumPages)
		})},
		{Name: "analytics-analyze", Cron: c.Retention, Offset: 31 * time.Minute, Run: on(func(ctx context.Context, s *analytics.Store) error {
			return s.Analyze(ctx)
		})},
	}
}
