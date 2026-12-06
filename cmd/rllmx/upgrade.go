package main

import (
	"github.com/spf13/cobra"

	"github.com/dimaskiddo/rllmx/internal/bootstrap"
	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/command/system"
)

func upgradeCommand(rt *command.DatabaseRuntime) *cobra.Command {
	c := &cobra.Command{
		Use:   "upgrade",
		Short: "Replace this binary with the newest release and restart it",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			u := &system.Upgrade{Version: version, Commit: commit, Fetch: bootstrap.ReleaseFetch(), Confirm: rt.Confirm}
			return u.Run(console(cmd))
		},
	}
	c.Flags().Bool("check", false, "report the newest release without replacing this binary")
	c.Flags().Bool("yes", false, "replace the binary without asking")
	return c
}
