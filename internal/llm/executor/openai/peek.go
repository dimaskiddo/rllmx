package openai

import (
	"bytes"
	"context"
	"io"
	"strings"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/executor"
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
)

// maxBootstrapFrames bounds how many handshake frames are held before the stream
// is committed, so a provider that keeps talking without producing anything is
// not held forever.
const maxBootstrapFrames = 16

// peekStreamMode reads the start of a stream answer. A busy or full verdict
// means the body is closed and nothing is to be replayed; a clean one returns a
// body that yields every byte again. Eager mode commits at the first frame that
// carries anything at all: with no other account to fail over to, holding the
// stream buys nothing and only delays the client.
func peekStreamMode(ctx context.Context, body io.ReadCloser, idle time.Duration, eager bool) (peekVerdict, io.ReadCloser) {
	var scan peekScan
	verdict := peekClean
	done, frames := 0, 0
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
		// Every frame boundary that ends in this read is one held handshake frame.
		if n := frameEnds(seen, prev); n > 0 {
			frames += n
			if eager || frames >= maxBootstrapFrames {
				return 0, false, true
			}
		}
		return 0, false, false
	})
	return verdict, rest
}

// frameEnds counts the blank lines that close an event and end at or after from,
// whether the stream writes them as LF or CRLF. It starts a few bytes back, so a
// boundary split across two reads is counted once, in the read that completes it.
func frameEnds(seen []byte, from int) int {
	start := max(from-3, 0)
	n := 0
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
				n++
			}
			i = j
		}
	}
	return n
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
	for _, set := range [][][]byte{peekRetry, peekCapacity, peekOutput} {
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
