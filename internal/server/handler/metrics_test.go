package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/gateway/metrics"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/store/analytics"
	"github.com/dimaskiddo/rllmx/tests"
)

// sampleRecord is one priced chat request the scrape then counts.
func sampleRecord() analytics.Record {
	return analytics.Record{
		Provider: "openai", Model: "gpt-5", ConnectionID: "c1", APIKeyID: "k1", Endpoint: "/v1/chat/completions",
		Status: 200, PromptTokens: 10, CompletionTokens: 5, CostKnown: true, Cost: 0.01, LatencyMs: 800,
	}
}

const (
	testToken = "0123456789abcdef0123456789abcdef"
	testPass  = "0123456789abcdef"
)

func metricsHandler(t *testing.T, c *Metrics) http.Handler {
	t.Helper()
	r := tests.NewEngine(t)
	// The stock set reads configuration this bare route does not have.
	r.GET("/metrics", func(g *gin.Context) { c.Index(g) })
	return r
}

func scrape(handler http.Handler, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.RemoteAddr = "203.0.113.9:5000"
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestTheScrapeRefusesAnUnsetOrWrongCredential(t *testing.T) {
	reg := metrics.New(nil)
	reg.Observe(sampleRecord())
	bearer := metricsHandler(t, &Metrics{Reg: reg, Token: testToken, Trust: server.NewTrust(nil)})
	basic := metricsHandler(t, &Metrics{Reg: reg, Username: "prom", Password: testPass, Trust: server.NewTrust(nil)})
	cases := []struct {
		name    string
		handler http.Handler
		hdr     map[string]string
		want    int
	}{
		{"no credential configured", metricsHandler(t, &Metrics{Reg: reg, Trust: server.NewTrust(nil)}), nil, http.StatusUnauthorized},
		{"no header", bearer, nil, http.StatusUnauthorized},
		{"wrong token", bearer, map[string]string{"Authorization": "Bearer nope"}, http.StatusUnauthorized},
		{"right token", bearer, map[string]string{"Authorization": "Bearer " + testToken}, http.StatusOK},
		{"basic against a token-only route", bearer, basicAuth("prom", testPass), http.StatusUnauthorized},
		{"bearer against a basic-only route", basic, map[string]string{"Authorization": "Bearer " + testToken}, http.StatusUnauthorized},
		{"right pair", basic, basicAuth("prom", testPass), http.StatusOK},
		{"wrong user", basic, basicAuth("other", testPass), http.StatusUnauthorized},
		{"wrong password", basic, basicAuth("prom", "nope-nope-nope-nope"), http.StatusUnauthorized},
	}
	for _, tc := range cases {
		rec := scrape(tc.handler, tc.hdr)
		if rec.Code != tc.want {
			t.Errorf("%s: %d %s", tc.name, rec.Code, rec.Body.String())
		}
	}
}

func basicAuth(user, pass string) map[string]string {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.SetBasicAuth(user, pass)
	return map[string]string{"Authorization": req.Header.Get("Authorization")}
}

func TestAnAcceptedScrapeIsOpenMetricsTextThatEnds(t *testing.T) {
	reg := metrics.New(nil)
	reg.Observe(sampleRecord())
	rec := scrape(metricsHandler(t, &Metrics{Reg: reg, Token: testToken, Trust: server.NewTrust(nil)}),
		map[string]string{"Authorization": "Bearer " + testToken})
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/openmetrics-text") {
		t.Errorf("content type %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("cache control %q", got)
	}
	if !strings.HasSuffix(rec.Body.String(), "# EOF\n") {
		t.Errorf("the scrape does not end with # EOF")
	}
}

func TestTheRefusalNamesTheBasicRealmAndCountsTowardTheLock(t *testing.T) {
	lim := auth.NewLimiter()
	c := &Metrics{Reg: metrics.New(nil), Username: "prom", Password: testPass, Limiter: lim, Trust: server.NewTrust(nil)}
	h := metricsHandler(t, c)
	first := scrape(h, basicAuth("prom", "wrong-password-x"))
	if first.Code != http.StatusUnauthorized || first.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("%d %q", first.Code, first.Header().Get("WWW-Authenticate"))
	}
	for i := 0; i < auth.FreeAttempts+1; i++ {
		scrape(h, basicAuth("prom", "wrong-password-x"))
	}
	if rec := scrape(h, basicAuth("prom", "wrong-password-x")); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("a guessing address was not locked: %d", rec.Code)
	}
}

func TestAScrapeNeitherClearsNorSpendsTheSignInBudget(t *testing.T) {
	lim := auth.NewLimiter()
	h := metricsHandler(t, &Metrics{Reg: metrics.New(nil), Token: testToken, Limiter: lim, Trust: server.NewTrust(nil)})
	now := time.Now()
	key := auth.Key("203.0.113.9:5000")
	for i := 0; i < auth.FreeAttempts-1; i++ {
		lim.Fail(key, now)
	}
	if rec := scrape(h, map[string]string{"Authorization": "Bearer " + testToken}); rec.Code != http.StatusOK {
		t.Fatalf("%d", rec.Code)
	}
	// One more failed sign-in locks the address only if the scrape left the
	// earlier failures standing.
	if _, locked := lim.Fail(key, now); locked == 0 {
		t.Fatal("a good scrape wiped the password sign-in's failures")
	}

	fresh := auth.NewLimiter()
	h = metricsHandler(t, &Metrics{Reg: metrics.New(nil), Token: testToken, Limiter: fresh, Trust: server.NewTrust(nil)})
	for i := 0; i < auth.FreeAttempts+1; i++ {
		scrape(h, map[string]string{"Authorization": "Bearer wrong"})
	}
	if fresh.Locked(key, now) != 0 {
		t.Fatal("bad scrapes locked the address's password sign-in")
	}
	if fresh.Locked("metrics:"+key, now) == 0 {
		t.Fatal("bad scrapes were not counted against the scrape itself")
	}
}
