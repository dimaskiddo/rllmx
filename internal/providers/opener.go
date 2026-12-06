package providers

import (
	"github.com/dimaskiddo/rllmx/internal/platform/file"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/internal/store/sqldb"
)

// SQLiteOpener opens one SQLite file per call. Every call gets its own pool,
// because two callers share nothing but the file. Closing the pool is the
// caller's job, through Conn.Close. The provider and the db commands both open
// legacy copies with it.
func SQLiteOpener() repository.Opener {
	return func(path, query string) (*repository.Conn, error) {
		// A one-off import reads from a copy, so four connections are plenty.
		db, err := sqldb.Open(sqldb.SQLite, file.URI(path)+"?"+query, 4)
		if err != nil {
			return nil, err
		}
		return &repository.Conn{DB: db, Close: db.Close}, nil
	}
}
