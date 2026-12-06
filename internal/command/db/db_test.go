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
	"github.com/dimaskiddo/rllmx/internal/store/data"
	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/lock"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests/cli"
	"github.com/dimaskiddo/rllmx/tests/store"
)

func TestDBBackupWritesACopyAndPrintsOnlyItsLocation(t *testing.T) {
	r := cli.NewRig(t)
	c := &cli.DBConsole{}
	if err := (&db.Backup{R: r.Runtime()}).Run(c); err != nil {
		t.Fatal(err)
	}
	if len(c.Lines) != 1 || !strings.HasPrefix(c.Lines[0], "backup written: ") {
		t.Fatalf("output %q", c.Lines)
	}
	file := strings.TrimPrefix(c.Lines[0], "backup written: ")
	if !strings.HasPrefix(file, filepath.Join(r.Dir, "db", "backups")) {
		t.Fatalf("backup at %s, want under the data directory's backups folder", file)
	}
	if info, err := os.Stat(file); err != nil || info.Size() == 0 {
		t.Fatalf("backup file: %v %v", info, err)
	}
	if r.Modes[0] != data.ModeBackup {
		t.Fatalf("mode %d: a backup opens the file read-only without query_only", r.Modes[0])
	}
}

func TestDBBackupToACustomDirectory(t *testing.T) {
	r := cli.NewRig(t)
	out := t.TempDir()
	c := &cli.DBConsole{Opts: map[string]string{"out": out}}
	if err := (&db.Backup{R: r.Runtime()}).Run(c); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.Output(), out) {
		t.Fatalf("output %q", c.Output())
	}
	if _, err := os.Stat(filepath.Join(r.Dir, "db", "backups")); err == nil {
		t.Fatal("the default folder was made although --out was given")
	}
}

func TestDBBackupIntoAMissingDirectoryFailsWithoutCreatingIt(t *testing.T) {
	r := cli.NewRig(t)
	missing := filepath.Join(t.TempDir(), "nope")
	c := &cli.DBConsole{Opts: map[string]string{"out": missing}}
	if err := (&db.Backup{R: r.Runtime()}).Run(c); err == nil {
		t.Fatal("a backup into a missing directory succeeded")
	}
	if _, err := os.Stat(missing); err == nil {
		t.Fatal("the missing directory was created")
	}
}

func TestDBBackupWithTheDefaultFolderMakesItPrivately(t *testing.T) {
	r := cli.NewRig(t)
	if err := (&db.Backup{R: r.Runtime()}).Run(&cli.DBConsole{}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(r.Dir, "db", "backups"))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("%v %v", info, err)
	}
}

func TestDBBackupOfPostgresPrintsAHintAndExitsTwo(t *testing.T) {
	r := cli.NewRig(t)
	rt := r.Runtime()
	rt.Open = func(context.Context, data.Mode) (*command.Handle, error) {
		return &command.Handle{Store: pgStore(t), DataDir: r.Dir}, nil
	}
	c := &cli.DBConsole{}
	err := (&db.Backup{R: rt}).Run(c)
	if err == nil {
		t.Fatal("a PostgreSQL backup reported success")
	}
	if r.Exited != 2 {
		t.Fatalf("exit code %d, want 2: a plain command only ever exits 0 or 1", r.Exited)
	}
	if !strings.Contains(strings.Join(c.Errs, " "), "pg_dump") {
		t.Fatalf("no pg_dump hint: %q", c.Errs)
	}
}

func TestDBCheckPassesOnAHealthyDatabase(t *testing.T) {
	r := cli.NewRig(t)
	c := &cli.DBConsole{}
	if err := (&db.Check{R: r.Runtime()}).Run(c); err != nil {
		t.Fatal(err)
	}
	if c.Output() != "database ok" {
		t.Fatalf("output %q", c.Output())
	}
	if r.Modes[0] != data.ModeRead {
		t.Fatalf("mode %d: a check never writes", r.Modes[0])
	}
}

func TestDBCheckFailsAndNamesTheProblem(t *testing.T) {
	r := cli.NewRig(t)
	if err := r.St.SQ.DB.Statement(`ALTER TABLE "apiKeys" DROP COLUMN "accessAllow"`); err != nil {
		t.Fatal(err)
	}
	c := &cli.DBConsole{}
	err := (&db.Check{R: r.Runtime()}).Run(c)
	if err == nil {
		t.Fatal("a database with a missing column passed")
	}
	if !strings.Contains(c.Output(), "schema: missing column apiKeys.accessAllow") {
		t.Fatalf("output %q", c.Output())
	}
}

func TestDBCheckOfAMissingDatabaseFails(t *testing.T) {
	r := cli.NewRig(t)
	r.OpenErr = errors.New("no database at the configured path")
	if err := (&db.Check{R: r.Runtime()}).Run(&cli.DBConsole{}); err == nil {
		t.Fatal("check of a missing database succeeded")
	}
}

func TestDBVacuumAsksAndAcceptsYes(t *testing.T) {
	r := cli.NewRig(t)
	c := &cli.DBConsole{Answers: []string{"y"}}
	if err := (&db.Vacuum{R: r.Runtime()}).Run(c); err != nil {
		t.Fatal(err)
	}
	if len(c.Asked) != 1 || !strings.Contains(c.Asked[0], "[y/N]") {
		t.Fatalf("prompt %q", c.Asked)
	}
	if c.Output() != "database vacuumed" {
		t.Fatalf("output %q", c.Output())
	}
	if r.Modes[0] != data.ModeWrite {
		t.Fatalf("mode %d: a vacuum needs the writer", r.Modes[0])
	}
}

func TestDBVacuumDeclinedChangesNothing(t *testing.T) {
	for _, answer := range []string{"n", "", "yes please", "Y!", " "} {
		r := cli.NewRig(t)
		c := &cli.DBConsole{Answers: []string{answer}}
		err := (&db.Vacuum{R: r.Runtime()}).Run(c)
		if err == nil || strings.Contains(c.Output(), "vacuumed") {
			t.Errorf("answer %q was accepted", answer)
		}
		if len(r.Modes) != 0 {
			t.Errorf("answer %q: the database was opened before the answer", answer)
		}
	}
}

func TestDBVacuumAcceptsYesAndYesInAnyCase(t *testing.T) {
	for _, answer := range []string{"y", "Y", "yes", "YES", " yes "} {
		r := cli.NewRig(t)
		if err := (&db.Vacuum{R: r.Runtime()}).Run(&cli.DBConsole{Answers: []string{answer}}); err != nil {
			t.Errorf("answer %q refused: %v", answer, err)
		}
	}
}

func TestDBVacuumWithoutATerminalNeedsYes(t *testing.T) {
	r := cli.NewRig(t)
	r.TTY = false
	c := &cli.DBConsole{Answers: []string{"y"}}
	if err := (&db.Vacuum{R: r.Runtime()}).Run(c); err == nil {
		t.Fatal("vacuum ran on a non-terminal without --yes")
	}
	if len(c.Asked) != 0 {
		t.Fatal("a prompt was shown without a terminal")
	}
	c = &cli.DBConsole{Flags: map[string]bool{"yes": true}}
	if err := (&db.Vacuum{R: r.Runtime()}).Run(c); err != nil {
		t.Fatalf("--yes refused: %v", err)
	}
	if len(c.Asked) != 0 {
		t.Fatal("--yes still asked")
	}
}

func TestDBVacuumRefusesWhileTheInstanceLockIsHeld(t *testing.T) {
	r := cli.NewRig(t)
	held, err := lock.Acquire(r.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	err = (&db.Vacuum{R: r.Runtime()}).Run(&cli.DBConsole{Flags: map[string]bool{"yes": true}})
	if !errors.Is(err, lock.ErrHeld) {
		t.Fatalf("err = %v", err)
	}
}

func TestDBVacuumReleasesTheLockAfterwards(t *testing.T) {
	r := cli.NewRig(t)
	if err := (&db.Vacuum{R: r.Runtime()}).Run(&cli.DBConsole{Flags: map[string]bool{"yes": true}}); err != nil {
		t.Fatal(err)
	}
	l, err := lock.Acquire(r.Dir)
	if err != nil {
		t.Fatalf("the lock is still held after the command: %v", err)
	}
	_ = l.Release()
}

func TestDBVacuumReleasesTheLockWhenItFails(t *testing.T) {
	r := cli.NewRig(t)
	rt := r.Runtime()
	inner := rt.Open
	rt.Open = func(ctx context.Context, m data.Mode) (*command.Handle, error) {
		if _, err := inner(ctx, m); err != nil {
			return nil, err
		}
		return nil, errors.New("open failed")
	}
	if err := (&db.Vacuum{R: rt}).Run(&cli.DBConsole{Flags: map[string]bool{"yes": true}}); err == nil {
		t.Fatal("a failed open succeeded")
	}
	l, err := lock.Acquire(r.Dir)
	if err != nil {
		t.Fatalf("a failed command left the lock held: %v", err)
	}
	_ = l.Release()
}

func TestDBVacuumReclaimsSpace(t *testing.T) {
	r := cli.NewRig(t)
	big := strings.Repeat("v", 2000)
	for i := range 300 {
		if err := r.St.KV().Set(context.Background(), "bulk", strings.Repeat("k", 8)+strings.Repeat("x", i%50)+string(rune('a'+i%26))+string(rune('a'+i/26%26)), `"`+big+`"`); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.St.SQ.DB.Statement(`DELETE FROM "kv" WHERE "scope" = 'bulk'`); err != nil {
		t.Fatal(err)
	}
	if err := r.St.Checkpoint(context.Background()); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(r.St.SQ.File)
	if err := (&db.Vacuum{R: r.Runtime()}).Run(&cli.DBConsole{Flags: map[string]bool{"yes": true}}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(r.St.SQ.File)
	if after.Size() >= before.Size()/2 {
		t.Fatalf("file %d -> %d bytes", before.Size(), after.Size())
	}
}

func TestDBCommandsRejectABadConfigurationWithoutQuotingIt(t *testing.T) {
	r := cli.NewRig(t)
	r.OpenErr = errors.New("settings: DB_ENCRYPTION_SECRET: must be exactly 64 hex characters")
	for name, cmd := range map[string]interface{ Run(command.Console) error }{
		"backup": &db.Backup{R: r.Runtime()}, "check": &db.Check{R: r.Runtime()}, "vacuum": &db.Vacuum{R: r.Runtime()},
	} {
		c := &cli.DBConsole{Flags: map[string]bool{"yes": true}}
		err := cmd.Run(c)
		if err == nil || !strings.Contains(err.Error(), "DB_ENCRYPTION_SECRET") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func pgStore(t *testing.T) *repository.Store {
	t.Helper()
	st := store.New(t)
	s, err := repository.New(repository.Options{DB: st.SQ.DB, Log: st.SQ.Log, Dialect: dialect.Postgres})
	if err != nil {
		t.Fatal(err)
	}
	return s
}
