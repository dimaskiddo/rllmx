package handler

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/quota"
	"github.com/dimaskiddo/rllmx/internal/platform/failure"
	"github.com/dimaskiddo/rllmx/internal/server"
)

// ClientUsage answers the usage questions a client tool asks its
// provider, from the calling key's own budget. Claude Code reads how much of its
// session and week it has used, and OpenCode its rolling and monthly windows; a
// key with a budget gets a true answer instead of the provider's, which is not
// the budget this key lives under. It makes no upstream call.
type ClientUsage struct {
	// Standing reads one key's standing in each budget window; nil answers 503.
	Standing func(ctx context.Context, keyID string) (quota.Standings, error)
}

// Claude answers GET /api/oauth/usage and GET /v1/organizations/{org}/usage with
// the day as the five-hour session and the month as the week.
func (h *ClientUsage) Claude(c *gin.Context) {
	s, ok := h.read(c)
	if !ok {
		return
	}
	window := func(w quota.Standing) gin.H {
		return gin.H{"utilization": w.Percent, "resets_at": stamp(w.ResetsAt)}
	}
	c.JSON(http.StatusOK, gin.H{
		"five_hour": window(s.Day),
		"seven_day": window(s.Month),
	})
}

// OpenCode answers GET /v1/usage with the day as the rolling window and the month
// as the monthly one. A window no budget limits is still answered at zero: the
// reference reader drops one that is absent, and a client would read that as a
// failure to fetch.
func (h *ClientUsage) OpenCode(c *gin.Context) {
	s, ok := h.read(c)
	if !ok {
		return
	}
	window := func(w quota.Standing) gin.H {
		return gin.H{"percent": w.Percent, "resetsAt": stamp(w.ResetsAt)}
	}
	c.JSON(http.StatusOK, gin.H{
		"usage": gin.H{"rolling": window(s.Day), "monthly": window(s.Month)},
	})
}

// read answers for the caller the guard recorded, and writes the refusal itself
// when there is none or the budget cannot be read. ok is false when it did.
func (h *ClientUsage) read(c *gin.Context) (quota.Standings, bool) {
	r := c.Request
	w := c.Writer
	format := failure.ForPath(r.URL.Path)
	caller, ok := server.CallerFrom(c)
	if !ok {
		failure.Write(w, format, http.StatusUnauthorized, "API key required")
		return quota.Standings{}, false
	}
	if h.Standing == nil {
		failure.Write(w, format, http.StatusServiceUnavailable, "")
		return quota.Standings{}, false
	}
	id := caller.ID
	if caller.Anonymous {
		id = ""
	}
	s, err := h.Standing(r.Context(), id)
	if err != nil {
		failure.Write(w, format, http.StatusServiceUnavailable, "")
		return quota.Standings{}, false
	}
	send := func(k, v string) { c.Header(k, v) }
	send("Cache-Control", "no-store")
	tight := s.Day
	if s.Month.Percent > tight.Percent {
		tight = s.Month
	}
	for name, vals := range failure.RateLimitHeaders(tight.Percent >= 100, tight.ResetsAt) {
		send(name, vals[0])
	}
	return s, true
}

// stamp is a reset moment in the form the provider sends; empty for all time.
func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
