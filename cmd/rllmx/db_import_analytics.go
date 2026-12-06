package main

import (
	"github.com/spf13/cobra"

	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/command/db"
)

func dbImportAnalyticsCommand(rt *command.DatabaseRuntime) *cobra.Command {
	c := &cobra.Command{
		Use:   "db:import-analytics",
		Short: "Move usage history from a legacy database into the analytics store; a rerun adds nothing",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return (&db.ImportAnalytics{R: rt}).Run(console(cmd))
		},
	}
	c.Flags().String("from", "", "legacy database file to read")
	c.Flags().Bool("drop-old", false, "drop the legacy usage tables once they are copied")
	return c
}
