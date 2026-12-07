package codebuddy

import (
	"bufio"
	"bytes"
	"errors"
	"io"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
)

// maxStreamLine bounds one line of the upstream's stream.
const maxStreamLine = 1 << 20

// terminalFinish gives a stream that ends with [DONE] while its choices are
// still open a closing frame: the gateway sometimes stops without a finish
// reason, and an OpenAI client waits for one. The frame names tool_calls when a
// tool delta was seen and stop otherwise, carries the last usage, and never
// appears after an error event, so a failure is not dressed as success.
type terminalFinish struct {
	src     io.ReadCloser
	reader  *bufio.Reader
	pending []byte
	// state follows the stream as it passes.
	open     map[int]bool
	finished map[int]bool
	id       string
	model    string
	created  int64
	usage    []byte
	failed   bool
	done     bool
}

func finishOnDone(body io.ReadCloser) io.ReadCloser {
	return &terminalFinish{src: body, reader: bufio.NewReaderSize(body, 32<<10), open: map[int]bool{}, finished: map[int]bool{}}
}

func (t *terminalFinish) Read(p []byte) (int, error) {
	for len(t.pending) == 0 {
		if t.done {
			return 0, io.EOF
		}
		line, err := executor.ReadBoundedLine(t.reader, maxStreamLine)
		if errors.Is(err, executor.ErrLineTooLong) {
			t.done = true
			return 0, err
		}
		if len(line) > 0 {
			t.line(line)
		}
		if err != nil {
			t.done = true
			if len(t.pending) == 0 {
				if err == io.EOF {
					return 0, io.EOF
				}
				return 0, err
			}
		}
	}
	n := copy(p, t.pending)
	t.pending = t.pending[n:]
	return n, nil
}

func (t *terminalFinish) Close() error { return t.src.Close() }

// line handles one line of the stream: state on a data line, and the closing
// frame just before a [DONE].
func (t *terminalFinish) line(raw []byte) {
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("event: error")) {
		t.failed = true
	}
	if !bytes.HasPrefix(trimmed, []byte("data:")) {
		t.emit(trimmed)
		return
	}
	data := bytes.TrimSpace(trimmed[len("data:"):])
	if bytes.Equal(data, []byte("[DONE]")) {
		if !t.failed && len(t.open) > 0 {
			if frame := t.closing(); frame != nil {
				t.emit(frame)
			}
		}
		t.emit(trimmed)
		return
	}
	if gjson.ValidBytes(data) {
		t.observe(gjson.ParseBytes(data), data)
	}
	t.emit(trimmed)
}

// emit writes one trimmed line back with a bare newline, so an event's blank
// line stays a line of its own.
func (t *terminalFinish) emit(line []byte) {
	t.pending = append(t.pending, line...)
	t.pending = append(t.pending, '\n')
}

// observe follows one chunk: its usage, whether it failed, and which choices are
// still open.
func (t *terminalFinish) observe(g gjson.Result, data []byte) {
	if g.Get("error").Exists() || g.Get("type").String() == "error" {
		t.failed = true
	}
	if u := g.Get("usage"); u.IsObject() {
		t.usage = []byte(u.Raw)
	}
	if id := g.Get("id").String(); id != "" {
		t.id = id
	}
	if m := g.Get("model").String(); m != "" {
		t.model = m
	}
	if c := g.Get("created"); c.Type == gjson.Number {
		t.created = c.Int()
	}
	for _, choice := range g.Get("choices").Array() {
		idx := int(choice.Get("index").Int())
		if choice.Get("finish_reason").Type == gjson.String && choice.Get("finish_reason").String() != "" {
			t.finished[idx] = true
			delete(t.open, idx)
			continue
		}
		if t.finished[idx] || !choice.Get("delta").Exists() {
			continue
		}
		if len(choice.Get("delta.tool_calls").Array()) > 0 {
			t.open[idx] = true
		} else if _, seen := t.open[idx]; !seen {
			t.open[idx] = false
		}
	}
}

// closing builds the terminal frame the open choices need.
func (t *terminalFinish) closing() []byte {
	choices := make([]any, 0, len(t.open))
	for idx, tool := range t.open {
		reason := "stop"
		if tool {
			reason = "tool_calls"
		}
		choices = append(choices, map[string]any{"index": idx, "delta": map[string]any{}, "finish_reason": reason})
	}
	chunk := map[string]any{"object": "chat.completion.chunk", "choices": choices}
	if t.id != "" {
		chunk["id"] = t.id
	}
	if t.model != "" {
		chunk["model"] = t.model
	}
	if t.created != 0 {
		chunk["created"] = t.created
	}
	if t.usage != nil {
		chunk["usage"] = codec.RawMessage(t.usage)
	}
	body, err := codec.Marshal(chunk)
	if err != nil {
		return nil
	}
	return append([]byte("data: "), body...)
}
