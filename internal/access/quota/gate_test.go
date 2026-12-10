package quota

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

func admitted(t *testing.T, g *Gate, key string, r Rate, ip string, est int64) *Ticket {
	t.Helper()
	tk, den := g.Admit(context.Background(), key, r, ip, est)
	if den != nil {
		t.Fatalf("refused: %+v", den)
	}
	return tk
}

func TestRequestsOverTheConcurrencyLimitRunInArrivalOrder(t *testing.T) {
	g := NewGate(GateConfig{}, nil)
	r := Rate{Concurrency: 1, QueueMS: 5000}
	first := admitted(t, g, "k", r, "", 0)
	var mu sync.Mutex
	var order []int
	var wg sync.WaitGroup
	for i := range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tk, den := g.Admit(context.Background(), "k", r, "", 0)
			if den != nil {
				t.Errorf("waiter %d refused: %+v", i, den)
				return
			}
			mu.Lock()
			order = append(order, i)
			mu.Unlock()
			tk.Done(-1)
		}()
		// Each waiter is in line before the next arrives.
		for g.Queued() != int64(i+1) {
			time.Sleep(time.Millisecond)
		}
	}
	first.Done(-1)
	wg.Wait()
	for i, got := range order {
		if got != i {
			t.Fatalf("served out of order: %v", order)
		}
	}
	if g.Queued() != 0 {
		t.Fatal("the line did not drain")
	}
}

func TestAWaiterPastItsTimeoutOrTheLineCapIsRefused(t *testing.T) {
	g := NewGate(GateConfig{}, nil)
	held := admitted(t, g, "k", Rate{Concurrency: 1, QueueMS: 50}, "", 0)
	start := time.Now()
	_, den := g.Admit(context.Background(), "k", Rate{Concurrency: 1, QueueMS: 50}, "", 0)
	if den == nil || den.Reason != ReasonQueueTimeout || time.Since(start) < 40*time.Millisecond {
		t.Fatalf("%+v after %v", den, time.Since(start))
	}
	if g.Queued() != 0 {
		t.Fatal("a timed-out waiter stayed in line")
	}
	_, den = g.Admit(context.Background(), "k", Rate{Concurrency: 1}, "", 0)
	if den == nil || den.Reason != ReasonConcurrency || den.RetryAfter < time.Second {
		t.Fatalf("a request with no queue was held: %+v", den)
	}

	long := Rate{Concurrency: 1, QueueMS: 60000}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for range maxWaiters {
		wg.Add(1)
		go func() { defer wg.Done(); g.Admit(ctx, "k", long, "", 0) }()
	}
	for g.Queued() != maxWaiters {
		time.Sleep(time.Millisecond)
	}
	_, den = g.Admit(context.Background(), "k", long, "", 0)
	if den == nil || den.Reason != ReasonQueueFull {
		t.Fatalf("the line has no cap: %+v", den)
	}
	cancel()
	wg.Wait()
	held.Done(-1)
}

func TestACancelledWaiterLeavesWithoutStallingTheOnesBehindIt(t *testing.T) {
	g := NewGate(GateConfig{}, nil)
	r := Rate{Concurrency: 1, QueueMS: 5000}
	held := admitted(t, g, "k", r, "", 0)
	ctxMid, cancelMid := context.WithCancel(context.Background())
	results := make(chan string, 3)
	enqueue := func(ctx context.Context, name string, n int64) {
		go func() {
			tk, den := g.Admit(ctx, "k", r, "", 0)
			if den != nil {
				results <- name + ":" + den.Reason
				return
			}
			results <- name + ":ok"
			tk.Done(-1)
		}()
		for g.Queued() != n {
			time.Sleep(time.Millisecond)
		}
	}
	enqueue(context.Background(), "first", 1)
	enqueue(ctxMid, "middle", 2)
	enqueue(context.Background(), "last", 3)
	cancelMid()
	if got := <-results; got != "middle:"+ReasonGone {
		t.Fatalf("%s", got)
	}
	held.Done(-1)
	got := []string{<-results, <-results}
	if got[0] != "first:ok" || got[1] != "last:ok" {
		t.Fatalf("%v", got)
	}
	// Nothing leaked: the key's slot is free again.
	admitted(t, g, "k", Rate{Concurrency: 1}, "", 0).Done(-1)
}

func TestARateLimitedLineIsWokenWhenATokenIsDue(t *testing.T) {
	g := NewGate(GateConfig{}, nil)
	r := Rate{RPM: 600, QueueMS: 5000}
	for range 600 {
		admitted(t, g, "k", r, "", 0).Done(-1)
	}
	start := time.Now()
	tk, den := g.Admit(context.Background(), "k", r, "", 0)
	if den != nil {
		t.Fatalf("%+v", den)
	}
	if tk.Waited <= 0 || time.Since(start) > 2*time.Second {
		t.Fatalf("waited %v", time.Since(start))
	}
	tk.Done(-1)
}

func TestTokensAreReservedThenSettledAgainstWhatWasUsed(t *testing.T) {
	g := NewGate(GateConfig{}, nil)
	r := Rate{TPM: 1000}
	tk := admitted(t, g, "k", r, "", 600)
	if _, den := g.Admit(context.Background(), "k", r, "", 600); den == nil || den.Reason != ReasonTPM {
		t.Fatalf("the reservation did not count: %+v", den)
	}
	if _, tokens := tk.Remaining(); tokens < 350 || tokens > 450 {
		t.Fatalf("%d tokens left, want about 400", tokens)
	}
	tk.Done(100)
	admitted(t, g, "k", r, "", 800).Done(0)

	tk = admitted(t, g, "k", r, "", 100)
	tk.Done(900)
	if _, den := g.Admit(context.Background(), "k", r, "", 300); den == nil || den.Reason != ReasonTPM {
		t.Fatalf("an answer that cost more than its estimate was not charged: %+v", den)
	}
	tk.Done(0)
}

func TestAnAbortedOrFailedRequestRefundsItsReservation(t *testing.T) {
	g := NewGate(GateConfig{}, nil)
	r := Rate{TPM: 1000}
	admitted(t, g, "k", r, "", 1000).Done(0)
	admitted(t, g, "k", r, "", 1000).Done(0)
	g.mu.Lock()
	e := g.byName["key:k"]
	g.mu.Unlock()
	if e.inflight != 0 {
		t.Fatalf("%d slots held", e.inflight)
	}
}

func TestADoneThatRunsTwiceSettlesOnce(t *testing.T) {
	g := NewGate(GateConfig{}, nil)
	r := Rate{Concurrency: 2, TPM: 1000}
	tk := admitted(t, g, "k", r, "", 500)
	tk.Done(0)
	tk.Done(0)
	g.mu.Lock()
	e := g.byName["key:k"]
	inflight := e.inflight
	g.mu.Unlock()
	if inflight != 0 || e.tpm.Level() > 1001 {
		t.Fatalf("inflight %d, tokens %v", inflight, e.tpm.Level())
	}
}

func TestOneAddressRotatingKeysHitsTheAddressCeiling(t *testing.T) {
	g := NewGate(GateConfig{IPConcurrency: 2}, nil)
	a := admitted(t, g, "k1", Rate{}, "203.0.113.9", 0)
	b := admitted(t, g, "k2", Rate{}, "203.0.113.9", 0)
	if _, den := g.Admit(context.Background(), "k3", Rate{}, "203.0.113.9", 0); den == nil || den.Reason != ReasonIPConcurrency {
		t.Fatalf("a third key got around the ceiling: %+v", den)
	}
	if _, den := g.Admit(context.Background(), "k1", Rate{}, "203.0.113.10", 0); den != nil {
		t.Fatalf("another address was refused: %+v", den)
	}
	a.Done(-1)
	b.Done(-1)
	admitted(t, g, "k3", Rate{}, "203.0.113.9", 0).Done(-1)
}

func TestTheAddressRequestRateIsEnforced(t *testing.T) {
	g := NewGate(GateConfig{IPRPM: 3}, nil)
	for range 3 {
		admitted(t, g, "k", Rate{}, "198.51.100.1", 0).Done(-1)
	}
	if _, den := g.Admit(context.Background(), "k", Rate{}, "198.51.100.1", 0); den == nil || den.Reason != ReasonIPRPM || den.RetryAfter <= 0 {
		t.Fatalf("%+v", den)
	}
}

func TestAddressChurnKeepsTheTableBounded(t *testing.T) {
	g := NewGate(GateConfig{IPRPM: 100}, nil)
	for i := range 3 * maxIPs {
		tk, den := g.Admit(context.Background(), "k", Rate{}, fmt.Sprintf("10.%d.%d.%d", i>>16&255, i>>8&255, i&255), 0)
		if den != nil {
			t.Fatalf("an idle table refused an address: %+v", den)
		}
		tk.Done(-1)
	}
	if ips, _ := g.tracked(); ips > maxIPs {
		t.Fatalf("%d addresses tracked, cap %d", ips, maxIPs)
	}
}

func TestAFullTableOfBusyAddressesRefusesInsteadOfEvicting(t *testing.T) {
	g := NewGate(GateConfig{IPConcurrency: 5}, nil)
	held := make([]*Ticket, 0, maxIPs)
	for i := range maxIPs {
		held = append(held, admitted(t, g, "k", Rate{}, fmt.Sprintf("10.%d.%d.%d", i>>16&255, i>>8&255, i&255), 0))
	}
	if _, den := g.Admit(context.Background(), "k", Rate{}, "192.0.2.1", 0); den == nil {
		t.Fatal("a full table of busy addresses let a new one in")
	}
	if ips, _ := g.tracked(); ips != maxIPs {
		t.Fatalf("%d", ips)
	}
	for _, tk := range held {
		tk.Done(-1)
	}
}

func TestIdleEntriesAgeOut(t *testing.T) {
	now := time.Unix(1000, 0)
	g := NewGate(GateConfig{IPRPM: 10}, func() time.Time { return now })
	for i := range 20 {
		admitted(t, g, fmt.Sprintf("k%d", i), Rate{Concurrency: 5}, fmt.Sprintf("10.0.0.%d", i), 0).Done(-1)
	}
	now = now.Add(gateIdleTTL + time.Second)
	for i := range 10 {
		admitted(t, g, "fresh", Rate{Concurrency: 5}, fmt.Sprintf("10.9.0.%d", i), 0).Done(-1)
	}
	if _, all := g.tracked(); all > 14 {
		t.Fatalf("%d entries kept after the idle time", all)
	}
}

func TestAKeyWithNoLimitIsOnlyHeldToTheAddress(t *testing.T) {
	g := NewGate(GateConfig{}, nil)
	for range 100 {
		admitted(t, g, "k", Rate{}, "203.0.113.1", 0)
	}
	if ips, all := g.tracked(); ips != 0 || all != 0 {
		t.Fatalf("a disabled gate kept state: %d %d", ips, all)
	}
}

func TestOneLongStreamDoesNotStopTheIdleEntriesBehindItAgeingOut(t *testing.T) {
	now := time.Unix(1000, 0)
	g := NewGate(GateConfig{}, func() time.Time { return now })
	held := admitted(t, g, "stream", Rate{Concurrency: 5}, "", 0)
	for i := range 20 {
		admitted(t, g, fmt.Sprintf("k%d", i), Rate{Concurrency: 5}, "", 0).Done(-1)
	}
	now = now.Add(gateIdleTTL + time.Second)
	for range 10 {
		admitted(t, g, "fresh", Rate{Concurrency: 5}, "", 0).Done(-1)
	}
	if _, all := g.tracked(); all > 3 {
		t.Fatalf("%d entries kept behind one busy stream", all)
	}
	held.Done(-1)
}
