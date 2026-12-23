package repository

import (
	"strings"

	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/sqldb"
)

type colType int

const (
	tText colType = iota
	tInt
	tReal
)

// Column describes one column. A column missing from an existing database is
// added; it must be nullable or have a default, because ALTER TABLE cannot add
// anything else, and the migration plan refuses one that has neither.
type Column struct {
	Name    string
	Type    colType
	NotNull bool
	Unique  bool
	PK      bool
	Default string
	Check   string
}

// Index is a table index in the expected schema.
type Index struct {
	Name    string
	Columns []string
}

// Table describes one table. PKColumns is set for a composite primary key.
type Table struct {
	Name      string
	Columns   []Column
	PKColumns []string
	Indexes   []Index
}

func txt(n string) Column     { return Column{Name: n, Type: tText} }
func txtNN(n string) Column   { return Column{Name: n, Type: tText, NotNull: true} }
func integer(n string) Column { return Column{Name: n, Type: tInt} }

func intDef(n, def string) Column {
	return Column{Name: n, Type: tInt, Default: def}
}

// tables is the compatibility contract: the tables, columns and index names
// 9router creates that this program uses. Sequence number 5 belonged to a table
// this program no longer creates; an existing database that has it keeps it. The usage tables are not here because
// usage lives in the analytics store. The DDL is written by createTableSQL
// through the connection's Sql: a schema builder would make varchar columns
// and drop the CHECK, UNIQUE and named indexes.
var tables = []Table{
	{Name: "_meta", Columns: []Column{{Name: "key", Type: tText, PK: true}, txtNN("value")}},
	{Name: "settings", Columns: []Column{{Name: "id", Type: tInt, PK: true, Check: `"id" = 1`}, txtNN("data")}},
	{Name: "providerConnections", Columns: []Column{
		{Name: "id", Type: tText, PK: true}, txtNN("provider"), txtNN("authType"), txt("name"), txt("email"),
		integer("priority"), intDef("isActive", "1"), txtNN("data"), txtNN("createdAt"), txtNN("updatedAt"),
	}, Indexes: []Index{
		{"idx_pc_provider", []string{"provider"}},
		{"idx_pc_provider_active", []string{"provider", "isActive"}},
		{"idx_pc_priority", []string{"provider", "priority"}},
	}},
	{Name: "providerNodes", Columns: []Column{
		{Name: "id", Type: tText, PK: true}, txt("type"), txt("name"), txtNN("data"), txtNN("createdAt"), txtNN("updatedAt"),
	}, Indexes: []Index{{"idx_pn_type", []string{"type"}}}},
	{Name: "apiKeys", Columns: []Column{
		{Name: "id", Type: tText, PK: true}, {Name: "key", Type: tText, NotNull: true, Unique: true}, txt("name"), txt("machineId"),
		intDef("isActive", "1"), txtNN("createdAt"), intDef("accessRestricted", "0"), txt("accessAllow"), txt("expiresAt"),
	}, Indexes: []Index{{"idx_ak_key", []string{"key"}}}},
	{Name: "combos", Columns: []Column{
		{Name: "id", Type: tText, PK: true}, {Name: "name", Type: tText, NotNull: true, Unique: true}, txt("kind"), txtNN("models"), txtNN("createdAt"), txtNN("updatedAt"),
	}, Indexes: []Index{{"idx_combo_name", []string{"name"}}}},
	{Name: "kv", Columns: []Column{txtNN("scope"), txtNN("key"), txtNN("value")}, PKColumns: []string{"scope", "key"},
		Indexes: []Index{{"idx_kv_scope", []string{"scope"}}}},
}

// ownTables are this program's own tables, created beside the compatibility set.
// A 9router database gains them on open and keeps every row it already had.
var ownTables = []Table{
	{Name: "users", Columns: []Column{
		{Name: "id", Type: tText, PK: true}, {Name: "username", Type: tText, NotNull: true, Unique: true},
		{Name: "email", Type: tText, Unique: true}, txtNN("password"),
		intDef("provisioned", "0"), txtNN("createdAt"), txt("fullName"), txt("ssoName"),
	}},
	{Name: "userKeys", Columns: []Column{
		{Name: "keyId", Type: tText, PK: true}, txtNN("userId"),
	}, Indexes: []Index{{"idx_userkeys_user", []string{"userId"}}}},
	{Name: "replayEntries", Columns: []Column{
		{Name: "key", Type: tText, PK: true}, txtNN("payload"),
		{Name: "expiresAt", Type: tInt, NotNull: true}, {Name: "sizeBytes", Type: tInt, NotNull: true},
	}, Indexes: []Index{{"idx_replay_expires", []string{"expiresAt"}}}},
}

// allTables is what the migrator and the repair pass create: the compatibility
// set first, then this program's own.
func allTables() []Table { return append(append([]Table{}, tables...), ownTables...) }

func sqlType(t colType, d dialect.Dialect) string {
	switch t {
	case tInt:
		if d == dialect.Postgres {
			return "BIGINT"
		}
		return "INTEGER"
	case tReal:
		if d == dialect.Postgres {
			return "DOUBLE PRECISION"
		}
		return "REAL"
	}
	return "TEXT"
}

func columnSQL(c Column, d dialect.Dialect, inline bool) string {
	var b strings.Builder
	b.WriteString(sqldb.QuoteIdent(c.Name))
	b.WriteByte(' ')
	b.WriteString(sqlType(c.Type, d))
	if c.PK && inline {
		b.WriteString(" PRIMARY KEY")
	}
	if c.NotNull {
		b.WriteString(" NOT NULL")
	}
	if c.Unique {
		b.WriteString(" UNIQUE")
	}
	if c.Default != "" {
		b.WriteString(" DEFAULT ")
		b.WriteString(c.Default)
	}
	if c.Check != "" {
		b.WriteString(" CHECK (")
		b.WriteString(c.Check)
		b.WriteByte(')')
	}
	return b.String()
}

func createTableSQL(t Table, d dialect.Dialect) string {
	parts := make([]string, 0, len(t.Columns)+1)
	for _, c := range t.Columns {
		parts = append(parts, columnSQL(c, d, len(t.PKColumns) == 0))
	}
	if len(t.PKColumns) > 0 {
		cols := make([]string, len(t.PKColumns))
		for i, c := range t.PKColumns {
			cols[i] = sqldb.QuoteIdent(c)
		}
		parts = append(parts, "PRIMARY KEY ("+strings.Join(cols, ", ")+")")
	}
	return "CREATE TABLE IF NOT EXISTS " + sqldb.QuoteIdent(t.Name) + " (" + strings.Join(parts, ", ") + ")"
}

func createIndexSQL(t Table, ix Index) string {
	cols := make([]string, len(ix.Columns))
	for i, c := range ix.Columns {
		cols[i] = sqldb.QuoteIdent(c)
	}
	return "CREATE INDEX IF NOT EXISTS " + sqldb.QuoteIdent(ix.Name) + " ON " + sqldb.QuoteIdent(t.Name) + " (" + strings.Join(cols, ", ") + ")"
}

func addColumnSQL(t Table, c Column, d dialect.Dialect) string {
	stmt := "ALTER TABLE " + sqldb.QuoteIdent(t.Name) + " ADD COLUMN "
	if d == dialect.Postgres {
		stmt += "IF NOT EXISTS "
	}
	return stmt + columnSQL(c, d, false)
}
