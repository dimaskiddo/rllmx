package data

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/dimaskiddo/rllmx/internal/store/sqldb"
)

func TestWriterDSNKeepsTheSettingsTheStoreDependsOn(t *testing.T) {
	dsn := sqliteMainDSN(filepath.Join("/data", "with space", "db", "data.sqlite"))
	for _, want := range []string{
		"file:/data/with%20space/db/data.sqlite?",
		"_txlock=immediate",
		"_pragma=busy_timeout(5000)",
		"_pragma=journal_mode(WAL)",
		"_pragma=foreign_keys(ON)",
		"_pragma=secure_delete(ON)",
		"_pragma=synchronous(NORMAL)",
	} {
		if !strings.Contains(dsn, want) {
			t.Errorf("writer DSN %q lacks %q", dsn, want)
		}
	}
}

// The usage file holds metadata alone, so its pages need no zeroing beyond what
// the delete already writes.
func TestTheAnalyticsDSNDoesNotPayForZeroingFreePages(t *testing.T) {
	dsn := sqliteAnalyticsDSN("/data/analytics.sqlite")
	if !strings.Contains(dsn, "_pragma=secure_delete(FAST)") {
		t.Errorf("analytics DSN %q must overwrite only where it costs no extra write", dsn)
	}
	if strings.Contains(dsn, "_pragma=secure_delete(ON)") {
		t.Errorf("analytics DSN %q zeroes free pages on top of the delete", dsn)
	}
}

func TestExtraPragmasRunBeforeTheJournalMode(t *testing.T) {
	dsn := sqliteAnalyticsDSN("/data/analytics.sqlite")
	av, wal := strings.Index(dsn, "auto_vacuum(2)"), strings.Index(dsn, "journal_mode(WAL)")
	if av < 0 || wal < 0 || av > wal {
		t.Fatalf("auto_vacuum only applies to a file with no tables, so it must come first: %q", dsn)
	}
}

func TestReadOnlyDSNCannotWriteOrChangeTheJournal(t *testing.T) {
	dsn := sqliteReadOnlyDSN("/data/db/data.sqlite")
	for _, want := range []string{"mode=ro", "_pragma=query_only(1)"} {
		if !strings.Contains(dsn, want) {
			t.Errorf("read-only DSN %q lacks %q", dsn, want)
		}
	}
	for _, bad := range []string{"journal_mode", "_txlock", "secure_delete"} {
		if strings.Contains(dsn, bad) {
			t.Errorf("read-only DSN %q must not set %s: setting it is a write", dsn, bad)
		}
	}
}

func TestTheBackupDSNIsReadOnlyButAllowsVacuumInto(t *testing.T) {
	dsn := sqliteBackupDSN("/data/db/data.sqlite")
	if !strings.Contains(dsn, "mode=ro") {
		t.Fatalf("backup DSN %q must open the file read-only", dsn)
	}
	for _, bad := range []string{"query_only", "journal_mode", "_txlock", "secure_delete"} {
		if strings.Contains(dsn, bad) {
			t.Errorf("backup DSN %q must not set %s: query_only makes VACUUM INTO fail, the rest are writes", dsn, bad)
		}
	}
}

// The DSN strings are only as good as what the driver does with them, so each
// setting is read back from the connection the production DSN opens.
func TestTheSQLiteDSNsApplyTheirPragmas(t *testing.T) {
	dir := t.TempDir()

	main := filepath.Join(dir, "data.sqlite")
	db, err := sqldb.Open(sqldb.SQLite, sqliteMainDSN(main), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for pragma, want := range map[string]string{
		"journal_mode":  "wal",
		"busy_timeout":  "5000",
		"secure_delete": "1",
		"foreign_keys":  "1",
		"synchronous":   "1",
	} {
		if got := readPragma(t, db, pragma); got != want {
			t.Errorf("main %s = %q, want %q", pragma, got, want)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	analytics := filepath.Join(dir, "analytics.sqlite")
	ad, err := sqldb.Open(sqldb.SQLite, sqliteAnalyticsDSN(analytics), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer ad.Close()
	for pragma, want := range map[string]string{
		"auto_vacuum":   "2",
		"secure_delete": "2",
	} {
		if got := readPragma(t, ad, pragma); got != want {
			t.Errorf("analytics %s = %q, want %q", pragma, got, want)
		}
	}
	if err := ad.Close(); err != nil {
		t.Fatal(err)
	}

	ro, err := sqldb.Open(sqldb.SQLite, sqliteReadOnlyDSN(main), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if got := readPragma(t, ro, "query_only"); got != "1" {
		t.Errorf("read-only query_only = %q, want 1", got)
	}
	if err := ro.Statement(`CREATE TABLE "probe"("id" INTEGER)`); err == nil {
		t.Fatal("a read-only connection accepted a write")
	}
}

func readPragma(t *testing.T, db sqldb.Conn, name string) string {
	t.Helper()
	var rows []string
	if err := db.Select(&rows, `PRAGMA `+name); err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	if len(rows) == 0 {
		t.Fatalf("read %s: no row", name)
	}
	return strings.ToLower(rows[0])
}

// The driver reads what postgresDSN writes: a password with URL metacharacters,
// the schema as a runtime parameter, and each ssl mode the settings allow.
func TestThePostgresDSNIsReadBackByTheDriver(t *testing.T) {
	dsn := postgresDSN("db.internal", 6432, "rllmx", "p@ss/w:rd?#", "main", "disable", "tenant1")
	cfg, err := pgconn.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("driver rejected %q: %v", dsn, err)
	}
	if cfg.Host != "db.internal" || cfg.Port != 6432 || cfg.User != "rllmx" || cfg.Database != "main" {
		t.Fatalf("host, port, user or database lost: %+v", cfg)
	}
	if cfg.Password != "p@ss/w:rd?#" {
		t.Fatalf("password changed on the way in: %q", cfg.Password)
	}
	if cfg.RuntimeParams["search_path"] != "tenant1" {
		t.Fatalf("search_path = %q, want tenant1", cfg.RuntimeParams["search_path"])
	}
	if cfg.TLSConfig != nil {
		t.Fatal("sslmode=disable still configured TLS")
	}
	for _, mode := range []string{"disable", "allow", "prefer", "require", "verify-ca", "verify-full"} {
		if _, err := pgconn.ParseConfig(postgresDSN("h", 5432, "u", "p", "d", mode, "")); err != nil {
			t.Errorf("sslmode=%s refused: %v", mode, err)
		}
	}
}
