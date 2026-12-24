package pipeline

import (
	"bytes"
	"context"
	"crypto/sha256"
	"net/http"
	"strconv"

	"github.com/dimaskiddo/rllmx/internal/gateway/toolloop"
	"github.com/dimaskiddo/rllmx/internal/store/document"
)

// The modes of the tool-loop setting.
const (
	loopOff   = "off"
	loopNudge = "nudge"
	loopBlock = "block"
)

// maxLoopArgs is the most bytes of one call's arguments that are read to tell
// two calls apart. A call with more is never part of a loop: it is rare, and
// reading it would make the check cost what the request does.
const maxLoopArgs = 16 << 10

// loopMessage is what a blocked client is told. It names no call and no
// argument, because the client already has both.
const loopMessage = "The same tool call was repeated without progress. Change the approach or ask the user."

// loopMode reads the setting. A row that never stored it refuses; any value but
// the two active ones is off, so a typo or a failed read leaves a request alone.
func loopMode(doc document.Doc) string {
	switch v := doc.Str("toolLoopMode", loopBlock); v {
	case loopNudge, loopBlock:
		return v
	}
	return loopOff
}

// toolLoop looks for an agent stuck in a loop of tool calls on the canonical
// request, so every client format is covered by one check. In block mode it
// answers before anything outbound happens; in nudge mode it adds one fixed
// sentence to the system prompt. Anything it cannot read lets the request
// through unchanged. ok is false when the request is already answered.
func (c *call) toolLoop(ctx context.Context) (Output, bool) {
	if c.in.Internal || c.p == nil || c.p.d.Settings == nil || c.req == nil || len(c.req.Messages) == 0 {
		return Output{}, true
	}
	doc, err := c.p.d.Settings.Effective(ctx)
	if err != nil {
		return Output{}, true
	}
	mode := loopMode(doc)
	if mode == loopOff {
		return Output{}, true
	}
	found, ok := toolloop.Detect(c.req.Messages, signCall)
	if !ok {
		return Output{}, true
	}
	c.loopNote = " · LOOP " + mode + " " + found.Kind + "×" + strconv.Itoa(found.Count)
	if m := c.p.d.LoopMeter; m != nil {
		m.ToolLoop(mode, found.Kind)
	}
	if mode == loopBlock {
		if c.p.d.Log != nil {
			c.p.d.Log.Infof("id=%s TOOL-LOOP block %s×%d", logName(c.in.RequestID), found.Kind, found.Count)
		}
		return c.fail(http.StatusBadRequest, "invalid_request", loopMessage), false
	}
	c.loopNudged = true
	c.applyLoopNote()
	return Output{}, true
}

// applyLoopNote puts the nudge into the request in hand. A combo member's
// request is read again from the client's body, so this runs for each.
func (c *call) applyLoopNote() {
	if c.loopNudged && c.req != nil {
		c.req.AppendSystem(toolloop.Note)
	}
}

// signCall hashes one call by its tool name, its arguments in canonical form
// (keys sorted, numbers as sent) and whether its result failed. Nothing but the
// hash leaves this function.
func signCall(name, arguments string, failed bool) ([32]byte, bool) {
	if len(arguments) > maxLoopArgs {
		return [32]byte{}, false
	}
	canon, ok := canonicalArgs([]byte(arguments))
	if !ok {
		return [32]byte{}, false
	}
	h := sha256.New()
	h.Write([]byte(name))
	h.Write([]byte{0})
	h.Write(canon)
	if failed {
		h.Write([]byte{0, 1})
	}
	var sum [32]byte
	h.Sum(sum[:0])
	return sum, true
}

// canonicalArgs is a call's arguments with the same meaning and the same bytes
// however the client spelled them. Empty arguments are an empty object. Text that
// is not one JSON object, or repeats a key, is refused: it has no single meaning.
func canonicalArgs(raw []byte) ([]byte, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return []byte("{}"), true
	}
	return canonicalObject(raw, false)
}
