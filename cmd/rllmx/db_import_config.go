package main

import (
	"github.com/spf13/cobra"

	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/command/db"
)

func dbImportConfigCommand(rt *command.DatabaseRuntime) *cobra.Command {
	c := &cobra.Command{
		Use:   "db:import-config",
		Short: "Seed an empty database from a legacy one; usage, the dashboard password and the login policy stay behind",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return (&db.ImportConfig{R: rt}).Run(console(cmd))
		},
	}
	c.Flags().String("from", "", "legacy database file to read")
	c.Flags().String("skills-from", "", "legacy skills folder to copy instead of the stored one")
	c.Flags().Bool("dry-run", false, "report what would be written without writing it")
	c.Flags().Bool("with-sso", false, "carry the stored single sign-on settings")
	c.Flags().Bool("yes", false, "import without asking")
	return c
}
