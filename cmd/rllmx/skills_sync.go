package main

import (
	"github.com/spf13/cobra"

	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/command/skills"
	"github.com/dimaskiddo/rllmx/internal/gateway/skill"
)

func skillsSyncCommand(db *command.DatabaseRuntime) *cobra.Command {
	c := &cobra.Command{
		Use:   "skills:sync",
		Short: "Import Agent Skills folders into DATA_DIR/skills/" + skill.CatalogDir,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return (&skills.Sync{R: db}).Run(console(cmd))
		},
	}
	c.Flags().String("source", "", "local folder or https repository to import")
	c.Flags().String("tag", "", "repository tag or branch to read")
	c.Flags().Bool("force", false, "replace folders already present")
	return c
}
