package db_test

import (
	"os"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/command/db"
	"github.com/dimaskiddo/rllmx/tests/cli"
)

func TestDBExportPlainNeedsThePasswordBeforeItWritesAnything(t *testing.T) {
	r := cli.NewAuthRig(t)
	r.StorePassword(t, "a-known-password")
	dir := t.TempDir()
	c := &cli.AuthConsole{Opts: map[string]string{"out": dir}, Flags: map[string]bool{"yes": true}, Secrets: []string{"wrong", "wrong", "wrong"}}
	if err := (&db.ExportPlain{R: r.Runtime()}).Run(c); err == nil {
		t.Fatal("a wrong password produced a copy")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("the failed run wrote %d entries", len(entries))
	}
}

func TestDBExportPlainRefusesToStartWithoutTheOpener(t *testing.T) {
	r := cli.NewAuthRig(t)
	r.StorePassword(t, "a-known-password")
	c := &cli.AuthConsole{Opts: map[string]string{"out": t.TempDir()}, Flags: map[string]bool{"yes": true}, Secrets: []string{"a-known-password"}}
	if err := (&db.ExportPlain{R: r.Runtime()}).Run(c); err == nil {
		t.Fatal("an export with no way to open the copy was accepted")
	}
}
