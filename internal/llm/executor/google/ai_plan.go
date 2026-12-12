package google

import (
	"bytes"
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/executor"
)

const (
	// interactionsPath is the stateless per-user quota route of the Interactions
	// API, which the plan's grant is good for.
	interactionsPath = "/interactions:createPerUserQuota"
	// defaultHeadWait is how long a stream is held for an upfront error before it
	// is handed over anyway: a model that thinks for long is not a failure.
	defaultHeadWait = 15 * time.Second
)

// forbidden are the headers that could change who a request is billed to: a key,
// a project, a proof or another bearer. The plan's own token is the only credential.
var forbidden = map[string]bool{"x-goog-api-key": true, "x-goog-user-project": true, "dpop": true, "authorization": true}

// AIPlan sends a call to the Google AI Ultra plan. The translator writes the
// request as Gemini's; this makes it an Interactions request, and folds the event
// stream that comes back into Gemini chunks, so everything after it is a Gemini
// provider's. It holds no state.
type AIPlan struct {
	Default *executor.Default
	// Placeholders are the stand-in thought signatures the router writes where it
	// has no real one. They are never sent back to Google.
	Placeholders []string
	// HeadWait overrides how long a stream is held for an upfront error.
	HeadWait time.Duration
	Now      func() time.Time
}

func (a *AIPlan) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *AIPlan) headWait() time.Duration {
	if a.HeadWait > 0 {
		return a.HeadWait
	}
	return defaultHeadWait
}

// Execute sends one call. The answer is always read as a stream, whatever the
// client asked for.
func (a *AIPlan) Execute(ctx context.Context, req executor.Request) (executor.Response, error) {
	if req.Key == "" {
		return executor.Response{}, executor.ErrNoCredential
	}
	req.Stream = true
	req.URL = strings.TrimRight(req.Entry.Transport.BaseURL, "/") + interactionsPath
	req.Body = interactionsBody(req.Model, req.Body, a.Placeholders)
	req.Overrides = allowed(req.Overrides)
	req.Extra = allowedHeader(req.Extra)
	for attempt := 0; ; attempt++ {
		resp, err := a.Default.Execute(ctx, req)
		if err != nil || resp.Status < http.StatusBadRequest {
			if err != nil {
				return resp, err
			}
			return a.ready(ctx, resp, req.Model)
		}
		raw := executor.FailedBody(resp)
		if d, ok := permissionDelay(resp.Status, raw, attempt); ok {
			if werr := executor.Wait(ctx, d, a.Default.Sleep); werr != nil {
				return executor.Response{}, werr
			}
			continue
		}
		status, body := classify(resp.Status, resp.Header, raw, a.now())
		return executor.ReplyWith(resp, status, body, "application/json"), nil
	}
}

// allowed is the headers without the ones that decide who is billed.
func allowed(h map[string]string) map[string]string {
	if h == nil {
		return nil
	}
	out := make(map[string]string, len(h))
	for k, v := range h {
		if !forbidden[strings.ToLower(k)] {
			out[k] = v
		}
	}
	return out
}

func allowedHeader(h http.Header) http.Header {
	if h == nil {
		return nil
	}
	out := make(http.Header, len(h))
	for k, v := range h {
		if !forbidden[strings.ToLower(k)] {
			out[k] = v
		}
	}
	return out
}

// ready holds a stream until its first output so that an error event that comes
// before any becomes an HTTP error, then folds the stream into Gemini chunks. A
// stream that is slow to speak is handed over as it is.
func (a *AIPlan) ready(ctx context.Context, resp executor.Response, model string) (executor.Response, error) {
	if resp.Status != http.StatusOK || resp.Body == nil {
		return resp, nil
	}
	head := newHeadScan(model)
	_, rest, _ := executor.PeekUntil(ctx, resp.Body, a.headWait(), func(seen []byte) (int, bool, bool) {
		e, started := head.read(seen)
		if e.Exists() {
			return errorStatus(e), true, false
		}
		return 0, false, started
	})
	if rest == nil {
		status, body := classify(errorStatus(head.f.err), resp.Header, []byte(`{"error":`+head.f.err.Raw+`}`), a.now())
		return executor.ReplyWith(resp, status, body, "application/json"), nil
	}
	h := executor.StreamHeader(resp.Header)
	h.Del("Content-Length")
	h.Del("Content-Encoding")
	resp.Header = h
	resp.Body = newFoldReader(rest, model, "gaip-"+strconv.FormatInt(a.now().UnixMilli(), 36))
	return resp, nil
}

// headScan reads the events at the start of a stream as the bytes arrive, each
// line once: a read that adds a few bytes must not parse the whole head again.
type headScan struct {
	f      *folder
	done   int
	output bool
}

func newHeadScan(model string) *headScan { return &headScan{f: newFolder(model, "")} }

// read takes the lines of seen it has not read yet. It reports the failure the
// events carry, and whether any of them is output. A last line with no newline is
// taken once it is complete JSON, which is all a further byte could add to.
func (h *headScan) read(seen []byte) (failure gjson.Result, output bool) {
	for h.done < len(seen) && !h.f.err.Exists() {
		rest := seen[h.done:]
		line, size := rest, len(rest)
		complete := false
		if end := bytes.IndexByte(rest, '\n'); end >= 0 {
			line, size, complete = rest[:end], end+1, true
		}
		data, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:"))
		data = bytes.TrimSpace(data)
		valid := ok && len(data) > 0 && gjson.ValidBytes(data)
		if !complete && !valid {
			break
		}
		h.done += size
		if valid && len(h.f.push(gjson.ParseBytes(data))) > 0 {
			h.output = true
		}
	}
	return h.f.err, h.output
}
