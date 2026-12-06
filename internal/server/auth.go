package server

import (
	"context"
	"net/http"
	"time"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/access/identity"
)

// Authenticator judges who is calling and which checks apply. The guard asks
// it and nothing else about logins and keys.
type Authenticator interface {
	// SessionInfo names the signed-in caller and their role.
	SessionInfo(r *http.Request) (auth.Session, bool)
	// APIKey judges the key the request presents.
	APIKey(r *http.Request) identity.KeyResult
	// RequireLogin reports whether the dashboard demands a login.
	RequireLogin(ctx context.Context) bool
	// RequireAPIKey reports whether a local client API call needs a valid key.
	RequireAPIKey(ctx context.Context) bool
}

// keyLimiter is the optional part of an Authenticator that throttles callers who
// present refused API keys. A guard whose authenticator lacks it does not
// throttle.
type keyLimiter interface {
	KeyLocked(r *http.Request) time.Duration
	KeyFailed(r *http.Request)
}

// denyAll is the authenticator of a guard built without one: nobody is signed
// in, no key is valid, and both requirements are on.
type denyAll struct{}

func (denyAll) SessionInfo(*http.Request) (auth.Session, bool) {
	return auth.Session{}, false
}
func (denyAll) APIKey(*http.Request) identity.KeyResult { return identity.KeyResult{} }
func (denyAll) RequireLogin(context.Context) bool       { return true }
func (denyAll) RequireAPIKey(context.Context) bool      { return true }
