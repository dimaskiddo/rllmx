package system

import (
	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/platform/upgrade"
)

// Upgrade replaces this binary with the newest release for this platform and
// restarts it. The download is verified against the release's checksums before
// anything on disk changes.
type Upgrade struct {
	Version string
	Commit  string
	// Fetch reads one release address through the guarded client.
	Fetch upgrade.Fetcher
	// Confirm is the destructive-command gate: it refuses, rather than reading a
	// missing terminal as a no, so a script that forgot --yes is told so.
	Confirm func(ctx command.Console, noun, question string) error
}

func (c *Upgrade) Run(ctx command.Console) error {
	opts := upgrade.Options{Version: c.Version, Fetch: c.Fetch}
	latest, err := upgrade.Check(ctx, opts)
	if err != nil {
		return err
	}
	if latest == upgrade.Version(c.Version) {
		ctx.Line("rllmx " + upgrade.Version(c.Version) + " is the newest release")
		return nil
	}
	ctx.Line("rllmx " + upgrade.Version(c.Version) + " -> " + latest)
	if ctx.OptionBool("check") {
		return nil
	}
	if err := c.Confirm(ctx, "upgrade", "Replace this binary and restart it? [y/N]"); err != nil {
		return err
	}
	res, err := upgrade.Install(ctx, opts)
	if err != nil {
		return err
	}
	ctx.Line("replaced " + res.Exe + "; restarting")
	return upgrade.Restart(res.Exe)
}
