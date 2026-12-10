package providers

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/file"
	"github.com/dimaskiddo/rllmx/internal/platform/network"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/server"
)

const (
	// heartbeatRemind is how often a monitor that stays unreachable is mentioned
	// again, so a long outage is one line a quarter hour and not one a minute.
	heartbeatRemind = 15 * time.Minute
	// heartbeatBodyCap bounds what is read of a monitor's answer, which only has
	// to be drained.
	heartbeatBodyCap = 4096
)

// heartbeatRunner tells a push monitor, on a timer, that this instance is up. A
// ping goes out only while the instance's own store and listener answer, so the
// monitor's silence means the instance is unwell and not that the network is.
// It is fail-open: nothing it meets reaches a request or ends the process.
//
// The URL holds the monitor's token. It is never logged, and a transport error,
// which names it, is reduced to a class before anything is written.
type heartbeatRunner struct {
	url      string
	interval time.Duration
	timeout  time.Duration
	client   *http.Client
	// ready waits for the stores; it says false when the process is stopping.
	ready func(ctx context.Context) bool
	// live checks this instance's own store and listener, and names what failed.
	live func(ctx context.Context) string
	log  redactor.Log
	now  func() time.Time

	ctx    context.Context
	cancel context.CancelFunc
	life   runGuard

	// down and warned belong to Run's goroutine.
	down   bool
	warned time.Time
}

func newHeartbeatRunner(app *App, h *HTTP) *heartbeatRunner {
	ctx, cancel := context.WithCancel(app.Context())
	cfg := h.Heartbeat
	target := server.HealthTargetOf(h.Settings)
	return &heartbeatRunner{
		url: cfg.URL, interval: cfg.Interval, timeout: cfg.Timeout,
		client: heartbeatClient(heartbeatAllow(h), cfg.Timeout),
		ready:  app.Data().Gate.Wait,
		live: func(ctx context.Context) string {
			store := app.Data().Runner.Store()
			if store == nil {
				return "local store"
			}
			if _, err := store.Connections().Count(ctx); err != nil {
				return "local store"
			}
			if err := server.Probe(ctx, target); err != nil {
				return "own health check"
			}
			return ""
		},
		log: app.Log, now: time.Now, ctx: ctx, cancel: cancel,
	}
}

// heartbeatAllow is the provider list with the heartbeat's own host added, for
// the ping and nothing else. Start-up accepts a clear-text address only for this
// machine or a host the operator listed, and the guard would refuse the first.
func heartbeatAllow(h *HTTP) *network.Allow {
	return h.Upstream.Allow.With(urlHost(h.Heartbeat.URL))
}

// heartbeatClient follows no redirect, because the token is in the request, and
// holds no idle connection, because it speaks once a minute.
func heartbeatClient(allow *network.Allow, timeout time.Duration) *http.Client {
	return network.NewClient(network.Options{
		ConnectTimeout: timeout, MaxRedirects: -1, BodyCap: heartbeatBodyCap, Allow: allow, DisableKeepAlives: true,
	})
}

// Run waits for the stores, then pings every interval until shutdown. The first
// ping is one interval in, so the listener is already up when it is checked.
func (r *heartbeatRunner) Run() error {
	defer r.life.enter()()
	if !r.ready(r.ctx) {
		return nil
	}
	for {
		t := time.NewTimer(r.interval)
		select {
		case <-r.ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
		r.tick(r.ctx)
	}
}

func (r *heartbeatRunner) Shutdown() error {
	r.cancel()
	r.life.wait(runnerGrace)
	return nil
}

// tick checks the instance, pings, and logs only a change of state.
func (r *heartbeatRunner) tick(ctx context.Context) {
	reason := r.ping(ctx)
	if ctx.Err() != nil {
		return
	}
	r.settle(reason)
}

// ping returns "" when the monitor accepted the ping, else the class of what
// went wrong. The class never carries the URL, its path or its query.
func (r *heartbeatRunner) ping(ctx context.Context) string {
	lctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	if why := r.live(lctx); why != "" {
		return why
	}
	pctx, pcancel := context.WithTimeout(ctx, r.timeout)
	defer pcancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, r.url, nil)
	if err != nil {
		return "request"
	}
	res, err := r.client.Do(req)
	if err != nil {
		return transportClass(err)
	}
	// A monitor's answer is a few bytes; what is left is drained and dropped.
	_, _ = file.ReadCapped(res.Body, heartbeatBodyCap)
	_ = res.Body.Close()
	if res.StatusCode/100 != 2 {
		return "status " + strconv.Itoa(res.StatusCode/100) + "xx"
	}
	return ""
}

// transportClass names a failed send without the text of the error, which holds
// the whole URL.
func transportClass(err error) string {
	var nerr net.Error
	switch {
	case errors.Is(err, network.ErrBlocked):
		return "address refused by the guard"
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &nerr) && nerr.Timeout():
		return "timeout"
	}
	return "network error"
}

func (r *heartbeatRunner) settle(reason string) {
	now := r.now()
	if reason == "" {
		if r.down {
			r.down = false
			r.log.Infof("heartbeat: pings are accepted again")
		}
		return
	}
	if r.down && now.Sub(r.warned) < heartbeatRemind {
		return
	}
	r.down, r.warned = true, now
	r.log.Warnf("heartbeat: no ping sent or accepted (%s)", reason)
}
