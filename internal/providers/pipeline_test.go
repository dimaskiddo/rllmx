package providers

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/gateway/pipeline"
	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/platform/cache"
	"github.com/dimaskiddo/rllmx/internal/platform/network"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/store"
)

func TestPipelineSourceBuildsOnceAndRetriesAfterAFailure(t *testing.T) {
	calls := 0
	built := &pipeline.Pipeline{}
	s := &PipelineSource{lazy[pipeline.Pipeline]{build: func(context.Context) (*pipeline.Pipeline, error) {
		calls++
		if calls == 1 {
			return nil, ErrStoreNotOpen
		}
		return built, nil
	}}}
	if p, err := s.Get(); p != nil || !errors.Is(err, ErrStoreNotOpen) {
		t.Fatalf("%v %v", p, err)
	}
	for i := 0; i < 3; i++ {
		if p, err := s.Get(); err != nil || p != built {
			t.Fatalf("%v %v", p, err)
		}
	}
	if calls != 2 {
		t.Fatalf("built %d times, want 2 (one failure, one success)", calls)
	}
}

func TestManyFirstRequestsBuildOnceAndLaterOnesTakeNoLock(t *testing.T) {
	var builds atomic.Int32
	gate := make(chan struct{})
	l := &lazy[int]{build: func(context.Context) (*int, error) {
		builds.Add(1)
		<-gate
		n := 5
		return &n, nil
	}}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if v, err := l.get(); err != nil || *v != 5 {
				t.Errorf("%v %v", v, err)
			}
		})
	}
	time.Sleep(30 * time.Millisecond)
	close(gate)
	wg.Wait()
	if n := builds.Load(); n != 1 {
		t.Fatalf("built %d times", n)
	}

	l.mu.Lock() // a held build lock must not stop a built value from being read
	defer l.mu.Unlock()
	done := make(chan struct{})
	go func() { l.get(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("a built value waited for the build lock")
	}
}

func TestABuildGetsAContextThatEnds(t *testing.T) {
	l := &lazy[int]{build: func(ctx context.Context) (*int, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("the build context has no deadline")
		}
		return nil, ErrStoreNotOpen
	}}
	if _, err := l.get(); !errors.Is(err, ErrStoreNotOpen) {
		t.Fatalf("err %v", err)
	}
}

func TestCallersOfAFailingBuildShareOneAttempt(t *testing.T) {
	var builds atomic.Int32
	gate := make(chan struct{})
	l := &lazy[int]{build: func(context.Context) (*int, error) {
		builds.Add(1)
		<-gate
		return nil, ErrStoreNotOpen
	}}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if _, err := l.get(); !errors.Is(err, ErrStoreNotOpen) {
				t.Errorf("err %v", err)
			}
		})
	}
	time.Sleep(30 * time.Millisecond)
	close(gate)
	wg.Wait()
	if n := builds.Load(); n != 1 {
		t.Fatalf("%d builds ran one after another, want one shared attempt", n)
	}
}

func TestAResetDuringABuildDropsWhatThatBuildRead(t *testing.T) {
	var builds atomic.Int32
	started, gate := make(chan struct{}), make(chan struct{})
	l := &lazy[int]{build: func(context.Context) (*int, error) {
		n := int(builds.Add(1))
		if n == 1 {
			close(started)
			<-gate
		}
		return &n, nil
	}}
	first := make(chan int)
	go func() { v, _ := l.get(); first <- *v }()
	<-started
	l.reset()
	// A caller after the reset must not join the build that began before it.
	got, err := l.get()
	if err != nil || *got != 2 {
		t.Fatalf("after the reset: %v %v", got, err)
	}
	close(gate)
	<-first
	if v, _ := l.get(); *v != 2 {
		t.Fatalf("the stale build replaced the fresh value: %d", *v)
	}
}

func TestAFallbackValueIsUsedAndNotKept(t *testing.T) {
	var builds atomic.Int32
	l := &lazy[int]{build: func(context.Context) (*int, error) {
		n := int(builds.Add(1))
		return &n, errors.New("partial")
	}}
	for i := 1; i <= 2; i++ {
		v, err := l.get()
		if err == nil || v == nil || *v != i {
			t.Fatalf("call %d: %v %v", i, v, err)
		}
	}
}

// loopbackList permits the test servers, which listen on a loopback address.
func loopbackList(t *testing.T) *network.Allow {
	t.Helper()
	a, err := network.ParseAllow("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// sendThrough drives one request through the default executor the way the
// pipeline does, with a sleep that never waits.
func sendThrough(ctx context.Context, c *http.Client, target string, timeout time.Duration) (executor.Response, error) {
	d := &executor.Default{Client: c, Sleep: func(time.Duration) <-chan time.Time {
		ch := make(chan time.Time, 1)
		ch <- time.Time{}
		return ch
	}}
	return d.Execute(ctx, executor.Request{URL: target, Timeout: timeout, Body: []byte(`{}`)})
}

// Every client the pipeline and its control-plane calls build refuses a private
// address with no list entry, and serves it once the address is listed.
func TestEveryUpstreamPathLeavesThroughTheGuard(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()

	blocked, blockedLane := upstreamClients(&settings.Upstream{})
	listed, listedLane := upstreamClients(&settings.Upstream{Allow: loopbackList(t)})
	h3, _ := upstreamClients(&settings.Upstream{Allow: loopbackList(t), HTTP3: true})

	cases := []struct {
		name    string
		client  *http.Client
		timeout time.Duration
		want    int
		blocked bool
	}{
		{"shared", blocked, 0, 0, true},
		{"free lane", blockedLane, 0, 0, true},
		{"bounded", blocked, 2 * time.Second, 0, true},
		{"shared listed", listed, 0, http.StatusOK, false},
		{"free lane listed", listedLane, 0, http.StatusOK, false},
		{"bounded listed", listed, 2 * time.Second, http.StatusOK, false},
		{"http3 listed", h3, 2 * time.Second, http.StatusOK, false},
		{"no redirect copy", network.NoRedirect(listed), 0, http.StatusOK, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			before := hits.Load()
			resp, err := sendThrough(t.Context(), c.client, srv.URL+"/chat/completions", c.timeout)
			if c.blocked {
				if !errors.Is(err, executor.ErrUnreachable) {
					t.Fatalf("err %v, want unreachable", err)
				}
				if got := hits.Load() - before; got != 0 {
					t.Fatalf("the server was reached %d times", got)
				}
				return
			}
			if err != nil || resp.Status != c.want {
				t.Fatalf("%d %v", resp.Status, err)
			}
			executor.Drain(resp.Body)
		})
	}
}

// The Headroom sidecar answers with an empty upstream list, because its own
// host is permitted for that client. Every other outbound call still refuses
// the same address, and a host the configuration never named is refused too.
func TestTheHeadroomHostIsReachableWithoutAnAllowEntry(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	timeout := 2 * time.Second
	h := &HTTP{
		Upstream: &settings.Upstream{ConnectTimeout: timeout},
		Saver:    &settings.Saver{HeadroomURL: srv.URL},
	}

	resp, err := HeadroomClient(h)(urlHost(srv.URL)).Get(srv.URL + "/health")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("%v %v", resp, err)
	}
	_ = resp.Body.Close()

	shared, _ := upstreamClients(h.Upstream)
	if _, err := shared.Get(srv.URL); !errors.Is(err, network.ErrBlocked) {
		t.Fatalf("the shared client reached the sidecar with no entry: %v", err)
	}

	other := HeadroomClient(h)("192.0.2.1")
	if _, err := other.Get("http://192.0.2.1/v1/compress"); !errors.Is(err, network.ErrBlocked) {
		t.Fatalf("a host the configuration never named was permitted: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("the sidecar was reached %d times", hits.Load())
	}
}

// A metadata address is refused even when the operator lists it.
func TestAMetadataTargetIsRefusedEvenWhenListed(t *testing.T) {
	allow, err := network.ParseAllow("169.254.169.254,100.100.100.200,168.63.129.16")
	if err != nil {
		t.Fatal(err)
	}
	client, _ := upstreamClients(&settings.Upstream{Allow: allow, ConnectTimeout: 200 * time.Millisecond})
	for _, target := range []string{"http://169.254.169.254/latest/meta-data", "http://100.100.100.200/latest/meta-data", "http://168.63.129.16/machine"} {
		resp, err := client.Get(target)
		if resp != nil {
			resp.Body.Close()
		}
		// The guard refuses before a socket is opened, so the error names the
		// address check rather than a dial that failed on its own.
		if !errors.Is(err, network.ErrBlocked) {
			t.Errorf("%s: err %v, want the guard's refusal", target, err)
		}
	}
}

// The certificate is always verified, even to a listed address.
func TestAnUpstreamCertificateIsAlwaysVerified(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	client, _ := upstreamClients(&settings.Upstream{Allow: loopbackList(t)})
	if _, err := sendThrough(t.Context(), client, srv.URL+"/chat/completions", 0); !errors.Is(err, executor.ErrUnreachable) {
		t.Fatalf("err %v, want unreachable", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("the server was reached %d times", hits.Load())
	}
}

// An answer that redirects is returned to the caller rather than followed, so
// a body and its credential never reach the address a redirect names.
func TestAnUpstreamRedirectIsNotFollowed(t *testing.T) {
	var reached atomic.Int32
	next := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached.Add(1) }))
	defer next.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, next.URL+"/moved", http.StatusFound)
	}))
	defer first.Close()

	client, _ := upstreamClients(&settings.Upstream{Allow: loopbackList(t)})
	resp, err := sendThrough(t.Context(), client, first.URL+"/chat/completions", 0)
	if err != nil || resp.Status != http.StatusFound {
		t.Fatalf("%d %v", resp.Status, err)
	}
	executor.Drain(resp.Body)
	if reached.Load() != 0 {
		t.Fatalf("the redirect was followed %d times", reached.Load())
	}
}

// A control-plane call carries a credential in a header or a body, so it
// answers a redirect instead of replaying itself at the address it names.
func TestControlCallsFollowNoRedirect(t *testing.T) {
	var reached atomic.Int32
	next := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached.Add(1) }))
	defer next.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, next.URL+"/moved", http.StatusTemporaryRedirect)
	}))
	defer first.Close()

	client := controlClient(&settings.Upstream{Allow: loopbackList(t)}, 1<<20)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, first.URL, strings.NewReader("client_secret=s"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("x-api-key", "k")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTemporaryRedirect || reached.Load() != 0 {
		t.Fatalf("status %d, the redirect was followed %d times", resp.StatusCode, reached.Load())
	}
}

// A dashboard session can write the sidecar address, so that address alone is
// not trusted: only the configured one and the built-in default are permitted.
func TestADashboardSidecarAddressIsNotTrusted(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	host := u.Hostname()

	dashboard := HeadroomClient(&HTTP{Upstream: &settings.Upstream{}})
	if resp, err := sendThrough(t.Context(), dashboard(host), srv.URL, 2*time.Second); err == nil {
		resp.Body.Close()
		t.Fatalf("a sidecar address the settings row wrote reached the loopback; %d hits", hits.Load())
	}

	configured := HeadroomClient(&HTTP{Upstream: &settings.Upstream{}, Saver: &settings.Saver{HeadroomURL: srv.URL}})
	response, err := sendThrough(t.Context(), configured(host), srv.URL, 2*time.Second)
	if err != nil {
		t.Fatalf("the configured sidecar host was refused: %v", err)
	}
	response.Body.Close()
}

func responseApp(t *testing.T, redisHost string, bound bool) *App {
	t.Helper()
	cfg := tests.Config{Values: map[string]any{
		"database.redis.default.host": redisHost,
		"cache.response.max_entries":  7,
		"cache.response.max_mb":       3,
	}}.Settings()
	app := &App{Config: cfg, Log: &tests.Log{}, ctx: context.Background()}
	if bound {
		app.cache = cache.New(tests.NewCache(), cache.WithoutShared())
	}
	return app
}

func TestTheResponseCacheIsBoundedInProcessAndNotWhenRedisIsConfigured(t *testing.T) {
	st := store.Migrated(t)
	rc := responseCache(responseApp(t, "", true), st.Store)
	if rc == nil || rc.Budget == nil || rc.Budget.MaxEntries != 7 || rc.Budget.MaxBytes != 3<<20 || rc.Flags == nil {
		t.Fatalf("%+v", rc)
	}
	shared := responseCache(responseApp(t, "127.0.0.1", true), st.Store)
	if shared == nil || shared.Budget != nil {
		t.Fatalf("a shared store must carry no process budget: %+v", shared)
	}
}

func TestNoBoundCacheLeavesTheResponseCacheOff(t *testing.T) {
	if rc := responseCache(responseApp(t, "", false), store.Migrated(t).Store); rc != nil {
		t.Fatalf("%+v", rc)
	}
}

// offeredCurves reads the groups a client names in its ClientHello. The
// handshake is stopped on the server side, so no certificate is needed.
func offeredCurves(t *testing.T, c *http.Client) []tls.CurveID {
	t.Helper()
	var got []tls.CurveID
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.TLS = &tls.Config{GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		got = hello.SupportedCurves
		return nil, errors.New("read the offer")
	}}
	srv.StartTLS()
	defer srv.Close()
	res, err := c.Get(srv.URL)
	if err == nil {
		res.Body.Close()
	}
	return got
}

// The free lane's gate reads the offer, so it keeps the hello it was tuned for
// even when the operator asks the rest of the program for the hybrid group.
func TestTheFreeLaneKeepsX25519WhileTheRestOfferTheHybrid(t *testing.T) {
	cfg := tests.Config{Values: map[string]any{"upstream.tls_curve": "pq", "upstream.http3": "false", "upstream.allow_private": "127.0.0.1/32"}}.Settings()
	client, freeLane := upstreamClients(cfg.Upstream)
	if got := offeredCurves(t, client); len(got) != 2 || got[0] != tls.X25519MLKEM768 {
		t.Fatalf("the shared client offers %v", got)
	}
	if got := offeredCurves(t, freeLane); len(got) != 1 || got[0] != tls.X25519 {
		t.Fatalf("the free lane offers %v, want x25519 alone", got)
	}
}

func TestBrowserClientsFollowTheFingerprintSwitch(t *testing.T) {
	if got := browserClients(&settings.Upstream{TLSFingerprint: settings.FingerprintOff}); len(got) != 0 {
		t.Fatalf("fingerprinting is off and %d browser clients were built", len(got))
	}
	on := browserClients(&settings.Upstream{TLSFingerprint: settings.FingerprintAuto, Allow: loopbackList(t)})
	for _, p := range []network.Profile{network.ProfileChromeAuto, network.ProfileEdgeAuto, network.ProfileClaudeCode} {
		b, ok := on[p]
		if !ok || b.Client == nil || b.Fresh == nil || b.Client == b.Fresh {
			t.Errorf("%s: want a pooled client and a distinct replay client, got %+v", p, b)
		}
	}
	if _, ok := on[network.ProfileNone]; ok {
		t.Fatal("none is the standard handshake and needs no browser client")
	}
}
