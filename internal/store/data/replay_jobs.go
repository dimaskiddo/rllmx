package data

import (
	"context"
	"time"

	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// ReplayJobs is the daily prune of the saved replay entries. It runs on
// PostgreSQL too, where the table is shared and the prune is idempotent.
func ReplayJobs(store func() *repository.Store, c Crons) []Job {
	return []Job{{Name: "replay-prune", Cron: c.Retention, Offset: 5 * time.Minute, Run: func(ctx context.Context) error {
		s := store()
		if s == nil {
			return nil
		}
		return s.Replay().Prune(ctx, repository.ReplayMaxRows, repository.ReplayMaxBytes)
	}}}
}
