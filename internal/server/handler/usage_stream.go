package handler

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/llm/stream"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/failure"
)

const (
	usageEvery = 150 * time.Millisecond
	usageBeat  = 25 * time.Second
)

// Stream answers GET /api/usage/stream: the live request list on connect, then
// one frame whenever a request starts or ends or a usage batch lands. It sends
// no all-time totals, so a frame costs a tracker read and, for a new batch, one
// small query.
func (h *Usage) Stream(c *gin.Context) {
	rctx := c.Request.Context()
	// A standard user's feed carries only their own keys, the same narrowing
	// the stats and the log take. A key list that cannot be read is not "every
	// key": the feed refuses before it opens.
	keys, ok := h.scope(c)
	if !ok {
		return
	}
	var accounts map[string]string
	if keys == nil {
		accounts = accountNames(rctx, h.store())
	}
	w := c.Writer
	sse, err := stream.NewSSE(w, stream.Options{WriteTimeout: stream.DefaultWriteTimeout})
	if err != nil {
		failure.Write(w, failure.ForPath(c.Request.URL.Path), http.StatusInternalServerError, "The feed cannot be started")
		return
	}
	every, interval := h.every, h.beat
	if every <= 0 {
		every = usageEvery
	}
	if interval <= 0 {
		interval = usageBeat
	}

	send := func(recent []usageRecent) error {
		raw, err := codec.Marshal(h.feedFrame(keys, accounts, recent))
		if err != nil {
			return err
		}
		return sse.Data(string(raw))
	}

	// The counters are read before the first frame: a change that lands while
	// it is written must still produce the next one.
	generation, flushed := h.generation(), h.flushed()
	recent, err := h.recent(rctx, keys)
	if err != nil {
		recent = []usageRecent{}
	}
	if err := send(recent); err != nil {
		return
	}

	tick, beat := time.NewTimer(every), time.NewTimer(interval)
	defer tick.Stop()
	defer beat.Stop()
	for {
		select {
		case <-rctx.Done():
			return
		case <-tick.C:
			tick.Reset(every)
			nextGeneration, nextFlushed := h.generation(), h.flushed()
			if nextGeneration == generation && nextFlushed == flushed {
				continue
			}
			if nextFlushed != flushed {
				if fresh, err := h.recent(rctx, keys); err == nil {
					recent = fresh
				}
			}
			generation, flushed = nextGeneration, nextFlushed
			if err := send(recent); err != nil {
				return
			}
		case <-beat.C:
			beat.Reset(interval)
			if err := sse.Raw([]byte(": ping\n\n")); err != nil {
				return
			}
		}
	}
}

// feedFrame is one frame of the feed. The live table names upstream accounts,
// which are the operator's, so a scoped caller's frame carries empty rows where
// the stats answer omits the table.
func (h *Usage) feedFrame(keys []string, accounts map[string]string, recent []usageRecent) gin.H {
	if keys != nil {
		return gin.H{
			"pending": gin.H{}, "activeRequests": []usageActive{}, "recentRequests": recent,
			"errorProvider": "",
		}
	}
	pending, active := h.live(accounts)
	return gin.H{
		"pending": pending, "activeRequests": active, "recentRequests": recent,
		"errorProvider": h.Inflight.ErrorProvider(),
	}
}

func (h *Usage) generation() uint64 { return h.Inflight.Generation() }

func (h *Usage) flushed() uint64 {
	if h.Flushed == nil {
		return 0
	}
	return h.Flushed()
}
