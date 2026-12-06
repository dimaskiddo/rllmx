package tests

import (
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/platform/file"
	"github.com/dimaskiddo/rllmx/internal/store/sqldb"
)

var connectionSeq atomic.Int64

// Conn is a real connection a test opened, on either engine.
type Conn struct {
	DB  sqldb.Conn
	Log *Log
	// File is the SQLite file, empty on PostgreSQL.
	File string
	// PGSchema is the PostgreSQL schema the test owns, empty on SQLite.
	PGSchema string
	Name     string
}

// Close releases the connection pool, so the file can be removed on every
// platform. It is safe to call twice.
func (s *Conn) Close() error {
	err := s.DB.Close()
	s.DB = sqldb.Conn{}
	return err
}

// NewSQLite builds a connection over a file in t.TempDir(). An in-memory
// database is not used, since every pooled connection would see its own empty
// one.
func NewSQLite(t testing.TB) *Conn {
	t.Helper()
	return OpenSQLite(t, filepath.Join(t.TempDir(), "data.sqlite"))
}

// OpenSQLite is NewSQLite over a file the test chose, for example a copy of a
// fixture database.
func OpenSQLite(t testing.TB, path string) *Conn {
	t.Helper()
	return open(t, path, writableDSN(path))
}

// OpenSQLiteReadOnly opens an existing file for reading only, the way the
// sqlite_ro connection does: a write fails in SQLite itself.
func OpenSQLiteReadOnly(t testing.TB, path string) *Conn {
	t.Helper()
	return OpenSQLiteWithQuery(t, path, "mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(1)")
}

// OpenSQLiteWithQuery opens path with the given DSN query string, for a test
// that needs a setting the other openers do not give, such as a short busy wait.
func OpenSQLiteWithQuery(t testing.TB, path, query string) *Conn {
	t.Helper()
	return open(t, path, file.URI(path)+"?"+query)
}

func open(t testing.TB, path, dsn string) *Conn {
	t.Helper()
	logger := &Log{}
	handle, err := sqldb.Open(sqldb.SQLite, dsn, 4)
	if err != nil {
		t.Fatalf("tests: open sqlite: %v", err)
	}
	s := &Conn{DB: handle, Log: logger, File: path, Name: fmt.Sprintf("sqlite_test_%d", connectionSeq.Add(1))}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func writableDSN(path string) string {
	return file.URI(path) + "?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=secure_delete(ON)"
}
