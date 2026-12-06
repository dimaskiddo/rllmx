package main

import (
	"github.com/spf13/cobra"

	"github.com/dimaskiddo/rllmx/internal/command/system"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
)

func healthCommand(server func() (*settings.Server, error)) *cobra.Command {
	return &cobra.Command{
		Use:   "health",
		Short: "Check the local server's /api/health; the exit code reflects the result",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return (&system.Health{Settings: server}).Run(console(cmd))
		},
	}
}
