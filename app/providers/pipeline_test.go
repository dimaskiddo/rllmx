package providers

import (
	"context"
	"errors"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rllmx/app/gateway/pipeline"
	"rllmx/app/llm/executor"
	"rllmx/app/platform/network"
	"rllmx/app/platform/settings"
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
func sendThrough(ctx context.Context, c *nethttp.Client, target string, timeout time.Duration) (executor.Response, error) {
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
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) { hits.Add(1) }))
	defer srv.Close()

	blocked, blockedLane := upstreamClients(&settings.Upstream{})
	listed, listedLane := upstreamClients(&settings.Upstream{Allow: loopbackList(t)})
	h3, _ := upstreamClients(&settings.Upstream{Allow: loopbackList(t), HTTP3: true})

	cases := []struct {
		name    string
		client  *nethttp.Client
		timeout time.Duration
		want    int
		blocked bool
	}{
		{"shared", blocked, 0, 0, true},
		{"free lane", blockedLane, 0, 0, true},
		{"bounded", blocked, 2 * time.Second, 0, true},
		{"shared listed", listed, 0, nethttp.StatusOK, false},
		{"free lane listed", listedLane, 0, nethttp.StatusOK, false},
		{"bounded listed", listed, 2 * time.Second, nethttp.StatusOK, false},
		{"http3 listed", h3, 2 * time.Second, nethttp.StatusOK, false},
		{"no redirect copy", network.NoRedirect(listed), 0, nethttp.StatusOK, false},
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
	srv := httptest.NewTLSServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) { hits.Add(1) }))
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
	next := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) { reached.Add(1) }))
	defer next.Close()
	first := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		nethttp.Redirect(w, r, next.URL+"/moved", nethttp.StatusFound)
	}))
	defer first.Close()

	client, _ := upstreamClients(&settings.Upstream{Allow: loopbackList(t)})
	resp, err := sendThrough(t.Context(), client, first.URL+"/chat/completions", 0)
	if err != nil || resp.Status != nethttp.StatusFound {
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
	next := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) { reached.Add(1) }))
	defer next.Close()
	first := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		nethttp.Redirect(w, r, next.URL+"/moved", nethttp.StatusTemporaryRedirect)
	}))
	defer first.Close()

	client := controlClient(&settings.Upstream{Allow: loopbackList(t)}, 1<<20)
	req, err := nethttp.NewRequestWithContext(t.Context(), nethttp.MethodPost, first.URL, strings.NewReader("client_secret=s"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("x-api-key", "k")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != nethttp.StatusTemporaryRedirect || reached.Load() != 0 {
		t.Fatalf("status %d, the redirect was followed %d times", resp.StatusCode, reached.Load())
	}
}
