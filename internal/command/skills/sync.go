package skills

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/gateway/skill"
	"github.com/dimaskiddo/rllmx/internal/store/data"
)

// Sync imports the catalog named by --source into the embedded registry's
// operator folder.
type Sync struct{ R *command.DatabaseRuntime }

func (c *Sync) Run(ctx command.Console) error {
	src := strings.TrimSpace(ctx.Option("source"))
	if src == "" {
		return errors.New("--source is required: a local folder or an https repository")
	}
	h, err := c.R.Open(ctx, data.ModeRead)
	if err != nil {
		return err
	}
	var sources []string
	if command.IsRemote(src) {
		if sources, err = command.ConfiguredSources(ctx, h); err != nil {
			return err
		}
	}
	ref := strings.TrimSpace(ctx.Option("tag"))
	if ref == "" {
		ref = "main"
	}
	dir, cleanup, err := command.CatalogSource(ctx, h.DataDir, src, ref, sources)
	if err != nil {
		return err
	}
	defer cleanup()
	res, err := skill.SyncECC(ctx, dir, filepath.Join(h.DataDir, "skills", skill.CatalogDir), ctx.OptionBool("force"))
	if err != nil {
		return err
	}
	ctx.Line(fmt.Sprintf("skills: %d of %d copied from %s, %d skipped", res.Updated, res.Total, src, res.Skipped))
	for _, id := range res.Skills {
		ctx.Line("  " + id)
	}
	return nil
}
