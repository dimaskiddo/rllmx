package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/dimaskiddo/rllmx/internal/bootstrap"
	"github.com/dimaskiddo/rllmx/internal/config"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
)

// cli runs the command line and returns the process exit code, and the built
// server when this run started one, so main can start an update it asked for.
// No name starts the server; a name runs that command.
func cli() (int, *bootstrap.App) {
	var program *bootstrap.App
	envFile := config.EnvFile()
	if env := envFlag(os.Args[1:]); env != "" {
		envFile = env
	}
	if _, err := config.Load(envFile); err != nil {
		fmt.Fprintln(os.Stderr, scrubbed(err))
		return 1, nil
	}

	root := &cobra.Command{
		Use:           "rllmx",
		Short:         "LLM gateway: single endpoint, many providers",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Only the server stops on a signal. A command waiting at a prompt
			// keeps the default, so Ctrl-C ends it instead of being swallowed.
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			built, err := bootstrap.Build(ctx, version, commit)
			if err != nil {
				return err
			}
			program = built
			return built.Run()
		},
	}
	root.PersistentFlags().StringP("env", "e", "", "env file to read instead of .env")
	root.CompletionOptions.DisableDefaultCmd = true
	root.AddCommand(commands()...)
	root.SetArgs(os.Args[1:])
	if err := root.ExecuteContext(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, scrubbed(err))
		return 1, program
	}
	return 0, program
}

// scrubbed is an error as the terminal may show it. An upstream or driver error
// can carry a key, or a URL with a token in its query.
func scrubbed(err error) string { return redactor.Scrub(err.Error()) }

// envFlag reads --env before the settings load, because the file it names is
// what they load.
func envFlag(args []string) string {
	for i, arg := range args {
		if arg == "--" {
			return ""
		}
		if v, ok := cutFlag(arg, "--env=", "-e=", "-e"); ok && v != "" {
			return v
		}
		switch arg {
		case "--env", "-e":
			if i+1 < len(args) && len(args[i+1]) > 0 && args[i+1][0] != '-' {
				return args[i+1]
			}
		}
	}
	return ""
}

func cutFlag(arg string, prefixes ...string) (string, bool) {
	for _, p := range prefixes {
		if v, ok := strings.CutPrefix(arg, p); ok {
			return v, true
		}
	}
	return "", false
}
