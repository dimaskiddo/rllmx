package main

import (
	"github.com/spf13/cobra"

	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/command/account"
)

func authModeCommand(db *command.DatabaseRuntime) *cobra.Command {
	c := &cobra.Command{
		Use:   "auth:mode",
		Short: "Set the dashboard sign-in mode; the password form stays on until a chosen single sign-on is configured",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return (&account.AuthMode{R: db}).Run(console(cmd))
		},
	}
	c.Flags().String("mode", "", "sign-in mode to set")
	c.Flags().String("sso-type", "", "single sign-on type to configure")
	c.Flags().String("client-id", "", "single sign-on client id")
	c.Flags().String("issuer", "", "single sign-on issuer address")
	return c
}
