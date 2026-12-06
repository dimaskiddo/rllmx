package middleware

import (
	"fmt"
	"net/http"
	"runtime/debug"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/platform/failure"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
	"github.com/dimaskiddo/rllmx/internal/server"
)

const (
	maxPanicText  = 500
	maxPanicStack = 4000
)

// Recover handles a panic in a handler. It logs the panic value, the path and
// the request id, plus the stack, and never request data. Before the response
// has started it answers 500 in the client's format. After that it re-panics
// http.ErrAbortHandler, so the client sees a broken stream instead of one that
// looks complete.
func Recover(l redactor.Log) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			err := recover()
			if err == nil {
				return
			}
			if err == http.ErrAbortHandler {
				panic(err)
			}
			r := c.Request
			l.Errorf("panic serving %s %s %s: %s\n%s", r.Method, text.CutRunes(text.StripControl(r.URL.Path), maxLoggedPath),
				server.RequestIDFrom(c), text.CutRunes(text.StripControl(fmt.Sprint(err)), maxPanicText), text.CutBytes(string(debug.Stack()), maxPanicStack))
			if c.Writer.Written() {
				panic(http.ErrAbortHandler)
			}
			failure.WriteFor(c.Writer, r, http.StatusInternalServerError, "")
			c.AbortWithStatus(http.StatusInternalServerError)
		}()
		c.Next()
	}
}
