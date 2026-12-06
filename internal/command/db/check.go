package db

import (
	"errors"

	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/store/data"
)

// Check runs the integrity check and the schema comparison.
type Check struct{ R *command.DatabaseRuntime }

func (c *Check) Run(ctx command.Console) error {
	h, err := c.R.Open(ctx, data.ModeRead)
	if err != nil {
		return err
	}
	rep, err := h.Store.Check(ctx)
	if err != nil {
		return err
	}
	if rep.OK() {
		ctx.Line("database ok")
		return nil
	}
	if rep.Integrity != "ok" {
		ctx.Line("integrity check failed: " + rep.Integrity)
	}
	for _, p := range rep.Problems {
		ctx.Line("schema: " + p)
	}
	return errors.New("database check found problems")
}
