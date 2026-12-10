package middleware

import (
	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/server"
)

// Options is what the stack needs from the application.
type Options struct {
	Guard *server.Guard
	Trust server.Trust
	Log   redactor.Log
	// MaxBody is the client API body cap in bytes.
	MaxBody int64
	// LoginPolicy is the sign-in page's CSP when a CAPTCHA provider is set.
	LoginPolicy string
	// Admission holds a client request to its address and key limits; nil lets
	// every request through.
	Admission gin.HandlerFunc
}

// Stack installs the global middleware, outermost first: the recover, request
// id, access log, security headers, CORS, deadlines, body limit, cross-site
// guard and access guard.
func Stack(engine *gin.Engine, o Options) {
	for _, m := range []gin.HandlerFunc{
		Recover(o.Log),
		RequestID(),
		AccessLog(o.Log),
		SecurityHeaders(o.Trust, o.LoginPolicy),
		CORS(),
		Deadlines(0, 0, 0),
		BodyLimit(o.MaxBody),
		SameOrigin([]string{server.SAMLACS}),
		Guard(o.Guard),
	} {
		engine.Use(m)
	}
	if o.Admission != nil {
		engine.Use(o.Admission)
	}
}
