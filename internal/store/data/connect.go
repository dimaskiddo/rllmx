package data

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/platform/file"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/sqldb"
)

// Connect opens one of the store connections. Every caller opens its own pool
// and closes it; the store, the server and a command never share one.
func Connect(s *settings.Store, name string) (sqldb.Conn, error) {
	dsn := DSN(s, name)
	if dsn == "" {
		return sqldb.Conn{}, fmt.Errorf("data: connection %q has no dsn", name)
	}
	driver := sqldb.SQLite
	if strings.HasPrefix(name, settings.EnginePostgres) {
		driver = sqldb.Postgres
	}
	return sqldb.Open(driver, dsn, s.MaxOpenConns)
}

// DSN is the connection string of a named connection.
func DSN(s *settings.Store, name string) string {
	switch name {
	case "sqlite":
		return sqliteMainDSN(s.File)
	case "sqlite_ro":
		return sqliteReadOnlyDSN(s.File)
	case "sqlite_backup":
		return sqliteBackupDSN(s.File)
	case "sqlite_analytics":
		return sqliteAnalyticsDSN(s.AnalyticsFile)
	case "postgres":
		return postgresDSN(s.Postgres.Host, s.Postgres.Port, s.Postgres.Username, s.Postgres.Password, s.Postgres.Database, s.Postgres.SSLMode, s.PGSchema)
	case "postgres_analytics":
		return postgresDSN(s.Postgres.Host, s.Postgres.Port, s.Postgres.Username, s.Postgres.Password, s.Postgres.AnalyticsDatabase, s.Postgres.SSLMode, "rllmx_analytics")
	}
	return ""
}

// sqliteDSN builds a file URI for a writable database with the settings the
// driver does not apply itself: a busy wait, WAL, foreign keys on and immediate
// write transactions. extra pragmas run before the journal mode is set, because
// auto_vacuum only takes effect on a file that has no tables yet. The path is
// escaped because the project folder may contain spaces.
func sqliteDSN(path string, extra ...string) string {
	dsn := file.URI(path) + "?_txlock=immediate&" + dialect.BusyWait
	for _, p := range extra {
		dsn += "&_pragma=" + p
	}
	return dsn +
		"&_pragma=journal_mode(WAL)" +
		"&_pragma=synchronous(NORMAL)" +
		"&_pragma=foreign_keys(ON)" +
		"&_pragma=temp_store(MEMORY)"
}

// sqliteMainDSN overwrites deleted content: the configuration file holds sealed
// secrets, and a row removed from it must not stay readable on a free page.
func sqliteMainDSN(path string) string {
	return sqliteDSN(path, "secure_delete(ON)")
}

// sqliteAnalyticsDSN keeps deleted content only where zeroing costs no extra
// write. Usage rows hold metadata alone, and the nightly prune would otherwise
// rewrite every page it frees.
func sqliteAnalyticsDSN(path string) string {
	return sqliteDSN(path, "auto_vacuum(2)", "secure_delete(FAST)")
}

// sqliteReadOnlyDSN opens an existing file for reading only: a missing file is
// an error, not a new empty database, and a write fails in SQLite itself. The
// journal mode is left alone, because setting it is a write.
func sqliteReadOnlyDSN(path string) string {
	return file.URI(path) + "?mode=ro&" + dialect.BusyWait + "&_pragma=query_only(1)"
}

// sqliteBackupDSN is the read-only open a backup copy is made from. It differs
// from sqliteReadOnlyDSN by leaving query_only off: SQLite refuses VACUUM INTO
// under it, while mode=ro alone already stops every write to the source.
func sqliteBackupDSN(path string) string {
	return file.URI(path) + "?mode=ro&" + dialect.BusyWait
}

// postgresDSN builds the URL the lib/pq driver opens. The user and password are
// escaped so a password with an @ or a / works.
func postgresDSN(host string, port int, user, password, database, sslmode, schema string) string {
	u := url.URL{Scheme: "postgres", User: url.UserPassword(user, password), Host: net.JoinHostPort(host, strconv.Itoa(port)), Path: "/" + database}
	q := url.Values{}
	q.Set("sslmode", sslmode)
	if schema != "" {
		q.Set("search_path", schema)
	}
	u.RawQuery = q.Encode()
	return u.String()
}
