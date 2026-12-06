package middleware

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/tests"
)

func TestStackInstallsTheRecoverFirstAndTheEightBodies(t *testing.T) {
	r := tests.NewEngine(t)
	Stack(r, Options{Guard: server.NewGuard(nil, true), Log: &tests.Log{}, MaxBody: 128 << 20})

	// The recover plus the eight middleware, in the order Stack installs them.
	if got := len(r.Handlers); got != 9 {
		t.Fatalf("stack has %d handlers, want the recover and eight middleware", got)
	}
	r.GET("/boom", func(c *gin.Context) { panic("boom") })
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest("GET", "/boom", nil))
	if rec.Code != 500 {
		t.Fatalf("status %d after a panic: the recover is not first", rec.Code)
	}
}
