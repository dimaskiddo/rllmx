package quota

import (
	"container/list"
	"context"
	"sync"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/ratelimit"
)

// The reasons a request is refused admission, which the metrics and the
// response name. They hold no key and no address.
const (
	ReasonIPRPM         = "ip_rpm"
	ReasonIPConcurrency = "ip_concurrency"
	ReasonRPM           = "rpm"
	ReasonTPM           = "tpm"
	ReasonConcurrency   = "concurrency"
	ReasonQueueFull     = "queue_full"
	ReasonQueueTimeout  = "queue_timeout"
	// ReasonGone is a caller that left while queued; nothing is answered.
	ReasonGone = "gone"
)

const (
	// maxWaiters bounds one key's line, so a burst of slow requests cannot hold
	// an unbounded number of connections open.
	maxWaiters = 128
	// maxIPs bounds the tracked addresses, so a flood of spoofed or distributed
	// ones cannot grow the table without limit.
	maxIPs = 10000
	// gateIdleTTL is how long an untouched, idle bucket is kept.
	gateIdleTTL = 10 * time.Minute
	// evictScan and sweepStep bound the work one request does to make room.
	evictScan = 64
	sweepStep = 8
)

// GateConfig is the host-level limit one client address is held to. Zero turns
// a field off.
type GateConfig struct {
	IPRPM         int
	IPConcurrency int
}

// Denial says why a request was not admitted and when to come back.
type Denial struct {
	Reason     string
	RetryAfter time.Duration
}

// Gate admits requests against a client address's ceiling, then the API key's
// concurrency, request rate and token rate, holding a request that does not fit
// in a strict first-in-first-out line. Its state is in this process only.
type Gate struct {
	cfg GateConfig
	now func() time.Time

	mu     sync.Mutex
	byName map[string]*entry
	lru    *list.List // of *entry, least recently used first
	ips    int
	queued int64
}

// NewGate builds a gate. A nil now takes time.Now.
func NewGate(cfg GateConfig, now func() time.Time) *Gate {
	if now == nil {
		now = time.Now
	}
	return &Gate{cfg: cfg, now: now, byName: map[string]*entry{}, lru: list.New()}
}

// Enabled reports whether any address ceiling is set.
func (g *Gate) Enabled() bool { return g != nil && (g.cfg.IPRPM > 0 || g.cfg.IPConcurrency > 0) }

// entry is one address's or one key's counters.
type entry struct {
	ip       bool
	name     string
	inflight int64
	rpm, tpm *ratelimit.Bucket
	rate     Rate
	queue    list.List // of *waiter
	timer    *time.Timer
	last     time.Time
	el       *list.Element
}

type waiter struct {
	ready   chan struct{}
	granted bool
	est     int64
}

func (e *entry) idle() bool { return e.inflight == 0 && e.queue.Len() == 0 }

// configure builds the key's buckets, and rebuilds them only when a rate that
// feeds one changes, so editing the queue timeout does not refill them.
func (e *entry) configure(r Rate, now func() time.Time) {
	rebuild := e.rate.RPM != r.RPM || e.rate.TPM != r.TPM
	e.rate = r
	if !rebuild {
		return
	}
	e.rpm, e.tpm = nil, nil
	if r.RPM > 0 {
		e.rpm = ratelimit.NewBucket(int(r.RPM), int(r.RPM), now)
	}
	if r.TPM > 0 {
		e.tpm = ratelimit.NewBucket(int(r.TPM), int(r.TPM), now)
	}
}

// try takes a slot, a request token and the estimated tokens, or says what
// stopped it and how long until it could pass.
func (e *entry) try(est int64) (reason string, wait time.Duration, ok bool) {
	if e.rate.Concurrency > 0 && e.inflight >= e.rate.Concurrency {
		return ReasonConcurrency, time.Second, false
	}
	if e.rpm != nil {
		if w, ok := e.rpm.Take(1); !ok {
			return ReasonRPM, w, false
		}
	}
	if e.tpm != nil {
		if w, ok := e.tpm.Take(float64(est)); !ok {
			if e.rpm != nil {
				e.rpm.Give(1)
			}
			return ReasonTPM, w, false
		}
	}
	e.inflight++
	return "", 0, true
}

// refund gives back what an admission took that the request never used.
func (e *entry) refund(est int64) {
	if e.rpm != nil {
		e.rpm.Give(1)
	}
	if e.tpm != nil {
		e.tpm.Give(float64(est))
	}
}

// entryLocked returns the named entry, making it when there is room. A full
// address table drops its least recently used idle entry, and refuses when every
// one it looks at is busy.
func (g *Gate) entryLocked(name string, ip bool) (*entry, bool) {
	now := g.now()
	g.sweepLocked(now)
	if e := g.byName[name]; e != nil {
		e.last = now
		g.lru.MoveToBack(e.el)
		return e, true
	}
	if ip && g.ips >= maxIPs && !g.evictIPLocked() {
		return nil, false
	}
	e := &entry{ip: ip, name: name, last: now}
	e.el = g.lru.PushBack(e)
	g.byName[name] = e
	if ip {
		g.ips++
	}
	return e, true
}

func (g *Gate) dropLocked(e *entry) {
	g.lru.Remove(e.el)
	delete(g.byName, e.name)
	if e.ip {
		g.ips--
	}
}

func (g *Gate) sweepLocked(now time.Time) {
	for range sweepStep {
		front := g.lru.Front()
		if front == nil {
			return
		}
		e := front.Value.(*entry)
		if now.Sub(e.last) < gateIdleTTL {
			return
		}
		if !e.idle() {
			// A stream older than the TTL is still counted: it goes to the back
			// instead of holding up the idle entries behind it.
			g.lru.MoveToBack(front)
			continue
		}
		g.dropLocked(e)
	}
}

func (g *Gate) evictIPLocked() bool {
	n := 0
	for el := g.lru.Front(); el != nil && n < evictScan; el = el.Next() {
		e := el.Value.(*entry)
		if e.ip && e.idle() {
			g.dropLocked(e)
			return true
		}
		n++
	}
	return false
}

// dispatchLocked admits the head of a key's line while it fits. When the head
// waits on a rate, one timer wakes the line when a token is due; a head that
// waits on a slot is woken by the request that frees it.
func (g *Gate) dispatchLocked(e *entry) {
	if e.timer != nil {
		e.timer.Stop()
		e.timer = nil
	}
	for {
		front := e.queue.Front()
		if front == nil {
			return
		}
		w := front.Value.(*waiter)
		reason, wait, ok := e.try(w.est)
		if !ok {
			if reason != ReasonConcurrency {
				e.timer = time.AfterFunc(wait, func() {
					g.mu.Lock()
					defer g.mu.Unlock()
					g.dispatchLocked(e)
				})
			}
			return
		}
		e.queue.Remove(front)
		w.granted = true
		close(w.ready)
	}
}

// Ticket is an admitted request. Done releases what it holds.
type Ticket struct {
	g      *Gate
	key    *entry
	ip     *entry
	est    int64
	once   sync.Once
	Waited time.Duration
}

// Admit lets one request through, or says why not. ip is the caller's
// normalised address key, "" for a caller that is exempt; est is the tokens the
// request is expected to use. A request that has to wait holds no lock while it
// does, and leaves the line at once when ctx ends.
func (g *Gate) Admit(ctx context.Context, keyID string, rate Rate, ip string, est int64) (*Ticket, *Denial) {
	t := &Ticket{g: g, est: est}
	if den := g.admitIP(ip, t); den != nil {
		return nil, den
	}
	if rate.Empty() {
		return t, nil
	}
	if den := g.admitKey(ctx, keyID, rate, est, t); den != nil {
		t.Done(0)
		return nil, den
	}
	return t, nil
}

func (g *Gate) admitIP(ip string, t *Ticket) *Denial {
	if ip == "" || !g.Enabled() {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	e, ok := g.entryLocked("ip:"+ip, true)
	if !ok {
		return &Denial{Reason: ReasonIPConcurrency, RetryAfter: time.Second}
	}
	if e.rpm == nil && g.cfg.IPRPM > 0 {
		e.rpm = ratelimit.NewBucket(g.cfg.IPRPM, g.cfg.IPRPM, g.now)
	}
	if g.cfg.IPConcurrency > 0 && e.inflight >= int64(g.cfg.IPConcurrency) {
		return &Denial{Reason: ReasonIPConcurrency, RetryAfter: time.Second}
	}
	if e.rpm != nil {
		if wait, ok := e.rpm.Take(1); !ok {
			return &Denial{Reason: ReasonIPRPM, RetryAfter: wait}
		}
	}
	e.inflight++
	t.ip = e
	return nil
}

func (g *Gate) admitKey(ctx context.Context, keyID string, rate Rate, est int64, t *Ticket) *Denial {
	if rate.TPM > 0 && est > rate.TPM {
		est = rate.TPM
	}
	g.mu.Lock()
	e, _ := g.entryLocked("key:"+keyID, false)
	e.configure(rate, g.now)
	if e.queue.Len() == 0 {
		reason, wait, ok := e.try(est)
		if ok {
			t.key, t.est = e, est
			g.mu.Unlock()
			return nil
		}
		if rate.QueueMS == 0 {
			g.mu.Unlock()
			return &Denial{Reason: reason, RetryAfter: wait}
		}
	} else if rate.QueueMS == 0 {
		g.mu.Unlock()
		return &Denial{Reason: ReasonConcurrency, RetryAfter: time.Second}
	}
	if e.queue.Len() >= maxWaiters {
		g.mu.Unlock()
		return &Denial{Reason: ReasonQueueFull, RetryAfter: time.Second}
	}
	w := &waiter{ready: make(chan struct{}), est: est}
	el := e.queue.PushBack(w)
	g.queued++
	g.dispatchLocked(e)
	start := g.now()
	g.mu.Unlock()

	timer := time.NewTimer(time.Duration(rate.QueueMS) * time.Millisecond)
	defer timer.Stop()
	left := ""
	select {
	case <-w.ready:
	case <-ctx.Done():
		left = ReasonGone
	case <-timer.C:
		left = ReasonQueueTimeout
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	g.queued--
	if w.granted {
		if left == ReasonGone {
			e.inflight--
			e.refund(est)
			g.dispatchLocked(e)
			return &Denial{Reason: left}
		}
		t.key, t.est, t.Waited = e, est, g.now().Sub(start)
		return nil
	}
	e.queue.Remove(el)
	g.dispatchLocked(e)
	return &Denial{Reason: left, RetryAfter: time.Second}
}

// Done releases the request's slot and settles its tokens against what it used.
// A negative tokens keeps the estimate; zero refunds all of it. It runs once.
func (t *Ticket) Done(tokens int64) {
	if t == nil {
		return
	}
	t.once.Do(func() {
		g := t.g
		g.mu.Lock()
		defer g.mu.Unlock()
		now := g.now()
		if e := t.key; e != nil {
			e.inflight--
			if e.tpm != nil && tokens >= 0 {
				e.tpm.Give(float64(t.est - tokens))
			}
			e.last = now
			g.lru.MoveToBack(e.el)
			g.dispatchLocked(e)
		}
		if e := t.ip; e != nil {
			e.inflight--
			e.last = now
			g.lru.MoveToBack(e.el)
		}
	})
}

// Remaining is what is left of the key's request and token allowances right
// now; -1 means that allowance is not limited.
func (t *Ticket) Remaining() (requests, tokens int64) {
	requests, tokens = -1, -1
	if t == nil || t.key == nil {
		return
	}
	t.g.mu.Lock()
	defer t.g.mu.Unlock()
	if b := t.key.rpm; b != nil {
		requests = int64(b.Level())
	}
	if b := t.key.tpm; b != nil {
		tokens = int64(b.Level())
	}
	return
}

// Queued is how many requests are waiting in a line now.
func (g *Gate) Queued() int64 {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.queued
}

// tracked reports how many addresses and keys are held; a test asserts the bound.
func (g *Gate) tracked() (ips, all int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ips, len(g.byName)
}
