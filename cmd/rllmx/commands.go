package main

import (
	"os"

	"github.com/spf13/cobra"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/config"
	"github.com/dimaskiddo/rllmx/internal/platform/logx"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/internal/providers"
	"github.com/dimaskiddo/rllmx/internal/store/data"
	"github.com/dimaskiddo/rllmx/internal/store/sqldb"
)

// commands lists every subcommand. The table is the allowlist: a name not in it
// does not exist.
func commands() []*cobra.Command {
	cfg := config.Current()
	db := command.NewDatabaseRuntime(func() command.Deps {
		return command.Deps{
			Config:  cfg,
			Log:     logx.L(),
			Connect: func(name string) (sqldb.Conn, error) { return data.Connect(cfg.DB, name) },
			Opener:  providers.SQLiteOpener(),
		}
	}, version)
	ar := command.NewAuthRuntime(db, func() auth.Hasher { return auth.Bcrypt{} })
	server := func() (*settings.Server, error) { return cfg.Server, nil }
	return []*cobra.Command{
		healthCommand(server),
		versionCommand(),
		upgradeCommand(db),
		dbBackupCommand(db),
		dbCheckCommand(db),
		dbMigrateCommand(db),
		dbVacuumCommand(db),
		dbImportAnalyticsCommand(db),
		dbImportConfigCommand(db),
		authModeCommand(db),
		skillsSyncCommand(db),
		keysCreateCommand(ar),
		keysListCommand(ar),
		keysRevokeCommand(ar),
		passwordResetCommand(ar),
		dbExportCommand(ar),
	}
}

// console is the command line a command reads: its flags, its arguments and the
// terminal.
func console(cmd *cobra.Command) command.Console {
	return command.NewCLI(cmd.Context(), cmd.Flags(), os.Stdin, os.Stdout)
}
