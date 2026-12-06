package main

import (
	"github.com/spf13/cobra"

	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/command/db"
)

func dbMigrateCommand(rt *command.DatabaseRuntime) *cobra.Command {
	return &cobra.Command{
		Use:   "db:migrate",
		Short: "Create or update the database schema; the server must not be running",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return (&db.Migrate{R: rt}).Run(console(cmd))
		},
	}
}
