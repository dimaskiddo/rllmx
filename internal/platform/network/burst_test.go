package network

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A burst of parallel calls keeps its connections for the next burst. Every
// request of a round is held until the client has opened its connection, so a
// connection cannot be freed early and reused by a later request.
func TestABurstKeepsItsConnectionsWarm(t *testing.T) {
	var opened, holding atomic.Int32
	gate := make(chan struct{})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		holding.Add(1)
		<-gate
		_, _ = io.WriteString(w, "ok")
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			opened.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()

	client := NewClient(Options{Allow: mustAllow(t, "127.0.0.1"), ConnectTimeout: 5 * time.Second})
	round := func() int32 {
		start := opened.Load()
		var wg sync.WaitGroup
		for range 64 {
			wg.Go(func() {
				resp, err := client.Get(srv.URL)
				if err != nil {
					t.Error(err)
					return
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			})
		}
		deadline := time.Now().Add(5 * time.Second)
		for holding.Load() < 64 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		close(gate)
		wg.Wait()
		return opened.Load() - start
	}

	first := round()
	if first < 64 {
		t.Fatalf("the first burst opened %d connections", first)
	}
	holding.Store(0)
	gate = make(chan struct{})
	// The second round reuses the pool, so no connection is opened.
	if second := round(); second != 0 {
		t.Fatalf("the second burst opened %d new connections", second)
	}
}
