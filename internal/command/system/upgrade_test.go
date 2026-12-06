package system_test

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/command/system"
	"github.com/dimaskiddo/rllmx/internal/platform/upgrade"
	"github.com/dimaskiddo/rllmx/tests/cli"
)

func feedAt(version string) func(context.Context, string) ([]byte, error) {
	return func(_ context.Context, address string) ([]byte, error) {
		if strings.Contains(address, "releases/latest") {
			asset := upgrade.AssetName(upgrade.Version(version), runtime.GOOS, runtime.GOARCH)
			return []byte(`{"tag_name":"` + version + `","assets":[{"name":"` + asset + `","browser_download_url":"https://example.invalid/a"}]}`), nil
		}
		return nil, errors.New("not served")
	}
}

// A script that forgot --yes is told so; before, the command printed nothing
// and exited 0 as if it had run.
func TestUpgradeWithoutATerminalSaysSoInsteadOfDoingNothing(t *testing.T) {
	refused := errors.New("upgrade needs a terminal to confirm; pass --yes to run it without one")
	u := &system.Upgrade{
		Version: "1.0.0", Fetch: feedAt("v9.9.9"),
		Confirm: func(command.Console, string, string) error { return refused },
	}
	c := &cli.Console{}
	err := u.Run(c)
	if !errors.Is(err, refused) {
		t.Fatalf("err = %v, output %q: the confirm gate was not reached", err, c.Output())
	}
}
