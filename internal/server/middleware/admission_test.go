package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/access/quota"
	"github.com/dimaskiddo/rllmx/internal/platform/failure"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/store"
)

type admissionSpy struct {
	mu      sync.Mutex
	refused map[string]int
	waits   int
}

func (s *admissionSpy) Admission(scope, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refused == nil {
		s.refused = map[string]int{}
	}
	s.refused[scope+"/"+reason]++
}

func (s *admissionSpy) AdmissionWait(float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.waits++
}

// admissionRig is an engine whose caller is set by a stand-in for the guard,
// with the admission stage after it.
type admissionRig struct {
	r     *gin.Engine
	rates *quota.Rates
	gate  *quota.Gate
	spy   *admissionSpy
	trust server.Trust
	hold  chan struct{}
	// entered gets one value each time the handler starts.
	entered chan struct{}
}

func newAdmissionRig(t *testing.T, cfg quota.GateConfig, caller identity.Caller) *admissionRig {
	t.Helper()
	st := store.Migrated(t)
	rig := &admissionRig{
		rates: quota.NewRates(func() *repository.Store { return st.Store }, nil),
		gate:  quota.NewGate(cfg, nil), spy: &admissionSpy{}, trust: server.NewTrust(nil),
	}
	rig.r = tests.NewEngine(t)
	rig.r.Use(func(c *gin.Context) { server.WithCaller(c, caller) })
	rig.r.Use(Admission(rig.gate, rig.rates, rig.trust, rig.spy))
	rig.entered = make(chan struct{}, 8)
	rig.r.POST("/v1/chat/completions", func(c *gin.Context) {
		rig.entered <- struct{}{}
		if rig.hold != nil {
			<-rig.hold
		}
		c.String(http.StatusOK, "reached")
	})
	rig.r.POST("/v1/messages", reached)
	rig.r.POST("/v1beta/models/m:generateContent", reached)
	rig.r.POST("/v1/responses", reached)
	rig.r.POST("/v1/api/chat", reached)
	rig.r.GET("/v1/models", reached)
	return rig
}

func (a *admissionRig) setRate(t *testing.T, id string, r quota.Rate) {
	t.Helper()
	if err := a.rates.Set(t.Context(), id, r); err != nil {
		t.Fatal(err)
	}
}

func post(a *admissionRig, path, peer string, hdr map[string]string) *httptest.ResponseRecorder {
	return send(a.r, http.MethodPost, path, hdr, `{"model":"m"}`, peer)
}

func TestARefusedRequestIsAnsweredInTheClientsFormatWithRetryAfter(t *testing.T) {
	rig := newAdmissionRig(t, quota.GateConfig{}, identity.Caller{ID: "k1", Name: "ci"})
	rig.setRate(t, "k1", quota.Rate{RPM: 1})
	for _, path := range []string{"/v1/chat/completions", "/v1/messages", "/v1beta/models/m:generateContent", "/v1/responses", "/v1/api/chat"} {
		rig.setRate(t, "k1", quota.Rate{RPM: 1})
		rig.gate = quota.NewGate(quota.GateConfig{}, nil)
		rig.r = rebuild(t, rig)
		if rec := post(rig, path, "203.0.113.9:5000", nil); rec.Code != 200 {
			t.Fatalf("%s: first request %d", path, rec.Code)
		}
		rec := post(rig, path, "203.0.113.9:5000", nil)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("%s: %d", path, rec.Code)
		}
		if secs := rec.Header().Get("Retry-After"); secs == "" || secs == "0" {
			t.Fatalf("%s: Retry-After %q", path, secs)
		}
		want := failure.Body(failure.ForPath(path), http.StatusTooManyRequests, "")
		if string(want) != rec.Body.String() {
			t.Fatalf("%s: body %s, want the client's own error shape %s", path, rec.Body.String(), want)
		}
	}
}

// rebuild installs the admission stage again over a fresh gate, because an
// engine's middleware cannot be swapped.
func rebuild(t *testing.T, a *admissionRig) *gin.Engine {
	t.Helper()
	r := tests.NewEngine(t)
	r.Use(func(c *gin.Context) { server.WithCaller(c, identity.Caller{ID: "k1", Name: "ci"}) })
	r.Use(Admission(a.gate, a.rates, a.trust, a.spy))
	for _, p := range []string{"/v1/chat/completions", "/v1/messages", "/v1beta/models/m:generateContent", "/v1/responses", "/v1/api/chat"} {
		r.POST(p, reached)
	}
	return r
}

func TestAForgedForwardingHeaderCannotChangeTheAddressBucket(t *testing.T) {
	rig := newAdmissionRig(t, quota.GateConfig{IPRPM: 2}, identity.Caller{ID: "k1"})
	for i := range 2 {
		hdr := map[string]string{"X-Forwarded-For": "198.51.100." + string(rune('1'+i))}
		if rec := post(rig, "/v1/chat/completions", "203.0.113.9:5000", hdr); rec.Code != 200 {
			t.Fatalf("%d", rec.Code)
		}
	}
	rec := post(rig, "/v1/chat/completions", "203.0.113.9:5000", map[string]string{"X-Forwarded-For": "192.0.2.77", "X-Real-IP": "192.0.2.88"})
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("a forged header bought a fresh allowance: %d", rec.Code)
	}
	if rig.spy.refused["ip/rpm"] != 1 {
		t.Fatalf("%v", rig.spy.refused)
	}
	if rec := post(rig, "/v1/chat/completions", "203.0.113.10:5000", nil); rec.Code != 200 {
		t.Fatalf("another address was refused: %d", rec.Code)
	}
}

func TestATrustedProxyNamesTheRealClient(t *testing.T) {
	rig := newAdmissionRig(t, quota.GateConfig{IPRPM: 1}, identity.Caller{ID: "k1"})
	rig.trust = server.NewTrust([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")})
	rig.r = rebuildWith(t, rig)
	a := map[string]string{"X-Forwarded-For": "198.51.100.1"}
	b := map[string]string{"X-Forwarded-For": "198.51.100.2"}
	if post(rig, "/v1/chat/completions", "10.0.0.5:1", a).Code != 200 || post(rig, "/v1/chat/completions", "10.0.0.5:1", b).Code != 200 {
		t.Fatal("two clients behind one proxy shared an allowance")
	}
	if post(rig, "/v1/chat/completions", "10.0.0.5:1", a).Code != http.StatusTooManyRequests {
		t.Fatal("the real client was not held to its own ceiling")
	}
}

func rebuildWith(t *testing.T, a *admissionRig) *gin.Engine {
	t.Helper()
	r := tests.NewEngine(t)
	r.Use(func(c *gin.Context) { server.WithCaller(c, identity.Caller{ID: "k1"}) })
	r.Use(Admission(a.gate, a.rates, a.trust, a.spy))
	r.POST("/v1/chat/completions", reached)
	return r
}

func TestRemainingAllowancesAreSetOnlyForLimitsTheKeyHas(t *testing.T) {
	rig := newAdmissionRig(t, quota.GateConfig{}, identity.Caller{ID: "k1"})
	rig.setRate(t, "k1", quota.Rate{RPM: 10})
	rec := post(rig, "/v1/chat/completions", "203.0.113.9:5000", nil)
	if rec.Header().Get("X-RateLimit-Remaining-Requests") == "" || rec.Header().Get("X-RateLimit-Remaining-Tokens") != "" {
		t.Fatalf("%v", rec.Header())
	}
}

func TestGetsAndExemptCallersAreNeverHeld(t *testing.T) {
	rig := newAdmissionRig(t, quota.GateConfig{IPRPM: 1}, identity.Caller{ID: "k1"})
	rig.setRate(t, "k1", quota.Rate{RPM: 1})
	for range 5 {
		if rec := send(rig.r, http.MethodGet, "/v1/models", nil, "", "203.0.113.9:5000"); rec.Code != 200 {
			t.Fatalf("a model list was counted: %d", rec.Code)
		}
	}
	for _, caller := range []identity.Caller{identity.AnonymousLocal(), identity.Probe()} {
		rig := newAdmissionRig(t, quota.GateConfig{IPRPM: 1}, caller)
		for range 4 {
			if rec := post(rig, "/v1/chat/completions", "203.0.113.9:5000", nil); rec.Code != 200 {
				t.Fatalf("%s was held: %d", caller.Name, rec.Code)
			}
		}
	}
	rig = newAdmissionRig(t, quota.GateConfig{IPRPM: 1}, identity.Caller{ID: "k1"})
	for range 4 {
		if rec := post(rig, "/v1/chat/completions", "127.0.0.1:5000", nil); rec.Code != 200 {
			t.Fatalf("this machine was held by address: %d", rec.Code)
		}
	}
}

func TestAnUnreadableRateTableFailsClosed(t *testing.T) {
	rig := newAdmissionRig(t, quota.GateConfig{}, identity.Caller{ID: "k1"})
	rig.rates = quota.NewRates(func() *repository.Store { return nil }, nil)
	rig.r = rebuildWith(t, rig)
	if rec := post(rig, "/v1/chat/completions", "203.0.113.9:5000", nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d", rec.Code)
	}
}

func TestAQueuedRequestRunsWhenASlotFreesAndIsCounted(t *testing.T) {
	rig := newAdmissionRig(t, quota.GateConfig{}, identity.Caller{ID: "k1"})
	rig.setRate(t, "k1", quota.Rate{Concurrency: 1, QueueMS: 3000})
	rig.hold = make(chan struct{})
	first := make(chan int, 1)
	go func() { first <- post(rig, "/v1/chat/completions", "203.0.113.9:5000", nil).Code }()
	<-rig.entered
	second := make(chan int, 1)
	go func() { second <- post(rig, "/v1/chat/completions", "203.0.113.9:5000", nil).Code }()
	for rig.gate.Queued() != 1 {
		time.Sleep(time.Millisecond)
	}
	close(rig.hold)
	if a, b := <-first, <-second; a != 200 || b != 200 {
		t.Fatalf("%d %d", a, b)
	}
	if rig.spy.waits != 1 {
		t.Fatalf("%d waits recorded", rig.spy.waits)
	}
}

func TestAClientThatLeavesWhileQueuedCostsNothingAndIsNotAnswered(t *testing.T) {
	rig := newAdmissionRig(t, quota.GateConfig{}, identity.Caller{ID: "k1"})
	rig.setRate(t, "k1", quota.Rate{Concurrency: 1, QueueMS: 5000})
	rig.hold = make(chan struct{})
	defer close(rig.hold)
	go post(rig, "/v1/chat/completions", "203.0.113.9:5000", nil)
	<-rig.entered
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{}`)).WithContext(ctx)
	req.RemoteAddr = "203.0.113.9:5000"
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { rig.r.ServeHTTP(rec, req); close(done) }()
	for rig.gate.Queued() != 1 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	if rec.Body.Len() != 0 || rig.gate.Queued() != 0 {
		t.Fatalf("%d %q", rig.gate.Queued(), rec.Body.String())
	}
}

func TestAPanickingHandlerGivesItsSlotBack(t *testing.T) {
	rig := newAdmissionRig(t, quota.GateConfig{}, identity.Caller{ID: "k1"})
	rig.setRate(t, "k1", quota.Rate{Concurrency: 1})
	r := tests.NewEngine(t)
	r.Use(Recover(&tests.Log{}))
	r.Use(func(c *gin.Context) { server.WithCaller(c, identity.Caller{ID: "k1"}) })
	r.Use(Admission(rig.gate, rig.rates, rig.trust, rig.spy))
	r.POST("/boom", func(*gin.Context) { panic("a handler fault") })
	r.POST("/v1/chat/completions", reached)
	if rec := send(r, http.MethodPost, "/boom", nil, `{}`, "203.0.113.9:5000"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("the panic answered %d", rec.Code)
	}
	if rec := send(r, http.MethodPost, "/v1/chat/completions", nil, `{}`, "203.0.113.9:5000"); rec.Code != http.StatusOK {
		t.Fatalf("the slot the panic held was never released: %d", rec.Code)
	}
}
