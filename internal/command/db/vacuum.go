package db

import (
	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/store/data"
)

// Vacuum rebuilds the database file to return free pages.
type Vacuum struct{ R *command.DatabaseRuntime }

func (c *Vacuum) Run(ctx command.Console) error {
	if err := c.R.Confirm(ctx, "vacuum", "Rebuild the database file? The server must not be running. [y/N]"); err != nil {
		return err
	}
	h, err := c.R.Open(ctx, data.ModeWrite)
	if err != nil {
		return err
	}
	if err := c.R.WithLock(h.DataDir, func() error {
		if err := h.Store.Vacuum(ctx); err != nil {
			return err
		}
		// The rebuilt pages sit in the WAL until a checkpoint folds them in.
		return h.Store.Checkpoint(ctx)
	}); err != nil {
		return err
	}
	ctx.Line("database vacuumed")
	return nil
}
