package oauth

import (
	"time"

	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/document"
)

// timeOf reads a stored time, in this program's form or any RFC 3339 one.
func timeOf(d document.Doc, key string) (time.Time, bool) {
	s, ok := d.GetString(key)
	if !ok || s == "" {
		return time.Time{}, false
	}
	t, err := dialect.ParseTimestamp(s)
	return t, err == nil
}

// Due reports whether a connection's access token should be renewed now: it has
// a refresh token, and it expires within the flow's lead time or, for a flow
// with an age rule, was last renewed too long ago. A token with no known expiry
// and no age rule is left alone; a refused request renews it.
func Due(f Flow, d document.Doc, now time.Time) bool {
	if rt, _ := d.GetString("refreshToken"); rt == "" {
		return false
	}
	lead := time.Duration(f.Refresh.LeadSeconds) * time.Second
	if exp, ok := timeOf(d, "expiresAt"); ok && exp.Sub(now) < lead {
		return true
	}
	if f.Refresh.MaxAgeSeconds > 0 {
		last, ok := timeOf(d, "lastRefreshAt")
		return !ok || now.Sub(last) >= time.Duration(f.Refresh.MaxAgeSeconds)*time.Second
	}
	return false
}
