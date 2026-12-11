package middleware

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/server"
)

const (
	// exposedHeaders are what a browser client may read off a client API answer:
	// the request id for support, Retry-After for a backoff, whether the response
	// cache answered, the account a video job belongs to so a poll can pin it, and
	// the token counts a binary image answer carries in place of its JSON body.
	exposedHeaders = "X-Request-Id, Retry-After, X-Rllm-Cache, X-Rllm-Connection-Id, x-9router-connection-id, X-Usage-Prompt-Tokens, X-Usage-Completion-Tokens, X-Usage-Total-Tokens"
	allowMethods   = "GET, POST, PUT, PATCH, DELETE, OPTIONS"
	// defaultHeaders cover every SDK header; a wildcard does not include
	// Authorization, so the list has to be explicit when the client names none.
	defaultHeaders = "Authorization, Content-Type, X-Api-Key, X-Goog-Api-Key, Anthropic-Version, Anthropic-Beta, X-Request-Id, X-Rllm-Cache, X-Connection-Id, Idempotency-Key"
	maxEchoBytes   = 1024
	maxAgeSeconds  = "86400"
)

// CORS opens the client API to any origin and leaves the dashboard API alone,
// because a browser loads the dashboard from its own origin. Only an OPTIONS
// that names the method it asks about is a preflight; any other OPTIONS goes
// through the guard like every other request.
func CORS() gin.HandlerFunc {
	return func(c *gin.Context) {
		r := c.Request
		if !server.IsClientAPI(r.URL.Path) {
			c.Next()
			return
		}

		c.Header("Access-Control-Allow-Origin", "*")
		c.Header("Access-Control-Expose-Headers", exposedHeaders)

		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			c.Header("Access-Control-Allow-Methods", allowMethods)
			c.Header("Access-Control-Allow-Headers", echoHeaders(r.Header.Get("Access-Control-Request-Headers")))
			c.Header("Access-Control-Max-Age", maxAgeSeconds)
			c.Header("Vary", "Access-Control-Request-Headers")
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

// echoHeaders returns the requested header names when they are only header-name
// characters, else the default list. Echoing keeps a client's own header working
// without opening the door to a header injection.
func echoHeaders(requested string) string {
	if requested == "" || len(requested) > maxEchoBytes {
		return defaultHeaders
	}
	for i := 0; i < len(requested); i++ {
		switch c := requested[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == ',', c == ' ':
		default:
			return defaultHeaders
		}
	}
	return requested
}
