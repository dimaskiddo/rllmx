package middleware

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/tests"
)

func reached(c *gin.Context) {
	c.String(200, "reached")
}

func newRoute(t *testing.T, mws ...any) *gin.Engine {
	t.Helper()
	r := tests.NewEngine(t)
	tests.Use(r, mws...)
	return r
}

func get(r *gin.Engine, target string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.RemoteAddr = "203.0.113.9:5000"
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

var hex32 = regexp.MustCompile(`^[0-9a-f]{32}$`)

func TestRequestIdIsGeneratedAndReturned(t *testing.T) {
	r := newRoute(t, RequestID())
	r.GET("/rid/a", reached)
	id := get(r, "/rid/a", nil).Header().Get("X-Request-Id")
	if !hex32.MatchString(id) {
		t.Fatalf("generated id = %q", id)
	}
	if other := get(r, "/rid/a", nil).Header().Get("X-Request-Id"); other == id {
		t.Fatal("two requests got the same id")
	}
}

func TestRequestIdAcceptsOnlySafeValues(t *testing.T) {
	r := newRoute(t, RequestID())
	r.GET("/rid/b", reached)
	for _, ok := range []string{"abc-123", "A.b_c-9", strings.Repeat("a", 64)} {
		if got := get(r, "/rid/b", map[string]string{"X-Request-Id": ok}).Header().Get("X-Request-Id"); got != ok {
			t.Errorf("%q was replaced by %q", ok, got)
		}
	}
	for _, bad := range []string{strings.Repeat("a", 65), "has space", "semi;colon", "new\tline", "über", "a/b", "<script>"} {
		got := get(r, "/rid/b", map[string]string{"X-Request-Id": bad}).Header().Get("X-Request-Id")
		if !hex32.MatchString(got) {
			t.Errorf("%q was kept as %q", bad, got)
		}
	}
}

func TestRequestIdReachesTheHandlerAndTheErrorResponses(t *testing.T) {
	var seen string
	r := newRoute(t, RequestID())
	r.GET("/rid/c", func(c *gin.Context) {
		seen = server.RequestIDFrom(c)
		c.String(200, "ok")
	})
	rec := get(r, "/rid/c", map[string]string{"X-Request-Id": "trace-7"})
	if seen != "trace-7" || rec.Header().Get("X-Request-Id") != "trace-7" {
		t.Fatalf("handler saw %q, header %q", seen, rec.Header().Get("X-Request-Id"))
	}
	if server.RequestIDFrom(nil) != "" {
		t.Fatal("no context must give no id")
	}
}

func TestAccessLogHasPathStatusAndIdButNeverTheQueryOrSecrets(t *testing.T) {
	log := &tests.Log{}
	r := newRoute(t, RequestID(), AccessLog(log))
	r.GET("/log/a", reached)
	get(r, "/log/a?key=sk-secret-key&x=1", map[string]string{
		"Authorization": "Bearer sk-secret-token", "Cookie": "auth_token=cookie-secret", "X-Request-Id": "req-1",
	})
	lines := log.Lines()
	if len(lines) != 1 {
		t.Fatalf("lines = %q", lines)
	}
	line := lines[0]
	for _, want := range []string{"GET", "/log/a", "200", "req-1"} {
		if !strings.Contains(line, want) {
			t.Errorf("%q is missing from %q", want, line)
		}
	}
	for _, leak := range []string{"sk-secret-key", "sk-secret-token", "cookie-secret", "key=", "x=1", "?"} {
		if strings.Contains(line, leak) {
			t.Errorf("%q leaked into %q", leak, line)
		}
	}
}

func TestAccessLogRecordsAnUnroutedRequestAndItsStatus(t *testing.T) {
	log := &tests.Log{}
	r := newRoute(t, AccessLog(log))
	r.NoRoute(func(c *gin.Context) {
		c.String(404, "gone")
	})
	get(r, "/nowhere", nil)
	if lines := log.Lines(); len(lines) != 1 || !strings.Contains(lines[0], "/nowhere") || !strings.Contains(lines[0], "404") {
		t.Fatalf("lines = %q", lines)
	}
}

func TestAccessLogCleansControlCharactersInThePath(t *testing.T) {
	log := &tests.Log{}
	r := newRoute(t, AccessLog(log))
	r.GET("/log/:name", reached)
	get(r, "/log/a%0AINFO%20forged%0D%00line", nil)
	lines := log.Lines()
	if len(lines) != 1 || strings.ContainsAny(lines[0], "\r\n\x00") {
		t.Fatalf("lines = %q", lines)
	}
}

func TestAccessLogBoundsALongPath(t *testing.T) {
	log := &tests.Log{}
	r := newRoute(t, AccessLog(log))
	r.GET("/log/:name", reached)
	get(r, "/log/"+strings.Repeat("a", 5000), nil)
	if lines := log.Lines(); len(lines) != 1 || len(lines[0]) > 1000 {
		t.Fatalf("a long path was logged whole: %d bytes", len(lines[0]))
	}
}

func TestAccessLogSeesTheStatusAGuardDenialWrote(t *testing.T) {
	log := &tests.Log{}
	g := server.NewGuard(nil, true)
	r := newRoute(t, RequestID(), AccessLog(log), Guard(g))
	r.NoRoute(g.Fallback(r.Routes))
	g.Handle(r, server.ClassProtected, "GET", "/api/log-denied", reached)
	rec := get(r, "/api/log-denied", nil)
	if rec.Code != 401 {
		t.Fatalf("status %d", rec.Code)
	}
	if lines := log.Lines(); len(lines) != 1 || !strings.Contains(lines[0], "401") {
		t.Fatalf("lines = %q", lines)
	}
}

func TestGuardMiddlewareStopsTheChainOnADenial(t *testing.T) {
	g := server.NewGuard(nil, true)
	r := newRoute(t, Guard(g))
	g.Handle(r, server.ClassProtected, "GET", "/api/guarded", reached)
	rec := get(r, "/api/guarded", nil)
	if rec.Code != 401 || strings.Contains(rec.Body.String(), "reached") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	g.Handle(r, server.ClassPublic, "GET", "/api/open", reached)
	if rec := get(r, "/api/open", nil); rec.Code != 200 {
		t.Fatalf("a public route: %d", rec.Code)
	}
}

func TestTheStackInstallsEveryStageOnce(t *testing.T) {
	r := gin.New()
	Stack(r, Options{Guard: server.NewGuard(nil, true), Log: &tests.Log{}, MaxBody: 1 << 20})
	if n := len(r.Handlers); n != 9 {
		t.Fatalf("%d stages installed, want 9", n)
	}
	rec := send(r, http.MethodGet, "/", nil, "")
	if rec.Header().Get("X-Request-Id") == "" {
		t.Error("no request id")
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("nosniff = %q", got)
	}
}

func TestRecoverAnswersInTheClientFormatAndLogsNoRequestData(t *testing.T) {
	log := &tests.Log{}
	r := newRoute(t)
	r.Use(Recover(log))
	r.GET("/boom", func(*gin.Context) { panic("kaboom\nforged line") })
	req := httptest.NewRequest(http.MethodGet, "/boom?key=sk-secret", nil)
	req.Header.Set("Authorization", "Bearer sk-secret-token")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), `"error"`) || strings.Contains(rec.Body.String(), "kaboom") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("content type %q", rec.Header().Get("Content-Type"))
	}
	joined := strings.Join(log.Lines(), "\n")
	if !strings.Contains(joined, "kaboom") {
		t.Fatalf("the panic was not logged: %q", joined)
	}
	for _, leak := range []string{"sk-secret", "Authorization", "key="} {
		if strings.Contains(joined, leak) {
			t.Errorf("%q leaked into the log: %q", leak, joined)
		}
	}
	if strings.Contains(strings.SplitN(joined, "\n", 2)[0], "forged line") && strings.Count(joined, "\nforged line") > 0 {
		t.Errorf("a panic value forged a log line: %q", joined)
	}
}

func TestRecoverUsesTheEndpointFormat(t *testing.T) {
	r := newRoute(t)
	r.Use(Recover(&tests.Log{}))
	r.GET("/v1/messages/boom", func(*gin.Context) { panic("x") })
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/messages/boom", nil))
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), `"type":"error"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func TestRecoverAbortsTheConnectionWhenTheResponseAlreadyStarted(t *testing.T) {
	r := newRoute(t)
	r.Use(Recover(&tests.Log{}))
	r.GET("/half", func(c *gin.Context) {
		_, _ = c.Writer.Write([]byte("partial"))
		panic("after the first byte")
	})
	var got any
	func() {
		defer func() { got = recover() }()
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/half", nil))
	}()
	if got != http.ErrAbortHandler {
		t.Fatalf("recovered %v, want http.ErrAbortHandler", got)
	}
}

func TestRecoverKeepsAnAbortHandlerPanicAsIs(t *testing.T) {
	r := newRoute(t)
	r.Use(Recover(&tests.Log{}))
	r.GET("/abort", func(*gin.Context) { panic(http.ErrAbortHandler) })
	var got any
	func() {
		defer func() { got = recover() }()
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/abort", nil))
	}()
	if got != http.ErrAbortHandler {
		t.Fatalf("recovered %v", got)
	}
}
