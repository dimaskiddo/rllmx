package repository

import (
	"context"
	"fmt"

	"github.com/dimaskiddo/rllmx/internal/store/dialect"
)

// Optimize lets dialect.SQLite refresh its query statistics. PostgreSQL has autovacuum,
// so it does nothing there.
func (s *Store) Optimize(ctx context.Context) error {
	if s.dialect != dialect.SQLite {
		return nil
	}
	return s.on(ctx).Statement(`PRAGMA optimize`)
}

// Checkpoint folds the dialect.SQLite WAL into the database file and truncates it.
func (s *Store) Checkpoint(ctx context.Context) error {
	if s.dialect != dialect.SQLite {
		return nil
	}
	var res []struct {
		Busy         int `db:"busy"`
		Log          int `db:"log"`
		Checkpointed int `db:"checkpointed"`
	}
	if err := s.on(ctx).Select(&res, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return err
	}
	if len(res) == 1 && res[0].Busy != 0 {
		return fmt.Errorf("repository: the WAL could not be truncated: another connection is reading")
	}
	return nil
}

// Fragmented reports whether the file has more than 5% free pages, which is
// what a full vacuum would return. A compact file is left alone: the rebuild
// costs a whole-file rewrite.
func (s *Store) Fragmented(ctx context.Context) (bool, error) {
	if s.dialect != dialect.SQLite {
		return false, nil
	}
	var res []struct {
		Pages int64 `db:"page_count"`
		Free  int64 `db:"freelist_count"`
	}
	// A PRAGMA statement reads one value, so the two come from the table-valued
	// form.
	if err := s.on(ctx).Select(&res, `SELECT (SELECT page_count FROM pragma_page_count()) AS page_count, (SELECT freelist_count FROM pragma_freelist_count()) AS freelist_count`); err != nil {
		return false, err
	}
	if len(res) != 1 {
		return false, nil
	}
	return res[0].Free*20 > res[0].Pages, nil
}

// Vacuum rebuilds the database file to return free pages. It needs exclusive
// use of the file, so the caller holds the instance lock.
func (s *Store) Vacuum(ctx context.Context) error {
	return s.on(ctx).Statement(`VACUUM`)
}
