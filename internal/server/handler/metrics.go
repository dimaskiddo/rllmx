package handler

import (
	"crypto/subtle"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/gateway/health"
	"github.com/dimaskiddo/rllmx/internal/gateway/metrics"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// metricsType is the OpenMetrics 1.0 media type.
const metricsType = "application/openmetrics-text; version=1.0.0; charset=utf-8"

// Metrics answers GET /metrics: the counters in OpenMetrics text,
// behind a bearer token or an HTTP Basic pair.
type Metrics struct {
	Reg      *metrics.Registry
	Token    string
	Username string
	Password string
	Inflight *health.Inflight
	DB       func() *repository.Store
	Users    *auth.Users
	// Version and Commit identify the running build.
	Version, Commit string
	Trust           server.Trust
	// Limiter counts refused attempts, so a Basic password cannot be guessed at
	// line rate. nil skips the count.
	Limiter *auth.Limiter
	// Queued reads how many requests wait in a key's line; nil reads zero.
	Queued func() int64
	// Now is the clock the limiter reads.
	Now func() time.Time
}

// Index answers the scrape. It writes the body itself: the answer can hold
// thousands of lines and is streamed rather than built in memory.
func (h *Metrics) Index(c *gin.Context) {
	r := c.Request
	now := time.Now
	if h.Now != nil {
		now = h.Now
	}
	// Its own key: a scrape that succeeds must not clear a password guesser's
	// failures, and a bad scrape must not lock the admin's sign-in.
	key := "metrics:" + auth.Key(h.Trust.ClientAddr(r))
	if h.Limiter != nil {
		if wait := h.Limiter.Locked(key, now()); wait > 0 {
			tooMany(c, wait)
			return
		}
	}
	if !h.allowed(r) {
		if h.Limiter != nil {
			h.Limiter.Fail(key, now())
		}
		if h.Username != "" {
			c.Header("WWW-Authenticate", `Basic realm="rllmx metrics"`)
		}
		flat(c, http.StatusUnauthorized, "Unauthorized")
		return
	}
	if h.Limiter != nil {
		h.Limiter.Succeed(key)
	}

	w := c.Writer
	w.Header().Set("Content-Type", metricsType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	h.write(w, r)
}

// allowed accepts the configured bearer token or Basic pair. An unset method is
// not accepted, and both halves of a pair are always compared, so the timing
// never says which was wrong.
func (h *Metrics) allowed(r *http.Request) bool {
	if h.Token != "" {
		if got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok &&
			subtle.ConstantTimeCompare([]byte(got), []byte(h.Token)) == 1 {
			return true
		}
	}
	if h.Username != "" {
		user, pass, ok := r.BasicAuth()
		if ok {
			u := subtle.ConstantTimeCompare([]byte(user), []byte(h.Username)) == 1
			p := subtle.ConstantTimeCompare([]byte(pass), []byte(h.Password)) == 1
			return u && p
		}
	}
	return false
}

// write streams the body. The handler has already written the status, so a
// failed write ends the answer and nothing else can be said.
func (h *Metrics) write(w http.ResponseWriter, r *http.Request) {
	_ = h.Reg.Write(w, h.info(r))
}

// info reads the live names and the in-flight table. A failed read leaves that
// family out; the scrape still answers.
func (h *Metrics) info(r *http.Request) metrics.Info {
	ctx := r.Context()
	out := metrics.Info{Version: h.Version, Commit: h.Commit}
	if h.Queued != nil {
		out.Queued = h.Queued()
	}
	if h.Inflight != nil {
		for _, a := range h.Inflight.Active() {
			out.Inflight = append(out.Inflight, metrics.Active{
				Provider: a.Provider, Model: a.Model, Connection: a.ConnectionID, Count: a.Count,
			})
		}
	}
	st := storeOf(h.DB)
	users := map[string]string{}
	if h.Users != nil {
		owners, _ := h.Users.Owners(ctx)
		names := map[string]string{}
		for _, u := range h.Users.All(ctx) {
			names[u.ID] = u.Username
		}
		for id, user := range owners {
			users[id] = names[user]
		}
	}
	for id, k := range keyNames(ctx, st) {
		out.Keys = append(out.Keys, metrics.KeyInfo{ID: id, Name: k.name, User: users[id]})
	}
	if st != nil {
		if rows, err := st.Connections().List(ctx, repository.ConnFilter{}); err == nil {
			for _, row := range rows {
				out.Accounts = append(out.Accounts, metrics.AccountInfo{
					ID: row.ID, Provider: row.Provider, Name: connectionAccount(row),
				})
			}
		}
	}
	return out
}
