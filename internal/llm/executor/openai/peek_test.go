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

func peekReads(t *testing.T, parts ...string) (peekVerdict, string) {
	t.Helper()
	verdict, rest := peekStreamMode(context.Background(), io.NopCloser(&readsOf{parts: parts}), time.Second)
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
	verdict, got := peekReads(t, half, half, overloadedFrame)
	if want := half + half + overloadedFrame; verdict != peekClean || got != want {
		t.Fatalf("verdict %v, %d of %d bytes replayed", verdict, len(got), len(want))
	}
	// Under the bound the same refusal is still seen, so another account can serve.
	few := strings.Repeat(handshakeFrame, 2)
	if verdict, _ := peekReads(t, few, few, overloadedFrame); verdict != peekBusy {
		t.Fatalf("a refusal inside the held window was missed: %v", verdict)
	}
}

// The handshake is held whether or not another account exists: a refusal after
// the metadata frame is still the router's to fail over or retry, not a 200 the
// client reads as an empty answer.
func TestTheHandshakeIsHeldForAnyNumberOfAccounts(t *testing.T) {
	const metadata = "event: response.metadata\ndata: {\"type\":\"response.metadata\",\"metadata\":{}}\n\n"
	if verdict, _ := peekReads(t, handshakeFrame, metadata, overloadedFrame); verdict != peekBusy {
		t.Fatalf("a refusal after the handshake was missed: %v", verdict)
	}
}

// A frame end can arrive split across two reads, or be written with CRLF; the
// bound counts it either way.
func TestAFrameEndSplitAcrossReadsOrWrittenWithCRLFStillCounts(t *testing.T) {
	for name, frame := range map[string][]string{
		"whole":                      {"event: x\ndata: {}\n\n"},
		"split between the newlines": {"event: x\ndata: {}\n", "\n"},
		"crlf":                       {"event: x\r\ndata: {}\r\n\r\n"},
		"split inside a crlf":        {"event: x\r\ndata: {}\r\n\r", "\n"},
	} {
		var parts []string
		for range maxBootstrapFrames {
			parts = append(parts, frame...)
		}
		// Every frame counts, so the refusal after the bound reaches the client.
		parts = append(parts, overloadedFrame)
		want := strings.Join(parts, "")
		if verdict, got := peekReads(t, parts...); verdict != peekClean || got != want {
			t.Errorf("%s: verdict %v, %d of %d bytes", name, verdict, len(got), len(want))
		}
		// One frame fewer, and the refusal is still seen.
		if verdict, _ := peekReads(t, append(parts[:len(parts)-len(frame)-1:len(parts)-len(frame)-1], overloadedFrame)...); verdict != peekBusy {
			t.Errorf("%s: a refusal inside the bound was missed: %v", name, verdict)
		}
	}
	if n := len(frameBounds([]byte("a\n\nb\n\nc"), 0)); n != 2 {
		t.Errorf("two frames counted as %d", n)
	}
	if n := len(frameBounds([]byte("a\n\nb\n\nc"), 4)); n != 1 {
		t.Errorf("a frame already counted was counted again: %d", n)
	}
}
