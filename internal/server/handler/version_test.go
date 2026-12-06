package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/tests"
)

func serve(t *testing.T, path string, handler gin.HandlerFunc, method string) *httptest.ResponseRecorder {
	t.Helper()
	r := tests.NewEngine(t)
	r.GET(path, handler)
	r.HEAD(path, handler)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, nil)
	r.ServeHTTP(rec, req)
	return rec
}

func TestVersionCarriesTheBuildAndNoRegistryLookup(t *testing.T) {
	rec := serve(t, "/api/version", NewVersion("1.2.3", "abc").Index, http.MethodGet)
	if rec.Code != 200 {
		t.Fatalf("%d", rec.Code)
	}
	body := strings.TrimSpace(rec.Body.String())
	for _, want := range []string{`"currentVersion":"1.2.3"`, `"commit":"abc"`, `"latestVersion":null`, `"hasUpdate":false`} {
		if !strings.Contains(body, want) {
			t.Errorf("%s is missing from %s", want, body)
		}
	}
	if rec := serve(t, "/api/version", NewVersion("1.2.3", "abc").Index, http.MethodHead); rec.Body.Len() != 0 || rec.Code != 200 {
		t.Fatalf("HEAD: %d %q", rec.Code, rec.Body.String())
	}
}
