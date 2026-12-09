// Package sqldb is the database layer: one connection or transaction, row
// scanning with `db` tags, and the schema questions the store asks. Every
// statement is written by the caller; nothing here builds one.
package sqldb

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
	// The two drivers register themselves with database/sql.
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"

	"github.com/dimaskiddo/rllmx/internal/store/dialect"
)

// Driver names a database/sql driver this package opens.
const (
	// SQLite is the CGO-free SQLite driver; its DSN carries the pragmas.
	SQLite = "sqlite"
	// Postgres is pgx's database/sql driver. Arguments travel as bound values
	// in the extended protocol, never inside the statement text.
	Postgres = "pgx"
)

// pingTimeout bounds the check Open makes that the database answers.
const pingTimeout = 10 * time.Second

// QuoteIdent quotes an identifier, doubling an embedded double quote so the
// name cannot end early. Callers pass a constant or a name already held to the
// identifier shape.
func QuoteIdent(id string) string { return `"` + strings.ReplaceAll(id, `"`, `""`) + `"` }

// Result is what a write changed.
type Result struct {
	RowsAffected int64
}

// Conn is one connection or one transaction over it. A transaction's Conn has
// no pool of its own. The zero value is invalid: every call fails rather than
// panics, because a store built without a connection is a wiring mistake, not a
// reason to take the process down.
type Conn struct {
	ctx  context.Context
	db   *sqlx.DB
	tx   *sqlx.Tx
	kind dialect.Dialect
}

// Open connects and sets the pool the server and the commands both use. The
// pool is checked once here, so an unreachable database is reported at start
// and a SQLite file that does not exist yet is created before anything asks
// whether its schema is missing.
func Open(driver, dsn string, maxOpen int) (Conn, error) {
	switch driver {
	case SQLite, Postgres:
	default:
		return Conn{}, fmt.Errorf("sqldb: unknown driver %q", driver)
	}
	if driver == SQLite && !strings.Contains(dsn, "_dqs=") {
		separator := "?"
		if strings.Contains(dsn, "?") {
			separator = "&"
		}
		// Double-quoted identifiers stay identifiers: a mistyped column name
		// fails instead of silently reading as a string literal.
		dsn += separator + "_dqs=0"
	}
	db, err := sqlx.Open(driver, dsn)
	if err != nil {
		return Conn{}, err
	}
	if maxOpen > 0 {
		db.SetMaxIdleConns(maxOpen)
		db.SetMaxOpenConns(maxOpen)
	}
	db.SetConnMaxIdleTime(time.Hour)
	db.SetConnMaxLifetime(time.Hour)
	// An unreachable server must not hold the start for the operating system's
	// connect timeout, which is minutes.
	ping, cancel := context.WithTimeout(context.Background(), pingTimeout)
	defer cancel()
	if err := db.PingContext(ping); err != nil {
		_ = db.Close()
		return Conn{}, err
	}
	kind := dialect.SQLite
	if driver == Postgres {
		kind = dialect.Postgres
	}
	return Conn{ctx: context.Background(), db: db, kind: kind}, nil
}

// Valid reports whether the connection was opened.
func (c Conn) Valid() bool { return c.db != nil || c.tx != nil }

// Close closes the pool. A transaction's Conn closes nothing.
func (c Conn) Close() error {
	if c.db == nil {
		return nil
	}
	return c.db.Close()
}

// WithContext derives a connection whose statements carry ctx.
func (c Conn) WithContext(ctx context.Context) Conn {
	c.ctx = ctx
	return c
}

// Select reads into dest. A slice takes every row; any other destination takes
// exactly one and fails with sql.ErrNoRows when there is none. A column the
// destination has no field for is ignored outside a transaction, and is an
// error inside one, so a statement written against the wrong table is caught
// where it can still be fixed.
func (c Conn) Select(dest any, query string, args ...any) error {
	if !c.Valid() {
		return errNoConnection
	}
	slice := reflect.Indirect(reflect.ValueOf(dest)).Kind() == reflect.Slice
	if c.tx != nil {
		if slice {
			return c.tx.SelectContext(c.ctx, dest, query, args...)
		}
		return c.tx.GetContext(c.ctx, dest, query, args...)
	}
	db := c.db.Unsafe()
	if slice {
		return db.SelectContext(c.ctx, dest, query, args...)
	}
	return db.GetContext(c.ctx, dest, query, args...)
}

// Statement runs a statement and discards its result.
func (c Conn) Statement(query string, args ...any) error {
	_, err := c.Exec(query, args...)
	return err
}

// Insert runs an insert. It is a statement like any other; the name says what
// the caller means.
func (c Conn) Insert(query string, args ...any) (Result, error) { return c.Exec(query, args...) }

// Delete runs a delete. It is a statement like any other.
func (c Conn) Delete(query string, args ...any) (Result, error) { return c.Exec(query, args...) }

// Exec runs a statement and reports what it changed.
func (c Conn) Exec(query string, args ...any) (Result, error) {
	if !c.Valid() {
		return Result{}, errNoConnection
	}
	var (
		res interface{ RowsAffected() (int64, error) }
		err error
	)
	if c.tx != nil {
		res, err = c.tx.ExecContext(c.ctx, query, args...)
	} else {
		res, err = c.db.ExecContext(c.ctx, query, args...)
	}
	if err != nil {
		return Result{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Result{}, err
	}
	return Result{RowsAffected: n}, nil
}

// Transaction runs fn in one transaction, committed when fn returns nil and
// rolled back otherwise. A panic in fn becomes an error after the rollback, so
// the caller sees a failed write rather than a crash with the write lock held.
func (c Conn) Transaction(fn func(tx Conn) error) (err error) {
	if c.db == nil {
		return errNoConnection
	}
	tx, err := c.db.BeginTxx(c.ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if re := recover(); re != nil {
			err = fmt.Errorf("panic: %v", re)
			if rbErr := tx.Rollback(); rbErr != nil {
				err = errors.Join(err, rbErr)
			}
		}
	}()
	if err = fn(Conn{ctx: c.ctx, tx: tx, kind: c.kind}); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// HasTable reports whether a table exists. A PostgreSQL name may be qualified
// with its schema; an unqualified one is looked up in the current schema only.
func (c Conn) HasTable(name string) (bool, error) {
	var n []int64
	var err error
	if c.kind == dialect.Postgres {
		schema, table, qualified := strings.Cut(name, ".")
		if !qualified {
			schema, table = "", name
		}
		if schema == "" {
			err = c.Select(&n, dialect.Rebind(`SELECT count(*) FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = ?`, c.kind), table)
		} else {
			err = c.Select(&n, dialect.Rebind(`SELECT count(*) FROM information_schema.tables WHERE table_schema = ? AND table_name = ?`, c.kind), schema, table)
		}
	} else {
		err = c.Select(&n, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name)
	}
	if err != nil {
		return false, err
	}
	return len(n) == 1 && n[0] > 0, nil
}

// Columns lists a table's columns in declaration order.
func (c Conn) Columns(table string) ([]string, error) {
	query := `SELECT name FROM pragma_table_info(?)`
	if c.kind == dialect.Postgres {
		query = `SELECT column_name FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = ? ORDER BY ordinal_position`
	}
	var names []string
	if err := c.Select(&names, dialect.Rebind(query, c.kind), table); err != nil {
		return nil, err
	}
	return names, nil
}

// Indexes lists the names of a table's indexes.
func (c Conn) Indexes(table string) ([]string, error) {
	query := `SELECT name FROM pragma_index_list(?)`
	if c.kind == dialect.Postgres {
		query = `SELECT indexname FROM pg_indexes WHERE schemaname = current_schema() AND tablename = ?`
	}
	var names []string
	if err := c.Select(&names, dialect.Rebind(query, c.kind), table); err != nil {
		return nil, err
	}
	return names, nil
}

// Sql runs one DDL statement. It is a statement like any other; the name says
// what the caller means.
func (c Conn) Sql(query string) error { return c.Statement(query) }

var errNoConnection = errors.New("sqldb: no connection")
