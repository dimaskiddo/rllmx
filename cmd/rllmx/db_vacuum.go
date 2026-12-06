package main

import (
	"github.com/spf13/cobra"

	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/command/db"
)

func dbVacuumCommand(rt *command.DatabaseRuntime) *cobra.Command {
	c := &cobra.Command{
		Use:   "db:vacuum",
		Short: "Rebuild the main database file to reclaim free space; the server must not be running",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return (&db.Vacuum{R: rt}).Run(console(cmd))
		},
	}
	c.Flags().Bool("yes", false, "rebuild without asking")
	return c
}
