package handler

import (
	"maps"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/llm/stream"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/failure"
	"github.com/dimaskiddo/rllmx/internal/platform/logbook"
)

const (
	// logEvery is how often the stream looks for new lines. A batch is what was
	// written since the last look.
	logEvery = 150 * time.Millisecond
	// logBeat keeps a proxy from closing an idle stream.
	logBeat = 25 * time.Second
)

// Logs serves the Console Log: the ring the redacting logger already
// filled. It is not a second logging path, so nothing here captures output.
type Logs struct {
	Book *logbook.Book
	// every and beat are the stream's cadence; zero takes the defaults.
	every, beat time.Duration
}

// List answers GET /api/translator/console-logs.
func (h *Logs) List(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	// One read, so the lines and the generation they belong to cannot differ.
	logs, generation := h.Book.Snapshot()
	c.JSON(http.StatusOK, gin.H{
		"success": true, "logs": logs, "generation": generation,
	})
}

// Clear answers DELETE /api/translator/console-logs.
func (h *Logs) Clear(c *gin.Context) {
	if h.Book != nil {
		h.Book.Clear()
	}
	c.JSON(http.StatusOK, gin.H{"success": true})
}

// Stream answers GET /api/translator/console-logs/stream: the ring on connect,
// a batched frame when lines arrive, a clear frame when the ring is emptied, and
// a comment every 25 s. It has no write deadline; the writer's own timeout
// bounds a client that stopped reading.
func (h *Logs) Stream(c *gin.Context) {
	rctx := c.Request.Context()
	w := c.Writer
	sse, err := stream.NewSSE(w, stream.Options{WriteTimeout: stream.DefaultWriteTimeout})
	if err != nil {
		failure.Write(w, failure.ForPath(c.Request.URL.Path), http.StatusInternalServerError, "The feed cannot be started")
		return
	}
	lines, gen := h.snapshot()
	if err := h.frame(sse, "init", gin.H{"logs": lines}); err != nil {
		return
	}
	seq := int64(0)
	if n := len(lines); n > 0 {
		seq = lines[n-1].Seq
	}
	every, interval := h.every, h.beat
	if every <= 0 {
		every = logEvery
	}
	if interval <= 0 {
		interval = logBeat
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
			fresh, g := h.since(seq, gen)
			if g != gen {
				if err := h.frame(sse, "clear", nil); err != nil {
					return
				}
				gen = g
			}
			if len(fresh) == 0 {
				continue
			}
			if err := h.frame(sse, "lines", gin.H{"lines": fresh}); err != nil {
				return
			}
			seq = fresh[len(fresh)-1].Seq
		case <-beat.C:
			beat.Reset(interval)
			if err := sse.Raw([]byte(": ping\n\n")); err != nil {
				return
			}
		}
	}
}

func (h *Logs) snapshot() ([]logbook.Entry, int64) {
	if h.Book == nil {
		return []logbook.Entry{}, 0
	}
	return h.Book.Snapshot()
}

func (h *Logs) since(seq, gen int64) ([]logbook.Entry, int64) {
	if h.Book == nil {
		return []logbook.Entry{}, gen
	}
	return h.Book.Since(seq, gen)
}

// frame writes one typed frame. The client switches on type, so a clear and a
// batch need no separate event name.
func (h *Logs) frame(sse *stream.SSE, typ string, fields gin.H) error {
	body := gin.H{"type": typ}
	maps.Copy(body, fields)
	raw, err := codec.Marshal(body)
	if err != nil {
		return err
	}
	return sse.Data(string(raw))
}
