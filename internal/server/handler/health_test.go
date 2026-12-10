package handler

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/gateway/health"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/server/middleware"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
)

func newGuardedHealth(t *testing.T) http.Handler {
	t.Helper()
	r := tests.NewEngine(t)
	g := server.NewGuard(nil, true)
	g.Handle(r, server.ClassPublic, "GET", "/api/health", NewHealth().Index)
	return r
}

func TestHealthAnswersOkTrue(t *testing.T) {
	h := newGuardedHealth(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"ok":true}` {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content type %q", ct)
	}
}

func TestHealthOnHeadSendsNoBody(t *testing.T) {
	h := newGuardedHealth(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/api/health", nil))
	if rec.Code != 200 || rec.Body.Len() != 0 {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
}

func TestHealthRevealsNothingAboutTheDeployment(t *testing.T) {
	h := newGuardedHealth(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if len(rec.Body.String()) > 20 {
		t.Fatalf("the body says more than ok: %q", rec.Body.String())
	}
}

func TestTheLatencyFeedSendsItsTableThenKeepAlives(t *testing.T) {
	m := newMgmtRig(t)
	tr := health.NewTracker(time.Now)
	tr.Record("openai", "gpt-x", true, 120*time.Millisecond)
	hc := &Health{
		DB:      func() *repository.Store { return m.st.Store },
		Tracker: tr,
		every:   10 * time.Millisecond,
		beat:    40 * time.Millisecond,
	}
	m.guard.Handle(m.router, server.ClassProtected, http.MethodGet, "/api/health/latency-stream", hc.LatencyStream)
	srv := httptest.NewServer(m.route)
	defer srv.Close()

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/health/latency-stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: m.cookie})
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("%d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	br := bufio.NewReader(resp.Body)
	first, err := br.ReadString('\n')
	if err != nil || !strings.HasPrefix(first, "data: ") || !strings.Contains(first, `"openai"`) {
		t.Fatalf("first frame %q (%v)", first, err)
	}
	if !strings.Contains(first, `"emaLatency":120`) {
		t.Fatalf("the table is missing from the frame: %s", first)
	}

	beat := false
	for i := 0; i < 40 && !beat; i++ {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("the feed ended before a keepalive: %v", err)
		}
		beat = strings.HasPrefix(line, ": keepalive")
	}
	if !beat {
		t.Fatal("no keepalive arrived")
	}
}

func TestTheLatencyFeedNeedsASession(t *testing.T) {
	m := newMgmtRig(t)
	hc := &Health{DB: func() *repository.Store { return m.st.Store }}
	m.guard.Handle(m.router, server.ClassProtected, http.MethodGet, "/api/health/latency-stream", hc.LatencyStream)
	srv := httptest.NewServer(m.route)
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL + "/api/health/latency-stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("%d for a request with no session", resp.StatusCode)
	}
}

// breakerRig mounts the two breaker routes behind the guard the program uses.
func breakerRig(t *testing.T, guardAuth server.Authenticator, tr *health.Tracker) http.Handler {
	t.Helper()
	r := tests.NewEngine(t)
	g := server.NewGuard(guardAuth, true)
	tests.Use(r, middleware.RequestID(), middleware.SameOrigin(nil), middleware.Guard(g))
	h := &Health{Tracker: tr}
	g.Handle(r, server.ClassProtected, http.MethodGet, "/api/health/breakers", h.Breakers)
	g.Handle(r, server.ClassAlwaysProtected, http.MethodPost, "/api/health/breakers/reset", h.ResetBreaker)
	return r
}

func breakerCall(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:5000"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func openBreakers(tr *health.Tracker, provider string, models ...string) {
	for _, m := range models {
		for range 5 {
			tr.Record(provider, m, false, 0)
		}
	}
}

func TestTheBreakerListNamesOnlyProviderModelAndState(t *testing.T) {
	tr := health.NewTracker(time.Now)
	openBreakers(tr, "openai", "gpt-x")
	rec := breakerCall(breakerRig(t, signedSession{}, tr), http.MethodGet, "/api/health/breakers", "")
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Breakers []map[string]any `json:"breakers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Breakers) != 1 {
		t.Fatalf("%v %s", err, rec.Body.String())
	}
	b := out.Breakers[0]
	if b["provider"] != "openai" || b["model"] != "gpt-x" || b["state"] != "open" || len(b) != 5 {
		t.Fatalf("%v", b)
	}
}

func TestAnEmptyBreakerListIsAnArray(t *testing.T) {
	rec := breakerCall(breakerRig(t, signedSession{}, health.NewTracker(nil)), http.MethodGet, "/api/health/breakers", "")
	if strings.TrimSpace(rec.Body.String()) != `{"breakers":[]}` {
		t.Fatalf("%s", rec.Body.String())
	}
	rec = breakerCall(breakerRig(t, signedSession{}, nil), http.MethodGet, "/api/health/breakers", "")
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"breakers":[]}` {
		t.Fatalf("a missing tracker answered %d %s", rec.Code, rec.Body.String())
	}
}

func TestAnAdminResetsOneModelsBreaker(t *testing.T) {
	tr := health.NewTracker(time.Now)
	openBreakers(tr, "openai", "gpt-x", "gpt-y")
	h := breakerRig(t, signedSession{}, tr)
	rec := breakerCall(h, http.MethodPost, "/api/health/breakers/reset", `{"provider":"openai","model":"gpt-x"}`)
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"cleared":true,"ok":true}` {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if tr.Open("openai", "gpt-x") || !tr.Open("openai", "gpt-y") {
		t.Fatal("the reset reached the wrong model")
	}
	rec = breakerCall(h, http.MethodPost, "/api/health/breakers/reset", `{"provider":"openai","model":"gpt-x"}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"cleared":false`) {
		t.Fatalf("a second reset: %d %s", rec.Code, rec.Body.String())
	}
}

func TestAResetNeedsBothNamesAndABoundedBody(t *testing.T) {
	tr := health.NewTracker(time.Now)
	openBreakers(tr, "openai", "gpt-x")
	h := breakerRig(t, signedSession{}, tr)
	for _, body := range []string{
		``, `{}`, `{"provider":"openai"}`, `{"model":"gpt-x"}`, `{"provider":"","model":"gpt-x"}`, `not json`,
		`{"provider":"openai","model":"` + strings.Repeat("m", 300) + `"}`,
		`{"provider":"openai","model":"gpt-x"} {"x":1}`,
	} {
		if rec := breakerCall(h, http.MethodPost, "/api/health/breakers/reset", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%q answered %d", body, rec.Code)
		}
	}
	if !tr.Open("openai", "gpt-x") {
		t.Fatal("a refused reset still cleared the breaker")
	}
}

func TestAStandardUserCannotResetABreaker(t *testing.T) {
	tr := health.NewTracker(time.Now)
	openBreakers(tr, "openai", "gpt-x")
	h := breakerRig(t, signedSession{role: auth.RoleUser, uid: "u1"}, tr)
	rec := breakerCall(h, http.MethodPost, "/api/health/breakers/reset", `{"provider":"openai","model":"gpt-x"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("a standard user answered %d, want 403", rec.Code)
	}
	if !tr.Open("openai", "gpt-x") {
		t.Fatal("a standard user cleared a breaker")
	}
}

func TestBreakerRoutesNeedASession(t *testing.T) {
	tr := health.NewTracker(time.Now)
	openBreakers(tr, "openai", "gpt-x")
	h := breakerRig(t, noSession{}, tr)
	if rec := breakerCall(h, http.MethodPost, "/api/health/breakers/reset", `{"provider":"openai","model":"gpt-x"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("reset with no session answered %d", rec.Code)
	}
	if rec := breakerCall(h, http.MethodGet, "/api/health/breakers", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("list with no session answered %d", rec.Code)
	}
	if !tr.Open("openai", "gpt-x") {
		t.Fatal("an unauthenticated caller cleared a breaker")
	}
}

// noSession is a guard whose caller has neither a session nor a key.
type noSession struct{}

func (noSession) Session(*http.Request) bool { return false }
func (noSession) SessionInfo(*http.Request) (auth.Session, bool) {
	return auth.Session{}, false
}
func (noSession) APIKey(*http.Request) identity.KeyResult { return identity.KeyResult{} }
func (noSession) RequireLogin(context.Context) bool       { return true }
func (noSession) RequireAPIKey(context.Context) bool      { return true }
