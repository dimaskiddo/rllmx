package repository

import (
	"context"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/sqldb"
)

func TestSchemaCoversTheCompatibilityTables(t *testing.T) {
	want := []string{"_meta", "settings", "providerConnections", "providerNodes", "apiKeys", "combos", "kv"}
	var got []string
	for _, tb := range tables {
		got = append(got, tb.Name)
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("tables = %v, want %v", got, want)
	}
	for _, tb := range tables {
		switch tb.Name {
		case "usageHistory", "usageDaily", "requestDetails", "proxyPoolFitness", "proxyPools":
			t.Errorf("table %s must not be created by rllmx", tb.Name)
		}
	}
}

func TestSchemaIndexNamesMatchTheStoredNames(t *testing.T) {
	want := map[string]bool{
		"idx_pc_provider": true, "idx_pc_provider_active": true, "idx_pc_priority": true, "idx_pn_type": true,
		"idx_ak_key": true, "idx_combo_name": true, "idx_kv_scope": true,
	}
	got := map[string]bool{}
	for _, tb := range tables {
		for _, ix := range tb.Indexes {
			got[ix.Name] = true
		}
	}
	for n := range want {
		if !got[n] {
			t.Errorf("index %s missing", n)
		}
	}
	for n := range got {
		if !want[n] {
			t.Errorf("unexpected index %s", n)
		}
	}
}

func TestCreateStatementsPerDialect(t *testing.T) {
	for _, tb := range tables {
		sq := createTableSQL(tb, dialect.SQLite)
		pg := createTableSQL(tb, dialect.Postgres)
		if !strings.Contains(sq, `"`+tb.Name+`"`) || !strings.Contains(pg, `"`+tb.Name+`"`) {
			t.Errorf("%s: identifier not quoted", tb.Name)
		}
		if strings.Contains(pg, "AUTOINCREMENT") || strings.Contains(sq, "BIGSERIAL") {
			t.Errorf("%s: wrong dialect keywords", tb.Name)
		}
		if strings.Contains(strings.ToUpper(sq), "TIMESTAMP") || strings.Contains(strings.ToUpper(sq), "DATETIME") {
			t.Errorf("%s: timestamp columns must be TEXT", tb.Name)
		}
		if strings.Contains(strings.ToUpper(sq), "VARCHAR") {
			t.Errorf("%s: the stored columns are TEXT, not varchar", tb.Name)
		}
	}
	if sq := createTableSQL(find(t, "settings"), dialect.SQLite); !strings.Contains(sq, "CHECK") {
		t.Errorf("settings lost its CHECK (id = 1): %s", sq)
	}
	if pg := createTableSQL(find(t, "apiKeys"), dialect.Postgres); !strings.Contains(pg, `"key" TEXT NOT NULL UNIQUE`) {
		t.Errorf("apiKeys.key must be UNIQUE: %s", pg)
	}
	if pg := createTableSQL(find(t, "providerConnections"), dialect.Postgres); !strings.Contains(pg, `"priority" BIGINT`) {
		t.Errorf("priority must be BIGINT on PostgreSQL: %s", pg)
	}
}

func TestCreateTableSQLIsTheStoredDDL(t *testing.T) {
	got := createTableSQL(find(t, "kv"), dialect.SQLite)
	const want = `CREATE TABLE IF NOT EXISTS "kv" ("scope" TEXT NOT NULL, "key" TEXT NOT NULL, "value" TEXT NOT NULL, PRIMARY KEY ("scope", "key"))`
	if got != want {
		t.Fatalf("kv DDL:\n got %s\nwant %s", got, want)
	}
	got = createTableSQL(find(t, "settings"), dialect.SQLite)
	const wantSettings = `CREATE TABLE IF NOT EXISTS "settings" ("id" INTEGER PRIMARY KEY CHECK ("id" = 1), "data" TEXT NOT NULL)`
	if got != wantSettings {
		t.Fatalf("settings DDL:\n got %s\nwant %s", got, wantSettings)
	}
	idx := createIndexSQL(find(t, "providerConnections"), find(t, "providerConnections").Indexes[1])
	const wantIdx = `CREATE INDEX IF NOT EXISTS "idx_pc_provider_active" ON "providerConnections" ("provider", "isActive")`
	if idx != wantIdx {
		t.Fatalf("index DDL:\n got %s\nwant %s", idx, wantIdx)
	}
}

func TestQuoteIdentDoublesEmbeddedQuotes(t *testing.T) {
	if got := sqldb.QuoteIdent(`a"b`); got != `"a""b"` {
		t.Fatalf("quote = %s", got)
	}
}

func find(t *testing.T, name string) Table {
	t.Helper()
	for _, tb := range tables {
		if tb.Name == name {
			return tb
		}
	}
	t.Fatalf("no table %s", name)
	return Table{}
}

func TestOwnTablesAreCreatedBesideTheCompatibilitySet(t *testing.T) {
	for _, own := range ownTables {
		for _, compat := range tables {
			if compat.Name == own.Name {
				t.Errorf("%s is both a compatibility table and one of ours", own.Name)
			}
		}
	}
	s := newMigrated(t)
	for _, tb := range ownTables {
		if !s.hasTable(tb.Name) {
			t.Errorf("%s is missing after migration", tb.Name)
		}
	}
	p, err := s.computePlan(context.Background())
	if err != nil || !p.empty() {
		t.Fatalf("%v %+v", err, p)
	}
}

// ALTER TABLE cannot add a NOT NULL column that has no default to a table that
// already holds rows, so the plan refuses it instead of leaving a half-migrated
// database. This is the check that runs against a real database, not only in a
// test of the schema's own list.
func TestAMissingNotNullColumnWithoutADefaultIsRefusedByThePlan(t *testing.T) {
	s := newMigrated(t)
	saved := ownTables
	t.Cleanup(func() { ownTables = saved })
	ownTables = append(append([]Table{}, saved...), Table{
		Name:    "providerNodes",
		Columns: []Column{{Name: "id", Type: tText, PK: true}, {Name: "mandatory", Type: tText, NotNull: true}},
	})
	_, err := s.computePlan(context.Background())
	if err == nil || !strings.Contains(err.Error(), "cannot be added to an existing table") {
		t.Fatalf("the plan accepted a column ALTER TABLE cannot add: %v", err)
	}
}
