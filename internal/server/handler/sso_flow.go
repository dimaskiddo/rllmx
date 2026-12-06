package handler

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/server"
)

// The OIDC and SAML handlers answer a browser mid-flow the same way, and a
// provider that failed one way must not be throttled another. What they share
// is here; what differs (the bind cookie's name, path and SameSite) stays in
// each handler.

// ssoLocal reports whether the request came from this machine.
func ssoLocal(a *auth.Authenticator, r *http.Request) bool {
	return server.IsLocalRequest(r, a.TrustLoopback)
}

// ssoCountFailure records one failed sign-in under key, which carries its own
// prefix so a provider failure never spends a password attempt's budget.
func ssoCountFailure(a *auth.Authenticator, key string) {
	a.Limiter.Fail(key, a.Now())
}

// ssoRedirect answers a 302 with no body.
func ssoRedirect(c *gin.Context, target string) {
	c.Header("Location", target)
	c.Header("Cache-Control", "no-store")
	c.AbortWithStatus(http.StatusFound)
}
