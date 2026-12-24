package handler

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/access/quota"
	"github.com/dimaskiddo/rllmx/internal/gateway/pipeline"
	"github.com/dimaskiddo/rllmx/internal/llm/stream"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"

	"github.com/dimaskiddo/rllmx/internal/platform/failure"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/server"
)

// Chat serves the client chat endpoints through the pipeline.
type Chat struct {
	// Pipe returns the pipeline, building it on first use. It fails while the
	// stores are not open.
	Pipe func() (*pipeline.Pipeline, error)
	Log  redactor.Log
	// Standing reads a key's budget standing so its answer can carry the
	// rate-limit headers a Claude client watches. Nil, or a read that fails,
	// leaves them off: they are a courtesy, never a reason to refuse.
	Standing func(ctx context.Context, keyID string) (quota.Standings, error)
}

// Serve answers a chat call in whatever format its path names: OpenAI, Claude,
// Responses, Gemini or Ollama.
func (h *Chat) Serve(c *gin.Context) {
	r := c.Request
	w := c.Writer
	format := failure.ForPath(r.URL.Path)

	caller, ok := server.CallerFrom(c)
	if !ok {
		failure.Write(w, format, http.StatusUnauthorized, "API key required")
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		failure.Write(w, format, failure.ReadStatus(err), "")
		return
	}
	p, err := h.Pipe()
	if err != nil || p == nil {
		if err != nil && h.Log != nil {
			h.Log.Warnf("chat: pipeline unavailable: %v", err)
		}
		failure.Write(w, format, http.StatusServiceUnavailable, "")
		return
	}

	h.rateLimitHeaders(c, caller)
	opts := stream.Options{WriteTimeout: stream.DefaultWriteTimeout, Log: h.Log}
	setHeader := func(answer http.Header) {
		for name, vals := range answer {
			c.Writer.Header()[name] = append([]string(nil), vals...)
		}
	}
	open := func(answer http.Header) (stream.Client, error) {
		setHeader(answer)
		return stream.NewSSE(c.Writer, opts)
	}
	if f, _ := translate.Detect(r.URL.Path); f == translate.FormatOllama {
		open = func(answer http.Header) (stream.Client, error) {
			setHeader(answer)
			return stream.NewNDJSON(c.Writer, opts)
		}
	}
	out := p.Handle(r.Context(), pipeline.Input{
		Path: r.URL.Path, Body: body, Caller: caller,
		RequestID: server.RequestIDFrom(c), UserAgent: r.UserAgent(), Header: pipeline.PickHeaders(r.Header),
		AcceptJSON: wantsJSON(r.Header.Get("Accept")),
		Cache:      cacheMode(r.Header.Get(pipeline.CacheHeader)),
		Settle:     settleOf(c),
	}, open)
	if out.Streamed || out.Status == failure.StatusClientClosed {
		return
	}
	writeAnswer(c.Writer, out)
}

// settleOf is how the pipeline reports what a request used to the admission that
// reserved it; nil when the request holds none.
func settleOf(c *gin.Context) func(int64) {
	f, _ := server.SettleFrom(c)
	return f
}

// rateLimitHeaders puts the key's standing on the response before the pipeline
// runs, because a stream commits its headers with its first frame. A key with no
// budget gets none: there is nothing true to say.
func (h *Chat) rateLimitHeaders(c *gin.Context, caller identity.Caller) {
	if h.Standing == nil || caller.ID == "" || caller.Anonymous {
		return
	}
	s, err := h.Standing(c.Request.Context(), caller.ID)
	if err != nil || (!s.Day.Limited && !s.Month.Limited && !s.Total.Limited) {
		return
	}
	tight := s.Day
	if s.Month.Percent > tight.Percent {
		tight = s.Month
	}
	for name, vals := range failure.RateLimitHeaders(tight.Percent >= 100, tight.ResetsAt) {
		c.Header(name, vals[0])
	}
}

// writeAnswer sends a buffered answer straight through the response writer, so
// no second copy of up to 64 MiB is kept for the life of the request.
func writeAnswer(w http.ResponseWriter, out pipeline.Output) {
	c := w.Header()
	for k, v := range out.Header {
		c[k] = v
	}
	w.WriteHeader(out.Status)
	_, _ = w.Write(out.Body)
}

// cacheMode reads the client's X-Rllm-Cache wish. Only "use" and "bypass" mean
// anything; every other value is no wish.
func cacheMode(v string) string {
	switch m := strings.ToLower(strings.TrimSpace(v)); m {
	case "use", "bypass":
		return m
	}
	return ""
}

// wantsJSON is true for an Accept header that names JSON and not an event stream.
func wantsJSON(accept string) bool {
	return strings.Contains(accept, "application/json") && !strings.Contains(accept, "text/event-stream")
}

// CountTokens answers POST /v1/messages/count_tokens with a local estimate. It
// makes no upstream call and leaves no usage row.
func (h *Chat) CountTokens(c *gin.Context) {
	r := c.Request
	w := c.Writer
	format := failure.ForPath(r.URL.Path)
	caller, ok := server.CallerFrom(c)
	if !ok {
		failure.Write(w, format, http.StatusUnauthorized, "API key required")
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		failure.Write(w, format, failure.ReadStatus(err), "")
		return
	}
	codec, ok := translate.Lookup(translate.FormatClaude)
	if !ok {
		failure.Write(w, format, http.StatusInternalServerError, "")
		return
	}
	req, err := codec.ReadRequest(body, translate.NewCtx(translate.FormatClaude, translate.FormatClaude))
	if err != nil {
		failure.Write(w, format, http.StatusBadRequest, "Invalid request body")
		return
	}
	// A key that may not call the model hears so here too: this route spends
	// nothing, but it names a model, so it must not confirm one the key may not
	// use.
	if caller.Restricted {
		p, err := h.Pipe()
		if err != nil || p == nil {
			failure.Write(w, format, http.StatusServiceUnavailable, "")
			return
		}
		if !p.Allows(r.Context(), caller, req.Model) {
			failure.Write(w, format, http.StatusForbidden, failure.NotAllowed(req.Model))
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"input_tokens":` + strconv.FormatInt(translate.CountTokens(req), 10) + `}`))
}
