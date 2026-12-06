package command_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/tests/cli"
)

func TestOnlyYAndYesConfirm(t *testing.T) {
	for _, answer := range []string{"ye", "yess", "yep", "y es", "yes!", "no", "n", "ok", "1", "true"} {
		if command.Confirmed(&cli.DBConsole{Answers: []string{answer}}, "q [y/N]") {
			t.Errorf("answer %q was taken as a yes", answer)
		}
	}
	if command.Confirmed(&cli.DBConsole{}, "q [y/N]") {
		t.Error("a prompt that failed to read was taken as a yes")
	}
}

// A work folder that cannot be made is reported, not skipped: the import would
// otherwise fail later with a message about something else.
func TestAWorkFolderThatCannotBeMadeIsAnError(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "db"), []byte("a file where a folder must go"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cleanup, err := command.TakeWorkDir(dir); err == nil {
		cleanup()
		t.Fatal("a work folder under a file was reported as made")
	}
	ok := t.TempDir()
	cleanup, err := command.TakeWorkDir(ok)
	if err != nil {
		t.Fatal(err)
	}
	cleanup()
	if _, err := os.Stat(command.ImportWorkDir(ok)); !os.IsNotExist(err) {
		t.Fatalf("the folder this command made was left behind: %v", err)
	}
}

// The copy goes where --out names, and otherwise into a private backups folder
// under the data directory.
func TestOutDirPrefersTheOptionAndMakesThePrivateDefault(t *testing.T) {
	dir := t.TempDir()
	got, err := command.OutDir(&cli.DBConsole{Opts: map[string]string{"out": "/somewhere"}}, dir)
	if err != nil || got != "/somewhere" {
		t.Fatalf("OutDir with --out = %q, %v", got, err)
	}
	got, err = command.OutDir(&cli.DBConsole{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(got)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("the default folder %s: %v %v", got, info, err)
	}
}
