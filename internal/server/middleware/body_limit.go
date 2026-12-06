package middleware

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/platform/failure"
	"github.com/dimaskiddo/rllmx/internal/server"
)

// BodyLimit bounds a request body before the handler reads it. A declared
// length over the cap is refused at once; a chunked body stops at the cap, so
// neither an announced nor a hidden upload can spend unbounded memory. The
// server stage caps the read too, ahead of the router; both take the cap from
// server.BodyCap, so they cannot disagree, and this stage keeps the bound when
// it runs without that one.
func BodyLimit(clientMax int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		r := c.Request
		limit := server.BodyCap(r.URL.Path, clientMax)
		if limit <= 0 {
			c.Next()
			return
		}

		if r.ContentLength > limit {
			failure.WriteFor(c.Writer, r, http.StatusRequestEntityTooLarge, "")
			c.AbortWithStatus(http.StatusRequestEntityTooLarge)
			return
		}
		if r.Body != nil && r.Body != http.NoBody {
			r.Body = http.MaxBytesReader(c.Writer, r.Body, limit)
		}
		c.Next()
	}
}
