package middleware

import (
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
	"github.com/dimaskiddo/rllmx/internal/server"
)

const maxLoggedPath = 200

// AccessLog writes one line per request: method, path, status, bytes, time and
// request id. The path is the one the router saw, never the query string, and
// control characters are removed so a path cannot forge a log line. Headers,
// cookies and bodies are never logged.
func AccessLog(log redactor.Log) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()

		r := c.Request
		status, size := 0, 0
		if o := c.Writer; o != nil {
			status, size = o.Status(), max(o.Size(), 0)
		}
		line := fmt.Sprintf("request id=%s method=%s path=%s status=%d bytes=%d dur=%s",
			server.RequestIDFrom(c), r.Method, text.CutRunes(text.StripControl(r.URL.Path), maxLoggedPath),
			status, size, time.Since(start).Round(time.Microsecond))
		if quiet(r.Method) {
			log.Debugf("%s", line)
		} else {
			log.Infof("%s", line)
		}
		// A body that could not be encoded leaves a short answer and a 200; the
		// framework keeps the cause here, and nothing else reads it.
		for _, e := range c.Errors {
			log.Warnf("request id=%s the answer could not be written: %v", server.RequestIDFrom(c), e.Err)
		}
	}
}

// quiet reports whether a method's line belongs at DEBUG. A read, such as a
// dashboard poll or a page load, is routine; a call that changes state is the
// kind of event the log is kept for.
func quiet(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}
