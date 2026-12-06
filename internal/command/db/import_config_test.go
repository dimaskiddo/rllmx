package db_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/command/db"
	"github.com/dimaskiddo/rllmx/internal/gateway/skill"
	"github.com/dimaskiddo/rllmx/internal/store/lock"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/cli"
)

func TestImportConfigDryRunWritesNothing(t *testing.T) {
	r := cli.NewImportRig(t)
	src := cli.LegacySource(t)
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": src}, Flags: map[string]bool{"dry-run": true}}}
	if err := (&db.ImportConfig{R: r.Runtime()}).Run(c); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.Output(), "dry run: nothing was written") {
		t.Fatalf("output %q", c.Output())
	}
	if !strings.Contains(c.Output(), "1 provider connections") {
		t.Fatalf("no plan printed: %q", c.Output())
	}
	var n []int64
	if err := r.Dest.SQ.DB.Select(&n, `SELECT count(*) FROM "providerConnections"`); err != nil {
		t.Fatal(err)
	}
	if n[0] != 0 {
		t.Fatal("the dry run wrote a connection")
	}
	if _, err := os.Stat(filepath.Join(r.Dir, "db", "import-tmp", "leftover")); err == nil {
		t.Fatal("the dry run left a temporary directory")
	}
}

func TestImportConfigWithYesAppliesAndVerifies(t *testing.T) {
	r := cli.NewImportRig(t)
	src := cli.LegacySource(t)
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": src}, Flags: map[string]bool{"yes": true}}}
	if err := (&db.ImportConfig{R: r.Runtime()}).Run(c); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.Output(), "verified: wrote 1 connections, 1 API keys, 1 nodes, 1 combos, 1 kv rows, 1 settings") {
		t.Fatalf("output %q", c.Output())
	}
	var keys []string
	if err := r.Dest.SQ.DB.Select(&keys, `SELECT "key" FROM "apiKeys"`); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || !strings.HasPrefix(keys[0], "enc:v1:") {
		t.Fatalf("keys = %v", keys)
	}
}

func TestImportConfigAsksAndAcceptsOnlyYes(t *testing.T) {
	for answer, want := range map[string]bool{
		"y": true, "yes": true, "Y": true, "YES": true,
		"n": false, "": false, "sure": false, " y": true,
	} {
		t.Run(answer, func(t *testing.T) {
			r := cli.NewImportRig(t)
			src := cli.LegacySource(t)
			c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": src}, Answers: []string{answer}}}
			err := (&db.ImportConfig{R: r.Runtime()}).Run(c)
			var n []int64
			if err := r.Dest.SQ.DB.Select(&n, `SELECT count(*) FROM "apiKeys"`); err != nil {
				t.Fatal(err)
			}
			if want && (err != nil || n[0] != 1) {
				t.Fatalf("answer %q: err %v, %d rows", answer, err, n[0])
			}
			if !want && (err == nil || n[0] != 0) {
				t.Fatalf("answer %q: err %v, %d rows", answer, err, n[0])
			}
		})
	}
}

func TestImportConfigWithoutATerminalNeedsYes(t *testing.T) {
	r := cli.NewImportRig(t)
	r.TTY = false
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": cli.LegacySource(t)}}}
	err := (&db.ImportConfig{R: r.Runtime()}).Run(c)
	if err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("err = %v", err)
	}
}

func TestImportConfigRefusesANonEmptyDestination(t *testing.T) {
	r := cli.NewImportRig(t)
	if err := r.Dest.SQ.DB.Statement(`INSERT INTO "kv"("scope","key","value") VALUES('modelAliases','x','"y"')`); err != nil {
		t.Fatal(err)
	}
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": cli.LegacySource(t)}, Flags: map[string]bool{"yes": true}}}
	err := (&db.ImportConfig{R: r.Runtime()}).Run(c)
	if err == nil || !strings.Contains(err.Error(), "only seeds an empty one") {
		t.Fatalf("err = %v", err)
	}
}

func TestImportConfigNeedsTheDestinationSchema(t *testing.T) {
	for name, flags := range map[string]map[string]bool{
		"apply":   {"yes": true},
		"dry run": {"dry-run": true},
	} {
		t.Run(name, func(t *testing.T) {
			r := cli.NewImportRigWithoutSchema(t)
			c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": cli.LegacySource(t)}, Flags: flags}}
			err := (&db.ImportConfig{R: r.Runtime()}).Run(c)
			if !errors.Is(err, repository.ErrNeedsMigration) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

// The skills copy is not part of the database transaction, so nothing may be
// copied until the destination is known to accept the rest.
func TestImportConfigCopiesNoSkillsIntoADestinationWithoutTheSchema(t *testing.T) {
	r := cli.NewImportRigWithoutSchema(t)
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{
		Opts:  map[string]string{"from": cli.LegacySource(t), "skills-from": cli.SkillsSource(t)},
		Flags: map[string]bool{"yes": true},
	}}
	if err := (&db.ImportConfig{R: r.Runtime()}).Run(c); !errors.Is(err, repository.ErrNeedsMigration) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.Dir, "skills")); err == nil {
		t.Fatal("skills were copied although the import could not run")
	}
}

// The server's start-up leaves a 0-byte database file behind; it is not a
// destination, and a dry run must not call it one.
func TestImportConfigRefusesAnEmptyDatabaseFile(t *testing.T) {
	for name, flags := range map[string]map[string]bool{
		"apply":   {"yes": true},
		"dry run": {"dry-run": true},
	} {
		t.Run(name, func(t *testing.T) {
			r := cli.NewImportRig(t)
			empty := filepath.Join(r.Dir, "empty.sqlite")
			if err := os.WriteFile(empty, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			rt := r.Runtime()
			inner := rt.Deps
			rt.Deps = func() command.Deps {
				fc := inner()
				fc.Config = tests.Config{Values: map[string]any{
					"database.default":                     "sqlite",
					"database.connections.sqlite.database": empty,
					"app.data_dir":                         r.Dir,
					"database.encryption_secret":           tests.DBSecret,
				}}.Settings()
				return fc
			}
			c := &cli.ImportConsole{DBConsole: cli.DBConsole{
				Opts:  map[string]string{"from": cli.LegacySource(t), "skills-from": cli.SkillsSource(t)},
				Flags: flags,
			}}
			err := (&db.ImportConfig{R: rt}).Run(c)
			if err == nil || !strings.Contains(err.Error(), "db:migrate") {
				t.Fatalf("err = %v", err)
			}
			if _, err := os.Stat(filepath.Join(r.Dir, "skills")); err == nil {
				t.Fatal("skills were copied into an unusable destination")
			}
		})
	}
}

func TestImportConfigAfterMigrate(t *testing.T) {
	r := cli.NewImportRigWithoutSchema(t)
	if err := (&db.Migrate{R: r.Runtime()}).Run(&cli.DBConsole{}); err != nil {
		t.Fatal(err)
	}
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": cli.LegacySource(t)}, Flags: map[string]bool{"yes": true}}}
	if err := (&db.ImportConfig{R: r.Runtime()}).Run(c); err != nil {
		t.Fatal(err)
	}
	var n []int64
	if err := r.Dest.SQ.DB.Select(&n, `SELECT count(*) FROM "providerConnections"`); err != nil || n[0] != 1 {
		t.Fatalf("connections = %v, %v", n, err)
	}
}

func TestImportConfigDryRunOnANonEmptyDestinationSaysSo(t *testing.T) {
	r := cli.NewImportRig(t)
	if err := r.Dest.SQ.DB.Statement(`INSERT INTO "kv"("scope","key","value") VALUES('modelAliases','x','"y"')`); err != nil {
		t.Fatal(err)
	}
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": cli.LegacySource(t)}, Flags: map[string]bool{"dry-run": true}}}
	if err := (&db.ImportConfig{R: r.Runtime()}).Run(c); err == nil || !strings.Contains(err.Error(), "only seeds an empty one") {
		t.Fatalf("err = %v", err)
	}
}

func TestImportConfigWithSSOCopiesThePolicy(t *testing.T) {
	r := cli.NewImportRig(t)
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": cli.LegacySource(t)}, Flags: map[string]bool{"yes": true, "with-sso": true}}}
	if err := (&db.ImportConfig{R: r.Runtime()}).Run(c); err != nil {
		t.Fatal(err)
	}
	d, err := r.Dest.Settings().Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := d.GetString("authMode"); v != "password" {
		t.Fatalf("authMode = %q", v)
	}
	if v, _ := d.GetString("password"); v != "" {
		t.Fatalf("the old password travelled: %q", v)
	}
}

func TestImportConfigAcceptsAFileOrADataDirectory(t *testing.T) {
	r := cli.NewImportRig(t)
	src := cli.LegacySource(t)
	dir := filepath.Dir(src)
	for _, from := range []string{src, dir} {
		c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": from}, Flags: map[string]bool{"dry-run": true}}}
		if err := (&db.ImportConfig{R: r.Runtime()}).Run(c); err != nil {
			t.Fatalf("%s: %v", from, err)
		}
	}
}

func TestImportConfigNeedsASourceThatExists(t *testing.T) {
	r := cli.NewImportRig(t)
	for _, from := range []string{"", filepath.Join(t.TempDir(), "nope.sqlite")} {
		c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": from}, Flags: map[string]bool{"yes": true}}}
		if err := (&db.ImportConfig{R: r.Runtime()}).Run(c); err == nil {
			t.Fatalf("%q was accepted", from)
		}
	}
}

func TestImportConfigNeverModifiesTheSource(t *testing.T) {
	r := cli.NewImportRig(t)
	src := cli.LegacySource(t)
	before, err := os.Stat(src)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": src}, Flags: map[string]bool{"yes": true}}}
	if err := (&db.ImportConfig{R: r.Runtime()}).Run(c); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(src)
	if err != nil {
		t.Fatal(err)
	}
	now, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if before.Size() != after.Size() || string(data) != string(now) {
		t.Fatal("the source changed")
	}
}

func TestImportConfigLeavesNoTemporaryDirectoryAfterAnyOutcome(t *testing.T) {
	for name, flags := range map[string]map[string]bool{
		"applied":  {"yes": true},
		"declined": {},
	} {
		t.Run(name, func(t *testing.T) {
			r := cli.NewImportRig(t)
			c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": cli.LegacySource(t)}, Flags: flags, Answers: []string{"n"}}}
			_ = (&db.ImportConfig{R: r.Runtime()}).Run(c)
			if _, err := os.Stat(filepath.Join(r.Dir, "db", "import-tmp")); !os.IsNotExist(err) {
				t.Fatalf("the copy folder the command created is still there: %v", err)
			}
		})
	}
}

// A folder that was already there belongs to the operator and stays, even after
// a successful import.
func TestImportConfigKeepsAFolderThatAlreadyExisted(t *testing.T) {
	r := cli.NewImportRig(t)
	dir := filepath.Join(r.Dir, "db", "import-tmp")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": cli.LegacySource(t)}, Flags: map[string]bool{"yes": true}}}
	if err := (&db.ImportConfig{R: r.Runtime()}).Run(c); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatalf("the existing folder was removed: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Fatalf("a copy was left behind: %s", e.Name())
	}
}

func TestImportConfigRefusesWhileTheLockIsHeld(t *testing.T) {
	r := cli.NewImportRig(t)
	held, err := lock.Acquire(r.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": cli.LegacySource(t)}, Flags: map[string]bool{"yes": true}}}
	if err := (&db.ImportConfig{R: r.Runtime()}).Run(c); !errors.Is(err, lock.ErrHeld) {
		t.Fatalf("err = %v", err)
	}
}

func TestImportConfigReleasesTheLockAfterwards(t *testing.T) {
	r := cli.NewImportRig(t)
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{Opts: map[string]string{"from": cli.LegacySource(t)}, Flags: map[string]bool{"yes": true}}}
	if err := (&db.ImportConfig{R: r.Runtime()}).Run(c); err != nil {
		t.Fatal(err)
	}
	l, err := lock.Acquire(r.Dir)
	if err != nil {
		t.Fatalf("the lock stayed held: %v", err)
	}
	_ = l.Release()
}

func TestImportConfigWritesNoSkillsWhenTheOperatorDeclines(t *testing.T) {
	r := cli.NewImportRig(t)
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{
		Opts:    map[string]string{"from": cli.LegacySource(t), "skills-from": cli.SkillsSource(t)},
		Answers: []string{"n"},
	}}
	if err := (&db.ImportConfig{R: r.Runtime()}).Run(c); err == nil {
		t.Fatal("a declined import did not stop")
	}
	if _, err := os.Stat(filepath.Join(r.Dir, "skills")); err == nil {
		t.Fatal("skills were copied although the operator declined")
	}
}

func TestImportConfigCopiesSkillsAfterTheConfirmationWithTheirRules(t *testing.T) {
	r := cli.NewImportRig(t)
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{
		Opts:  map[string]string{"from": cli.LegacySource(t), "skills-from": cli.SkillsSource(t)},
		Flags: map[string]bool{"yes": true},
	}}
	if err := (&db.ImportConfig{R: r.Runtime()}).Run(c); err != nil {
		t.Fatal(err)
	}
	reg := skill.NewRegistry(filepath.Join(r.Dir, "skills"), nil)
	if _, ok := reg.Find("terse"); !ok {
		t.Fatalf("terse missing: %v", reg.Problems())
	}
	if _, ok := reg.Find("router"); !ok {
		t.Fatalf("a rule-only skill did not load after the copy: %v", reg.Problems())
	}
}

func TestImportConfigDryRunListsSkillsAndWritesNone(t *testing.T) {
	r := cli.NewImportRig(t)
	c := &cli.ImportConsole{DBConsole: cli.DBConsole{
		Opts:  map[string]string{"from": cli.LegacySource(t), "skills-from": cli.SkillsSource(t)},
		Flags: map[string]bool{"dry-run": true},
	}}
	if err := (&db.ImportConfig{R: r.Runtime()}).Run(c); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.Output(), "would copy terse") {
		t.Fatalf("the dry run did not list the skills: %q", c.Output())
	}
	if _, err := os.Stat(filepath.Join(r.Dir, "skills")); err == nil {
		t.Fatal("a dry run wrote skills")
	}
}
