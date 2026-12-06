package command

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/term"

	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/internal/store/data"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/internal/store/sqldb"
)

// Deps are the pieces a db command opens the database with, as
// interfaces. The real ones come from bootstrap; a test hands in fakes.
type Deps struct {
	Config *settings.Config
	Log    redactor.Log
	// Connect opens a named store connection.
	Connect func(name string) (sqldb.Conn, error)
	// Opener opens one SQLite file under its own connection name, for a legacy
	// source copy. The provider supplies it; a test may leave it nil.
	Opener repository.Opener
}

// NewDatabaseRuntime is the runtime the registered db commands use. Open reads
// the settings, picks the connection for the mode, and builds a store with no
// migrator except for ModeInit: only the schema command changes the schema, so
// for every other command a database that needs a change is reported as it is.
func NewDatabaseRuntime(f func() Deps, version string) *DatabaseRuntime {
	return &DatabaseRuntime{
		Open: func(ctx context.Context, m data.Mode) (*Handle, error) {
			fc := f()
			cfg := fc.Config.DB
			name := data.Connection(cfg.Engine, m)
			if cfg.Engine == settings.EngineSQLite {
				if err := RequireFile(cfg.File, m == data.ModeInit); err != nil {
					return nil, err
				}
			}
			db, err := fc.Connect(name)
			if err != nil {
				return nil, err
			}
			store, err := data.NewStore(data.Deps{DB: db, Log: fc.Log, Version: version, Open: fc.Opener}, cfg)
			if err != nil {
				return nil, err
			}
			return &Handle{Store: store, DataDir: cfg.DataDir}, nil
		},
		Analytics: func(ctx context.Context) (*AnalyticsHandle, error) {
			fc := f()
			cfg := fc.Config.DB
			h := &AnalyticsHandle{DataDir: cfg.DataDir, Source: cfg.File, Log: fc.Log, Opener: fc.Opener}
			if cfg.Engine == settings.EngineSQLite {
				if err := RequireFile(cfg.File, false); err != nil {
					return nil, err
				}
				// A plain source needs no key opener, and a wrong secret must be
				// reported as that rather than as a key per row.
				keys, err := OpenReadStore(fc, cfg, version)
				if err != nil {
					return nil, err
				}
				if err := keys.Verify(ctx); err != nil {
					return nil, err
				}
				h.Keys = keys
			}
			usage, err := data.OpenAnalytics(ctx, cfg, data.AnalyticsDeps{
				Connect: fc.Connect, Log: fc.Log, Open: fc.Opener, Version: version,
			})
			if err != nil {
				return nil, err
			}
			h.Store = usage
			return h, nil
		},
		Terminal: func() bool { return term.IsTerminal(int(os.Stdin.Fd())) },
		Deps:     f,
	}
}

// OpenReadStore builds the configuration store over the read-only connection,
// the one a command consults for a sealed key or to see what a database holds.
// The version only names backups, which a read-only store never writes.
func OpenReadStore(fc Deps, cfg *settings.Store, version string) (*repository.Store, error) {
	db, err := fc.Connect(data.Connection(cfg.Engine, data.ModeRead))
	if err != nil {
		return nil, err
	}
	return data.NewStore(data.Deps{DB: db, Log: fc.Log, Version: version}, cfg)
}

// OutDir is where a command that writes a copy puts it: the --out folder when
// one was given, and otherwise the data folder's backups, made private on the
// way. A folder the operator names is theirs to have made.
func OutDir(ctx Console, dataDir string) (string, error) {
	if dir := ctx.Option("out"); dir != "" {
		return dir, nil
	}
	dir := data.BackupDir(dataDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("db: create %s: %w", filepath.Base(dir), err)
	}
	return dir, nil
}

// ImportWorkDir is where a command copies a legacy source. The copy is removed
// whatever the outcome.
func ImportWorkDir(dataDir string) string { return filepath.Join(dataDir, "db", "import-tmp") }

// TakeWorkDir makes the copy folder and returns a function that removes it when
// this command created it. A folder that already existed is left alone, and a
// folder that still holds something is not empty, so the remove fails harmlessly.
// A folder that cannot be made is an error: the import has nowhere to copy to.
func TakeWorkDir(dataDir string) (func(), error) {
	dir := ImportWorkDir(dataDir)
	_, statErr := os.Stat(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("db: create the work folder: %w", err)
	}
	created := os.IsNotExist(statErr)
	return func() {
		if created {
			_ = os.Remove(dir)
		}
	}, nil
}

// RequireFile refuses a missing database file, and an empty one unless
// mayBeEmpty. No command makes a database: the server's start-up leaves the
// empty file inside DATA_DIR, so a path with nothing there is a typo, and only
// the schema command may fill the empty file.
func RequireFile(path string, mayBeEmpty bool) error {
	if path == "" {
		return errors.New("db: no database file is configured")
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return errors.New("db: there is no database at the configured path; run rllmx db:migrate, or start the server once")
	}
	if info.Size() == 0 && !mayBeEmpty {
		return errors.New("db: the database file is empty; run rllmx db:migrate, or start the server once")
	}
	return nil
}
