package repository

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dimaskiddo/rllmx/internal/store/sqldb"
)

// The replay table keeps what an upstream signed or reasoned, so a turn can be
// sent back after a restart. Nothing else holds it: no provider re-issues a
// signature, and the clients that need it do not echo it.
const (
	ReplayTTL      = 7 * 24 * time.Hour
	ReplayMaxRows  = 30_000
	ReplayMaxBytes = 128 << 20

	replayQueue        = 1024
	replayWriteTimeout = 10 * time.Second
	replayLogEvery     = time.Minute
)

// ReplayRepo reads and writes the replayEntries table. A payload is sealed with
// its own key as additional data, so a row copied under another key does not open.
type ReplayRepo struct{ s *Store }

// Replay returns the replay-entry repository.
func (s *Store) Replay() *ReplayRepo { return &ReplayRepo{s} }

func replayAAD(key string) string { return "rllm/v1/replayEntries/" + key }

// Put stores or replaces one entry.
func (r *ReplayRepo) Put(ctx context.Context, key string, val []byte, expires time.Time) error {
	box, err := r.s.sealer()
	if err != nil {
		return err
	}
	return r.s.stmt(r.s.on(ctx), `INSERT INTO "replayEntries"("key","payload","expiresAt","sizeBytes") VALUES(?,?,?,?) ON CONFLICT("key") DO UPDATE SET "payload"=excluded."payload","expiresAt"=excluded."expiresAt","sizeBytes"=excluded."sizeBytes"`,
		key, box.Seal(replayAAD(key), string(val)), expires.UnixMilli(), int64(len(val)))
}

// Get returns a live entry. A payload that does not open, because it was sealed
// under another secret or moved to another key, reads as a miss.
func (r *ReplayRepo) Get(ctx context.Context, key string) ([]byte, bool, error) {
	box, err := r.s.sealer()
	if err != nil {
		return nil, false, err
	}
	var rows []string
	if err := r.s.sel(r.s.on(ctx), &rows, `SELECT "payload" FROM "replayEntries" WHERE "key" = ? AND "expiresAt" > ?`, key, time.Now().UnixMilli()); err != nil {
		return nil, false, err
	}
	if len(rows) == 0 {
		return nil, false, nil
	}
	plain, err := box.Open(replayAAD(key), rows[0])
	if err != nil {
		return nil, false, nil
	}
	return []byte(plain), true, nil
}

// Delete removes one entry. A missing row is not an error.
func (r *ReplayRepo) Delete(ctx context.Context, key string) error {
	return r.s.stmt(r.s.on(ctx), `DELETE FROM "replayEntries" WHERE "key" = ?`, key)
}

// Prune drops expired rows, then the soonest to expire until both caps hold.
func (r *ReplayRepo) Prune(ctx context.Context, maxRows, maxBytes int64) error {
	return r.s.Tx(ctx, func(tx sqldb.Conn) error {
		if err := r.s.stmt(tx, `DELETE FROM "replayEntries" WHERE "expiresAt" <= ?`, time.Now().UnixMilli()); err != nil {
			return err
		}
		var tot []struct {
			Rows  int64 `db:"n"`
			Bytes int64 `db:"b"`
		}
		if err := r.s.sel(tx, &tot, `SELECT count(*) AS n, CAST(COALESCE(sum("sizeBytes"), 0) AS BIGINT) AS b FROM "replayEntries"`); err != nil {
			return err
		}
		if len(tot) != 1 || (tot[0].Rows <= maxRows && tot[0].Bytes <= maxBytes) {
			return nil
		}
		var rows []struct {
			Key  string `db:"key"`
			Size int64  `db:"sizeBytes"`
		}
		if err := r.s.sel(tx, &rows, `SELECT "key", "sizeBytes" FROM "replayEntries" ORDER BY "expiresAt", "key"`); err != nil {
			return err
		}
		n, b := tot[0].Rows, tot[0].Bytes
		for _, row := range rows {
			if n <= maxRows && b <= maxBytes {
				break
			}
			if err := r.s.stmt(tx, `DELETE FROM "replayEntries" WHERE "key" = ?`, row.Key); err != nil {
				return err
			}
			n--
			b -= row.Size
		}
		return nil
	})
}

type replayItem struct {
	key string
	val []byte
}

// ReplayWriter saves entries off the request path. Enqueue never blocks: a full
// queue drops the entry, which only costs a replay the memory cache still holds.
type ReplayWriter struct {
	r  *ReplayRepo
	ch chan replayItem

	mu     sync.RWMutex
	closed bool
	done   chan struct{}

	ctx     context.Context
	cancel  context.CancelFunc
	lastLog atomic.Int64
}

// NewWriter starts the flush goroutine; Close stops it.
func (r *ReplayRepo) NewWriter() *ReplayWriter {
	w := &ReplayWriter{r: r, ch: make(chan replayItem, replayQueue), done: make(chan struct{})}
	w.ctx, w.cancel = context.WithCancel(context.Background())
	go w.run()
	return w
}

// Enqueue queues an entry for the default lifetime and reports whether it was accepted.
func (w *ReplayWriter) Enqueue(key string, val []byte) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed {
		return false
	}
	select {
	case w.ch <- replayItem{key, val}:
		return true
	default:
		return false
	}
}

// Get reads an entry through the repository.
func (w *ReplayWriter) Get(ctx context.Context, key string) ([]byte, bool, error) {
	return w.r.Get(ctx, key)
}

// Delete removes an entry at once; a queued write for the same key is not recalled.
func (w *ReplayWriter) Delete(ctx context.Context, key string) error {
	return w.r.Delete(ctx, key)
}

// Close stops accepting entries and writes what is queued. When ctx ends first
// the rest is dropped, and Close still waits for the goroutine.
func (w *ReplayWriter) Close(ctx context.Context) error {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		close(w.ch)
	}
	w.mu.Unlock()
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		w.cancel()
		<-w.done
		return ctx.Err()
	}
}

func (w *ReplayWriter) run() {
	defer close(w.done)
	defer w.cancel()
	for it := range w.ch {
		if w.ctx.Err() != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(w.ctx, replayWriteTimeout)
		err := w.r.Put(ctx, it.key, it.val, time.Now().Add(ReplayTTL))
		cancel()
		if err != nil {
			w.warn(err)
		}
	}
}

func (w *ReplayWriter) warn(err error) {
	now := time.Now().UnixNano()
	if last := w.lastLog.Load(); now-last > int64(replayLogEvery) && w.lastLog.CompareAndSwap(last, now) {
		w.r.s.log.Warnf("replay: an entry was not saved: %v", err)
	}
}
