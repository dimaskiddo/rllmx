package zed

import (
	"bytes"
	"errors"
	"io"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/llm/stream"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

// maxEnvelopeMessage bounds the upstream's own words in an error frame.
const maxEnvelopeMessage = 512

// envelope unwraps the hosted service's answer. Each line is one JSON object
// holding the provider's chunk under event, or a status that ends the turn.
// The adapter hands the pipeline the inner chunks as server-sent events, the
// framing every codec reads.
type envelope struct {
	src  *stream.Lines
	body io.Closer
	out  bytes.Buffer
	done bool
	// err is how the read ended when it was not a clean end, so a dropped
	// connection is not taken for a finished turn.
	err error
}

func newEnvelope(body io.ReadCloser) *envelope {
	return &envelope{src: stream.NewLines(body), body: body}
}

func (e *envelope) Read(p []byte) (int, error) {
	for e.out.Len() == 0 {
		if e.done {
			if e.err != nil {
				return 0, e.err
			}
			return 0, io.EOF
		}
		e.step()
	}
	return e.out.Read(p)
}

func (e *envelope) Close() error { return e.body.Close() }

// step reads one line and writes what the pipeline should see.
func (e *envelope) step() {
	ev, err := e.src.Next()
	switch {
	case errors.Is(err, io.EOF):
		e.done = true
		return
	case errors.Is(err, stream.ErrEventTooLarge):
		e.fail("the upstream sent an event that is too large")
		return
	case err != nil:
		e.done, e.err = true, err
		return
	}
	if !gjson.ValidBytes(ev.Data) {
		return
	}
	g := gjson.ParseBytes(ev.Data)
	if inner := g.Get("event"); inner.Exists() && inner.Type != gjson.Null {
		e.frame(inner.Raw)
		return
	}
	if st := g.Get("status"); st.Exists() {
		e.status(st)
		return
	}
	e.frame(g.Raw)
}

// status ends the turn, or reports the failure the service named.
func (e *envelope) status(st gjson.Result) {
	if st.Type == gjson.String {
		switch st.String() {
		case "stream_ended":
			e.done = true
		case "failed":
			e.fail("request failed")
		}
		return
	}
	if !st.IsObject() {
		return
	}
	if failed := st.Get("failed"); failed.Exists() {
		e.fail(failureText(failed))
		return
	}
	if st.Get("stream_ended").Exists() {
		e.done = true
	}
}

// failureText is the service's own words for a failure, bounded and stripped
// of control characters.
func failureText(failed gjson.Result) string {
	msg := failed.Get("message").String()
	if msg == "" {
		msg = failed.Get("error").String()
	}
	if msg == "" {
		msg = failed.Get("code").String()
	}
	if msg == "" {
		msg = "request failed"
	}
	return text.CutBytes(text.StripControl(msg), maxEnvelopeMessage)
}

// fail hands the codec an error event and ends the turn.
func (e *envelope) fail(msg string) {
	raw, _ := sjson.Set(`{"type":"error"}`, "error.message", msg)
	e.frame(raw)
	e.done = true
}

func (e *envelope) frame(payload string) {
	e.out.WriteString("data: ")
	e.out.WriteString(payload)
	e.out.WriteString("\n\n")
}
