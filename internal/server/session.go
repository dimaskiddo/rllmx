package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
)

// sessionKey is where the guard keeps who a request acts as, for the dashboard
// handlers that shape their answer by role.
type sessionKey struct{}

// WithSession records the signed-in caller. The guard calls it for every
// request it lets through with a session; a test calls it to stand in.
func WithSession(c *gin.Context, s auth.Session) {
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), sessionKey{}, s))
}

// SessionFrom returns the signed-in caller and their role.
func SessionFrom(c *gin.Context) (auth.Session, bool) {
	s, ok := c.Request.Context().Value(sessionKey{}).(auth.Session)
	return s, ok
}

// userRoutes is everything a standard user may reach: their own session, their
// own keys and the usage of those keys. Everything else is the admin's.
var userRoutes = map[string]bool{
	http.MethodGet + " /api/auth/status":            true,
	http.MethodPost + " /api/auth/logout":           true,
	http.MethodPost + " /api/auth/change-password":  true,
	http.MethodGet + " /api/settings/require-login": true,
	http.MethodGet + " /api/keys":                   true,
	http.MethodGet + " /api/usage/stats":            true,
	http.MethodGet + " /api/usage/chart":            true,
	http.MethodGet + " /api/usage/history":          true,
	http.MethodGet + " /api/usage/logs":             true,
	http.MethodGet + " /api/usage/request-logs":     true,
	http.MethodGet + " /api/usage/providers":        true,
	http.MethodPost + " /api/locale":                true,
}

// roleAllows is the second gate: the class decides whether a request is
// authenticated at all, the role decides what a signed-in caller may reach.
func roleAllows(role, method, path string) bool {
	if role != auth.RoleUser {
		return true
	}
	// Pages and static files carry no data of their own; the API behind them is
	// what the list below narrows.
	if !strings.HasPrefix(path, "/api/") {
		return true
	}
	if userRoutes[method+" "+path] {
		return true
	}
	// One key, read, switched on and off, or revealed. Ownership is checked by
	// the handler.
	switch method {
	case http.MethodGet, http.MethodPut:
		return oneSegmentAfter(path, "/api/keys/")
	case http.MethodPost:
		rest, ok := strings.CutPrefix(path, "/api/keys/")
		id, found := strings.CutSuffix(rest, "/reveal")
		return ok && found && id != "" && !strings.Contains(id, "/")
	}
	return false
}

// oneSegmentAfter reports whether path names exactly one segment under prefix.
func oneSegmentAfter(path, prefix string) bool {
	rest, ok := strings.CutPrefix(path, prefix)
	return ok && rest != "" && !strings.Contains(rest, "/")
}

// KeyLister is what ScopedKeys asks for a user's keys.
type KeyLister interface {
	KeysOf(ctx context.Context, userID string) ([]string, error)
}

// ScopedKeys is the one place a session becomes a set of key ids. scoped is
// false for the admin and for a request with no session (a local one with login
// off), who see every key. A standard user gets their own keys, never nil: a
// caller reads nil as "every key". A nil lister gives a user none.
func ScopedKeys(ctx context.Context, who *auth.Session, users KeyLister) (keys []string, scoped bool, err error) {
	if who == nil || who.Role != auth.RoleUser {
		return nil, false, nil
	}
	if users == nil {
		return []string{}, true, nil
	}
	keys, err = users.KeysOf(ctx, who.UserID)
	if err != nil {
		return nil, true, err
	}
	if keys == nil {
		keys = []string{}
	}
	return keys, true, nil
}
