package middleware

import (
	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/captcha"
	"github.com/dimaskiddo/rllmx/internal/server"
)

// SecurityHeaders sets the headers every response carries. The reference sets
// none of them, because a browser only ever loads its dashboard from the same
// origin; behind a reverse proxy that is not true here. A page and the dashboard
// API get the full set; the client API gets only what leaves its open CORS alone.
// trust decides whether the caller arrived over HTTPS, so HSTS is sent only where
// it can be honoured; loginPolicy is pagePolicy plus the CAPTCHA provider's
// hosts, sent to the sign-in page only.
func SecurityHeaders(trust server.Trust, loginPolicy string) gin.HandlerFunc {
	// The headers are set before the handler runs, so they are present on a
	// success, an error and a stream alike.
	return func(c *gin.Context) {
		r := c.Request
		c.Header("X-Content-Type-Options", "nosniff")

		switch {
		case server.IsDashboardAPI(r.URL.Path):
			c.Header("Cache-Control", "no-store")
			isolate(c)
		case server.IsClientAPI(r.URL.Path):
		case r.URL.Path == "/login" && loginPolicy != "":
			c.Header("Content-Security-Policy", loginPolicy)
			c.Header("Referrer-Policy", "no-referrer")
			isolate(c)
		default:
			c.Header("Content-Security-Policy", pagePolicy)
			c.Header("Referrer-Policy", "no-referrer")
			isolate(c)
		}

		if trust.SecureRequest(r) {
			c.Header("Strict-Transport-Security", "max-age=31536000")
		}
		c.Next()
	}
}

const (
	// pagePolicy lets a page load only from its own origin and forbids what a
	// dashboard never needs: a base address, a plug-in object, a form that posts
	// elsewhere and being framed. Scripts and styles stay on the origin with no
	// inline code. Images may also be data: URIs, because the stylesheet draws
	// its checkboxes, selects and chevrons from inline SVG.
	pagePolicy = "default-src 'self'; img-src 'self' data:; base-uri 'none'; form-action 'self'; object-src 'none'; frame-ancestors 'none'"
	// permissions turns off every browser capability the dashboard has no use for.
	permissions = "camera=(), microphone=(), geolocation=(), payment=(), usb=(), interest-cohort=()"
)

// LoginPolicy is the sign-in page's policy while a CAPTCHA provider is set: the
// page policy plus the hosts the provider's script and frame need. An empty
// provider returns "".
func LoginPolicy(provider string) string { return captcha.Policy(pagePolicy, provider) }

// isolate keeps a page and the dashboard API to their own origin: no other
// window shares its browsing context, no other site embeds its answers, and no
// frame holds it. The client API is left out, because its CORS is open on
// purpose and a cross-origin policy would close it again.
func isolate(c *gin.Context) {
	c.Header("Permissions-Policy", permissions)
	c.Header("Cross-Origin-Opener-Policy", "same-origin")
	c.Header("Cross-Origin-Resource-Policy", "same-origin")
	c.Header("X-Frame-Options", "DENY")
}
