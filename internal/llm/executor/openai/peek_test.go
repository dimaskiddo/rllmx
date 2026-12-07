package openai

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

const handshakeFrame = "event: response.in_progress\ndata: {\"type\":\"response.in_progress\"}\n\n"

const overloadedFrame = "event: error\ndata: {\"error\":{\"type\":\"server_is_overloaded\"}}\n\n"

// readsOf returns each part as the result of one Read.
type readsOf struct{ parts []string }

func (r *readsOf) Read(p []byte) (int, error) {
	if len(r.parts) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.parts[0])
	r.parts[0] = r.parts[0][n:]
	if r.parts[0] == "" {
		r.parts = r.parts[1:]
	}
	return n, nil
}

func peekReads(t *testing.T, eager bool, parts ...string) (peekVerdict, string) {
	t.Helper()
	verdict, rest := peekStreamMode(context.Background(), io.NopCloser(&readsOf{parts: parts}), time.Second, eager)
	if rest == nil {
		return verdict, ""
	}
	got, _ := io.ReadAll(rest)
	return verdict, string(got)
}

// Several handshake frames can arrive in one read, and each one counts toward
// the bound: after it the stream is committed and a later refusal is the
// client's to read.
func TestEveryHandshakeFrameOfOneReadCountsTowardTheBound(t *testing.T) {
	half := strings.Repeat(handshakeFrame, maxBootstrapFrames/2+1)
	verdict, got := peekReads(t, false, half, half, overloadedFrame)
	if want := half + half + overloadedFrame; verdict != peekClean || got != want {
		t.Fatalf("verdict %v, %d of %d bytes replayed", verdict, len(got), len(want))
	}
	// Under the bound the same refusal is still seen, so another account can serve.
	few := strings.Repeat(handshakeFrame, 2)
	if verdict, _ := peekReads(t, false, few, few, overloadedFrame); verdict != peekBusy {
		t.Fatalf("a refusal inside the held window was missed: %v", verdict)
	}
}

func TestAnEagerPeekCommitsAtTheFirstFrame(t *testing.T) {
	verdict, got := peekReads(t, true, handshakeFrame, overloadedFrame)
	if want := handshakeFrame + overloadedFrame; verdict != peekClean || got != want {
		t.Fatalf("verdict %v, %q", verdict, got)
	}
}
