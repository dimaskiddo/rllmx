package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/server/middleware"
	"github.com/dimaskiddo/rllmx/tests"
)

// signedIn is an authenticator for a dashboard session, so a request gets past
// the guard and reaches whatever answers an unmatched path.
type signedIn struct{}

func (signedIn) Session(*http.Request) bool { return true }
func (signedIn) SessionInfo(*http.Request) (auth.Session, bool) {
	return auth.Session{Role: auth.RoleAdmin}, true
}
func (signedIn) APIKey(*http.Request) identity.KeyResult { return identity.KeyResult{} }
func (signedIn) RequireLogin(context.Context) bool       { return true }
func (signedIn) RequireAPIKey(context.Context) bool      { return true }

func build(t *testing.T) (*gin.Engine, *server.Guard) {
	t.Helper()
	return buildWith(t, nil)
}

func buildWith(t *testing.T, auth server.Authenticator) (*gin.Engine, *server.Guard) {
	t.Helper()
	r := tests.NewEngine(t)
	g := server.NewGuard(auth, true)
	tests.Use(r, middleware.RequestID(), middleware.Guard(g))
	Register(r, g, Base{Version: "1.2.3", Commit: "abc123", Connections: func(context.Context) (int64, error) { return 0, nil }})
	return r, g
}

func call(r http.Handler, method, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = "203.0.113.9:5000"
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestHealthIsPublicThroughTheGuard(t *testing.T) {
	r, _ := build(t)
	for _, m := range []string{http.MethodGet, http.MethodHead} {
		rec := call(r, m, "/api/health")
		if rec.Code != 200 {
			t.Errorf("%s: %d", m, rec.Code)
		}
		if m == http.MethodGet && strings.TrimSpace(rec.Body.String()) != `{"ok":true}` {
			t.Errorf("body %q", rec.Body.String())
		}
	}
}

func TestRootHealthCarriesTheBuild(t *testing.T) {
	r, _ := build(t)
	rec := call(r, http.MethodGet, "/health")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /health: %d", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["ok"] != true || body["version"] != "1.2.3" || body["commit"] != "abc123" {
		t.Fatalf("body %v", body)
	}
	if h := call(r, http.MethodHead, "/health"); h.Code != http.StatusOK || h.Body.Len() != 0 {
		t.Fatalf("HEAD /health: %d, %q", h.Code, h.Body.String())
	}
}

func TestRootHealthHidesTheBuildWhenSwitchedOff(t *testing.T) {
	r := buildHealth(t, false)
	rec := call(r, http.MethodGet, "/health")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /health: %d", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body) != 1 || body["ok"] != true {
		t.Fatalf("body %v", body)
	}
}

func buildHealth(t *testing.T, show bool) *gin.Engine {
	t.Helper()
	r := tests.NewEngine(t)
	g := server.NewGuard(nil, true)
	tests.Use(r, middleware.RequestID(), middleware.Guard(g))
	Register(r, g, Base{Version: "1.2.3", Commit: "abc123", Health: &Health{ShowBuild: show},
		Connections: func(context.Context) (int64, error) { return 0, nil }})
	return r
}

// declared names every route the driver holds, by method and path. The driver
// keeps that table for the whole process, so it is read before and after a build
// to tell what the build added.
func declared(t *testing.T) map[string]bool {
	t.Helper()
	held := map[string]bool{}
	for _, info := range tests.NewEngine(t).Routes() {
		held[info.Method+" "+info.Path] = true
	}
	return held
}

func TestEveryRouteWebDeclaresIsInTheGuardTable(t *testing.T) {
	// A repeated or shuffled run finds routes other tests declared on guards of
	// their own, so only what this build adds is held against its guard. On a
	// clean process that is every route.
	before := declared(t)
	r, g := build(t)
	for _, info := range r.Routes() {
		if !strings.HasPrefix(info.Path, "/api/") || before[info.Method+" "+info.Path] {
			continue
		}
		if missing := g.Unclassified(gin.RoutesInfo{info}); len(missing) != 0 {
			t.Errorf("routes outside the guard table: %v", missing)
		}
	}
	for _, path := range []string{"/api/health", "/api/version", "/api/init"} {
		if class, ok := g.RouteClass("GET", path); !ok || class != server.ClassPublic {
			t.Errorf("%s class = %d ok=%v", path, class, ok)
		}
	}
}

func TestVersionReportsTheBuildAndNeverAPackageRegistry(t *testing.T) {
	r, _ := build(t)
	rec := call(r, http.MethodGet, "/api/version")
	if rec.Code != 200 {
		t.Fatalf("%d", rec.Code)
	}
	body := strings.TrimSpace(rec.Body.String())
	for _, want := range []string{`"currentVersion":"1.2.3"`, `"commit":"abc123"`, `"latestVersion":null`, `"hasUpdate":false`} {
		if !strings.Contains(body, want) {
			t.Errorf("%s is missing from %s", want, body)
		}
	}
}

func TestInitReportsSetupNeededFromTheConnectionCount(t *testing.T) {
	for _, tc := range []struct {
		n     int64
		err   error
		setup bool
	}{
		{n: 0, setup: true},
		{n: 3, setup: false},
		{n: 0, err: errors.New("store closed"), setup: false},
	} {
		called := false
		r := tests.NewEngine(t)
		g := server.NewGuard(nil, true)
		Register(r, g, Base{Connections: func(context.Context) (int64, error) {
			called = true
			return tc.n, tc.err
		}})
		rec := call(r, http.MethodGet, "/api/init")
		if !called || rec.Code != 200 {
			t.Fatalf("%d called=%v", rec.Code, called)
		}
		want := `"needsSetup":false`
		if tc.setup {
			want = `"needsSetup":true`
		}
		if body := strings.TrimSpace(rec.Body.String()); !strings.Contains(body, want) || !strings.Contains(body, `"initialized":true`) {
			t.Errorf("body %q, want %s", body, want)
		}
	}
}

func TestInitWithoutACounterNeedsNoSetup(t *testing.T) {
	r := tests.NewEngine(t)
	g := server.NewGuard(nil, true)
	Register(r, g, Base{})
	rec := call(r, http.MethodGet, "/api/init")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"needsSetup":false`) {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
}

func TestAnUnknownPathIsAnsweredByTheFallback(t *testing.T) {
	r, _ := build(t)
	if rec := call(r, http.MethodGet, "/api/nope"); rec.Code != 401 {
		t.Fatalf("unknown /api path, anonymous: %d", rec.Code)
	}
	if rec := call(r, http.MethodPost, "/v1/chat/completions"); rec.Code != 401 {
		t.Fatalf("unknown /v1 path, anonymous: %d", rec.Code)
	}
}

func TestFallbackAnswersACallerWhoIsLetIn(t *testing.T) {
	r, _ := buildWith(t, signedIn{})
	rec := call(r, http.MethodGet, "/api/nope")
	if rec.Code != 404 || strings.TrimSpace(rec.Body.String()) != `{"error":"Not found"}` {
		t.Fatalf("unknown path: %d %q (a plain 404 would mean no fallback is wired)", rec.Code, rec.Body.String())
	}
	rec = call(r, http.MethodDelete, "/api/health")
	if rec.Code != 405 || !strings.Contains(rec.Header().Get("Allow"), "GET") {
		t.Fatalf("wrong method: %d allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
}

func TestThereIsNoShutdownRoute(t *testing.T) {
	r, _ := build(t)
	for _, p := range []string{"/api/shutdown", "/api/update", "/api/restart"} {
		for _, m := range []string{http.MethodGet, http.MethodPost} {
			if rec := call(r, m, p); rec.Code != 401 {
				t.Errorf("%s %s: %d (an anonymous caller must not learn whether the route exists)", m, p, rec.Code)
			}
		}
	}
}

func TestEveryChatRouteIsAnLLMRouteThatNeedsAKey(t *testing.T) {
	r := tests.NewEngine(t)
	g := server.NewGuard(nil, true)
	tests.Use(r, middleware.RequestID(), middleware.Guard(g))
	Register(r, g, Base{Chat: &Chat{}})
	for _, p := range []string{
		"/v1/chat/completions", "/v1/messages", "/v1/messages/count_tokens", "/v1/responses", "/v1/responses/compact",
		"/v1beta/models/*path", "/v1/api/chat",
	} {
		if class, ok := g.RouteClass("POST", p); !ok || class != server.ClassLLM {
			t.Errorf("%s: class = %d ok=%v", p, class, ok)
		}
		if _, ok := g.RouteClass("GET", p); ok {
			t.Errorf("GET %s is declared", p)
		}
	}
	for _, p := range []string{"/v1/messages", "/v1beta/models/a:generateContent", "/v1/api/chat"} {
		if rec := call(r, http.MethodPost, p); rec.Code != 401 {
			t.Errorf("%s without a key: %d", p, rec.Code)
		}
	}
}

func TestChatCompletionsIsLeftOutWithoutA(t *testing.T) {
	_, g := build(t)
	if _, ok := g.RouteClass("POST", "/v1/chat/completions"); ok {
		t.Fatal("the route is declared without a handler")
	}
}

func TestModelRoutesAreAnLLMGetAndSitBesideTheChatRoutes(t *testing.T) {
	r := tests.NewEngine(t)
	g := server.NewGuard(nil, true)
	tests.Use(r, middleware.RequestID(), middleware.Guard(g))
	Register(r, g, Base{Chat: &Chat{}, Models: &Models{}})
	for _, p := range []string{"/v1/models", "/v1/models/*path", "/v1beta/models"} {
		if class, ok := g.RouteClass("GET", p); !ok || class != server.ClassLLM {
			t.Errorf("GET %s: class = %d ok=%v", p, class, ok)
		}
		if _, ok := g.RouteClass("POST", p); ok && p != "/v1beta/models/*path" {
			t.Errorf("POST %s is declared", p)
		}
	}
	for _, p := range []string{"/v1/models", "/v1/models/info?id=a/b", "/v1/models/openai/gpt-x", "/v1beta/models"} {
		if rec := call(r, http.MethodGet, p); rec.Code != 401 {
			t.Errorf("GET %s without a key: %d", p, rec.Code)
		}
	}
	if rec := call(r, http.MethodPost, "/v1beta/models/a:generateContent"); rec.Code != 401 {
		t.Errorf("the Gemini chat route moved: %d", rec.Code)
	}
}

func TestModelRoutesAreLeftOutWithoutA(t *testing.T) {
	_, g := build(t)
	if _, ok := g.RouteClass("GET", "/v1/models"); ok {
		t.Fatal("the route is declared without a handler")
	}
}

func oauthRoutes(t *testing.T) (*gin.Engine, *server.Guard) {
	t.Helper()
	r := tests.NewEngine(t)
	g := server.NewGuard(nil, true)
	tests.Use(r, middleware.RequestID(), middleware.Guard(g))
	Register(r, g, Base{OAuth: &OAuth{}, Pages: &Pages{}})
	return r, g
}

func TestTheLoginRoutesNeedASessionAndTheCallbackPageIsPublic(t *testing.T) {
	r, g := oauthRoutes(t)
	for _, rt := range [][2]string{
		{"GET", "/api/oauth/{provider}/authorize"}, {"GET", "/api/oauth/{provider}/device-code"}, {"POST", "/api/oauth/poll"}, {"POST", "/api/oauth/exchange"},
		{"POST", "/api/oauth/callback"}, {"GET", "/api/oauth/status"},
		{"POST", "/api/oauth/{provider}/pat"}, {"POST", "/api/oauth/{provider}/import"}, {"POST", "/api/oauth/{provider}/bulk-import"},
	} {
		if class, ok := g.RouteClass(rt[0], rt[1]); !ok || class != server.ClassAlwaysProtected {
			t.Errorf("%s %s: class = %d ok=%v", rt[0], rt[1], class, ok)
		}
	}
	for _, p := range []string{"/", "/login", "/callback", "/static/*file"} {
		if class, ok := g.RouteClass("GET", p); !ok || class != server.ClassPublic {
			t.Errorf("GET %s: class = %d ok=%v", p, class, ok)
		}
	}
	for _, p := range []string{"/dashboard", "/dashboard/*path"} {
		if class, ok := g.RouteClass("GET", p); !ok || class != server.ClassPage {
			t.Errorf("GET %s: class = %d ok=%v", p, class, ok)
		}
	}
	if rec := call(r, http.MethodGet, "/api/oauth/claude/authorize"); rec.Code != 401 {
		t.Errorf("authorize without a session: %d", rec.Code)
	}
	if rec := call(r, http.MethodPost, "/api/oauth/exchange"); rec.Code != 401 {
		t.Errorf("exchange without a session: %d", rec.Code)
	}
}

func TestTheStaticAndParameterisedLoginRoutesDoNotCollide(t *testing.T) {
	_, g := oauthRoutes(t)
	if _, ok := g.RouteClass("GET", "/api/oauth/status"); !ok {
		t.Fatal("status is not routed beside the {provider} route")
	}
	if _, ok := g.RouteClass("POST", "/api/oauth/exchange"); !ok {
		t.Fatal("exchange is not routed beside the {provider} route")
	}
}

// The pages and the static route share the driver's table: a page path must not
// swallow /static, and /dashboard must not fall through to the fallback.
func TestThePagesAreServedBesideTheStaticRoute(t *testing.T) {
	pages := &Pages{Files: fstest.MapFS{
		"static/shell.html": {Data: []byte("<p>shell</p>")},
		"static/login.html": {Data: []byte("<p>login</p>")},
		"static/js/a.js":    {Data: []byte("export {}")},
	}}
	for _, signed := range []bool{false, true} {
		r := tests.NewEngine(t)
		var auth server.Authenticator
		if signed {
			auth = signedIn{}
		}
		g := server.NewGuard(auth, true)
		tests.Use(r, middleware.RequestID(), middleware.Guard(g))
		Register(r, g, Base{Pages: pages})

		if rec := call(r, "GET", "/"); rec.Code != 302 || rec.Header().Get("Location") != "/dashboard" {
			t.Errorf("signed=%v: / %d %q", signed, rec.Code, rec.Header().Get("Location"))
		}
		for _, target := range []string{"/login", "/static/js/a.js"} {
			if rec := call(r, "GET", target); rec.Code != 200 {
				t.Errorf("signed=%v: %s %d", signed, target, rec.Code)
			}
		}
		for _, target := range []string{"/dashboard", "/dashboard/", "/dashboard/keys/new"} {
			rec := call(r, "GET", target)
			if signed {
				if rec.Code != 200 || !strings.Contains(rec.Body.String(), "shell") {
					t.Errorf("%s signed in: %d %q", target, rec.Code, rec.Body.String())
				}
				continue
			}
			if rec.Code != 302 || rec.Header().Get("Location") != "/login" {
				t.Errorf("%s without a session: %d %q", target, rec.Code, rec.Header().Get("Location"))
			}
		}
		if signed {
			if rec := call(r, "HEAD", "/dashboard"); rec.Code != 200 || rec.Header().Get("ETag") == "" {
				t.Errorf("HEAD /dashboard: %d %v", rec.Code, rec.Header())
			}
		}
	}
}

func TestTheLoginRoutesAreLeftOutWithoutTheirControllers(t *testing.T) {
	_, g := build(t)
	for _, p := range []string{"/", "/login", "/callback", "/static/*file", "/dashboard", "/dashboard/*path", "/api/oauth/status"} {
		if _, ok := g.RouteClass("GET", p); ok {
			t.Errorf("%s is declared without a handler", p)
		}
	}
}

func TestMediaRoutesAreLLMRoutesThatNeedAKey(t *testing.T) {
	r := tests.NewEngine(t)
	g := server.NewGuard(nil, true)
	tests.Use(r, middleware.RequestID(), middleware.Guard(g))
	Register(r, g, Base{Media: &Media{}})
	for _, p := range []string{
		"/v1/embeddings", "/v1/images/generations", "/v1/audio/speech", "/v1/audio/transcriptions",
		"/v1/videos/generations", "/v1/videos/edits", "/v1/videos/extensions",
	} {
		if class, ok := g.RouteClass("POST", p); !ok || class != server.ClassLLM {
			t.Errorf("%s: class = %d ok=%v", p, class, ok)
		}
		if rec := call(r, http.MethodPost, p); rec.Code != 401 {
			t.Errorf("%s without a key: %d", p, rec.Code)
		}
	}
	if class, ok := g.RouteClass("GET", "/v1/audio/voices"); !ok || class != server.ClassLLM {
		t.Errorf("voices: class = %d ok=%v", class, ok)
	}
	if class, ok := g.RouteClass("GET", "/v1/videos/{id}"); !ok || class != server.ClassLLM {
		t.Errorf("video job: class = %d ok=%v", class, ok)
	}
	if class, ok := g.RouteClass("GET", "/api/media-providers/tts/voices"); !ok || class != server.ClassProtected {
		t.Errorf("dashboard voices: class = %d ok=%v", class, ok)
	}
}

func TestEveryKeyRouteNeedsASessionEvenWhenLoginIsOff(t *testing.T) {
	// A key is a secret; the always-protected class is the one the account logins
	// use, and it refuses an anonymous local caller even with requireLogin off.
	r := tests.NewEngine(t)
	g := server.NewGuard(nil, true)
	tests.Use(r, middleware.RequestID(), middleware.Guard(g))
	Register(r, g, Base{Keys: &Keys{}})
	for _, rt := range [][2]string{
		{"GET", "/api/keys"}, {"POST", "/api/keys"},
		{"GET", "/api/keys/{id}"}, {"PUT", "/api/keys/{id}"}, {"DELETE", "/api/keys/{id}"},
	} {
		if class, ok := g.RouteClass(rt[0], rt[1]); !ok || class != server.ClassAlwaysProtected {
			t.Errorf("%s %s: class = %d ok=%v", rt[0], rt[1], class, ok)
		}
	}
	if rec := call(r, http.MethodGet, "/api/keys"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("an anonymous key listing: %d", rec.Code)
	}
}
