package middleware

import (
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/tests"
)

// A read is routine, so its line belongs at DEBUG; a call that changes state is
// the event the log is kept for.
func TestOnlyAMutatingRequestIsLoggedAtInfo(t *testing.T) {
	for method, want := range map[string]bool{
		http.MethodGet: true, http.MethodHead: true, http.MethodOptions: true,
		http.MethodPost: false, http.MethodPut: false, http.MethodPatch: false, http.MethodDelete: false,
	} {
		if got := quiet(method); got != want {
			t.Errorf("quiet(%s) = %v, want %v", method, got, want)
		}
	}
}

// A handler that fails to write its answer leaves the cause on the context; the
// log line is the only place an operator can see it.
func TestAnAnswerThatCouldNotBeWrittenIsLogged(t *testing.T) {
	lg := &tests.Log{}
	r := tests.NewEngine(t)
	r.Use(AccessLog(lg))
	r.GET("/x", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"v": math.NaN()})
	})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if !strings.Contains(strings.Join(lg.Lines(), "\n"), "could not be written") {
		t.Fatalf("no line named the failed write: %q", lg.Lines())
	}
}
