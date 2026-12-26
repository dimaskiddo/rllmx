package openai

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/platform/file"
)

// Strings that mark an error event inside a stream. A retry one means the
// upstream refused before it produced anything, so another account may serve it;
// a capacity one means this model is full for everybody.
var (
	peekRetry    = patterns("server_is_overloaded", "service_unavailable_error", `"rate_limit_error"`, `"rate_limit_exceeded"`)
	peekCapacity = patterns("selected model is at capacity", "model_at_capacity")
	// peekOutput marks real output: from here on nothing is retried.
	peekOutput = patterns(
		"event: response.output_text.delta", "event: response.function_call_arguments.delta",
		`"type":"response.output_text.delta"`, `"type":"response.function_call_arguments.delta"`,
	)
	// peekRejectedError marks a reasoning blob the backend refused as not its own.
	peekRejectedError = patterns("invalid_encrypted_content", "could not be verified", "could not be decrypted", "was not issued to this caller")
)

// patterns returns the lower-case byte form the scan searches for.
func patterns(s ...string) [][]byte {
	out := make([][]byte, len(s))
	for i, v := range s {
		out[i] = []byte(strings.ToLower(v))
	}
	return out
}

type peekVerdict int

const (
	peekClean peekVerdict = iota
	// peekBusy is an error before any output: the account may be tried again, or
	// another account may serve it.
	peekBusy
	peekFull
	// peekRejected is an encrypted reasoning blob the backend will not take:
	// the caller may resend once without those items.
	peekRejected
)

// maxBootstrapFrames bounds how many handshake frames are held before the stream
// is committed, so a provider that keeps talking without producing anything is
// not held forever.
const maxBootstrapFrames = 16

// bootstrapMaxWait bounds the whole hold: queue keepalives carry no output and
// must not count toward the frame limit, so time is the bound instead.
const bootstrapMaxWait = 4 * time.Minute

// peekStreamMode reads the start of a stream answer. A busy or full verdict
// means the body is closed and nothing is to be replayed; a clean one returns a
// body that yields every byte again.
func peekStreamMode(ctx context.Context, body io.ReadCloser, idle time.Duration) (peekVerdict, io.ReadCloser) {
	return peekStreamModeUntil(ctx, body, idle, bootstrapMaxWait)
}

// peekStreamModeUntil is peekStreamMode with an explicit hold deadline.
func peekStreamModeUntil(ctx context.Context, body io.ReadCloser, idle, hold time.Duration) (peekVerdict, io.ReadCloser) {
	var scan peekScan
	verdict := peekClean
	done, frames, start, framePos := 0, 0, time.Now(), 0
	_, rest, _ := executor.PeekUntil(ctx, body, idle, func(seen []byte) (int, bool, bool) {
		chunk := seen[done:]
		prev := done
		done = len(seen)
		v, output := scan.add(chunk)
		if v != peekClean {
			verdict = v
			return 0, true, false
		}
		if output {
			return 0, false, true
		}
		// A held handshake frame ends at each boundary: LF or CRLF. Comment and
		// keepalive frames are queue heartbeats, so only time bounds them.
		for _, end := range frameBounds(seen, prev) {
			if !isHeartbeatFrame(seen[framePos:end]) {
				frames++
			}
			framePos = end
			if frames >= maxBootstrapFrames {
				return 0, false, true
			}
		}
		if hold > 0 && time.Since(start) > hold {
			return 0, false, true
		}
		return 0, false, false
	})
	return verdict, rest
}

// frameBounds returns the indexes just past each blank line that closes an event
// and ends at or after from, whether the stream writes LF or CRLF.
func frameBounds(seen []byte, from int) []int {
	start := max(from-3, 0)
	var out []int
	for i := start; i < len(seen); i++ {
		if seen[i] != '\n' {
			continue
		}
		j := i + 1
		if j < len(seen) && seen[j] == '\r' {
			j++
		}
		if j < len(seen) && seen[j] == '\n' {
			if j >= from {
				out = append(out, j+1)
			}
			i = j
		}
	}
	return out
}

// isHeartbeatFrame reports a frame that carries no output: every line is a
// comment (starts with ":") or a keepalive event/data line.
func isHeartbeatFrame(b []byte) bool {
	sawLine := false
	for len(b) > 0 {
		var line []byte
		line, b, _ = bytes.Cut(b, []byte("\n"))
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		sawLine = true
		switch {
		case line[0] == ':':
		case bytes.HasPrefix(line, []byte("event:")):
			if string(bytes.TrimSpace(line[len("event:"):])) != "keepalive" {
				return false
			}
		case bytes.HasPrefix(line, []byte("data:")):
			if !bytes.Contains(bytes.ToLower(line[len("data:"):]), []byte("keepalive")) {
				return false
			}
		default:
			return false
		}
	}
	return sawLine
}

// peekScan looks for an error event that comes before any output, lowercasing
// only the bytes it has not seen. A string that straddles two reads is found
// because each search starts a pattern's length before the new bytes.
type peekScan struct {
	low []byte
}

// longestPeek is the longest string add searches for.
var longestPeek = func() int {
	n := 0
	for _, set := range [][][]byte{peekRetry, peekCapacity, peekOutput, peekRejectedError} {
		for _, s := range set {
			n = max(n, len(s))
		}
	}
	return n
}()

// add takes the next bytes and reports a busy or full verdict, or that real
// output has started. Once a scan reports output or a verdict the caller stops.
func (s *peekScan) add(chunk []byte) (verdict peekVerdict, output bool) {
	from := max(len(s.low)-longestPeek+1, 0)
	for _, c := range chunk {
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		s.low = append(s.low, c)
	}
	window := s.low[from:]
	out := firstIndex(window, peekOutput)
	if i := firstIndex(window, peekRejectedError); i >= 0 && (out < 0 || i < out) {
		return peekRejected, false
	}
	if i := firstIndex(window, peekCapacity); i >= 0 && (out < 0 || i < out) {
		return peekFull, false
	}
	if i := firstIndex(window, peekRetry); i >= 0 && (out < 0 || i < out) {
		return peekBusy, false
	}
	return peekClean, out >= 0
}

// firstIndex is the lowest position of any pattern in b, or -1.
func firstIndex(b []byte, patterns [][]byte) int {
	best := -1
	for _, p := range patterns {
		if i := bytes.Index(b, p); i >= 0 && (best < 0 || i < best) {
			best = i
		}
	}
	return best
}

// streamFields start the first line of an event stream; a bare colon is a comment.
var streamFields = patterns("event:", "data:", "id:", "retry:", ":")

// byteOrderMark may lead a body, and the stream reader skips it.
var byteOrderMark = []byte("\ufeff")

const (
	maxBlankStart = 4 << 10
	maxUntyped    = 64 << 20
	quietMessage  = "The upstream did not start answering in time"
)

// startType reads the type off the first bytes of a body. decided is false while
// they could still become a stream; a page is decided with no type.
func startType(seen []byte) (kind string, decided bool) {
	if len(seen) < len(byteOrderMark) && bytes.HasPrefix(byteOrderMark, seen) {
		return "", false
	}
	start := bytes.TrimLeft(bytes.TrimPrefix(seen, byteOrderMark), " \t\r\n")
	if len(start) == 0 {
		return "", len(seen) >= maxBlankStart
	}
	if start[0] == '{' || start[0] == '[' {
		return "application/json", true
	}
	for _, f := range streamFields {
		if bytes.HasPrefix(start, f) {
			return "text/event-stream", true
		}
		if bytes.HasPrefix(f, start) {
			return "", false
		}
	}
	return "", true
}

// nameType fills in the type the backend often leaves off a 2xx, from how the
// body starts. A page or an empty body stays unnamed, so it is refused and never
// read as a stream with nothing in it. No type is guessed from silence: past
// wait the answer is a 504. idle bounds each later silence of a body that is no
// stream. A verdict other than clean means the body is closed.
func nameType(ctx context.Context, resp executor.Response, wait, idle time.Duration) (executor.Response, peekVerdict, error) {
	look := ctx
	if wait > 0 {
		var cancel context.CancelFunc
		look, cancel = context.WithTimeout(ctx, wait)
		defer cancel()
	}
	kind, decided := "", false
	_, rest, seen := executor.PeekUntil(look, resp.Body, 0, func(seen []byte) (int, bool, bool) {
		kind, decided = startType(seen)
		return 0, false, decided
	})
	resp.Body = rest
	switch {
	case !decided && look.Err() != nil:
		_ = rest.Close()
		if err := ctx.Err(); err != nil {
			return resp, peekClean, err
		}
		return quietResponse(), peekClean, nil
	case !decided:
		// The body ended here: its error, if any, follows the bytes already read.
		_, err := io.Copy(io.Discard, rest)
		_ = rest.Close()
		resp.Body = io.NopCloser(bytes.NewReader(seen))
		return resp, peekClean, err
	case kind == "application/json":
		return nameJSON(ctx, resp, idle)
	case kind != "":
		resp.Header = executor.StreamHeader(resp.Header)
		return resp, peekClean, nil
	}
	page := &idleReader{body: rest, idle: idle}
	raw := file.ReadUpTo(page, executor.MaxErrorBody)
	_ = rest.Close()
	if err := ctx.Err(); err != nil {
		return resp, peekClean, err
	}
	if page.quiet.Load() && len(bytes.TrimSpace(raw)) == 0 {
		return quietResponse(), peekClean, nil
	}
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	return resp, peekClean, nil
}

// idleReader closes its body when one read stays silent past idle, which ends
// that read. Zero is no bound.
type idleReader struct {
	body  io.ReadCloser
	idle  time.Duration
	quiet atomic.Bool
}

func (r *idleReader) Read(b []byte) (int, error) {
	if r.idle > 0 {
		t := time.AfterFunc(r.idle, func() {
			r.quiet.Store(true)
			_ = r.body.Close()
		})
		defer t.Stop()
	}
	return r.body.Read(b)
}

// nameJSON names a whole Responses object JSON. Anything else, such as an error
// object under the 200, stays unnamed or gets the verdict its text carries.
func nameJSON(ctx context.Context, resp executor.Response, idle time.Duration) (executor.Response, peekVerdict, error) {
	body := &idleReader{body: resp.Body, idle: idle}
	raw, err := file.ReadCapped(body, maxUntyped)
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	valid := gjson.ValidBytes(raw)
	switch {
	case ctx.Err() != nil:
		return resp, peekClean, ctx.Err()
	case errors.Is(err, file.ErrTooLarge):
		// Refused for its size, which is not the account's fault.
		return resp, peekClean, nil
	case body.quiet.Load() && !valid:
		return quietResponse(), peekClean, nil
	case err != nil && !valid:
		return resp, peekClean, err
	}
	if valid && answersJSON(raw) {
		resp.Header = resp.Header.Clone()
		resp.Header.Set("Content-Type", "application/json")
		return resp, peekClean, nil
	}
	var scan peekScan
	verdict, _ := scan.add(raw)
	return resp, verdict, nil
}

// answersJSON reports a Responses object that holds an answer, not a failure.
func answersJSON(raw []byte) bool {
	switch gjson.GetBytes(raw, "status").String() {
	case "failed", "cancelled":
		return false
	}
	return gjson.GetBytes(raw, "error").Type == gjson.Null && gjson.GetBytes(raw, "output").IsArray()
}

// quietResponse is the 504 for an answer whose headers came and whose body did not.
func quietResponse() executor.Response {
	resp := failureResponse(quietMessage)
	resp.Status = http.StatusGatewayTimeout
	return resp
}
