package db

import (
	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/store/data"
)

// Migrate creates or updates the schema and seals what the server expects.
type Migrate struct{ R *command.DatabaseRuntime }

func (c *Migrate) Run(ctx command.Console) error {
	h, err := c.R.Open(ctx, data.ModeInit)
	if err != nil {
		return err
	}
	return c.R.WithLock(h.DataDir, func() error {
		warns, err := h.Store.Migrate(ctx)
		if err != nil {
			return err
		}
		for _, w := range warns {
			ctx.Line(w)
		}
		ctx.Line("schema is up to date")
		return nil
	})
}
