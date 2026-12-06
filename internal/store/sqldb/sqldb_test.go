package sqldb

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/platform/file"
)

func openTest(t *testing.T) Conn {
	t.Helper()
	c, err := Open(SQLite, file.URI(filepath.Join(t.TempDir(), "t.sqlite"))+"?_pragma=busy_timeout(5000)", 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

type row struct {
	ID   string `db:"id"`
	Data string `db:"data"`
}

// The caller sets the pool, because a request makes more than one read.
func TestThePoolSizeIsWhatTheCallerAsksFor(t *testing.T) {
	for _, n := range []int{0, 6} {
		c, err := Open(SQLite, file.URI(filepath.Join(t.TempDir(), "t.sqlite")), n)
		if err != nil {
			t.Fatal(err)
		}
		if got := c.db.Stats().MaxOpenConnections; got != n {
			t.Fatalf("max open = %d, want %d", got, n)
		}
		_ = c.Close()
	}
}

func TestSelectReadsASliceAndOneRow(t *testing.T) {
	c := openTest(t)
	if err := c.Sql(`CREATE TABLE "probe" ("id" TEXT PRIMARY KEY, "data" TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		if _, err := c.Insert(`INSERT INTO "probe" ("id","data") VALUES (?,?)`, id, "x"); err != nil {
			t.Fatal(err)
		}
	}
	var many []row
	if err := c.Select(&many, `SELECT "id","data" FROM "probe" ORDER BY "id"`); err != nil || len(many) != 2 || many[1].ID != "b" {
		t.Fatalf("rows = %+v, err = %v", many, err)
	}
	var one row
	if err := c.Select(&one, `SELECT "id","data" FROM "probe" WHERE "id" = ?`, "a"); err != nil || one.Data != "x" {
		t.Fatalf("row = %+v, err = %v", one, err)
	}
	if err := c.Select(&one, `SELECT "id" FROM "probe" WHERE "id" = ?`, "none"); err == nil {
		t.Fatal("a missing row read as a zero value")
	}
}

func TestAnExtraColumnIsIgnoredOutsideATransaction(t *testing.T) {
	c := openTest(t)
	if err := c.Sql(`CREATE TABLE "probe" ("id" TEXT PRIMARY KEY, "data" TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Insert(`INSERT INTO "probe" ("id","data") VALUES ('a','x')`); err != nil {
		t.Fatal(err)
	}
	var rows []row
	if err := c.Select(&rows, `SELECT "id","data",42 AS "extra" FROM "probe"`); err != nil || len(rows) != 1 {
		t.Fatalf("rows = %+v, err = %v: an extra column is ignored outside a transaction", rows, err)
	}
}

func TestTransactionRollsBackOnError(t *testing.T) {
	c := openTest(t)
	if err := c.Sql(`CREATE TABLE "probe" ("id" TEXT PRIMARY KEY, "data" TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	err := c.Transaction(func(tx Conn) error {
		if _, err := tx.Insert(`INSERT INTO "probe" ("id","data") VALUES ('a','x')`); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	var n []int64
	if err := c.Select(&n, `SELECT count(*) FROM "probe"`); err != nil || n[0] != 0 {
		t.Fatalf("count = %v, err = %v", n, err)
	}
}

// A panic must become an error after the rollback, so a caller sees a failed
// write rather than a crash with the writer held.
func TestTransactionRollsBackOnPanic(t *testing.T) {
	c := openTest(t)
	if err := c.Sql(`CREATE TABLE "probe" ("id" TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	err := c.Transaction(func(tx Conn) error {
		if _, err := tx.Insert(`INSERT INTO "probe" ("id") VALUES ('a')`); err != nil {
			return err
		}
		panic("boom")
	})
	if err == nil {
		t.Fatal("a panic was swallowed")
	}
	if err := c.Transaction(func(tx Conn) error {
		_, err := tx.Insert(`INSERT INTO "probe" ("id") VALUES ('b')`)
		return err
	}); err != nil {
		t.Fatalf("the writer stayed held: %v", err)
	}
}

func TestCatalogQuestions(t *testing.T) {
	c := openTest(t)
	if err := c.Sql(`CREATE TABLE "probe" ("id" TEXT PRIMARY KEY, "data" TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := c.Sql(`CREATE INDEX "idx_probe_data" ON "probe" ("data")`); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.HasTable("probe"); err != nil || !ok {
		t.Fatalf("HasTable = %v, %v", ok, err)
	}
	if ok, err := c.HasTable("missing"); err != nil || ok {
		t.Fatalf("HasTable(missing) = %v, %v", ok, err)
	}
	cols, err := c.Columns("probe")
	if err != nil || len(cols) != 2 || cols[0] != "id" || cols[1] != "data" {
		t.Fatalf("Columns = %v, %v", cols, err)
	}
	idx, err := c.Indexes("probe")
	found := false
	for _, name := range idx {
		found = found || name == "idx_probe_data"
	}
	if err != nil || !found {
		t.Fatalf("Indexes = %v, %v", idx, err)
	}
}

func TestAnInvalidConnectionFailsEveryCall(t *testing.T) {
	var c Conn
	if err := c.Statement(`SELECT 1`); !errors.Is(err, errNoConnection) {
		t.Fatalf("Statement = %v", err)
	}
	if err := c.Transaction(func(Conn) error { return nil }); !errors.Is(err, errNoConnection) {
		t.Fatalf("Transaction = %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close = %v", err)
	}
}
