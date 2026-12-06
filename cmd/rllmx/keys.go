package main

import (
	"github.com/spf13/cobra"

	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/command/account"
)

func keysCreateCommand(ar *command.AuthRuntime) *cobra.Command {
	c := &cobra.Command{
		Use:   "keys:create",
		Short: "Create a client API key and print it once",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return (&account.KeysCreate{R: ar}).Run(console(cmd))
		},
	}
	c.Flags().String("name", "", "name for the key")
	return c
}

func keysListCommand(ar *command.AuthRuntime) *cobra.Command {
	return &cobra.Command{
		Use:   "keys:list",
		Short: "List client API keys with their checksum class",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return (&account.KeysList{R: ar}).Run(console(cmd))
		},
	}
}

func keysRevokeCommand(ar *command.AuthRuntime) *cobra.Command {
	return &cobra.Command{
		Use:   "keys:revoke {id}",
		Short: "Deactivate a client API key",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return (&account.KeysRevoke{R: ar}).Run(console(cmd))
		},
	}
}

func passwordResetCommand(ar *command.AuthRuntime) *cobra.Command {
	return &cobra.Command{
		Use:   "password:reset",
		Short: "Change the dashboard password and end every session",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return (&account.PasswordReset{R: ar}).Run(console(cmd))
		},
	}
}
