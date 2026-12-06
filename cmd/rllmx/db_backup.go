package main

import (
	"github.com/spf13/cobra"

	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/command/db"
)

func dbBackupCommand(rt *command.DatabaseRuntime) *cobra.Command {
	c := &cobra.Command{
		Use:   "db:backup",
		Short: "Write a full copy of the main database",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return (&db.Backup{R: rt}).Run(console(cmd))
		},
	}
	c.Flags().String("out", "", "directory to write the copy into")
	return c
}
