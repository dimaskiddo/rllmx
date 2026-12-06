package db

import (
	"errors"
	"fmt"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/internal/store/data"
	"github.com/dimaskiddo/rllmx/internal/store/importer"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// ImportConfig seeds an empty database from a legacy one.
type ImportConfig struct{ R *command.DatabaseRuntime }

func (c *ImportConfig) Run(ctx command.Console) error {
	from := ctx.Option("from")
	if from == "" {
		return errors.New("--from is required: a legacy database file or its data directory")
	}
	fc := c.R.Deps()
	if fc.Config == nil || fc.Opener == nil {
		return errors.New("db: the command is not configured")
	}
	cfg := fc.Config.DB
	src, err := repository.ResolveSourceDatabase(from)
	if err != nil {
		return err
	}
	// The lock is held for the whole command, a dry run included, so a server
	// cannot start against the same data directory while the plan is read.
	return c.R.WithLock(cfg.DataDir, func() error {
		cleanup, err := command.TakeWorkDir(cfg.DataDir)
		if err != nil {
			return err
		}
		defer cleanup()
		plan, err := c.plan(ctx, fc, src, cfg.DataDir)
		if err != nil {
			return err
		}
		return c.run(ctx, fc, plan, cfg)
	})
}

// copySkills copies the folders named by --skills-from, after the operator has
// agreed to the import, or lists them on a dry run. A remote source needs the
// operator's allowlist, which is read from an existing database.
func (c *ImportConfig) copySkills(ctx command.Console, cfg *settings.Store) error {
	src := strings.TrimSpace(ctx.Option("skills-from"))
	if src == "" {
		return nil
	}
	var sources []string
	if command.IsRemote(src) {
		h, err := c.R.Open(ctx, data.ModeRead)
		if err != nil {
			return err
		}
		if sources, err = command.ConfiguredSources(ctx, h); err != nil {
			return err
		}
	}
	return command.ImportSkills(ctx, cfg.DataDir, src, "main", sources, ctx.OptionBool("dry-run"))
}

// plan reads the source through a private copy and returns the plan. The copy
// is gone before the destination is opened.
func (c *ImportConfig) plan(ctx command.Console, fc command.Deps, src, dataDir string) (*importer.Plan, error) {
	snap, err := repository.OpenSnapshot(fc.Opener, src, command.ImportWorkDir(dataDir))
	if err != nil {
		return nil, err
	}
	p, err := importer.Read(ctx, snap.DB(), importer.Options{WithSSO: ctx.OptionBool("with-sso")})
	cerr := snap.Close()
	if err != nil {
		return nil, err
	}
	if cerr != nil {
		return nil, cerr
	}
	ctx.Line(p.Report())
	return p, nil
}

// run checks the destination and applies the plan, or stops after the check
// for a dry run. The check comes first on both paths: the skills copy is not
// part of the database transaction, so nothing is copied, and no confirmation is
// asked, for an import that cannot run.
func (c *ImportConfig) run(ctx command.Console, fc command.Deps, plan *importer.Plan, cfg *settings.Store) error {
	if err := c.checkDestination(ctx, fc, cfg); err != nil {
		return err
	}
	if ctx.OptionBool("dry-run") {
		if err := c.copySkills(ctx, cfg); err != nil {
			return err
		}
		ctx.Line("dry run: nothing was written")
		return nil
	}
	if err := c.R.Confirm(ctx, "import-config", "Import this into the destination database? [y/N]"); err != nil {
		return err
	}
	if err := c.copySkills(ctx, cfg); err != nil {
		return err
	}
	h, err := c.R.Open(ctx, data.ModeWrite)
	if err != nil {
		return err
	}
	got, err := importer.Apply(ctx, h.Store, plan)
	if err != nil {
		return err
	}
	if got != plan.Counts() {
		return fmt.Errorf("import wrote %d connections, %d API keys, %d nodes, %d combos, %d kv rows, %d settings but the plan held more",
			got.Connections, got.APIKeys, got.Nodes, got.Combos, got.KV(), got.Settings)
	}
	ctx.Line(fmt.Sprintf("verified: wrote %d connections, %d API keys, %d nodes, %d combos, %d kv rows, %d settings",
		got.Connections, got.APIKeys, got.Nodes, got.Combos, got.KV(), got.Settings))
	return nil
}

// checkDestination refuses a destination that already holds configuration, has
// no schema yet, or is no database at all. It creates nothing: the server's
// start-up leaves a 0-byte file, and that is a file db:migrate has yet to fill.
func (c *ImportConfig) checkDestination(ctx command.Console, fc command.Deps, cfg *settings.Store) error {
	if cfg.Engine == settings.EngineSQLite {
		if err := command.RequireFile(cfg.File, false); err != nil {
			return err
		}
	}
	st, err := command.OpenReadStore(fc, cfg, "")
	if err != nil {
		return err
	}
	populated, err := st.HasConfiguration(ctx)
	if err != nil {
		return err
	}
	if populated {
		return importer.ErrDestinationNotEmpty
	}
	return importer.RequireSchema(ctx, st)
}
