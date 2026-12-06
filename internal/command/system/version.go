package system

import "github.com/dimaskiddo/rllmx/internal/command"

// Version prints the version and commit the binary was built with.
type Version struct {
	Version string
	Commit  string
}

func (r *Version) Run(ctx command.Console) error {
	ctx.Line("rllmx " + r.Version + " (" + r.Commit + ")")
	return nil
}
