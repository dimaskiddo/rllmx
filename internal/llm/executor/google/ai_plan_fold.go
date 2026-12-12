package google

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/platform/codec"
)

// maxEventLine bounds one line of the event stream; a tool call's arguments can
// be long, and a line past this is an error rather than a cut answer.
const maxEventLine = 8 << 20

// openStep is a step that has started and not stopped.
type openStep struct {
	kind      string // thought, text or call
	signature string
	id, name  string
	args      strings.Builder
}

// folder folds the events of an Interactions stream into Gemini response chunks,
// so the Gemini reader handles thinking, tool calls and usage as it does for any
// Gemini provider.
type folder struct {
	model, id string
	open      map[int]*openStep
	// pending are the signed thoughts not yet attached to a call.
	pending   []string
	completed bool
	// err is the failure the stream reported, as a JSON object; it does not exist
	// while there is none.
	err gjson.Result
}

func newFolder(model, id string) *folder {
	return &folder{model: model, id: id, open: map[int]*openStep{}}
}

// The wire types of a Gemini response chunk. Their fields are in the order the
// keys sort, which is the order the chunks have always been written in.
type (
	chunkPart struct {
		FunctionCall     *chunkCall `json:"functionCall,omitempty"`
		Text             string     `json:"text,omitempty"`
		Thought          bool       `json:"thought,omitempty"`
		ThoughtSignature string     `json:"thoughtSignature,omitempty"`
	}
	chunkCall struct {
		Args codec.RawMessage `json:"args"`
		ID   string           `json:"id,omitempty"`
		Name string           `json:"name"`
	}
	chunkUsage struct {
		Cached     int64 `json:"cachedContentTokenCount"`
		Candidates int64 `json:"candidatesTokenCount"`
		Prompt     int64 `json:"promptTokenCount"`
		Thoughts   int64 `json:"thoughtsTokenCount"`
		Total      int64 `json:"totalTokenCount"`
	}
	chunkContent struct {
		Parts []chunkPart `json:"parts"`
		Role  string      `json:"role"`
	}
	chunkCandidate struct {
		Content      chunkContent `json:"content"`
		FinishReason string       `json:"finishReason,omitempty"`
		Index        int          `json:"index"`
	}
	chunkBody struct {
		Candidates   [1]chunkCandidate `json:"candidates"`
		ModelVersion string            `json:"modelVersion"`
		ResponseID   string            `json:"responseId"`
		Usage        *chunkUsage       `json:"usageMetadata,omitempty"`
	}
)

// chunk is one Gemini response chunk.
func (f *folder) chunk(parts []chunkPart, finish string, usage *chunkUsage) []byte {
	raw, _ := codec.Marshal(chunkBody{
		Candidates:   [1]chunkCandidate{{Content: chunkContent{Parts: parts, Role: "model"}, FinishReason: finish}},
		ModelVersion: f.model, ResponseID: f.id, Usage: usage,
	})
	return raw
}

func (f *folder) emit(out *[][]byte, part chunkPart) {
	*out = append(*out, f.chunk([]chunkPart{part}, "", nil))
}

// finishFor maps the status an interaction ends with. A status that is not a
// finish is not an answer.
var finishFor = map[string]string{"completed": "STOP", "requires_action": "STOP", "incomplete": "MAX_TOKENS"}

// push takes one event and returns the chunks it makes.
func (f *folder) push(ev gjson.Result) [][]byte {
	var out [][]byte
	if !ev.IsObject() {
		return nil
	}
	switch ev.Get("event_type").String() {
	case "step.start":
		f.start(ev, &out)
	case "step.delta":
		f.delta(ev, &out)
	case "step.stop":
		if i := ev.Get("index"); i.Type == gjson.Number {
			f.closeStep(int(i.Int()), &out)
		}
	case "interaction.completed":
		f.complete(ev.Get("interaction"), &out)
	case "error":
		f.closeAll(&out)
		f.err = ev.Get("error")
		if !f.err.IsObject() {
			f.err = gjson.Parse(`{"message":"Google AI plan stream error"}`)
		}
	}
	return out
}

func (f *folder) start(ev gjson.Result, out *[][]byte) {
	i, step := ev.Get("index"), ev.Get("step")
	if i.Type != gjson.Number || !step.IsObject() {
		return
	}
	idx := int(i.Int())
	if _, dup := f.open[idx]; dup {
		return
	}
	switch step.Get("type").String() {
	case "thought":
		f.open[idx] = &openStep{kind: "thought", signature: step.Get("signature").String()}
		for _, p := range step.Get("summary").Array() {
			if t := p.Get("text").String(); t != "" {
				f.emit(out, chunkPart{Text: t, Thought: true})
			}
		}
	case "model_output":
		f.open[idx] = &openStep{kind: "text"}
		for _, p := range step.Get("content").Array() {
			if t := p.Get("text").String(); t != "" {
				f.emit(out, chunkPart{Text: t})
			}
		}
	case "function_call":
		s := &openStep{kind: "call", id: step.Get("id").String(), name: step.Get("name").String(), signature: step.Get("signature").String()}
		if a := step.Get("arguments"); a.IsObject() && len(a.Map()) > 0 {
			s.args.WriteString(a.Raw)
		}
		f.open[idx] = s
	}
}

func (f *folder) delta(ev gjson.Result, out *[][]byte) {
	i, d := ev.Get("index"), ev.Get("delta")
	if i.Type != gjson.Number || !d.IsObject() {
		return
	}
	idx := int(i.Int())
	typ := d.Get("type").String()
	s := f.open[idx]
	if s == nil {
		// A delta that came before its step: the step is the kind the delta is of.
		switch typ {
		case "text":
			s = &openStep{kind: "text"}
		case "arguments_delta":
			s = &openStep{kind: "call"}
		case "thought_summary", "thought_signature":
			s = &openStep{kind: "thought"}
		default:
			return
		}
		f.open[idx] = s
	}
	switch {
	case typ == "thought_summary" && s.kind == "thought":
		if t := d.Get("content.text").String(); t != "" {
			f.emit(out, chunkPart{Text: t, Thought: true})
		}
	case typ == "thought_signature" && s.kind != "text":
		if sig := d.Get("signature").String(); sig != "" {
			s.signature = sig
		}
	case typ == "text" && s.kind == "text":
		if t := d.Get("text").String(); t != "" {
			f.emit(out, chunkPart{Text: t})
		}
	case typ == "arguments_delta" && s.kind == "call":
		s.args.WriteString(d.Get("arguments").String())
	}
}

// closeStep ends a step. A signed thought waits for the next call; a call is
// written whole, carrying every signature that waited.
func (f *folder) closeStep(idx int, out *[][]byte) {
	s := f.open[idx]
	if s == nil {
		return
	}
	delete(f.open, idx)
	switch {
	case s.kind == "thought" && s.signature != "":
		f.pending = append(f.pending, s.signature)
	case s.kind == "call":
		f.emit(out, chunkPart{
			FunctionCall:     &chunkCall{Args: codec.RawMessage(objectOrEmpty(s.args.String())), ID: s.id, Name: s.name},
			ThoughtSignature: pack(f.pending, s.signature),
		})
		f.pending = nil
	}
}

func (f *folder) closeAll(out *[][]byte) {
	idx := make([]int, 0, len(f.open))
	for i := range f.open {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		f.closeStep(i, out)
	}
}

// objectOrEmpty is s when it is a JSON object, else an empty one.
func objectOrEmpty(s string) string {
	if g := gjson.Parse(s); g.IsObject() {
		return s
	}
	return "{}"
}

// complete ends the interaction: a finished one writes its usage and finish, any
// other status is a failure and never a partial answer reported as a success.
func (f *folder) complete(it gjson.Result, out *[][]byte) {
	f.closeAll(out)
	finish, ok := finishFor[it.Get("status").String()]
	if !ok {
		e := map[string]any{"code": 502, "message": fmt.Sprintf("Google AI plan interaction ended with status %q", it.Get("status").String())}
		if ie := it.Get("error"); ie.IsObject() {
			ie.ForEach(func(k, v gjson.Result) bool { e[k.String()] = codec.RawMessage(v.Raw); return true })
			if ie.Get("message").String() == "" {
				e["message"] = fmt.Sprintf("Google AI plan interaction ended with status %q", it.Get("status").String())
			}
		}
		raw, _ := codec.Marshal(e)
		f.err = gjson.ParseBytes(raw)
		return
	}
	// Thoughts with no call after them stay replayable for a Gemini-native client.
	for _, sig := range f.pending {
		f.emit(out, chunkPart{ThoughtSignature: sig})
	}
	f.pending = nil
	u := it.Get("usage")
	*out = append(*out, f.chunk([]chunkPart{}, finish, &chunkUsage{
		Prompt: u.Get("total_input_tokens").Int(), Cached: u.Get("total_cached_tokens").Int(),
		Candidates: u.Get("total_output_tokens").Int(), Thoughts: u.Get("total_thought_tokens").Int(),
		Total: u.Get("total_tokens").Int(),
	}))
	f.completed = true
}

// foldReader reads an Interactions event stream and gives the Gemini stream it
// folds into. It stops at the end of the interaction, a failure or the end of the
// body, and a body that ends before the interaction did is a failure.
type foldReader struct {
	src  io.ReadCloser
	scan *bufio.Scanner
	f    *folder
	buf  bytes.Buffer
	done bool
}

func newFoldReader(src io.ReadCloser, model, id string) io.ReadCloser {
	sc := bufio.NewScanner(src)
	sc.Buffer(make([]byte, 0, 64<<10), maxEventLine)
	return &foldReader{src: src, scan: sc, f: newFolder(model, id)}
}

func (r *foldReader) Read(p []byte) (int, error) {
	for r.buf.Len() == 0 {
		if r.done {
			return 0, io.EOF
		}
		r.fill()
	}
	return r.buf.Read(p)
}

// fill reads until a line makes a frame, or the stream is over.
func (r *foldReader) fill() {
	for r.scan.Scan() {
		data, ok := strings.CutPrefix(strings.TrimSpace(r.scan.Text()), "data:")
		data = strings.TrimSpace(data)
		if !ok || data == "" || data == "[DONE]" || !gjson.Valid(data) {
			continue
		}
		for _, c := range r.f.push(gjson.Parse(data)) {
			writeFrame(&r.buf, c)
		}
		switch {
		case r.f.err.Exists():
			writeFrame(&r.buf, errorFrame(r.f.err))
			r.finish()
			return
		case r.f.completed:
			r.finish()
			return
		}
		if r.buf.Len() > 0 {
			return
		}
	}
	if err := r.scan.Err(); err != nil || !r.f.completed {
		writeFrame(&r.buf, errorFrame(gjson.Parse(`{"code":502,"message":"Google AI plan stream ended before the interaction completed"}`)))
	}
	r.finish()
}

// finish ends the stream and lets the upstream go.
func (r *foldReader) finish() {
	r.done = true
	_ = r.src.Close()
}

func (r *foldReader) Close() error {
	r.done = true
	return r.src.Close()
}

func writeFrame(b *bytes.Buffer, data []byte) {
	b.WriteString("data: ")
	b.Write(data)
	b.WriteString("\n\n")
}

// errorFrame is a failure as the Gemini error object the Gemini reader turns into
// the stream's error.
func errorFrame(e gjson.Result) []byte {
	status := e.Get("status").String()
	if status == "" {
		status = rpcName(errorStatus(e))
	}
	raw, _ := codec.Marshal(map[string]any{"error": map[string]any{"code": errorStatus(e), "status": status, "message": e.Get("message").String()}})
	return raw
}
