package pipeline

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/gateway/account"
	"github.com/dimaskiddo/rllmx/internal/gateway/health"
	"github.com/dimaskiddo/rllmx/internal/llm/stream"
	"github.com/dimaskiddo/rllmx/internal/platform/ratelimit"
	"github.com/dimaskiddo/rllmx/tests"
)

const leastBusy = `{"fallbackStrategy":"least-busy"}`

// gatedPacer holds every attempt at the pacer until the gate opens, so a test
// can look at the accounts while the requests are all still running.
type gatedPacer struct {
	gate    chan struct{}
	arrived chan struct{}
}

func newGatedPacer() *gatedPacer {
	return &gatedPacer{gate: make(chan struct{}), arrived: make(chan struct{}, 16)}
}

func (g *gatedPacer) Wait(ctx context.Context, _ string) error {
	g.arrived <- struct{}{}
	select {
	case <-g.gate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// leastRig serves the node provider with a least-busy selector and one real
// in-flight table, the same one the pipeline counts into.
func leastRig(t *testing.T, accounts int, steps ...tests.Reply) (*rig, *health.Inflight, []string) {
	t.Helper()
	r := newRigWith(t, leastBusy, steps...)
	flight := health.NewInflight(nil)
	r.p.d.Inflight = flight
	r.p.d.Selector = account.NewSelector(account.SelectorOptions{
		Conns: r.st.Connections(), Settings: tests.Settings{JSON: leastBusy}, Load: flight, Log: r.log,
	})
	var ids []string
	for _, key := range []string{"k1", "k2", "k3", "k4"}[:accounts] {
		ids = append(ids, r.conn(nodeID, key).ID)
	}
	return r, flight, ids
}

func idle(t *testing.T, f *health.Inflight, ids []string) {
	t.Helper()
	for _, id := range ids {
		if n := f.InFlight(id); n != 0 {
			t.Fatalf("account %s still counts %d requests", id, n)
		}
	}
	if len(f.Active()) != 0 {
		t.Fatalf("slots stayed: %+v", f.Active())
	}
}

func TestConcurrentRequestsSpreadAcrossAccountsAndLeaveNoCount(t *testing.T) {
	r, flight, ids := leastRig(t, 3, tests.Reply{ContentType: "application/json", Body: okJSON})
	pacer := newGatedPacer()
	r.p.d.Pacer = pacer
	var wg sync.WaitGroup
	statuses := make(chan int, 3)
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, _ := r.run("/v1/chat/completions", chatBody)
			statuses <- out.Status
		}()
	}
	for range 3 {
		select {
		case <-pacer.arrived:
		case <-time.After(5 * time.Second):
			t.Fatal("a request never reached the pacer")
		}
	}
	for _, id := range ids {
		if n := flight.InFlight(id); n != 1 {
			t.Fatalf("account %s serves %d of three simultaneous requests, want one each", id, n)
		}
	}
	close(pacer.gate)
	wg.Wait()
	close(statuses)
	for s := range statuses {
		if s != http.StatusOK {
			t.Fatalf("status %d", s)
		}
	}
	idle(t, flight, ids)
}

func TestAnUpstreamErrorLeavesNoCount(t *testing.T) {
	r, flight, ids := leastRig(t, 2,
		tests.Reply{Status: 500, ContentType: "application/json", Body: `{"error":{"message":"down"}}`},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	if out, _ := r.do("/v1/chat/completions", chatBody); out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	idle(t, flight, ids)
}

func TestAClientThatLeavesWhileHeldLeavesNoCount(t *testing.T) {
	r, flight, ids := leastRig(t, 2, tests.Reply{ContentType: "application/json", Body: okJSON})
	r.p.d.Pacer = blockedPacer{}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	defer cancel()
	in := Input{Path: "/v1/chat/completions", Body: []byte(chatBody), Caller: identity.Caller{ID: "key-1", Name: "ci"}, RequestID: "rid-lb"}
	out := r.p.Handle(ctx, in, func(http.Header) (stream.Client, error) { return nil, context.Canceled })
	if out.Status != 499 {
		t.Fatalf("status %d, want 499", out.Status)
	}
	idle(t, flight, ids)
}

func TestAClientThatLeavesMidStreamLeavesNoCount(t *testing.T) {
	r, flight, ids := leastRig(t, 2, tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()[:2], ThenSilent: true})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := httptest.NewRecorder()
	done := make(chan Output, 1)
	go func() {
		in := Input{Path: "/v1/chat/completions", Body: []byte(chatStream), Caller: identity.Caller{ID: "key-1", Name: "ci"}, RequestID: "rid-mid"}
		done <- r.p.Handle(ctx, in, func(http.Header) (stream.Client, error) { return stream.NewSSE(rec, stream.Options{}) })
	}()
	held := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if len(flight.Active()) == 1 {
			held = true
			break
		}
	}
	if !held {
		t.Fatal("the stream never counted as in flight")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a cancelled stream never ended")
	}
	idle(t, flight, ids)
}

func TestAStreamThatFinishesLeavesNoCount(t *testing.T) {
	r, flight, ids := leastRig(t, 2, tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	if out, _ := r.do("/v1/chat/completions", chatStream); !out.Streamed || out.Status != http.StatusOK {
		t.Fatalf("%+v", out)
	}
	idle(t, flight, ids)
}

// A pick that claimed a slot and then found the pinned account unavailable, or
// was refused at the pacer, never starts an attempt, so it must give the slot back.
func TestARequestThatNeverSendsLeavesNoCount(t *testing.T) {
	t.Run("pinned account is not a candidate", func(t *testing.T) {
		r, flight, ids := leastRig(t, 2, tests.Reply{ContentType: "application/json", Body: okJSON})
		in := Input{Path: "/v1/chat/completions", Body: []byte(chatBody), Connection: "no-such-account",
			Caller: identity.Caller{ID: "key-1", Name: "ci"}, RequestID: "rid-pin"}
		out := r.p.Handle(context.Background(), in, func(http.Header) (stream.Client, error) { return nil, context.Canceled })
		if out.Status != http.StatusServiceUnavailable {
			t.Fatalf("%d %s", out.Status, out.Body)
		}
		if len(r.up.Calls()) != 0 {
			t.Fatal("a pinned request reached an account that was not pinned")
		}
		idle(t, flight, ids)
	})
	t.Run("pacer refuses", func(t *testing.T) {
		r, flight, ids := leastRig(t, 2, tests.Reply{ContentType: "application/json", Body: okJSON})
		r.p.d.Pacer = &pacerSpy{err: ratelimit.ErrWait}
		if out, _ := r.do("/v1/chat/completions", chatBody); out.Status != http.StatusServiceUnavailable {
			t.Fatalf("%d %s", out.Status, out.Body)
		}
		idle(t, flight, ids)
	})
}
