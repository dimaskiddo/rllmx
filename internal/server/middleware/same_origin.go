package middleware

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/platform/failure"
	"github.com/dimaskiddo/rllmx/internal/server"
)

// SameOrigin refuses a state-changing dashboard call sent from another site.
// The session cookie is `SameSite=Lax`, which already keeps it off a cross-site
// POST; this is the second gate, and it also covers a browser that sends the
// cookie anyway. Exempt holds exact paths that accept a cross-site write by
// design.
func SameOrigin(exempt []string) gin.HandlerFunc {
	isExempt := func(path string) bool {
		for _, p := range exempt {
			if p == path {
				return true
			}
		}
		return false
	}
	// A request carrying neither Origin nor Sec-Fetch-Site is a script or a CLI,
	// not a browser, and passes.
	return func(c *gin.Context) {
		r := c.Request
		if !stateChanging(r.Method) || !server.IsDashboardAPI(r.URL.Path) || isExempt(r.URL.Path) {
			c.Next()
			return
		}
		if ok := sameOrigin(r); !ok {
			failure.WriteFor(c.Writer, r, http.StatusForbidden, "Cross-site request refused")
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		c.Next()
	}
}

func stateChanging(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// sameOrigin decides from the fetch metadata the browser sends. A repeated
// header is never trusted, and `same-site` is refused: another port of this
// machine is same-site, not same-origin, and gets the cookie.
func sameOrigin(r *http.Request) bool {
	if sites := r.Header.Values("Sec-Fetch-Site"); len(sites) > 0 {
		if len(sites) > 1 {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(sites[0])) {
		case "same-origin", "none":
			return true
		}
		return false
	}
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	}
	if len(origins) > 1 {
		return false
	}
	host, ok := server.OriginHost(origins[0])
	return ok && host != "" && host == strings.ToLower(r.Host)
}
