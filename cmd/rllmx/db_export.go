package main

import (
	"github.com/spf13/cobra"

	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/command/db"
)

func dbExportCommand(ar *command.AuthRuntime) *cobra.Command {
	c := &cobra.Command{
		Use:   "db:export-plain",
		Short: "Write a database copy with every credential in plain text",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return (&db.ExportPlain{R: ar}).Run(console(cmd))
		},
	}
	c.Flags().String("out", "", "directory to write the copy into")
	c.Flags().Bool("yes", false, "write the copy without asking")
	return c
}
