package repository

import (
	"context"
	"strings"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/text"
	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/document"
	"github.com/dimaskiddo/rllmx/internal/store/sqldb"
)

// rateLimited is the error code a limit leaves on a connection.
const rateLimited = 429

// LockPrefix starts the name of every per-model lock field in a connection's data.
const LockPrefix = modelLockPrefix

// AccountLockModel is the name the dashboard shows for the account-level lock,
// and the one model id whose lock key is that lock's own.
const AccountLockModel = "__all"

// ReservedModel reports a model id that would address the account-level lock
// instead of a model's: nothing that takes a client's model string may lock or
// clear under it.
func ReservedModel(model string) bool { return model == AccountLockModel }

// LockKey is the data field that holds the lock of a model, or the
// account-level lock for an empty model.
func LockKey(model string) string {
	if model == "" {
		return accountLockKey
	}
	return modelLockPrefix + model
}

// LockFromLevel records a failure whose lock end comes from decide, which gets
// the backoff level read inside the transaction. Declining writes nothing; the
// result says whether a lock was written.
func (r *ConnectionsRepo) LockFromLevel(ctx context.Context, id, model string, status int, reason string, decide func(level int) (until time.Time, next int, lock bool)) (bool, error) {
	locked := false
	err := r.s.Tx(ctx, func(tx sqldb.Conn) error {
		c, d, err := r.lockRow(tx, id)
		if err != nil {
			return err
		}
		level, _ := d.GetInt("backoffLevel")
		until, next, ok := decide(int(level))
		if !ok {
			return nil
		}
		reason = text.CutRunes(reason, maxReasonRunes)
		steps := []func() error{
			func() error { return dropEndedLocks(&d, time.Now()) },
			func() error { return d.SetString(LockKey(model), dialect.FormatTimestamp(until)) },
			func() error { return d.SetString("testStatus", "unavailable") },
			func() error { return d.SetString("lastError", reason) },
			func() error { return d.SetString("lastErrorAt", dialect.Now()) },
			func() error { return d.SetInt("errorCode", int64(status)) },
			func() error { return d.SetInt("backoffLevel", int64(next)) },
		}
		for _, step := range steps {
			if err := step(); err != nil {
				return err
			}
		}
		if _, err = r.writeData(tx, c, d); err != nil {
			return err
		}
		locked = true
		return nil
	})
	return locked, err
}

// resetHealth clears what a failure left on a connection: its error fields and
// its backoff. The locks are cleared separately, because a caller may keep them.
func resetHealth(d *document.Doc) error {
	for _, k := range []string{"lastError", "lastErrorAt", "errorCode", "rateLimitedUntil"} {
		if err := d.SetNull(k); err != nil {
			return err
		}
	}
	return d.SetInt("backoffLevel", 0)
}

// clearAllLocks nulls every per-model and account lock, so a passed check starts
// the connection clean as the reference's activation reset does.
func clearAllLocks(d *document.Doc) error {
	for _, k := range d.Keys() {
		if strings.HasPrefix(k, modelLockPrefix) {
			if err := d.SetNull(k); err != nil {
				return err
			}
		}
	}
	return nil
}

// dropEndedLocks removes the locks that ended before at, and cleared ones, so
// a connection that sees many model names does not grow a key for each of them.
func dropEndedLocks(d *document.Doc, at time.Time) error {
	for _, k := range d.Keys() {
		if !strings.HasPrefix(k, modelLockPrefix) {
			continue
		}
		if until, ok := lockExpiry(*d, k); d.IsNull(k) || (ok && !until.After(at)) {
			if err := d.Delete(k); err != nil {
				return err
			}
		}
	}
	return nil
}

// ClearLocks records a success: drops the model's lock, the account lock and
// expired locks (only expired ones for an empty model). The account turns
// healthy only when no lock is still in the future; a failure recorded after
// since is left alone so an older success cannot undo it.
//
// A success usually clears nothing, and a write transaction would take the
// single writer slot for it, so the row is read first and the transaction is
// opened only when it has something to change. The transaction still re-reads
// under the lock: a failure recorded between the two reads is honoured.
func (r *ConnectionsRepo) ClearLocks(ctx context.Context, id, model string, at, since time.Time) error {
	return r.clearLocks(ctx, id, model, false, at, since)
}

// ClearAllLocks drops every lock of a connection, whatever model it is for and
// however far off its deadline. A success clears only the locks it has outlived;
// an operator or a provider that says the limit is gone clears them all.
func (r *ConnectionsRepo) ClearAllLocks(ctx context.Context, id string, at time.Time) error {
	return r.clearLocks(ctx, id, "", true, at, time.Time{})
}

func (r *ConnectionsRepo) clearLocks(ctx context.Context, id, model string, all bool, at, since time.Time) error {
	c, found, err := r.Get(ctx, id)
	if err != nil {
		return err
	}
	if !found {
		return ErrNotFound
	}
	if d := c.Doc(); !c.Corrupt && !failedSince(d, since) {
		status, _ := d.GetString("testStatus")
		if drop, _ := locksToClear(d, model, all, at); len(drop) == 0 && status != "unavailable" {
			return nil
		}
	}
	return r.s.Tx(ctx, func(tx sqldb.Conn) error {
		c, d, err := r.lockRow(tx, id)
		if err != nil {
			return err
		}
		if failedSince(d, since) {
			return nil
		}
		status, _ := d.GetString("testStatus")
		drop, active := locksToClear(d, model, all, at)
		if len(drop) == 0 && status != "unavailable" {
			return nil
		}
		for _, k := range drop {
			if err := d.SetNull(k); err != nil {
				return err
			}
		}
		if !active {
			if err := resetHealth(&d); err != nil {
				return err
			}
			if err := d.SetString("testStatus", "active"); err != nil {
				return err
			}
		}
		_, err = r.writeData(tx, c, d)
		return err
	})
}

// ReleaseLocks drops the 429 locks of a connection that free says are gone, each
// judged on its own: free gets the model a lock is for, and "" for the account
// lock. It reports whether the account is healthy again, which happens when every
// lock in force was released, or, with none in force, when free("") holds.
//
// Only a connection whose last failure was a 429 is touched, so a refused token
// or an upstream fault keeps its lock whatever the usage says. A failure recorded
// after since keeps everything: the reading that freed a lock may predate it.
func (r *ConnectionsRepo) ReleaseLocks(ctx context.Context, id string, free func(model string) bool, at, since time.Time) (bool, error) {
	released := false
	err := r.s.Tx(ctx, func(tx sqldb.Conn) error {
		c, d, err := r.lockRow(tx, id)
		if err != nil {
			return err
		}
		if !rateLimitedData(d) || failedSince(d, since) {
			return nil
		}
		held, kept, changed := false, false, false
		for _, k := range d.Keys() {
			if !strings.HasPrefix(k, modelLockPrefix) || d.IsNull(k) {
				continue
			}
			if until, ok := lockExpiry(d, k); ok && !until.After(at) {
				if err := d.SetNull(k); err != nil {
					return err
				}
				changed = true
				continue
			}
			held = true
			model := strings.TrimPrefix(k, modelLockPrefix)
			if k == accountLockKey {
				model = ""
			}
			if !free(model) {
				kept = true
				continue
			}
			if err := d.SetNull(k); err != nil {
				return err
			}
			changed = true
		}
		healthy := (held && !kept) || (!held && free(""))
		if healthy {
			if err := resetHealth(&d); err != nil {
				return err
			}
			if err := d.SetString("testStatus", "active"); err != nil {
				return err
			}
		} else if !changed {
			return nil
		}
		if _, err := r.writeData(tx, c, d); err != nil {
			return err
		}
		released = healthy
		return nil
	})
	return released, err
}

// locksToClear is what a success would drop on one row, and whether a lock in
// the future keeps the account unavailable. The read-ahead and the write share
// it, so the two cannot disagree on whether there is anything to do.
func locksToClear(d document.Doc, model string, all bool, at time.Time) (drop []string, active bool) {
	for _, k := range d.Keys() {
		if !strings.HasPrefix(k, modelLockPrefix) || d.IsNull(k) {
			continue
		}
		until, ok := lockExpiry(d, k)
		future := ok && until.After(at)
		switch {
		case model != "" && (k == LockKey(model) || k == accountLockKey):
			drop = append(drop, k)
		case all:
			// An explicit clear, not a success: every lock goes, however far off
			// its deadline.
			drop = append(drop, k)
		case !future:
			drop = append(drop, k)
		default:
			active = true
		}
	}
	return drop, active
}

// failedSince reports whether the connection recorded a failure after since.
// A success that began earlier must not undo it. A zero since never matches.
func failedSince(d document.Doc, since time.Time) bool {
	if since.IsZero() {
		return false
	}
	v, ok := d.GetString("lastErrorAt")
	if !ok {
		return false
	}
	t, err := dialect.ParseTimestamp(v)
	return err == nil && t.After(since)
}

func lockExpiry(d document.Doc, key string) (time.Time, bool) {
	v, ok := d.GetString(key)
	if !ok {
		return time.Time{}, false
	}
	t, err := dialect.ParseTimestamp(v)
	return t, err == nil
}
