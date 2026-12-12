package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// QuotaReader answers what is left of a connection's plan, and spends a refill
// when the dashboard asks. It is defined here so a test can fake it.
type QuotaReader interface {
	Read(ctx context.Context, conn repository.Connection, force bool) (quota.Reading, error)
	ClaudeReset(ctx context.Context, conn repository.Connection, grant string) (quota.ResetResult, error)
	CodexCredits(ctx context.Context, conn repository.Connection) (quota.ResetCredits, error)
	CodexConsume(ctx context.Context, conn repository.Connection) (quota.ConsumeResult, error)
}

// connection finds the connection a usage route names, answering the reference's
// 404 when it is not there.
func (h *Usage) connection(c *gin.Context) (repository.Connection, bool) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return repository.Connection{}, false
	}
	conn, ok, err := st.Connections().Get(c.Request.Context(), c.Param("id"))
	if err != nil {
		h.failed(c, "quota", "Failed to fetch usage", err)
		return repository.Connection{}, false
	}
	if !ok {
		flat(c, http.StatusNotFound, "Connection not found")
		return repository.Connection{}, false
	}
	return conn, true
}

func (h *Usage) quotaReader() QuotaReader {
	if h.Quota == nil {
		return nil
	}
	return h.Quota()
}

// Connection answers GET /api/usage/{id} with the connection's plan readings.
func (h *Usage) Connection(c *gin.Context) {
	conn, ok := h.connection(c)
	if !ok {
		return
	}
	q := h.quotaReader()
	if q == nil {
		flat(c, http.StatusInternalServerError, "Failed to fetch usage")
		return
	}
	// An account held by a 429 is read fresh: a limit reset outside this router
	// frees it, and a cached reading would keep the lock.
	limited := conn.RateLimited()
	force := c.Query("force") == "1" || limited
	// The store stamps a failure with the wall clock, so the read is timed by it too.
	started := time.Now()
	out, err := q.Read(c.Request.Context(), conn, force)
	switch {
	case errors.Is(err, quota.ErrUnsupported):
		c.JSON(http.StatusOK, gin.H{
			"message": "Usage API not implemented for " + conn.Provider,
		})
		return
	case errors.Is(err, quota.ErrNotEligible):
		c.JSON(http.StatusOK, gin.H{
			"message": "Usage not available for this connection",
		})
		return
	case errors.Is(err, quota.ErrExpired):
		flat(c, http.StatusUnauthorized, "Credential refresh failed: "+quotaReason(err))
		return
	case err != nil:
		h.failed(c, "quota", "Failed to fetch usage", err)
		return
	}
	if limited {
		h.releaseFromUsage(c.Request.Context(), conn, out, started)
	}
	c.JSON(http.StatusOK, out)
}

// releaseFromUsage drops the 429 locks a fresh reading shows are gone. Each lock
// is judged on its own model, and a failure that landed after the read began
// keeps its lock. A failed release changes nothing the client sees.
func (h *Usage) releaseFromUsage(ctx context.Context, conn repository.Connection, out quota.Reading, started time.Time) {
	st := h.store()
	if st == nil || out.Message != "" {
		return
	}
	free := func(model string) bool { return quota.Room(conn.Provider, out, model) }
	if _, err := st.Connections().ReleaseLocks(ctx, conn.ID, free, time.Now(), started); err != nil && h.Log != nil {
		h.Log.Warnf("quota: releasing a freed limit failed: %v", err)
	}
}

// quotaReason is the reason a renewal failed, without the credential or a page
// of upstream text.
func quotaReason(err error) string {
	msg := strings.TrimSpace(err.Error())
	if i := strings.IndexByte(msg, ':'); i >= 0 {
		msg = strings.TrimSpace(msg[i+1:])
	}
	if len(msg) > 160 {
		msg = msg[:160]
	}
	if msg == "" {
		msg = "the token could not be renewed"
	}
	return msg
}

// claudeConnection checks that a reset route is asked about the right account.
func claudeConnection(c *gin.Context, conn repository.Connection) bool {
	if conn.Provider != "claude" || (conn.AuthType != "oauth" && conn.AuthType != "access_token") {
		flat(c, http.StatusBadRequest, "Limit reset is only available for Claude OAuth connections.")
		return false
	}
	return true
}

// codexConnection checks that a reset-credit route is asked about a Codex login.
func codexConnection(c *gin.Context, conn repository.Connection) bool {
	if conn.Provider != "codex" {
		flat(c, http.StatusBadRequest, "Codex reset credits are only available for Codex connections.")
		return false
	}
	if conn.AuthType != "oauth" && conn.AuthType != "access_token" {
		flat(c, http.StatusBadRequest, "Codex reset credits require an OAuth or access-token connection.")
		return false
	}
	return true
}

// ClaudeReset answers POST /api/usage/{id}/claude-reset: it spends one of the
// account's free refills, which cannot be undone.
func (h *Usage) ClaudeReset(c *gin.Context) {
	conn, ok := h.connection(c)
	if !ok {
		return
	}
	if !claudeConnection(c, conn) {
		return
	}
	q := h.quotaReader()
	if q == nil {
		flat(c, http.StatusInternalServerError, "Failed to reset limits")
		return
	}
	var body struct {
		GrantID string `json:"grantId"`
	}
	// No body at all names no grant, which the reader answers; a body that is
	// there but is not one JSON object is refused. The decoder reports a cut-off
	// body as end of input, the same as an empty one, so emptiness is read first.
	if c.Request.ContentLength != 0 {
		if err := bindJSON(c, &body); err != nil {
			flat(c, http.StatusBadRequest, "Invalid request body")
			return
		}
	}
	out, err := q.ClaudeReset(c.Request.Context(), conn, strings.TrimSpace(body.GrantID))
	switch {
	case errors.Is(err, quota.ErrInvalidGrant):
		flat(c, http.StatusBadRequest, "Invalid reset grant id.")
		return
	case errors.Is(err, quota.ErrExpired):
		flat(c, http.StatusUnauthorized, "Credential refresh failed: "+quotaReason(err))
		return
	case err != nil:
		h.failed(c, "claude-reset", "Failed to reset limits", err)
		return
	}
	if out.OK {
		// The refill has just freed the windows, so the locks that followed the
		// old deadlines are stale.
		if st := h.store(); st != nil {
			if err := st.Connections().ClearAllLocks(c.Request.Context(), conn.ID, time.Now()); err != nil && h.Log != nil {
				h.Log.Warnf("claude-reset: clearing the locks failed: %v", err)
			}
		}
		c.JSON(http.StatusOK, out)
		return
	}
	if out.Message == "" {
		reason := out.Reason
		if reason == "" {
			reason = out.Result
		}
		if reason == "" {
			reason = "unknown"
		}
		out.Message = "Reset not applied: " + reason
	}
	status := out.Status
	if status < 400 || status > 499 {
		status = http.StatusConflict
	}
	c.JSON(status, out)
}

// CodexCredits answers GET /api/usage/{id}/codex-reset-credits with the refills
// the account still holds.
func (h *Usage) CodexCredits(c *gin.Context) {
	conn, ok := h.connection(c)
	if !ok {
		return
	}
	if !codexConnection(c, conn) {
		return
	}
	q := h.quotaReader()
	if q == nil {
		flat(c, http.StatusInternalServerError, "Failed to fetch reset credits")
		return
	}
	out, err := q.CodexCredits(c.Request.Context(), conn)
	switch {
	case errors.Is(err, quota.ErrAuth), errors.Is(err, quota.ErrExpired):
		flat(c, http.StatusUnauthorized, "Credential refresh failed: "+quotaReason(err))
		return
	case errors.Is(err, quota.ErrRefused):
		flat(c, http.StatusInternalServerError, "Failed to fetch reset credits")
		return
	case err != nil:
		h.failed(c, "codex-credits", "Failed to fetch reset credits", err)
		return
	}
	c.JSON(http.StatusOK, out)
}

// CodexResetCredits answers POST /api/usage/{id}/codex-reset-credits: it spends
// one credit and resets the windows the service names.
func (h *Usage) CodexResetCredits(c *gin.Context) {
	conn, ok := h.connection(c)
	if !ok {
		return
	}
	if !codexConnection(c, conn) {
		return
	}
	q := h.quotaReader()
	if q == nil {
		flat(c, http.StatusInternalServerError, "Failed to reset credits")
		return
	}
	out, err := q.CodexConsume(c.Request.Context(), conn)
	switch {
	case errors.Is(err, quota.ErrAuth), errors.Is(err, quota.ErrExpired):
		flat(c, http.StatusUnauthorized, "Credential refresh failed: "+quotaReason(err))
		return
	case err != nil:
		h.failed(c, "codex-reset", "Failed to reset credits", err)
		return
	}
	if out.Reset {
		// The provider has just freed the window, so the lock that followed the
		// old deadline is stale and the account serves again at once.
		if st := h.store(); st != nil {
			if err := st.Connections().ClearAllLocks(c.Request.Context(), conn.ID, time.Now()); err != nil {
				h.failed(c, "codex-reset", "The credit was spent but the lock could not be cleared", err)
				return
			}
		}
		c.JSON(http.StatusOK, out)
		return
	}
	if out.Code == "no_credit" {
		if out.Message == "" {
			out.Message = "No Codex reset credits available."
		}
		c.JSON(http.StatusConflict, out)
		return
	}
	if out.Message == "" {
		out.Message = "Codex reset credit consume returned an unexpected response."
	}
	status := out.Status
	if status < 400 || status > 499 {
		status = http.StatusBadGateway
	}
	c.JSON(status, out)
}
