package main

import (
	"github.com/spf13/cobra"

	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/command/db"
)

func dbCheckCommand(rt *command.DatabaseRuntime) *cobra.Command {
	return &cobra.Command{
		Use:   "db:check",
		Short: "Check database integrity and schema; changes nothing",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return (&db.Check{R: rt}).Run(console(cmd))
		},
	}
}
