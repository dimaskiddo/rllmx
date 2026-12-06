package db

import (
	"errors"

	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/store/data"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// Backup writes a full copy of the main database.
type Backup struct{ R *command.DatabaseRuntime }

func (c *Backup) Run(ctx command.Console) error {
	h, err := c.R.Open(ctx, data.ModeBackup)
	if err != nil {
		return err
	}
	dir, err := command.OutDir(ctx, h.DataDir)
	if err != nil {
		return err
	}
	file, err := h.Store.Backup(ctx, dir, "manual")
	if errors.Is(err, repository.ErrBackupUnsupported) {
		ctx.Error(err.Error())
		c.R.Exit(2)
		return err
	}
	if err != nil {
		return err
	}
	ctx.Line("backup written: " + file)
	return nil
}
