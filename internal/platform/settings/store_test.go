package settings

import (
	"maps"
	"strings"
	"testing"
)

const goodSecret = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"

func storeValues(over map[string]any) Env {
	m := map[string]any{
		"database.encryption_secret":           goodSecret,
		"database.analytics.retention_days":    90,
		"database.connections.sqlite.database": "/var/lib/rllmx/db/data.sqlite",
		"database.default":                     "sqlite",
		"app.data_dir":                         "/var/lib/rllmx",
	}
	maps.Copy(m, over)
	return testEnv(m)
}

func TestLoadStoreReadsTheSecretAndTheRetention(t *testing.T) {
	s, err := loadServer(storeValues(nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Secret) != 32 || s.Secret[0] != 0 || s.Secret[31] != 0x1f {
		t.Fatalf("secret bytes = %x", s.Secret)
	}
	if s.RetentionDays != 90 {
		t.Fatalf("retention = %d", s.RetentionDays)
	}
}

// The pool default follows the engine, and the variable overrides both.
func TestThePoolSizeComesFromTheEngineOrTheVariable(t *testing.T) {
	cases := []struct {
		name string
		over map[string]any
		want int
	}{
		{"sqlite default", nil, 8},
		{"postgres default", map[string]any{"database.default": "postgres"}, 32},
		{"an explicit value", map[string]any{"database.max_open_conns": 6}, 6},
		{"out of range", map[string]any{"database.max_open_conns": 1000}, 8},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, err := loadServer(storeValues(c.over))
			if err != nil {
				t.Fatal(err)
			}
			if s.MaxOpenConns != c.want {
				t.Fatalf("max open = %d, want %d", s.MaxOpenConns, c.want)
			}
		})
	}
}

func TestTheSecretIsRequiredToOpenAStore(t *testing.T) {
	_, err := loadServer(storeValues(map[string]any{"database.encryption_secret": ""}))
	if err == nil || !strings.Contains(err.Error(), "DB_ENCRYPTION_SECRET") {
		t.Fatalf("error = %v", err)
	}
}

func TestAnEmptySecretLoadsSoVersionAndHealthWork(t *testing.T) {
	if _, err := LoadStore(storeValues(map[string]any{"database.encryption_secret": ""}), "/var/lib/rllmx"); err != nil {
		t.Fatalf("an empty secret is allowed at start (version and health need none): %v", err)
	}
}

func TestABadSecretIsRefusedAtBootAndNeverQuoted(t *testing.T) {
	const marker = "zz-secret-marker-value"
	for _, bad := range []string{marker, "00", goodSecret + "00", strings.ToUpper(goodSecret)[:63] + "G", "0x" + goodSecret[2:]} {
		{
			name := "store"
			_, err := LoadStore(storeValues(map[string]any{"database.encryption_secret": bad}), "/var/lib/rllmx")
			if err == nil || !strings.Contains(err.Error(), "DB_ENCRYPTION_SECRET") {
				t.Errorf("%s %q: error = %v", name, bad, err)
				continue
			}
			if strings.Contains(err.Error(), bad) && len(bad) > 4 || strings.Contains(err.Error(), marker) {
				t.Errorf("%s: the error repeats the secret: %v", name, err)
			}
		}
	}
}

func TestUpperCaseHexIsAccepted(t *testing.T) {
	if _, err := loadServer(storeValues(map[string]any{"database.encryption_secret": strings.ToUpper(goodSecret)})); err != nil {
		t.Fatal(err)
	}
}

func TestRetentionBounds(t *testing.T) {
	for _, ok := range []int{1, 90, 36500} {
		if _, err := loadServer(storeValues(map[string]any{"database.analytics.retention_days": ok})); err != nil {
			t.Errorf("%d rejected: %v", ok, err)
		}
	}
	for _, bad := range []int{0, -1, 36501} {
		s, err := loadServer(storeValues(map[string]any{"database.analytics.retention_days": bad}))
		if err != nil {
			t.Errorf("%d: a tuning value stopped the start: %v", bad, err)
			continue
		}
		if s.RetentionDays != 90 || len(s.Warnings) != 1 || !strings.Contains(s.Warnings[0], "ANALYTICS_RETENTION_DAYS") {
			t.Errorf("%d: retention %d, warnings %v", bad, s.RetentionDays, s.Warnings)
		}
	}
}

func TestTheDatabaseSettingsNameTheEngineTheFolderAndTheSchema(t *testing.T) {
	s, err := loadServer(storeValues(nil))
	if err != nil {
		t.Fatal(err)
	}
	if s.Engine != "sqlite" || s.DataDir != "/var/lib/rllmx" || s.PGSchema != "" || s.File != "/var/lib/rllmx/db/data.sqlite" {
		t.Fatalf("store = %+v", s)
	}
	pg, err := loadServer(storeValues(map[string]any{"database.default": "postgres", "database.connections.postgres.schema": "rllmx"}))
	if err != nil || pg.Engine != "postgres" || pg.PGSchema != "rllmx" || pg.File != "" {
		t.Fatalf("postgres store = %+v %v", pg, err)
	}
}

func TestOnlySQLiteAndPostgresAreEngines(t *testing.T) {
	for _, bad := range []string{"mysql", "sqlite_ro", "sqlite_analytics", "SQLITE", " sqlite"} {
		values := storeValues(map[string]any{"database.default": bad})
		if _, err := LoadStore(values, "/var/lib/rllmx"); err == nil || !strings.Contains(err.Error(), "DB_CONNECTION") {
			t.Errorf("%q: LoadStore err = %v", bad, err)
		}
	}
	for _, ok := range []string{"sqlite", "postgres"} {
		if _, err := LoadStore(storeValues(map[string]any{"database.default": ok}), "/var/lib/rllmx"); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
}

func TestADatabaseCommandNeedsNoSecret(t *testing.T) {
	s, err := LoadStore(storeValues(map[string]any{"database.encryption_secret": ""}), "/var/lib/rllmx")
	if err != nil {
		t.Fatalf("backup, check and vacuum never touch a secret: %v", err)
	}
	if len(s.Secret) != 0 {
		t.Fatalf("secret = %x", s.Secret)
	}
	if _, err := LoadStore(storeValues(map[string]any{"database.encryption_secret": "nothex"}), "/var/lib/rllmx"); err == nil {
		t.Fatal("a secret that is set but malformed was accepted")
	}
	if app, err := LoadApp(storeValues(map[string]any{"app.data_dir": ""})); err != nil || app.DataDir == "" {
		t.Fatalf("an empty DATA_DIR must fall back to its default: %+v %v", app, err)
	}
}

func TestRequireSecretNamesTheVariableAndNeverTheValue(t *testing.T) {
	none, err := LoadStore(storeValues(map[string]any{"database.encryption_secret": ""}), "/var/lib/rllmx")
	if err != nil {
		t.Fatal(err)
	}
	if err := none.RequireSecret(); err == nil || !strings.Contains(err.Error(), "DB_ENCRYPTION_SECRET") {
		t.Fatalf("err = %v", err)
	}
	have, err := LoadStore(storeValues(nil), "/var/lib/rllmx")
	if err != nil {
		t.Fatal(err)
	}
	if err := have.RequireSecret(); err != nil {
		t.Fatalf("a store with a secret was refused: %v", err)
	}
}

// loadServer is what the server does: read the database settings, then require
// the secret before anything seals or opens a value.
func loadServer(env Env) (*Store, error) {
	app, err := LoadApp(env)
	if err != nil {
		return nil, err
	}
	s, err := LoadStore(env, app.DataDir)
	if err != nil {
		return nil, err
	}
	if err := s.RequireSecret(); err != nil {
		return nil, err
	}
	return s, nil
}

// A container started with the connection variables and no file still needs a
// schema, an ssl mode and a port it can read.
func TestPostgresDefaultsToThePublicSchemaAndPreferredTLS(t *testing.T) {
	s, err := LoadStore(FixedEnv(map[string]string{"DB_CONNECTION": "postgres"}), "/var/lib/rllmx")
	if err != nil {
		t.Fatal(err)
	}
	if s.PGSchema != "public" || s.Postgres.SSLMode != "prefer" || s.Postgres.Port != 5432 {
		t.Fatalf("defaults = %q %q %d", s.PGSchema, s.Postgres.SSLMode, s.Postgres.Port)
	}
}

// A port is where the program dials, so a value that is not one stops the load
// instead of quietly becoming the default.
func TestAPortThatIsNotOneStopsTheLoad(t *testing.T) {
	for _, bad := range []string{"abc", "0", "99999", "-1"} {
		_, err := LoadStore(FixedEnv(map[string]string{"DB_CONNECTION": "postgres", "DB_PORT": bad}), "/d")
		if err == nil || !strings.Contains(err.Error(), "DB_PORT") || strings.Contains(err.Error(), "99999") {
			t.Errorf("DB_PORT=%q: error = %v", bad, err)
		}
	}
	if s, err := LoadStore(FixedEnv(map[string]string{"DB_CONNECTION": "postgres", "DB_PORT": " 6432 "}), "/d"); err != nil || s.Postgres.Port != 6432 {
		t.Fatalf("a good port was refused: %v", err)
	}
}
