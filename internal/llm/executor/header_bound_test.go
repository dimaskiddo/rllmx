package executor

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/network"
)

func loopback(t *testing.T) *network.Allow {
	t.Helper()
	allow, err := network.ParseAllow("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	return allow
}

func boundedClient(t *testing.T) *http.Client {
	return network.NewClient(network.Options{Allow: loopback(t), ConnectTimeout: 5 * time.Second})
}

// A provider's header bound is applied without a clone per call, so two calls
// in a row keep one connection.
func TestAHeaderBoundReusesThePool(t *testing.T) {
	var opened atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			opened.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()

	d := &Default{Client: boundedClient(t)}
	for range 3 {
		resp, err := d.Execute(context.Background(), Request{URL: srv.URL, Timeout: 2 * time.Second, Body: []byte(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		Drain(resp.Body)
	}
	if got := opened.Load(); got != 1 {
		t.Fatalf("three bounded calls opened %d connections", got)
	}
}

// The bound still fires when no headers arrive, and the next call is served.
func TestAHeaderBoundTimesOutAndTheNextCallRecovers(t *testing.T) {
	release := make(chan struct{})
	var block atomic.Bool
	block.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if block.Load() {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
	}))
	defer srv.Close()
	defer close(release)

	sleep := func(time.Duration) <-chan time.Time {
		ch := make(chan time.Time, 1)
		ch <- time.Time{}
		return ch
	}
	d := &Default{Client: boundedClient(t), Sleep: sleep}
	started := time.Now()
	if _, err := d.Execute(context.Background(), Request{URL: srv.URL, Timeout: 100 * time.Millisecond, Body: []byte(`{}`)}); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("err %v, want unreachable", err)
	}
	if el := time.Since(started); el > 2*time.Second {
		t.Fatalf("the header bound took %v", el)
	}
	block.Store(false)
	resp, err := d.Execute(context.Background(), Request{URL: srv.URL, Timeout: 2 * time.Second, Body: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	Drain(resp.Body)
}

// The bound covers the wait for headers only: a body that keeps arriving after
// them is never cut by the provider's mark.
func TestAHeaderBoundDoesNotCutABodyThatKeepsComing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		time.Sleep(200 * time.Millisecond)
		_, _ = io.WriteString(w, "late")
	}))
	defer srv.Close()

	d := &Default{Client: boundedClient(t)}
	resp, err := d.Execute(context.Background(), Request{URL: srv.URL, Timeout: 50 * time.Millisecond, Body: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "late" {
		t.Fatalf("body %q, err %v", body, err)
	}
}

// A replay after a 502 goes through the fresh client, so a warm connection to
// another host survives it.
func TestAReplayLeavesTheSharedPoolAlone(t *testing.T) {
	shared := boundedClient(t)
	var kept atomic.Int32
	warm := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	warm.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			kept.Add(1)
		}
	}
	warm.Start()
	defer warm.Close()

	var calls atomic.Int32
	flaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	defer flaky.Close()

	first, err := shared.Get(warm.URL)
	if err != nil {
		t.Fatal(err)
	}
	Drain(first.Body)

	sleep := func(time.Duration) <-chan time.Time {
		ch := make(chan time.Time, 1)
		ch <- time.Time{}
		return ch
	}
	fresh := network.NewClient(network.Options{DisableKeepAlives: true, Allow: loopback(t)})
	d := &Default{Client: shared, Fresh: fresh, Sleep: sleep}
	resp, err := d.Execute(context.Background(), Request{URL: flaky.URL, Body: []byte(`{}`)})
	if err != nil || resp.Status != http.StatusOK {
		t.Fatalf("%d %v", resp.Status, err)
	}
	Drain(resp.Body)
	if calls.Load() != 2 {
		t.Fatalf("the flaky upstream saw %d calls", calls.Load())
	}

	second, err := shared.Get(warm.URL)
	if err != nil {
		t.Fatal(err)
	}
	Drain(second.Body)
	if got := kept.Load(); got != 1 {
		t.Fatalf("the warm host opened %d connections after a replay elsewhere", got)
	}
}
