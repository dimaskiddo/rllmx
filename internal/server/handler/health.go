package handler

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/gateway/health"
	"github.com/dimaskiddo/rllmx/internal/llm/stream"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/failure"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

const (
	// feedEvery is how often the latency feed looks for a change.
	feedEvery = 2 * time.Second
	// feedBeat keeps a proxy from closing an idle feed.
	feedBeat = 30 * time.Second
)

// Health answers the liveness route and the health feed. The feed's
// fields are optional: without them the liveness route still answers.
type Health struct {
	// DB reads the connections whose providers are always on the feed, so a
	// quiet provider is not mistaken for a removed one.
	DB func() *repository.Store
	// Tracker is the per-provider health table; nil answers an empty feed.
	Tracker *health.Tracker
	// Version and Commit describe the binary that answers.
	Version, Commit string
	// ShowBuild names the build in Root; the operator's switch is
	// HTTP_HEALTH_BUILD_INFO.
	ShowBuild bool
	// every and beat are the feed's cadence; zero takes the defaults.
	every, beat time.Duration
}

// NewHealth builds the handler the health route serves.
func NewHealth() *Health {
	return &Health{ShowBuild: true}
}

// Index answers 200 {"ok":true} to anyone, and no body to HEAD.
func (r *Health) Index(c *gin.Context) {
	if c.Request.Method == http.MethodHead {
		c.Header("Content-Type", "application/json")
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// Root answers the root liveness route with the build, when the operator allows
// it, so a probe outside the API prefix can tell which binary answered.
func (r *Health) Root(c *gin.Context) {
	if c.Request.Method == http.MethodHead {
		c.Header("Content-Type", "application/json")
		return
	}
	body := gin.H{"ok": true}
	if r.ShowBuild {
		body["version"], body["commit"] = r.Version, r.Commit
	}
	c.JSON(http.StatusOK, body)
}

// maxBreakerName bounds the provider and model a reset names, the same length
// the tracker keeps.
const maxBreakerName = 256

// Breakers answers GET /api/health/breakers: the models whose breaker is open or
// waiting for a trial, with no key, prompt or upstream text.
func (r *Health) Breakers(c *gin.Context) {
	list := r.Tracker.Breakers()
	if list == nil {
		list = []health.Breaker{}
	}
	c.JSON(http.StatusOK, gin.H{"breakers": list})
}

// ResetBreaker answers POST /api/health/breakers/reset: it closes one model's
// breaker so the next request tries it again. The route is an admin's.
func (r *Health) ResetBreaker(c *gin.Context) {
	var in struct {
		Provider string `json:"provider"`
		Model    string `json:"model"`
	}
	if err := bindJSONCapped(c, &in, 1<<10); err != nil || in.Provider == "" || in.Model == "" ||
		len(in.Provider) > maxBreakerName || len(in.Model) > maxBreakerName {
		flat(c, http.StatusBadRequest, "provider and model are required")
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "cleared": r.Tracker.Reset(in.Provider, in.Model)})
}

// LatencyStream answers GET /api/health/latency-stream: the health table as it
// is, then again whenever it changes, with a comment every 30 s so a proxy
// keeps the connection open. Unlike the rest of the API it has no write
// deadline; the writer's own timeout bounds a client that stopped reading.
func (r *Health) LatencyStream(c *gin.Context) {
	rctx := c.Request.Context()
	w := c.Writer
	sse, err := stream.NewSSE(w, stream.Options{WriteTimeout: stream.DefaultWriteTimeout})
	if err != nil {
		failure.Write(w, failure.ForPath(c.Request.URL.Path), http.StatusInternalServerError, "The feed cannot be started")
		return
	}
	seeds := r.seeds(rctx)
	every, interval := r.every, r.beat
	if every <= 0 {
		every = feedEvery
	}
	if interval <= 0 {
		interval = feedBeat
	}
	tick, beat := time.NewTimer(every), time.NewTimer(interval)
	defer tick.Stop()
	defer beat.Stop()
	last := ""
	for {
		payload := r.payload(seeds)
		// The first frame is sent at once, and after that only a change: a feed
		// that repeats itself every two seconds is noise.
		if payload != last {
			if err := sse.Data(payload); err != nil {
				return
			}
			last = payload
		}
		select {
		case <-rctx.Done():
			return
		case <-tick.C:
			tick.Reset(every)
		case <-beat.C:
			beat.Reset(interval)
			if err := sse.Raw([]byte(": keepalive\n\n")); err != nil {
				return
			}
		}
	}
}

// seeds names the providers with an active connection.
func (r *Health) seeds(ctx context.Context) []string {
	st := storeOf(r.DB)
	if st == nil {
		return nil
	}
	active := true
	conns, err := st.Connections().List(ctx, repository.ConnFilter{IsActive: &active})
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(conns))
	for _, c := range conns {
		if c.Provider != "" && !seen[c.Provider] {
			seen[c.Provider] = true
			out = append(out, c.Provider)
		}
	}
	return out
}

// payload is the feed frame. encoding/json sorts the map, so an unchanged table
// is the same bytes and is not sent twice.
func (r *Health) payload(seeds []string) string {
	states := map[string]health.State{}
	if r.Tracker != nil {
		states = r.Tracker.Snapshot()
	}
	for _, p := range seeds {
		if _, ok := states[p]; !ok {
			states[p] = health.State{CircuitState: health.Closed}
		}
	}
	body, err := codec.Marshal(gin.H{"providers": states})
	if err != nil {
		return "{}"
	}
	return string(body)
}
