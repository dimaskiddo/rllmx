package system_test

import (
	"testing"

	"github.com/dimaskiddo/rllmx/internal/command/system"
	"github.com/dimaskiddo/rllmx/tests/cli"
)

func TestVersionPrintsTheVersionAndTheCommit(t *testing.T) {
	c := &cli.Console{}
	if err := (&system.Version{Version: "1.2.3", Commit: "abc1234"}).Run(c); err != nil {
		t.Fatal(err)
	}
	if c.Output() != "rllmx 1.2.3 (abc1234)" {
		t.Fatalf("output %q", c.Output())
	}
}

func TestVersionOfADevelopmentBuild(t *testing.T) {
	c := &cli.Console{}
	_ = (&system.Version{Version: "dev", Commit: "none"}).Run(c)
	if c.Output() != "rllmx dev (none)" {
		t.Fatalf("output %q", c.Output())
	}
}
