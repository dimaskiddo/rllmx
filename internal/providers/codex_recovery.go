package providers

import (
	"context"
	"sync"
	"time"

	"github.com/dimaskiddo/rllmx/internal/gateway/pipeline"
	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// codexProvider is the one provider whose locks a usage reset outside this
// router can free while the stored deadline still stands.
const codexProvider = "codex"

// codexProbeTTL is how often one connection is asked. A genuinely limited
// account keeps failing, so a probe per request would only add load.
const codexProbeTTL = time.Minute

// usageReader is the one reading the recovery asks for.
type usageReader interface {
	Read(ctx context.Context, conn repository.Connection, force bool) (quota.Reading, error)
}

// codexRecovery clears a Codex model lock whose upstream limit a usage read
// shows is gone, before a request gives up on every account. It asks at most
// once a minute per connection and holds only those times in memory.
type codexRecovery struct {
	conns *repository.ConnectionsRepo
	quota usageReader
	log   redactor.Log
	now   func() time.Time

	mu     sync.Mutex
	probed map[string]time.Time
}

// codexRecoverer is the recoverer the pipeline asks, or a nil interface when the
// pieces it needs are not wired, so the pipeline's nil check holds.
func codexRecoverer(conns *repository.ConnectionsRepo, q *quota.Reader, l redactor.Log) pipeline.Recoverer {
	if conns == nil || q == nil {
		return nil
	}
	return &codexRecovery{conns: conns, quota: q, log: l, now: time.Now, probed: map[string]time.Time{}}
}

// Recover asks each locked Codex connection whether its limit is still real, and
// clears the lock of one that is not. It reports whether anything was cleared.
func (r *codexRecovery) Recover(ctx context.Context, provider, model string, locked []repository.Connection) bool {
	if r == nil || provider != codexProvider {
		return false
	}
	cleared := false
	for _, conn := range locked {
		if !r.claim(conn.ID) {
			continue
		}
		if r.probe(ctx, conn, model) {
			cleared = true
		}
	}
	return cleared
}

// claim reserves the probe slot for a connection, so concurrent requests share
// one read.
func (r *codexRecovery) claim(id string) bool {
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, at := range r.probed {
		if now.Sub(at) >= codexProbeTTL {
			delete(r.probed, k)
		}
	}
	if at, ok := r.probed[id]; ok && now.Sub(at) < codexProbeTTL {
		return false
	}
	r.probed[id] = now
	return true
}

// probe reads the account's usage and clears the lock only when every window it
// reports is under its share. An answer that names no window is not a reason to
// unlock, and a failed read keeps the lock.
func (r *codexRecovery) probe(ctx context.Context, conn repository.Connection, model string) bool {
	reading, err := r.quota.Read(ctx, conn, true)
	if err != nil || !notLimited(reading) {
		return false
	}
	if err := r.conns.ClearLocks(ctx, conn.ID, model, r.now(), time.Time{}); err != nil {
		if r.log != nil {
			r.log.Warnf("codex: clearing a released lock failed: %v", err)
		}
		return false
	}
	if r.log != nil {
		r.log.Infof("codex: upstream usage is no longer limited, cleared the lock conn=%s", conn.ID)
	}
	return true
}

// notLimited reports a reading in which every window still has room. A window at
// or over its total, a message, or no window at all is not that.
func notLimited(reading quota.Reading) bool {
	if reading.Message != "" || len(reading.Quotas) == 0 {
		return false
	}
	for _, q := range reading.Quotas {
		if q.Unlimited || q.Total <= 0 {
			continue
		}
		if q.Used >= q.Total {
			return false
		}
	}
	return true
}
