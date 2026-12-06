package db

import (
	"errors"

	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// ExportPlain writes a copy of the database with every credential in plain
// text, for going back to 9router.
type ExportPlain struct{ R *command.AuthRuntime }

func (c *ExportPlain) Run(ctx command.Console) error {
	h, err := c.R.OpenVerified(ctx, "db:export-plain")
	if err != nil {
		return err
	}
	dir, err := command.OutDir(ctx, h.DataDir)
	if err != nil {
		return err
	}
	if err := c.R.R.Confirm(ctx, "db:export-plain", "Write a copy with every credential in plain text?"); err != nil {
		return err
	}
	file, err := h.Store.ExportPlain(ctx, dir)
	if errors.Is(err, repository.ErrExportUnsupported) {
		ctx.Error(err.Error())
		c.R.R.Exit(2)
		return err
	}
	if err != nil {
		return err
	}
	ctx.Line("plain copy written: " + file)
	ctx.Warning("This copy holds every credential in clear text; keep it private.")
	return nil
}
