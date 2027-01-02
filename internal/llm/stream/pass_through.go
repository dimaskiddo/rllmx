package stream

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

// passthrough forwards an upstream that already speaks the client's format.
// Frames keep their event names. Only the repairs a strict client needs are
// made, and the usage is still read for the stored row.
func (r *runner) passthrough(ctx context.Context) {
	reader := newTextReader(r.j.UpstreamFormat)
	n := &normalizer{seen: map[int64]bool{}}
	var blocks thinkingTap
	var chat reasoningTap
	for {
		ev, err := r.pull.next(ctx, nil, r.keepC(), r.peekC())
		if errors.Is(err, errPeek) {
			if !r.release() {
				return
			}
			continue
		}
		if errors.Is(err, errKeepalive) {
			if !r.quiet() {
				return
			}
			continue
		}
		r.resetKeep()
		if errors.Is(err, io.EOF) {
			if !r.releaseHeld() {
				return
			}
			r.endPassthrough(n)
			return
		}
		if err != nil {
			r.fail(err, ReasonText(err))
			return
		}
		r.sawEvent()
		data := ev.Data
		if reader.failed(ev.Name, data) {
			e := reader.errorOf(ev.Name, data)
			r.fail(upstreamCause(e), upstreamReason(e))
			return
		}
		if r.j.UpstreamFormat == translate.FormatOpenAI {
			if isDone(r.j.UpstreamFormat, data) {
				r.ended = true
				continue
			}
			var keep bool
			data, keep = n.fix(data)
			if !keep {
				continue
			}
			if r.j.ReasoningAliasFields {
				data = liftReasoning(data)
			}
		} else if !gjson.ValidBytes(data) {
			continue
		}
		if r.j.Rewrite != nil {
			data = r.j.Rewrite(ev.Name, data)
		}
		r.track.Feed(data)
		r.streamed += reader.count(r.track, data)
		if r.j.OnThinking != nil || r.j.OnToolUse != nil {
			switch r.j.UpstreamFormat {
			case translate.FormatClaude:
				blocks.see(data, r.j.OnThinking, r.j.OnToolUse)
			case translate.FormatOpenAI:
				chat.see(data, r.j.OnThinking, r.j.OnToolUse)
			}
		}
		if f := reader.finish(data); f != "" {
			r.finish = f
		}
		if r.holding {
			r.sawContent = contentEvent(r.j.UpstreamFormat, data)
		}
		if r.j.UpstreamFormat == translate.FormatResponses && isResponsesTerminal(ev.Name, data) {
			r.ended = true
		}
		if !r.send([]translate.Frame{{Event: ev.Name, Data: data}}) {
			return
		}
	}
}

// endPassthrough closes a stream whose upstream ended. A body that stopped
// without a finish is a cut answer, so the client is told instead of being
// handed an ending the upstream never sent. OpenAI streams end with one
// [DONE]; Gemini and Ollama have no end marker.
func (r *runner) endPassthrough(n *normalizer) {
	switch r.j.UpstreamFormat {
	case translate.FormatResponses:
		if !r.ended {
			r.fail(ErrTruncated, ReasonText(ErrTruncated))
		}
		r.send([]translate.Frame{{Done: true}})
	case translate.FormatOpenAI:
		if r.cut(r.streamed) {
			r.fail(ErrTruncated, ReasonText(ErrTruncated))
			return
		}
		if r.streamed == 0 && r.finish == "" && !r.wrote {
			// No byte reached the client and the upstream chose nothing: an empty
			// answer, so a combo may still answer it with its next member.
			return
		}
		if r.finish == "" {
			// A strict client rejects a stream that closes without a finish,
			// so the one the upstream left out is supplied here.
			r.finish = translate.FinishWithCalls(r.finish, n.calls())
			r.send([]translate.Frame{n.finishFrame(r.finish)})
		}
		r.send([]translate.Frame{{Done: true}})
	default:
		if r.cut(r.streamed) {
			r.fail(ErrTruncated, ReasonText(ErrTruncated))
		}
	}
}

// isResponsesTerminal reports the events after which a Responses stream is over.
func isResponsesTerminal(name string, data []byte) bool {
	typ := gjson.GetBytes(data, "type").String()
	if typ == "" {
		typ = name
	}
	switch typ {
	case "response.completed", "response.done", "response.failed", "response.incomplete":
		return true
	}
	return false
}

// responsesFinish is the hub's finish for a Responses terminal event: how the
// upstream ended it, or nothing for an event that does not end the answer.
func responsesFinish(data []byte) string {
	switch gjson.GetBytes(data, "type").String() {
	case "response.completed", "response.done":
		return translate.FinishStop
	case "response.incomplete":
		switch gjson.GetBytes(data, "response.incomplete_details.reason").String() {
		case "content_filter":
			return translate.FinishFilter
		case "max_output_tokens":
			return translate.FinishLength
		}
		return translate.FinishStop
	}
	return ""
}

// normalizer repairs Chat Completions chunks for strict clients. It also keeps
// what the close frame needs, since the upstream may never name an ending.
type normalizer struct {
	id    string
	model string
	tools bool
	seen  map[int64]bool
	ids   map[int64]string
}

// calls reports whether the answer streamed a tool call, so a finish the
// upstream left out can name the right reason.
func (n *normalizer) calls() int {
	if n.tools {
		return 1
	}
	return 0
}

// finishFrame is the closing chunk an OpenAI stream gets when the upstream
// ended it without naming a reason.
func (n *normalizer) finishFrame(reason string) translate.Frame {
	id := n.id
	if id == "" {
		id = translate.StrictStreamID("")
	}
	o := translate.Obj{
		"id": id, "object": "chat.completion.chunk",
		"created": time.Now().Unix(), "model": n.model,
		"choices": []any{translate.Obj{"index": 0, "delta": translate.Obj{}, "finish_reason": reason}},
	}
	return translate.Frame{Data: translate.FrameData(o)}
}

// fix returns a repaired chunk and false when the line is not one worth
// forwarding: not JSON, or an empty delta.
func (n *normalizer) fix(data []byte) ([]byte, bool) {
	if !gjson.ValidBytes(data) || !translate.IsObject(data) {
		return nil, false
	}
	out := data
	if gjson.GetBytes(out, "choices").Exists() {
		id := gjson.GetBytes(out, "id").String()
		if translate.WeakStreamID(id) {
			if n.id == "" {
				n.id = translate.StrictStreamID("")
			}
			out, _ = sjson.SetBytes(out, "id", n.id)
		} else if n.id == "" {
			n.id = id
		}
		if n.model == "" {
			n.model = gjson.GetBytes(out, "model").String()
		}
		if !gjson.GetBytes(out, "object").Exists() {
			out, _ = sjson.SetBytes(out, "object", "chat.completion.chunk")
		}
		if gjson.GetBytes(out, "created").Int() == 0 {
			out, _ = sjson.SetBytes(out, "created", time.Now().Unix())
		}
	}
	out, _ = sjson.DeleteBytes(out, "prompt_filter_results")
	for i := range gjson.GetBytes(out, "choices").Array() {
		out, _ = sjson.DeleteBytes(out, choicePath(i, "content_filter_results"))
		tcPath := choicePath(i, "delta.tool_calls")
		tc := gjson.GetBytes(out, tcPath)
		if tc.IsArray() {
			if len(tc.Array()) == 0 {
				out, _ = sjson.DeleteBytes(out, tcPath)
			} else {
				n.tools = true
			}
		}
		out = n.toolIDs(out, i)
	}
	if !worthSending(out) {
		return nil, false
	}
	return out, true
}

// toolIDs gives a fragment that opens a tool-call index without an id one, and
// keeps it for the rest of the call.
func (n *normalizer) toolIDs(b []byte, choice int) []byte {
	if n.ids == nil {
		n.ids = map[int64]string{}
	}
	path := choicePath(choice, "delta.tool_calls")
	for i, tc := range gjson.GetBytes(b, path).Array() {
		idx := tc.Get("index").Int()
		if id := tc.Get("id").String(); id != "" {
			n.ids[idx] = id
			continue
		}
		if _, open := n.ids[idx]; !open {
			id := "call_stream_" + strconv.FormatInt(idx, 10)
			n.ids[idx] = id
			b, _ = sjson.SetBytes(b, path+"."+strconv.Itoa(i)+".id", id)
		}
	}
	return b
}

// choicePath names a field of one choice. Small indexes come from strconv's
// static table, so the common case allocates only the joined string.
func choicePath(choice int, rest string) string {
	return "choices." + strconv.Itoa(choice) + "." + rest
}

// contentEvent reports an event a client can read as part of the answer: text
// or a tool call. A role, a reasoning delta, a usage count and a finish are not
// content, so an answer that fails after them can still be served elsewhere.
func contentEvent(format string, data []byte) bool {
	get := func(path string) gjson.Result { return gjson.GetBytes(data, path) }
	switch format {
	case translate.FormatOpenAI:
		for _, c := range get("choices").Array() {
			d := c.Get("delta")
			if d.Get("content").String() != "" || hasCalls(d.Get("tool_calls")) {
				return true
			}
		}
	case translate.FormatClaude:
		switch get("type").String() {
		case "content_block_start":
			// A tool call is content from its first frame: it may take no arguments.
			b := get("content_block")
			return b.Get("type").String() == "tool_use" || (b.Get("type").String() == "text" && b.Get("text").String() != "")
		case "content_block_delta":
			switch get("delta.type").String() {
			case "text_delta":
				return get("delta.text").String() != ""
			case "input_json_delta":
				return get("delta.partial_json").String() != ""
			}
		}
	case translate.FormatResponses:
		switch get("type").String() {
		case "response.output_text.delta", "response.function_call_arguments.delta", "response.custom_tool_call_input.delta":
			return get("delta").String() != ""
		case "response.output_text.done":
			return get("text").String() != ""
		case "response.output_item.added", "response.output_item.done":
			switch get("item.type").String() {
			case "function_call", "custom_tool_call":
				return true
			}
		}
	case translate.FormatGemini:
		for _, p := range get("candidates.0.content.parts").Array() {
			if p.Get("text").String() != "" || p.Get("functionCall").Exists() {
				return true
			}
		}
	case translate.FormatOllama:
		return get("message.content").String() != "" || hasCalls(get("message.tool_calls"))
	}
	return false
}

// hasCalls reports a tool call list that holds a call: a role frame often
// carries the field as null or empty.
func hasCalls(v gjson.Result) bool { return v.IsArray() && len(v.Array()) > 0 }

// worthSending is false for a chunk that carries nothing: no role, content,
// reasoning, tool call, finish reason or usage.
func worthSending(b []byte) bool {
	if !gjson.GetBytes(b, "choices").Exists() {
		return true
	}
	if gjson.GetBytes(b, "usage").IsObject() || gjson.GetBytes(b, "error").Exists() {
		return true
	}
	c := gjson.GetBytes(b, "choices.0")
	d := c.Get("delta")
	return d.Get("content").String() != "" || d.Get("role").Exists() || c.Get("finish_reason").String() != "" ||
		d.Get("tool_calls").Exists() || d.Get("reasoning_content").String() != "" || d.Get("reasoning").String() != "" ||
		d.Get("reasoning_details").Exists() || !d.Exists()
}

// liftReasoning copies a vendor reasoning alias into `reasoning_content` on
// each choice's delta that has none, for a client that reads only the second
// name. A non-string alias is left as it came.
func liftReasoning(data []byte) []byte {
	if !bytes.Contains(data, []byte("reasoning")) && !bytes.Contains(data, []byte(`"thinking"`)) {
		return data
	}
	for i := range gjson.GetBytes(data, "choices").Array() {
		prefix := choicePath(i, "delta")
		if v := gjson.GetBytes(data, prefix+".reasoning_content"); v.Type == gjson.String && v.String() != "" {
			continue
		}
		if text := translate.ReasoningText(gjson.GetBytes(data, prefix)); text != "" {
			data, _ = sjson.SetBytes(data, prefix+".reasoning_content", text)
		}
	}
	return data
}

// textReader pulls the text length and the finish out of passthrough events so
// the row has the same facts a translated stream would give.
type textReader struct{ format string }

func newTextReader(format string) *textReader { return &textReader{format: format} }

// The readers below look each path up with GetBytes, which scans the event in
// place; ParseBytes would copy the whole event for every call.

// count feeds the estimate with the text the event carried and returns every
// byte a client would be waiting on: that text plus reasoning and tool-call
// arguments, the same measure the translate loop keeps, so a cut is judged alike.
func (t *textReader) count(tr *Tracker, data []byte) int {
	get := func(path string) gjson.Result { return gjson.GetBytes(data, path) }
	text, extra := 0, 0
	switch t.format {
	case translate.FormatOpenAI:
		text = len(get("choices.0.delta.content").String()) + len(get("choices.0.delta.reasoning_content").String())
		extra = len(get("choices.0.delta.reasoning").String())
		for _, c := range get("choices.0.delta.tool_calls").Array() {
			extra += len(c.Get("function.arguments").String())
		}
	case translate.FormatClaude:
		text = len(get("delta.text").String()) + len(get("delta.thinking").String())
		extra = len(get("delta.partial_json").String())
	case translate.FormatResponses:
		switch get("type").String() {
		case "response.output_text.delta", "response.reasoning_summary_text.delta":
			text = len(get("delta").String())
		case "response.function_call_arguments.delta":
			extra = len(get("delta").String())
		}
	case translate.FormatGemini:
		for _, p := range get("candidates.0.content.parts").Array() {
			text += len(p.Get("text").String())
			extra += len(p.Get("functionCall").Raw)
		}
	case translate.FormatOllama:
		text = len(get("message.content").String()) + len(get("message.thinking").String())
		extra = len(get("message.tool_calls").Raw)
	}
	tr.AddText(text)
	return text + extra
}

func (t *textReader) finish(data []byte) string {
	get := func(path string) gjson.Result { return gjson.GetBytes(data, path) }
	switch t.format {
	case translate.FormatOpenAI:
		return get("choices.0.finish_reason").String()
	case translate.FormatClaude:
		if reason := get("delta.stop_reason").String(); reason != "" {
			return translate.FinishFromClaude(reason)
		}
	case translate.FormatGemini:
		if f := get("candidates.0.finishReason").String(); f != "" {
			return translate.FinishFromGemini(f)
		}
		return translate.FinishFromBlock(get("promptFeedback.blockReason").String())
	case translate.FormatResponses:
		return responsesFinish(data)
	case translate.FormatOllama:
		if get("done").Bool() {
			return get("done_reason").String()
		}
	}
	return ""
}

// failed reports an error event inside the stream. An event the source names
// "error" is one whatever its body looks like, which is how a socket-framed
// upstream reports a failure.
func (t *textReader) failed(name string, data []byte) bool {
	if name == "error" {
		return true
	}
	get := func(path string) gjson.Result { return gjson.GetBytes(data, path) }
	switch t.format {
	case translate.FormatClaude:
		return get("type").String() == "error"
	case translate.FormatResponses:
		typ := get("type").String()
		return typ == "response.failed" || typ == "error"
	case translate.FormatOllama:
		return get("error").Exists() && !get("message").Exists()
	}
	e := get("error")
	return translate.StreamError(e)
}

// errorOf reads the upstream's own words out of an error event, for the frame
// the client is given.
func (t *textReader) errorOf(name string, data []byte) *translate.ChunkError {
	get := func(path string) gjson.Result { return gjson.GetBytes(data, path) }
	if t.format == translate.FormatResponses {
		if e := get("response.error"); e.IsObject() {
			return translate.ReadErrorObject(e)
		}
	}
	if e := get("error"); e.Exists() {
		return translate.ReadErrorObject(e)
	}
	// An event named "error" whose body is the error itself.
	if name == "error" {
		return translate.ReadErrorObject(gjson.ParseBytes(data))
	}
	return &translate.ChunkError{}
}
