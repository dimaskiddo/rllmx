package db_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/command/db"
	"github.com/dimaskiddo/rllmx/internal/store/lock"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/cli"
)

func importedRows(t *testing.T, r *cli.ImportRig) int64 {
	t.Helper()
	if r.Usage == nil {
		return 0
	}
	sq := tests.OpenSQLiteReadOnly(t, r.Usage.Path())
	defer sq.Close()
	var n []int64
	if err := sq.DB.Select(&n, `SELECT count(*) FROM "requests"`); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n[0]
}

func hasTable(t *testing.T, file, name string) bool {
	t.Helper()
	sq := tests.OpenSQLiteReadOnly(t, file)
	defer sq.Close()
	ok, err := repository.TableExists(context.Background(), sq.DB, name)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestImportAnalyticsReadsAFile(t *testing.T) {
	r := cli.NewImportRig(t)
	src := cli.LegacySource(t)
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": src}}}
	if err := (&db.ImportAnalytics{R: r.Runtime()}).Run(c); err != nil {
		t.Fatal(err)
	}
	out := c.Output()
	if !strings.Contains(out, "read 2 rows: 2 new, 0 already imported, 0 unreadable") {
		t.Fatalf("output %q", out)
	}
	if !strings.Contains(out, "verified: 2 rows") {
		t.Fatalf("output %q", out)
	}
	if importedRows(t, r) != 2 {
		t.Fatalf("%d rows imported", importedRows(t, r))
	}
}

func TestImportAnalyticsSecondRunAddsNothing(t *testing.T) {
	r := cli.NewImportRig(t)
	src := cli.LegacySource(t)
	first := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": src}}}
	if err := (&db.ImportAnalytics{R: r.Runtime()}).Run(first); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(first.Output(), "2 new") {
		t.Fatalf("first run: %q", first.Output())
	}
	second := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": src}}}
	if err := (&db.ImportAnalytics{R: r.Runtime()}).Run(second); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(second.Output(), "0 new, 2 already imported") {
		t.Fatalf("second run: %q", second.Output())
	}
	if importedRows(t, r) != 2 {
		t.Fatalf("%d rows after two runs", importedRows(t, r))
	}
}

func TestImportAnalyticsDefaultsToTheMainDatabase(t *testing.T) {
	r := cli.NewImportRig(t)
	// The main database holds no usage history, so the run reports an
	// unreadable source rather than importing nothing silently.
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{}}
	if err := (&db.ImportAnalytics{R: r.Runtime()}).Run(c); err == nil {
		t.Fatal("a source without usageHistory was accepted")
	}
}

func TestImportAnalyticsMissingSourceFails(t *testing.T) {
	r := cli.NewImportRig(t)
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": filepath.Join(t.TempDir(), "nope.sqlite")}}}
	if err := (&db.ImportAnalytics{R: r.Runtime()}).Run(c); err == nil {
		t.Fatal("a missing source was accepted")
	}
}

func TestImportAnalyticsRefusesWhileTheLockIsHeld(t *testing.T) {
	r := cli.NewImportRig(t)
	held, err := lock.Acquire(r.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": cli.LegacySource(t)}}}
	if err := (&db.ImportAnalytics{R: r.Runtime()}).Run(c); !errors.Is(err, lock.ErrHeld) {
		t.Fatalf("err = %v", err)
	}
}

func TestDropOldNeedsATerminalAndTheTypedWord(t *testing.T) {
	for name, answer := range map[string]string{
		"lowercase": "drop", "empty": "", "yes": "yes", "padded": " DROP ",
	} {
		t.Run(name, func(t *testing.T) {
			r := cli.NewImportRig(t)
			src := cli.LegacySource(t)
			wantDrop := answer == " DROP "
			c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": src}, Flags: map[string]bool{"drop-old": true}, Answers: []string{answer}}}
			err := (&db.ImportAnalytics{R: r.Runtime()}).Run(c)
			gone := !hasTable(t, src, "usageHistory")
			if wantDrop {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				if !gone {
					t.Fatal("the tables are still there")
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "cancelled") {
				t.Fatalf("err = %v", err)
			}
			if gone {
				t.Fatal("the tables were dropped without the word")
			}
		})
	}
}

func TestDropOldWithoutATerminalIsRefused(t *testing.T) {
	r := cli.NewImportRig(t)
	r.TTY = false
	src := cli.LegacySource(t)
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": src}, Flags: map[string]bool{"drop-old": true}, Answers: []string{"DROP"}}}
	if err := (&db.ImportAnalytics{R: r.Runtime()}).Run(c); err == nil || !strings.Contains(err.Error(), "terminal") {
		t.Fatalf("err = %v", err)
	}
	if !hasTable(t, src, "usageHistory") {
		t.Fatal("the tables were dropped without a terminal")
	}
}

func TestDropOldRemovesTheThreeTablesAfterABackup(t *testing.T) {
	r := cli.NewImportRig(t)
	src := cli.LegacySource(t)
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": src}, Flags: map[string]bool{"drop-old": true}, Answers: []string{"DROP"}}}
	if err := (&db.ImportAnalytics{R: r.Runtime()}).Run(c); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.Output(), "backup written: "+filepath.Join(r.Dir, "db", "backups")) {
		t.Fatalf("no backup line: %q", c.Output())
	}
	for _, name := range []string{"usageHistory", "usageDaily", "requestDetails"} {
		if hasTable(t, src, name) {
			t.Errorf("%s is still there", name)
		}
	}
	if !hasTable(t, src, "proxyPoolFitness") {
		t.Fatal("the fork's table was dropped")
	}
	entries, err := os.ReadDir(filepath.Join(r.Dir, "db", "backups"))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "before-drop-") {
			found = true
			info, err := os.Stat(filepath.Join(r.Dir, "db", "backups", e.Name(), "data.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Errorf("backup file mode %o", info.Mode().Perm())
			}
		}
	}
	if !found {
		t.Fatalf("no before-drop backup: %v", entries)
	}
}

func TestDropOldNeverRunsWhenVerificationFails(t *testing.T) {
	r := cli.NewImportRig(t)
	src := cli.LegacySource(t)
	sq := tests.OpenSQLite(t, src)
	if err := sq.DB.Statement(`INSERT INTO "usageHistory"("timestamp","provider","promptTokens") VALUES('not a time','openai',1)`); err != nil {
		t.Fatal(err)
	}
	sq.Close()
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": src}, Flags: map[string]bool{"drop-old": true}, Answers: []string{"DROP"}}}
	if err := (&db.ImportAnalytics{R: r.Runtime()}).Run(c); err == nil || !strings.Contains(err.Error(), "could not be imported") {
		t.Fatalf("err = %v", err)
	}
	if len(c.Asked) != 0 {
		t.Fatalf("the word was asked for anyway: %v", c.Asked)
	}
	if !hasTable(t, src, "usageHistory") {
		t.Fatal("the tables were dropped after an incomplete import")
	}
}

// A failed import returns its error to the command line, which prints it and
// exits 1. Exiting inside the command printed nothing and skipped the work
// folder's cleanup.
func TestImportAnalyticsFailuresReturnTheErrorInsteadOfExiting(t *testing.T) {
	r := cli.NewImportRig(t)
	src := cli.LegacySource(t)
	sq := tests.OpenSQLite(t, src)
	if err := sq.DB.Statement(`INSERT INTO "usageHistory"("timestamp","provider","promptTokens") VALUES('not a time','openai',1)`); err != nil {
		t.Fatal(err)
	}
	sq.Close()
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": src}, Flags: map[string]bool{"drop-old": true}, Answers: []string{"DROP"}}}
	if err := (&db.ImportAnalytics{R: r.Runtime()}).Run(c); err == nil {
		t.Fatal("an incomplete import reported success")
	}
	if r.Exited != 0 {
		t.Fatalf("the command exited with %d instead of returning its error", r.Exited)
	}

	cancelled := cli.NewImportRig(t)
	good := cli.LegacySource(t)
	c = &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": good}, Flags: map[string]bool{"drop-old": true}, Answers: []string{"no"}}}
	if err := (&db.ImportAnalytics{R: cancelled.Runtime()}).Run(c); err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("err = %v", err)
	}
	if cancelled.Exited != 0 {
		t.Fatalf("a cancelled prompt exited with %d", cancelled.Exited)
	}
}
