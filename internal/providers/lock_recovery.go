package providers

import (
	"context"
	"sync"
	"time"

	"github.com/dimaskiddo/rllmx/internal/gateway/account"
	"github.com/dimaskiddo/rllmx/internal/gateway/pipeline"
	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// probeRule is what asking one provider takes: how often, and whether only a
// login can be asked.
type probeRule struct {
	// every is how often one connection is asked. A genuinely limited account
	// keeps failing, so a probe per request would only add load.
	every time.Duration
	// oauthOnly marks a provider whose usage endpoint answers a login alone.
	oauthOnly bool
}

// ruleFor is the rule of a provider whose locks a usage reset outside this
// router can free while the stored deadline still stands.
func ruleFor(provider string) (probeRule, bool) {
	switch provider {
	case "codex":
		return probeRule{every: 3 * time.Minute}, true
	case "claude":
		return probeRule{every: 5 * time.Minute, oauthOnly: true}, true
	}
	return probeRule{}, false
}

// probeBudget bounds one background read, which no request waits on.
const probeBudget = 30 * time.Second

// maxProbeEvery is the longest rule interval, after which a remembered probe
// can be forgotten whatever its provider.
const maxProbeEvery = 5 * time.Minute

// maxProbes bounds the background reads running at once.
const maxProbes = 4

// usageReader is the one reading the recovery asks for.
type usageReader interface {
	Read(ctx context.Context, conn repository.Connection, force bool) (quota.Reading, error)
}

// lockRecovery clears a lock whose upstream limit a usage read shows is gone. It
// asks before a request gives up on every account, and in the background while
// another account serves. It holds only the times it asked in memory.
type lockRecovery struct {
	conns *repository.ConnectionsRepo
	quota usageReader
	log   redactor.Log
	now   func() time.Time

	mu     sync.Mutex
	probed map[string]time.Time

	// life ends with the process. A background read outlives the request that
	// hinted it, so it hangs from this context and not from the request's.
	life context.Context
	// running bounds the background reads and wg lets a test wait for them. Each
	// read ends at probeBudget or when life ends.
	running chan struct{}
	wg      sync.WaitGroup
}

func newLockRecovery(life context.Context, conns *repository.ConnectionsRepo, q usageReader, l redactor.Log, now func() time.Time) *lockRecovery {
	return &lockRecovery{conns: conns, quota: q, log: l, now: now, life: life, probed: map[string]time.Time{}, running: make(chan struct{}, maxProbes)}
}

// lockRecoverer is the recoverer the pipeline asks, or a nil interface when the
// pieces it needs are not wired, so the pipeline's nil check holds.
func lockRecoverer(life context.Context, conns *repository.ConnectionsRepo, q *quota.Reader, l redactor.Log) pipeline.Recoverer {
	if conns == nil || q == nil {
		return nil
	}
	return newLockRecovery(life, conns, q, l, time.Now)
}

// Recover asks each locked connection whether its limit is still real, and
// clears the lock of one that is not. It reports whether anything was cleared.
func (r *lockRecovery) Recover(ctx context.Context, provider, model string, locked []repository.Connection) bool {
	rule, ok := ruleFor(provider)
	if r == nil || !ok {
		return false
	}
	cleared := false
	for _, conn := range locked {
		since, ok := r.claim(conn, rule)
		if !ok {
			continue
		}
		if r.probe(ctx, conn, model, rule, since) {
			cleared = true
		}
	}
	return cleared
}

// Hint asks the same question without holding the request: the connections are
// read in the background, and the answer reaches the next request. Beyond
// maxProbes reads at once a hint is dropped, since the next request hints again.
func (r *lockRecovery) Hint(_ context.Context, provider, model string, locked []repository.Connection) {
	rule, ok := ruleFor(provider)
	if r == nil || !ok {
		return
	}
	for _, conn := range locked {
		select {
		case r.running <- struct{}{}:
		default:
			return
		}
		since, ok := r.claim(conn, rule)
		if !ok {
			<-r.running
			continue
		}
		r.wg.Go(func() {
			defer func() { <-r.running }()
			pctx, cancel := context.WithTimeout(r.life, probeBudget)
			defer cancel()
			r.probe(pctx, conn, model, rule, since)
		})
	}
}

// claim reserves the probe slot for a connection, so concurrent requests share
// one read, and returns when the probe began. A connection is asked only when a
// limit holds it: an active login or key with a live 429, never a refused token
// or an upstream fault, whose usage says nothing about the lock.
func (r *lockRecovery) claim(conn repository.Connection, rule probeRule) (time.Time, bool) {
	if !eligible(conn, rule) {
		return time.Time{}, false
	}
	return r.reserve(conn.ID, rule.every)
}

func eligible(conn repository.Connection, rule probeRule) bool {
	if !conn.IsActive || (rule.oauthOnly && conn.AuthType != "oauth") {
		return false
	}
	return conn.RateLimited()
}

func (r *lockRecovery) reserve(id string, every time.Duration) (time.Time, bool) {
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, at := range r.probed {
		if now.Sub(at) >= maxProbeEvery {
			delete(r.probed, k)
		}
	}
	if at, ok := r.probed[id]; ok && now.Sub(at) < every {
		return time.Time{}, false
	}
	r.probed[id] = now
	return now, true
}

// probe reads the account's usage and clears the lock only when it shows room.
// An answer that names no window is not a reason to unlock, and a failed read
// keeps the lock. A failure recorded after since keeps it too: the
// read may predate it.
func (r *lockRecovery) probe(ctx context.Context, conn repository.Connection, model string, rule probeRule, since time.Time) bool {
	reading, err := r.quota.Read(ctx, conn, true)
	if err != nil || !quota.Room(conn.Provider, reading, model) {
		return false
	}
	if err := r.conns.ClearLocks(ctx, conn.ID, model, r.now(), since); err != nil {
		if r.log != nil {
			r.log.Warnf("recovery: clearing a released lock failed: %v", err)
		}
		return false
	}
	// A failure recorded after since leaves the lock in place without an error,
	// so the row is read again before anything is claimed.
	if now, ok, err := r.conns.Get(ctx, conn.ID); err != nil || !ok || account.LockActive(now.Doc(), model, r.now()) {
		return false
	}
	if r.log != nil {
		r.log.Infof("recovery: upstream usage is no longer limited, cleared the lock provider=%s conn=%s", conn.Provider, conn.ID)
	}
	return true
}
