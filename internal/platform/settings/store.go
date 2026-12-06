package settings

import (
	"encoding/hex"
	"errors"
)

const (
	minRetention = 1
	maxRetention = 36500

	minMaxOpenConns      = 1
	maxMaxOpenConns      = 256
	sqliteMaxOpenConns   = 8
	postgresMaxOpenConns = 32
	secretHexLen         = 64
	secretByteLen        = secretHexLen / 2

	// EngineSQLite and EnginePostgres are the two values of DB_CONNECTION.
	EngineSQLite   = "sqlite"
	EnginePostgres = "postgres"
)

var (
	errSecretRequired = errors.New("settings: DB_ENCRYPTION_SECRET: required to open the database; make one with: openssl rand -hex 32")
	errSecretFormat   = errors.New("settings: DB_ENCRYPTION_SECRET: must be exactly 64 hex characters")
	errEngine         = errors.New("settings: DB_CONNECTION: must be sqlite or postgres")
)

// Store is the validated view of the settings the data stores need. The data
// package builds the DSNs, because that is where the driver and its pragmas
// live.
type Store struct {
	Notices

	// Secret is the 32-byte key behind DB_ENCRYPTION_SECRET, empty for a
	// command that never touches a secret. Treat it as a secret: it is never
	// printed or logged.
	Secret []byte
	// RetentionDays is how long per-request usage rows are kept.
	RetentionDays int
	// MaxOpenConns is the size of each database pool. A request makes more than
	// one read, so the pool bounds how many streams are served at once.
	MaxOpenConns int
	// Engine is EngineSQLite or EnginePostgres.
	Engine string
	// PGSchema is the PostgreSQL schema the tables live in; empty on SQLite.
	PGSchema string
	// DataDir is DATA_DIR as an absolute path.
	DataDir string
	// File is the SQLite database file, empty on PostgreSQL.
	File string
	// AnalyticsFile is the SQLite file of the usage store, empty on PostgreSQL.
	AnalyticsFile string
	// Postgres is everything a PostgreSQL connection needs.
	Postgres Postgres
}

// Postgres holds the DB_* values the driver connects with.
type Postgres struct {
	Host              string
	Port              int
	Username          string
	Password          string
	Database          string
	AnalyticsDatabase string
	SSLMode           string
}

// LoadStore reads what a command that opens the database needs. The secret is
// optional here: it is parsed when set, and left empty otherwise, so version and
// health work without one.
func LoadStore(env Env, dataDir string) (*Store, error) {
	engine := env.String("DB_CONNECTION", EngineSQLite)
	switch engine {
	case EngineSQLite, EnginePostgres:
	default:
		return nil, errEngine
	}
	s := &Store{Engine: engine, DataDir: dataDir}
	s.RetentionDays = number(env, "ANALYTICS_RETENTION_DAYS", minRetention, maxRetention, 90, &s.Notices)
	// WAL serves SQLite readers in parallel and the writes stay serialized, so
	// a small pool is enough; a Postgres server is built for many connections.
	openConns := sqliteMaxOpenConns
	if engine == EnginePostgres {
		openConns = postgresMaxOpenConns
	}
	s.MaxOpenConns = number(env, "DB_MAX_OPEN_CONNS", minMaxOpenConns, maxMaxOpenConns, openConns, &s.Notices)

	main := text(env, "DB_DATABASE")
	analytics := text(env, "DB_DATABASE_ANALYTICS")
	if engine == EnginePostgres {
		s.PGSchema = env.String("DB_SCHEMA", "public")
		dbPort, err := port(env, "DB_PORT", 5432)
		if err != nil {
			return nil, err
		}
		s.Postgres = Postgres{
			Host:     text(env, "DB_HOST"),
			Port:     dbPort,
			Username: text(env, "DB_USERNAME"),
			Password: text(env, "DB_PASSWORD"),
			SSLMode:  env.String("DB_SSLMODE", "prefer"),
		}
		s.Postgres.Database = main
		s.Postgres.AnalyticsDatabase = analytics
		if s.Postgres.AnalyticsDatabase == "" {
			s.Postgres.AnalyticsDatabase = main
		}
	} else {
		s.File = main
		if s.File == "" {
			s.File = dataDir + "/db/data.sqlite"
		}
		s.AnalyticsFile = analytics
		if s.AnalyticsFile == "" {
			s.AnalyticsFile = dataDir + "/db/analytics.sqlite"
		}
	}
	if raw := text(env, "DB_ENCRYPTION_SECRET"); raw != "" {
		secret, err := parseSecret(raw)
		if err != nil {
			return nil, err
		}
		s.Secret = secret
	}
	return s, nil
}

// RequireSecret fails when no secret was set. The server calls it when it opens
// the database, not when it loads the settings, so version and health work
// without one.
func (s *Store) RequireSecret() error {
	if len(s.Secret) == 0 {
		return errSecretRequired
	}
	return nil
}

// PGSchemaIdent reports whether the schema is one PostgreSQL will take. The
// value is not repeated: it may have been mistyped into a log.
func (s *Store) PGSchemaIdent() bool {
	if s.Engine != EnginePostgres {
		return true
	}
	for i, r := range s.PGSchema {
		switch {
		case r == '_', r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9' && i > 0:
		default:
			return false
		}
	}
	return s.PGSchema != ""
}

func parseSecret(raw string) ([]byte, error) {
	if len(raw) != secretHexLen {
		return nil, errSecretFormat
	}
	b, err := hex.DecodeString(raw)
	if err != nil || len(b) != secretByteLen {
		return nil, errSecretFormat
	}
	return b, nil
}
