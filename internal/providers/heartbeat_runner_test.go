package providers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/config"
	"github.com/dimaskiddo/rllmx/internal/platform/logbook"
	"github.com/dimaskiddo/rllmx/internal/platform/network"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/tests"
)

const secretPath = "/api/push/SECRETTOKEN?token=SECRETQUERY"

// monitor is a push monitor that records what it was sent.
type monitor struct {
	*httptest.Server
	hits   atomic.Int64
	mu     sync.Mutex
	agents []string
	verbs  []string
}

func newMonitor(t *testing.T, handle func(http.ResponseWriter, *http.Request)) *monitor {
	t.Helper()
	m := &monitor{}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.hits.Add(1)
		m.mu.Lock()
		m.agents = append(m.agents, r.Header.Get("User-Agent"))
		m.verbs = append(m.verbs, r.Method)
		m.mu.Unlock()
		if handle != nil {
			handle(w, r)
		}
	}))
	t.Cleanup(m.Server.Close)
	return m
}

func loopbackAllow(t *testing.T) *network.Allow {
	t.Helper()
	a, err := network.ParseAllow("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func beat(t *testing.T, url string, interval, timeout time.Duration, allow *network.Allow, log *tests.Log) *heartbeatRunner {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return &heartbeatRunner{
		url: url, interval: interval, timeout: timeout, client: heartbeatClient(allow, timeout),
		ready: func(context.Context) bool { return true }, live: func(context.Context) string { return "" },
		log: log, now: time.Now, ctx: ctx, cancel: cancel,
	}
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestThePingsFireOnScheduleAsAGetWithTheEdgeAgentAndStopOnShutdown(t *testing.T) {
	m := newMonitor(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"ok":true}`)) })
	r := beat(t, m.URL+"/push", 20*time.Millisecond, time.Second, loopbackAllow(t), &tests.Log{})
	done := make(chan error, 1)
	go func() { done <- r.Run() }()
	until(t, "three pings", func() bool { return m.hits.Load() >= 3 })
	if err := r.Shutdown(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after Shutdown")
	}
	after := m.hits.Load()
	time.Sleep(80 * time.Millisecond)
	if m.hits.Load() != after {
		t.Fatal("a ping went out after shutdown")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.verbs {
		if m.verbs[i] != http.MethodGet || m.agents[i] != network.EdgeUserAgent() {
			t.Fatalf("ping %d: %s %q", i, m.verbs[i], m.agents[i])
		}
	}
}

func TestTheFirstPingWaitsOneInterval(t *testing.T) {
	m := newMonitor(t, nil)
	r := beat(t, m.URL, 300*time.Millisecond, time.Second, loopbackAllow(t), &tests.Log{})
	go func() { _ = r.Run() }()
	t.Cleanup(func() { _ = r.Shutdown() })
	time.Sleep(100 * time.Millisecond)
	if m.hits.Load() != 0 {
		t.Fatal("a ping went out before the listener had a full interval to open")
	}
	until(t, "the first ping", func() bool { return m.hits.Load() == 1 })
}

func TestAPingThatOutlastsTheTimeoutFailsAndTheNextStillRuns(t *testing.T) {
	slow := make(chan struct{})
	m := newMonitor(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-slow:
		case <-r.Context().Done():
		}
	})
	t.Cleanup(func() { close(slow) })
	log := &tests.Log{}
	r := beat(t, m.URL, time.Hour, 80*time.Millisecond, loopbackAllow(t), log)
	start := time.Now()
	r.tick(context.Background())
	if time.Since(start) > 2*time.Second {
		t.Fatalf("a ping held the runner for %s", time.Since(start))
	}
	r.tick(context.Background())
	if m.hits.Load() != 2 {
		t.Fatalf("%d pings, want both ticks to try", m.hits.Load())
	}
	if lines := log.Lines(); len(lines) != 1 || !strings.Contains(lines[0], "timeout") {
		t.Fatalf("%v", lines)
	}
}

// Headers can arrive and the body stall; the timeout covers the whole ping.
func TestAMonitorThatStallsAfterItsHeadersIsCutAtTheTimeout(t *testing.T) {
	release := make(chan struct{})
	m := newMonitor(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	t.Cleanup(func() { close(release) })
	r := beat(t, m.URL, time.Hour, 100*time.Millisecond, loopbackAllow(t), &tests.Log{})
	done := make(chan struct{})
	go func() { r.tick(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("a stalled body held the runner past its timeout")
	}
}

func TestAnOversizedAnswerIsCutAndDoesNotStallTheNextTick(t *testing.T) {
	m := newMonitor(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 1<<20)))
	})
	log := &tests.Log{}
	r := beat(t, m.URL, time.Hour, 2*time.Second, loopbackAllow(t), log)
	start := time.Now()
	r.tick(context.Background())
	r.tick(context.Background())
	if time.Since(start) > 3*time.Second || m.hits.Load() != 2 {
		t.Fatalf("%s, %d pings", time.Since(start), m.hits.Load())
	}
	if len(log.Lines()) != 0 {
		t.Fatalf("a 2xx with a long body was reported: %v", log.Lines())
	}
}

func TestAFailingLocalCheckSendsNoPing(t *testing.T) {
	m := newMonitor(t, nil)
	log := &tests.Log{}
	r := beat(t, m.URL, time.Hour, time.Second, loopbackAllow(t), log)
	for _, why := range []string{"local store", "own health check"} {
		r.live = func(context.Context) string { return why }
		r.tick(context.Background())
	}
	if m.hits.Load() != 0 {
		t.Fatal("a degraded instance told the monitor it was well")
	}
	if len(log.Lines()) != 1 || !strings.Contains(log.Lines()[0], "local store") {
		t.Fatalf("%v", log.Lines())
	}
}

func TestTheGuardRefusesWhatTheOperatorDidNotList(t *testing.T) {
	m := newMonitor(t, nil)
	metadata, err := network.ParseAllow("169.254.169.254,10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		url   string
		allow *network.Allow
	}{
		"loopback, no list": {m.URL + "/x", nil},
		"private, no list":  {"http://10.0.0.1/x", nil},
		"metadata, listed":  {"http://169.254.169.254/latest/meta-data", metadata},
		"metadata, no list": {"http://169.254.169.254/x", nil},
	} {
		log := &tests.Log{}
		r := beat(t, c.url, time.Hour, time.Second, c.allow, log)
		r.tick(context.Background())
		lines := log.Lines()
		if len(lines) != 1 || !strings.Contains(lines[0], "address refused by the guard") {
			t.Errorf("%s: %v", name, lines)
		}
	}
	if m.hits.Load() != 0 {
		t.Fatal("the guard let a loopback ping through without a list entry")
	}
	r := beat(t, m.URL, time.Hour, time.Second, loopbackAllow(t), &tests.Log{})
	r.tick(context.Background())
	if m.hits.Load() != 1 {
		t.Fatal("a listed loopback monitor was refused")
	}
}

// A redirect would carry the monitor's token to wherever it points.
func TestARedirectIsNotFollowed(t *testing.T) {
	target := newMonitor(t, nil)
	hop := newMonitor(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/elsewhere", http.StatusFound)
	})
	log := &tests.Log{}
	r := beat(t, hop.URL+secretPath, time.Hour, time.Second, loopbackAllow(t), log)
	r.tick(context.Background())
	if target.hits.Load() != 0 {
		t.Fatal("the ping followed a redirect")
	}
	if lines := log.Lines(); len(lines) != 1 || !strings.Contains(lines[0], "status 3xx") {
		t.Fatalf("%v", lines)
	}
}

func TestAFailingPingNeverPutsTheMonitorsTokenInALog(t *testing.T) {
	down := newMonitor(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	gone := newMonitor(t, nil)
	goneURL := gone.URL
	gone.Close()
	for name, base := range map[string]string{"status 500": down.URL, "unreachable": goneURL} {
		log := &tests.Log{}
		r := beat(t, base+secretPath, time.Hour, time.Second, loopbackAllow(t), log)
		r.tick(context.Background())
		lines := log.Lines()
		if len(lines) != 1 {
			t.Fatalf("%s: %v", name, lines)
		}
		for _, banned := range []string{"SECRET", "api/push", "127.0.0.1", "?"} {
			if strings.Contains(lines[0], banned) {
				t.Errorf("%s: the line %q carries %q", name, lines[0], banned)
			}
		}
	}
	// The transport's own error does name the URL, which is why the runner logs a class.
	req, _ := http.NewRequest(http.MethodGet, goneURL+secretPath, nil)
	_, err := heartbeatClient(loopbackAllow(t), time.Second).Do(req)
	if err == nil || !strings.Contains(err.Error(), "SECRETTOKEN") {
		t.Fatalf("the check above proves nothing: %v", err)
	}
}

// The console ring and the process logger take the same lines, so the token
// must be missing from the ring the dashboard shows, not only from the fake.
func TestAFailingPingLeavesTheTokenOutOfTheConsoleRing(t *testing.T) {
	down := newMonitor(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	book := logbook.New(16)
	out, err := redactor.NewOutput(redactor.Options{
		Level: redactor.LevelDebug,
		Tee:   func(level string, at time.Time, message string) { book.Add(level, at, message) },
	})
	if err != nil {
		t.Fatal(err)
	}
	r := beat(t, down.URL+secretPath, time.Hour, time.Second, loopbackAllow(t), &tests.Log{})
	r.log = out.Logger()
	r.tick(context.Background())
	lines, _ := book.Snapshot()
	if len(lines) != 1 {
		t.Fatalf("the ring holds %+v, want the one warning", lines)
	}
	for _, banned := range []string{"SECRET", "api/push", "127.0.0.1"} {
		if strings.Contains(lines[0].Message, banned) {
			t.Errorf("the ring line %q carries %q", lines[0].Message, banned)
		}
	}
}

func TestOnlyAChangeOfStateIsLogged(t *testing.T) {
	var status atomic.Int64
	status.Store(http.StatusInternalServerError)
	m := newMonitor(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(int(status.Load())) })
	log := &tests.Log{}
	r := beat(t, m.URL, time.Hour, time.Second, loopbackAllow(t), log)
	clock := time.Now()
	r.now = func() time.Time { return clock }
	for range 3 {
		r.tick(context.Background())
	}
	if lines := log.Lines(); len(lines) != 1 || !strings.Contains(lines[0], "status 5xx") {
		t.Fatalf("three failures in a row: %v", lines)
	}
	clock = clock.Add(heartbeatRemind + time.Second)
	r.tick(context.Background())
	if len(log.Lines()) != 2 {
		t.Fatalf("a long outage was never mentioned again: %v", log.Lines())
	}
	status.Store(http.StatusOK)
	r.tick(context.Background())
	r.tick(context.Background())
	lines := log.Lines()
	if len(lines) != 3 || !strings.Contains(lines[2], "accepted again") {
		t.Fatalf("%v", lines)
	}
}

func TestACancelledTickIsNotReportedAsAnOutage(t *testing.T) {
	m := newMonitor(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	log := &tests.Log{}
	r := beat(t, m.URL, time.Hour, 5*time.Second, loopbackAllow(t), log)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(30*time.Millisecond, cancel)
	r.tick(ctx)
	if len(log.Lines()) != 0 {
		t.Fatalf("shutting down logged %v", log.Lines())
	}
}

func heartbeatApp(t *testing.T, hb *settings.Heartbeat) (*App, *HTTP) {
	t.Helper()
	cfg := *config.Current()
	cfg.Heartbeat = hb
	app := newApp(&cfg)
	h, err := NewHTTP(app)
	if err != nil {
		t.Fatal(err)
	}
	return app, h
}

func TestNoHeartbeatURLRegistersNoRunnerAndAURLRegistersOne(t *testing.T) {
	app, h := heartbeatApp(t, nil)
	for _, r := range h.Runners(app) {
		if _, ok := r.(*heartbeatRunner); ok {
			t.Fatal("a heartbeat runner was built with no URL")
		}
	}
	app, h = heartbeatApp(t, &settings.Heartbeat{URL: "https://hc-ping.com/abc", Interval: time.Minute, Timeout: 10 * time.Second})
	var found *heartbeatRunner
	for _, r := range h.Runners(app) {
		if hb, ok := r.(*heartbeatRunner); ok {
			found = hb
		}
	}
	if found == nil {
		t.Fatal("the heartbeat runner is missing")
	}
	if got := found.live(context.Background()); got != "local store" {
		t.Fatalf("with no store open the instance said %q", got)
	}
}

func TestTheHeartbeatsOwnHostNeedsNoEntryInThePrivateList(t *testing.T) {
	m := newMonitor(t, nil)
	app, h := heartbeatApp(t, &settings.Heartbeat{URL: m.URL + "/push", Interval: time.Minute, Timeout: time.Second})
	h.Upstream.Allow = nil
	r := newHeartbeatRunner(app, h)
	r.live = func(context.Context) string { return "" }
	if got := r.ping(context.Background()); got != "" {
		t.Fatalf("a heartbeat to this machine was refused by the guard: %q", got)
	}
	if m.hits.Load() != 1 {
		t.Fatalf("%d pings arrived", m.hits.Load())
	}
}

func TestTheHeartbeatsHostIsPermittedForThePingAndForNothingElse(t *testing.T) {
	cfg := &settings.Config{Heartbeat: &settings.Heartbeat{URL: "http://127.0.0.1:9999/push?token=s3cret"}}
	if got := sidecarHosts(cfg); got != "heartbeat=127.0.0.1" {
		t.Fatalf("sidecarHosts = %q: the line names the host and never the path", got)
	}
	h := &HTTP{Upstream: &settings.Upstream{}, Heartbeat: cfg.Heartbeat}
	ip := netip.MustParseAddr("127.0.0.1")
	if allow := heartbeatAllow(h); !allow.PermitsAddr(ip) {
		t.Fatal("the heartbeat's own host is not permitted for its client")
	}
	if h.Upstream.Allow.PermitsAddr(ip) {
		t.Fatal("the heartbeat's host leaked into the provider list")
	}
}
