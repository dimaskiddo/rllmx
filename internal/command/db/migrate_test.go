package db_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/command/db"
	"github.com/dimaskiddo/rllmx/internal/store/data"
	"github.com/dimaskiddo/rllmx/internal/store/lock"
	"github.com/dimaskiddo/rllmx/tests/cli"
	"github.com/dimaskiddo/rllmx/tests/store"
)

func TestDBMigrateCreatesTheSchema(t *testing.T) {
	r := cli.NewRig(t)
	r.St = store.New(t)
	c := &cli.DBConsole{}
	if err := (&db.Migrate{R: r.Runtime()}).Run(c); err != nil {
		t.Fatal(err)
	}
	missing, err := r.St.NeedsMigration(context.Background())
	if err != nil || missing {
		t.Fatalf("needs migration = %v, %v", missing, err)
	}
	var version []string
	if err := r.St.SQ.DB.Select(&version, `SELECT "value" FROM "_meta" WHERE "key" = 'schemaVersion'`); err != nil || len(version) != 1 {
		t.Fatalf("_meta = %v, %v", version, err)
	}
	if len(r.Modes) != 1 || r.Modes[0] != data.ModeInit {
		t.Fatalf("modes = %v, want ModeInit", r.Modes)
	}
	if !strings.Contains(c.Output(), "schema is up to date") {
		t.Fatalf("output %q", c.Output())
	}
}

func TestDBMigrateRefusesWhileTheServerHoldsTheLock(t *testing.T) {
	r := cli.NewRig(t)
	r.St = store.New(t)
	held, err := lock.Acquire(r.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	if err := (&db.Migrate{R: r.Runtime()}).Run(&cli.DBConsole{}); !errors.Is(err, lock.ErrHeld) {
		t.Fatalf("err = %v", err)
	}
}
