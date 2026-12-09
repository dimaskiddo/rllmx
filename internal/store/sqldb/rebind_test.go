package sqldb

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/dimaskiddo/rllmx/internal/store/dialect"
)

type spyDriver struct {
	mu      sync.Mutex
	queries []string
}

func (d *spyDriver) Open(string) (driver.Conn, error) { return spyConn{d}, nil }

type spyConn struct{ d *spyDriver }

func (spyConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (spyConn) Close() error                        { return nil }
func (spyConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }

func (c spyConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	c.d.mu.Lock()
	c.d.queries = append(c.d.queries, q)
	c.d.mu.Unlock()
	return emptyRows{}, nil
}

type emptyRows struct{}

func (emptyRows) Columns() []string         { return []string{"x"} }
func (emptyRows) Close() error              { return nil }
func (emptyRows) Next([]driver.Value) error { return io.EOF }

// PostgreSQL understands only $1, so a schema lookup that still carries a
// question mark fails at start-up on that engine and on no other.
func TestSchemaLookupsAreRebindForPostgres(t *testing.T) {
	spy := &spyDriver{}
	sql.Register("sqldb-spy", spy)
	raw, err := sql.Open("sqldb-spy", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	c := Conn{ctx: context.Background(), db: sqlx.NewDb(raw, "sqldb-spy"), kind: dialect.Postgres}

	if _, err := c.HasTable("requests"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.HasTable("rllmx_analytics.requests"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Columns("requests"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Indexes("requests"); err != nil {
		t.Fatal(err)
	}
	if len(spy.queries) != 4 {
		t.Fatalf("ran %d queries, want 4", len(spy.queries))
	}
	for _, q := range spy.queries {
		if strings.Contains(q, "?") || !strings.Contains(q, "$1") {
			t.Fatalf("query was not rebound: %s", q)
		}
	}
}

// An address nothing answers on must fail at the ping's own deadline instead of
// the operating system's. A listener that never accepts stands in for it.
func TestOpenGivesUpOnAServerThatNeverAnswers(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	dsn := "host=" + host + " port=" + port + " user=u dbname=d sslmode=disable connect_timeout=1"

	start := time.Now()
	if _, err := Open(Postgres, dsn, 1); err == nil {
		t.Fatal("a server that never answered was reported as open")
	}
	if took := time.Since(start); took > pingTimeout+5*time.Second {
		t.Fatalf("Open took %v, want about %v at most", took, pingTimeout)
	}
}

func TestThePostgresDriverNameIsRegistered(t *testing.T) {
	for _, name := range sql.Drivers() {
		if name == Postgres {
			return
		}
	}
	t.Fatalf("no database/sql driver named %q: %v", Postgres, sql.Drivers())
}
