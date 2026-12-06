// Package cli holds the consoles and rigs the command tests share. A command
// family package keeps its tests beside its code, so what they all need lives
// here rather than in one family's files.
package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/command"
	"github.com/dimaskiddo/rllmx/internal/store/analytics"
	"github.com/dimaskiddo/rllmx/internal/store/data"
	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/sqldb"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/store"
)

// Console records what a command prints. Prompts panic, which is how a test
// notices a command that asks for input it never queued.
type Console struct {
	Lines []string
	Errs  []string
}

func (*Console) Deadline() (time.Time, bool)  { return time.Time{}, false }
func (*Console) Done() <-chan struct{}        { return nil }
func (*Console) Err() error                   { return nil }
func (*Console) Value(any) any                { return nil }
func (c *Console) Line(m string)              { c.Lines = append(c.Lines, m) }
func (c *Console) Info(m string)              { c.Lines = append(c.Lines, m) }
func (c *Console) Error(m string)             { c.Errs = append(c.Errs, m) }
func (c *Console) Warning(m string)           { c.Lines = append(c.Lines, "warning: "+m) }
func (c *Console) Table([]string, [][]string) {}
func (c *Console) Option(string) string       { return "" }
func (c *Console) OptionBool(string) bool     { return false }
func (c *Console) Argument(int) string        { return "" }
func (c *Console) Args() []string             { return nil }
func (c *Console) Ask(string) (string, error) { panic("no prompt queued") }
func (c *Console) Secret(string) (string, error) {
	panic("no prompt queued")
}
func (c *Console) Output() string { return strings.Join(c.Lines, "\n") }

// DBConsole answers the options and the one prompt a db command uses.
type DBConsole struct {
	Console
	Opts    map[string]string
	Flags   map[string]bool
	Answers []string
	Asked   []string
}

func (c *DBConsole) Option(k string) string   { return c.Opts[k] }
func (c *DBConsole) OptionBool(k string) bool { return c.Flags[k] }
func (c *DBConsole) Ask(q string) (string, error) {
	c.Asked = append(c.Asked, q)
	if len(c.Answers) == 0 {
		return "", errors.New("no answer")
	}
	a := c.Answers[0]
	c.Answers = c.Answers[1:]
	return a, nil
}

// ImportConsole answers the prompts an import asks: the y/N confirmation and the
// typed DROP word.
type ImportConsole struct{ DBConsole }

// AuthConsole answers the hidden prompts and the one yes/no question the auth
// commands use. A prompt that was never queued is an error, so a command that
// asks for more than the test expects fails instead of hanging.
type AuthConsole struct {
	Console
	Opts         map[string]string
	Flags        map[string]bool
	Secrets      []string
	Asked        []string
	Errors       []string
	TableRows    [][]string
	TableHeaders []string
}

func (c *AuthConsole) Option(k string) string   { return c.Opts[k] }
func (c *AuthConsole) OptionBool(k string) bool { return c.Flags[k] }
func (c *AuthConsole) Argument(int) string      { return c.Opts["arg0"] }
func (c *AuthConsole) Ask(q string) (string, error) {
	return c.answer(q, "no answer")
}
func (c *AuthConsole) Secret(q string) (string, error) {
	return c.answer(q, "no secret queued")
}
func (c *AuthConsole) answer(q, empty string) (string, error) {
	c.Asked = append(c.Asked, q)
	if len(c.Secrets) == 0 {
		return "", errors.New(empty)
	}
	a := c.Secrets[0]
	c.Secrets = c.Secrets[1:]
	return a, nil
}
func (c *AuthConsole) Warning(m string) { c.Errors = append(c.Errors, m) }
func (c *AuthConsole) Table(headers []string, rows [][]string) {
	c.TableHeaders, c.TableRows = headers, rows
}

// Rig is one db command run over a real store and a temp data directory.
type Rig struct {
	T       *testing.T
	St      *store.Store
	Dir     string
	TTY     bool
	Exited  int
	OpenErr error
	Modes   []data.Mode
}

func NewRig(t *testing.T) *Rig {
	t.Helper()
	return &Rig{T: t, St: store.Migrated(t), Dir: t.TempDir(), TTY: true}
}

func (r *Rig) Runtime() *command.DatabaseRuntime {
	return &command.DatabaseRuntime{
		Open: func(_ context.Context, m data.Mode) (*command.Handle, error) {
			r.Modes = append(r.Modes, m)
			if r.OpenErr != nil {
				return nil, r.OpenErr
			}
			return &command.Handle{Store: r.St.Store, DataDir: r.Dir}, nil
		},
		Terminal: func() bool { return r.TTY },
		ExitWith: func(code int) { r.Exited = code },
	}
}

// ImportRig is a data directory with a destination database, its own usage
// store and the legacy source an import reads.
type ImportRig struct {
	T      *testing.T
	Dest   *store.Store
	Usage  *analytics.Store
	Dir    string
	TTY    bool
	Exited int
}

func NewImportRig(t *testing.T) *ImportRig { return importRigAt(t, true) }

// NewImportRigWithoutSchema is the destination a command finds when the server
// has never opened it: a file with a header and no tables.
func NewImportRigWithoutSchema(t *testing.T) *ImportRig { return importRigAt(t, false) }

func importRigAt(t *testing.T, migrate bool) *ImportRig {
	t.Helper()
	dir := t.TempDir()
	dest := store.Over(t, tests.OpenSQLite(t, filepath.Join(dir, "data.sqlite")), tests.DBSecret)
	if migrate {
		if _, err := dest.Migrate(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	return &ImportRig{T: t, Dest: dest, Dir: dir, TTY: true}
}

// usageStore opens the usage store over its own file, the way the server does.
func (r *ImportRig) usageStore(ctx context.Context) (*analytics.Store, error) {
	if r.Usage != nil {
		return r.Usage, nil
	}
	path := filepath.Join(r.Dir, "db", "analytics.sqlite")
	if err := analytics.Prepare(path); err != nil {
		return nil, err
	}
	sq := tests.OpenSQLiteWithQuery(r.T, path, "_txlock=immediate&_pragma=busy_timeout(5000)")
	s, err := analytics.Open(ctx, analytics.Options{
		DB: sq.DB, Log: sq.Log, Dialect: dialect.SQLite,
		File: path, Version: "test", Open: store.Opener(r.T),
	})
	if err != nil {
		return nil, err
	}
	r.Usage = s
	return s, nil
}

func (r *ImportRig) Runtime() *command.DatabaseRuntime {
	return &command.DatabaseRuntime{
		Open: func(_ context.Context, _ data.Mode) (*command.Handle, error) {
			return &command.Handle{Store: r.Dest.Store, DataDir: r.Dir}, nil
		},
		Analytics: func(ctx context.Context) (*command.AnalyticsHandle, error) {
			usage, err := r.usageStore(ctx)
			if err != nil {
				return nil, err
			}
			return &command.AnalyticsHandle{
				Store: usage, Keys: r.Dest.Store, DataDir: r.Dir, Source: r.Dest.SQ.File,
				Log: r.Dest.SQ.Log, Opener: store.Opener(r.T),
			}, nil
		},
		Terminal: func() bool { return r.TTY },
		ExitWith: func(code int) { r.Exited = code },
		Deps: func() command.Deps {
			return command.Deps{
				Config: tests.Config{Values: map[string]any{
					"database.default":                               "sqlite",
					"database.connections.sqlite.database":           r.Dest.SQ.File,
					"database.connections.sqlite_analytics.database": filepath.Join(r.Dir, "db", "analytics.sqlite"),
					"app.data_dir":                                   r.Dir,
					"database.analytics.retention_days":              90,
					"database.encryption_secret":                     tests.DBSecret,
				}}.Settings(),
				Log:     r.Dest.SQ.Log,
				Opener:  store.Opener(r.T),
				Connect: func(string) (sqldb.Conn, error) { return r.Dest.SQ.DB, nil },
			}
		},
	}
}

// AuthRig is one auth command run over a real store and a temp data directory.
type AuthRig struct {
	T   *testing.T
	St  *store.Store
	Dir string
	TTY bool
	now time.Time
}

func NewAuthRig(t *testing.T) *AuthRig {
	t.Helper()
	return &AuthRig{T: t, St: store.Migrated(t), Dir: t.TempDir(), TTY: true, now: time.Now()}
}

func (r *AuthRig) Runtime() *command.AuthRuntime {
	db := &command.DatabaseRuntime{
		Open: func(_ context.Context, _ data.Mode) (*command.Handle, error) {
			return &command.Handle{Store: r.St.Store, DataDir: r.Dir}, nil
		},
		Terminal: func() bool { return r.TTY },
		ExitWith: func(int) {},
		Deps: func() command.Deps {
			return command.Deps{Config: tests.Config{Values: map[string]any{"app.data_dir": r.Dir}}.Settings()}
		},
	}
	a := command.NewAuthRuntime(db, func() auth.Hasher { return RouteHash{} })
	a.Now = func() time.Time { return r.now }
	a.Sleep = func(time.Duration) {}
	return a
}

func (r *AuthRig) StorePassword(t *testing.T, password string) {
	t.Helper()
	if err := r.St.Settings().SetPasswordHash(context.Background(), "hashed:"+password); err != nil {
		t.Fatal(err)
	}
}

// RouteHash stands in for bcrypt so a test can read the stored value.
type RouteHash struct{}

func (RouteHash) Make(v string) (string, error) { return "hashed:" + v, nil }
func (RouteHash) Check(v, h string) bool        { return h == "hashed:"+v }
func (RouteHash) NeedsRehash(string) bool       { return false }

// SkillManifest is the smallest valid on-disk skill the copy accepts.
const SkillManifest = `{"id":"terse","name":"Terse","description":"short answers","hook":"system-prompt","routable":true}`

// LegacySource writes a small legacy database: the configuration tables the
// import reads plus usage, a request-details table and the fork's fitness table
// the drop must leave alone.
func LegacySource(t *testing.T) string {
	t.Helper()
	sq := tests.NewSQLite(t)
	defer sq.Close()
	for _, stmt := range []string{
		`CREATE TABLE "_meta"("key" TEXT PRIMARY KEY, "value" TEXT NOT NULL)`,
		`CREATE TABLE "settings"("id" INTEGER PRIMARY KEY CHECK (id = 1), "data" TEXT NOT NULL)`,
		`CREATE TABLE "providerConnections"("id" TEXT PRIMARY KEY, "provider" TEXT NOT NULL, "authType" TEXT NOT NULL, "name" TEXT, "email" TEXT, "priority" INTEGER, "isActive" INTEGER DEFAULT 1, "data" TEXT NOT NULL, "createdAt" TEXT NOT NULL, "updatedAt" TEXT NOT NULL)`,
		`CREATE TABLE "providerNodes"("id" TEXT PRIMARY KEY, "type" TEXT, "name" TEXT, "data" TEXT NOT NULL, "createdAt" TEXT NOT NULL, "updatedAt" TEXT NOT NULL)`,
		`CREATE TABLE "apiKeys"("id" TEXT PRIMARY KEY, "key" TEXT NOT NULL UNIQUE, "name" TEXT, "machineId" TEXT, "isActive" INTEGER DEFAULT 1, "createdAt" TEXT NOT NULL, "accessRestricted" INTEGER DEFAULT 0, "accessAllow" TEXT)`,
		`CREATE TABLE "combos"("id" TEXT PRIMARY KEY, "name" TEXT NOT NULL UNIQUE, "kind" TEXT, "models" TEXT NOT NULL, "createdAt" TEXT NOT NULL, "updatedAt" TEXT NOT NULL)`,
		`CREATE TABLE "kv"("scope" TEXT NOT NULL, "key" TEXT NOT NULL, "value" TEXT NOT NULL, PRIMARY KEY ("scope","key"))`,
		`CREATE TABLE "usageHistory"("id" INTEGER PRIMARY KEY AUTOINCREMENT, "timestamp" TEXT NOT NULL, "provider" TEXT, "model" TEXT, "connectionId" TEXT, "apiKey" TEXT, "endpoint" TEXT, "promptTokens" INTEGER DEFAULT 0, "completionTokens" INTEGER DEFAULT 0, "cost" REAL DEFAULT 0, "status" TEXT, "tokens" TEXT, "meta" TEXT)`,
		`CREATE TABLE "usageDaily"("dateKey" TEXT PRIMARY KEY, "data" TEXT NOT NULL)`,
		`CREATE TABLE "requestDetails"("id" INTEGER PRIMARY KEY AUTOINCREMENT, "timestamp" TEXT, "provider" TEXT)`,
		`CREATE TABLE "proxyPoolFitness"("poolId" TEXT NOT NULL, "scope" TEXT NOT NULL, "until" TEXT, PRIMARY KEY ("poolId","scope"))`,
		`INSERT INTO "_meta"("key","value") VALUES('totalRequestsLifetime','42')`,
		`INSERT INTO "settings"("id","data") VALUES(1,'{"stickyRoundRobinLimit":4,"authMode":"password","password":"$2a$10$x"}')`,
		`INSERT INTO "providerConnections"("id","provider","authType","name","email","priority","isActive","data","createdAt","updatedAt") VALUES('c1','openai','apikey','work','w@example.test',1,1,'{"apiKey":"sk-up","testStatus":"active","modelLock_gpt-5":"2026-01-01T00:00:00.000Z","stickyCount":1}','2026-01-01T00:00:00.000Z','2026-01-01T00:00:00.000Z')`,
		`INSERT INTO "apiKeys"("id","key","name","machineId","isActive","createdAt","accessRestricted","accessAllow") VALUES('k1','sk-alpha-111111-aaaa','ci','m1',1,'2026-01-01T00:00:00.000Z',1,'["openai/*"]')`,
		`INSERT INTO "providerNodes"("id","type","name","data","createdAt","updatedAt") VALUES('n1','openai-compatible','local','{"prefix":"dke"}','2026-01-01T00:00:00.000Z','2026-01-01T00:00:00.000Z')`,
		`INSERT INTO "combos"("id","name","kind","models","createdAt","updatedAt") VALUES('b1','fast',NULL,'["openai/gpt-5"]','2026-01-01T00:00:00.000Z','2026-01-01T00:00:00.000Z')`,
		`INSERT INTO "kv"("scope","key","value") VALUES('modelAliases','opus','"openai/gpt-5"')`,
		`INSERT INTO "usageHistory"("timestamp","provider","model","apiKey","promptTokens","completionTokens","cost","status","tokens") VALUES('2026-01-01T00:00:00.000Z','openai','gpt-5','sk-alpha-111111-aaaa',10,20,0.5,'ok','{"cached_tokens":3}')`,
		`INSERT INTO "usageHistory"("timestamp","provider","model","apiKey","promptTokens","completionTokens","cost","status","tokens") VALUES('2026-01-02T00:00:00.000Z','openai','gpt-5',NULL,1,2,0.25,'429','{}')`,
	} {
		if err := sq.DB.Statement(stmt); err != nil {
			t.Fatalf("source: %s: %v", stmt, err)
		}
	}
	return sq.File
}

// SkillsSource is a folder of skills holding one that acts only on a rule.
func SkillsSource(t *testing.T) string {
	t.Helper()
	src := t.TempDir()
	for name, body := range map[string]string{
		"terse/manifest.json":  SkillManifest,
		"terse/prompt.txt":     "Answer briefly.",
		"router/manifest.json": `{"id":"router","name":"Router","description":"reroutes","hook":"pre-route"}`,
		"router/rules.json":    `{"rules":[{"stage":"pre-route","when":{"modelRegex":"^m$"},"then":{"rerouteModel":"wire/short"}}]}`,
	} {
		p := filepath.Join(src, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return src
}

var (
	_ command.Console = (*Console)(nil)
	_ command.Console = (*DBConsole)(nil)
	_ command.Console = (*AuthConsole)(nil)
)
