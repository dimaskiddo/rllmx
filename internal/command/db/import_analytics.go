package db

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/store/analytics"
	"github.com/dimaskiddo/rllmx/internal/store/data"
	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// ImportAnalytics moves the usage history of a legacy database into the
// analytics store.
type ImportAnalytics struct{ R *command.DatabaseRuntime }

func (c *ImportAnalytics) Run(ctx command.Console) error {
	dropOld := ctx.OptionBool("drop-old")
	if dropOld && !c.R.Terminal() {
		return errors.New("--drop-old needs a terminal to confirm; run it in a terminal")
	}
	h, err := c.R.Analytics(ctx)
	if err != nil {
		return err
	}
	src := ctx.Option("from")
	if src == "" {
		src = h.Source
	}
	if src == "" {
		return errors.New("db: no source database; pass --from")
	}
	if info, err := os.Stat(src); err != nil || info.IsDir() {
		return fmt.Errorf("db: source database %s", filepath.Base(src))
	}
	return c.R.WithLock(h.DataDir, func() error { return c.importInto(ctx, h, src, dropOld) })
}

// importInto reads the source and verifies what landed. The caller holds the
// lock and has already removed its work folder.
func (c *ImportAnalytics) importInto(ctx command.Console, h *command.AnalyticsHandle, src string, dropOld bool) error {
	cleanup, err := command.TakeWorkDir(h.DataDir)
	if err != nil {
		return err
	}
	defer cleanup()
	opt := analytics.ImportOptions{WorkDir: command.ImportWorkDir(h.DataDir)}
	if h.Keys != nil {
		opt.OpenKey = h.Keys.OpenAPIKey
	}
	rep, err := h.Store.ImportUsage(ctx, src, opt)
	if err != nil {
		return err
	}
	ctx.Line(fmt.Sprintf("read %d rows: %d new, %d already imported, %d unreadable", rep.Rows, rep.Inserted, rep.Skipped, rep.Invalid))
	if rep.Invalid > 0 {
		ctx.Line("rows with an unreadable timestamp were skipped; the old tables are kept")
	}
	if err := rep.Verify(); err != nil {
		return err
	}
	ctx.Line(fmt.Sprintf("verified: %d rows, %d prompt tokens, %d completion tokens, cost %.6f",
		rep.Imported.Rows, rep.Imported.PromptTokens, rep.Imported.CompletionTokens, rep.Imported.Cost))
	if !dropOld {
		return nil
	}
	if rep.Invalid > 0 {
		return errors.New("not dropping the old tables: some rows could not be imported")
	}
	return c.dropOld(ctx, h, src)
}

// dropOld removes the three legacy usage tables after a backup. The word DROP
// is typed: the old program can still open the file, but its usage is gone.
func (c *ImportAnalytics) dropOld(ctx command.Console, h *command.AnalyticsHandle, src string) error {
	ctx.Line("This drops usageHistory, usageDaily and requestDetails from " + src + ".")
	ctx.Line("The legacy program can still open the file but loses all of its usage history.")
	answer, err := ctx.Ask("Type DROP to continue")
	if err != nil || strings.TrimSpace(answer) != "DROP" {
		return errors.New("cancelled")
	}
	file, err := c.backupSource(ctx, h, src)
	if err != nil {
		return fmt.Errorf("backup before dropping failed, nothing was dropped: %w", err)
	}
	ctx.Line("backup written: " + file)
	if err := h.Store.DropLegacyTables(ctx, src, "DROP"); err != nil {
		return err
	}
	ctx.Line("old usage tables dropped; run rllmx db:vacuum to reclaim the space")
	return nil
}

// backupSource copies the legacy source into the data directory's backups
// folder through the same store code the automatic backups use.
func (c *ImportAnalytics) backupSource(ctx command.Console, h *command.AnalyticsHandle, src string) (string, error) {
	conn, err := h.OpenSource(src)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()
	store, err := repository.New(repository.Options{
		DB: conn.DB, Log: h.Log, Dialect: dialect.SQLite,
		BackupDir: data.BackupDir(h.DataDir),
	})
	if err != nil {
		return "", err
	}
	dir := data.BackupDir(h.DataDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return store.Backup(ctx, dir, "before-drop")
}
