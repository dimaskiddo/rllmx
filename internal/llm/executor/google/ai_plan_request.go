package google

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/platform/codec"
)

const (
	// skipSignature is what Gemini takes in place of a thought signature it
	// cannot check, for a call whose signed thought is gone.
	skipSignature = "skip_thought_signature_validator"
	// packedPrefix starts a call's replay signature, which carries the signed
	// thoughts that came before the call as well as the call's own signature:
	// "gaip1:<thought>,<thought>:<own>". A client that only keeps a signature per
	// call returns it whole, so the thoughts survive to the next turn that way.
	packedPrefix = "gaip1:"
)

// interactionsBody turns the Gemini generateContent body the translator wrote
// into an Interactions body. The interaction is stateless and always streamed:
// the answer is read as a stream whatever the client asked for. placeholders are
// the stand-in signatures the router writes where it has no real one; they are
// never replayed.
func interactionsBody(model string, gemini []byte, placeholders []string) []byte {
	req := gjson.ParseBytes(gemini)
	if !req.IsObject() {
		req = gjson.Result{}
	}
	if w := req.Get("request"); w.IsObject() {
		req = w
	}
	out := map[string]any{
		"model": strings.TrimPrefix(model, "models/"), "store": false, "stream": true,
		"input": steps(req.Get("contents"), placeholders),
	}
	sys := req.Get("systemInstruction")
	if !sys.Exists() {
		sys = req.Get("system_instruction")
	}
	if t := partsText(sys.Get("parts")); t != "" {
		out["system_instruction"] = t
	}
	tools := toolList(req.Get("tools"))
	if len(tools) > 0 {
		out["tools"] = tools
	}
	cfg := generationConfig(firstObject(req, "generationConfig", "generation_config"))
	if len(tools) > 0 {
		if choice, ok := toolChoice(firstObject(req, "toolConfig", "tool_config")); ok {
			cfg["tool_choice"] = choice
		}
	}
	out["generation_config"] = cfg
	raw, _ := codec.Marshal(out)
	return raw
}

// either is the value under the camelCase name, else the one under its
// snake_case spelling: the REST body is protobuf JSON, which takes both.
func either(g gjson.Result, camel, snake string) gjson.Result {
	if v := g.Get(camel); v.Exists() {
		return v
	}
	return g.Get(snake)
}

func firstObject(g gjson.Result, names ...string) gjson.Result {
	for _, n := range names {
		if v := g.Get(n); v.IsObject() {
			return v
		}
	}
	return gjson.Result{}
}

// partsText joins the text parts, one to a line.
func partsText(parts gjson.Result) string {
	var out []string
	for _, p := range parts.Array() {
		if t := p.Get("text"); t.Type == gjson.String && t.String() != "" {
			out = append(out, t.String())
		}
	}
	return strings.Join(out, "\n")
}

// toolList flattens the declarations of every tool group into function tools.
func toolList(tools gjson.Result) []any {
	var out []any
	for _, group := range tools.Array() {
		for _, fn := range either(group, "functionDeclarations", "function_declarations").Array() {
			params := cmp.Or(rawOf(fn.Get("parameters")), rawOf(either(fn, "parametersJsonSchema", "parameters_json_schema")), `{"type":"object","properties":{}}`)
			out = append(out, map[string]any{
				"type": "function", "name": fn.Get("name").String(), "description": fn.Get("description").String(),
				"parameters": codec.RawMessage(params),
			})
		}
	}
	return out
}

// rawOf is the raw JSON of an object value, or "".
func rawOf(v gjson.Result) string {
	if v.IsObject() {
		return v.Raw
	}
	return ""
}

// toolChoice maps Gemini's function calling mode. Auto is the default and sends
// nothing; a mode the API has no word for sends nothing either.
func toolChoice(cfg gjson.Result) (any, bool) {
	fc := either(cfg, "functionCallingConfig", "function_calling_config")
	mode := strings.ToLower(fc.Get("mode").String())
	switch mode {
	case "any":
		if names := either(fc, "allowedFunctionNames", "allowed_function_names").Array(); len(names) > 0 {
			list := make([]string, 0, len(names))
			for _, n := range names {
				list = append(list, n.String())
			}
			return map[string]any{"allowed_tools": map[string]any{"mode": "any", "tools": list}}, true
		}
		return "any", true
	case "none":
		return "none", true
	}
	return nil, false
}

// generationConfig maps the sampling and thinking settings. Thought summaries
// are asked for whenever a thinking level is, unless the client turned the
// thoughts off.
func generationConfig(gc gjson.Result) map[string]any {
	out := map[string]any{}
	think := either(gc, "thinkingConfig", "thinking_config")
	if level := either(think, "thinkingLevel", "thinking_level").String(); level != "" {
		out["thinking_level"] = strings.ToLower(level)
		if include := either(think, "includeThoughts", "include_thoughts"); !include.Exists() || include.Bool() {
			out["thinking_summaries"] = "auto"
		}
	}
	for _, f := range [...]struct{ camel, snake string }{{"maxOutputTokens", "max_output_tokens"}, {"temperature", "temperature"}, {"topP", "top_p"}} {
		if v := either(gc, f.camel, f.snake); v.Type == gjson.Number {
			out[f.snake] = codec.RawMessage(v.Raw)
		}
	}
	if stops := either(gc, "stopSequences", "stop_sequences").Array(); len(stops) > 0 {
		list := make([]string, 0, len(stops))
		for _, s := range stops {
			list = append(list, s.String())
		}
		out["stop_sequences"] = list
	}
	return out
}

// steps turns the conversation into Interactions steps.
func steps(contents gjson.Result, placeholders []string) []any {
	out := []any{}
	calls := 0
	// An answer without an id belongs to the oldest call of its name that has none.
	open := map[string][]string{}
	for _, content := range contents.Array() {
		parts := content.Get("parts").Array()
		if content.Get("role").String() == "model" {
			out = append(out, modelSteps(parts, placeholders, &calls, open)...)
			continue
		}
		out = append(out, userSteps(parts, &calls, open)...)
	}
	return out
}

// modelSteps is one model turn. Its signed thoughts lead, as the API emitted
// them, then the text and the calls in order.
func modelSteps(parts []gjson.Result, placeholders []string, calls *int, open map[string][]string) []any {
	type item struct {
		text, own string
		call      gjson.Result
		isCall    bool
	}
	var thoughts []any
	var rest []item
	for _, p := range parts {
		sig := cmp.Or(p.Get("thoughtSignature").String(), p.Get("thought_signature").String())
		if fc := p.Get("functionCall"); fc.Exists() {
			packed, own := unpack(sig, placeholders)
			for _, t := range packed {
				thoughts = append(thoughts, map[string]any{"type": "thought", "signature": t})
			}
			rest = append(rest, item{call: fc, own: own, isCall: true})
			continue
		}
		if p.Get("thought").Bool() || (p.Get("text").String() == "" && sig != "") {
			// A thought with no signature cannot replay: the API checks the signature,
			// not the summary.
			if !realSignature(sig, placeholders) {
				continue
			}
			step := map[string]any{"type": "thought", "signature": sig}
			if t := p.Get("text").String(); p.Get("thought").Bool() && t != "" {
				step["summary"] = []any{map[string]any{"type": "text", "text": t}}
			}
			thoughts = append(thoughts, step)
			continue
		}
		if t := p.Get("text"); t.Type == gjson.String && strings.TrimSpace(t.String()) != "" {
			rest = append(rest, item{text: t.String()})
		}
	}
	out := slices.Clone(thoughts)
	signed := len(thoughts) > 0
	for _, it := range rest {
		if !it.isCall {
			if n := len(out); n > 0 {
				if last, ok := out[n-1].(map[string]any); ok && last["type"] == "model_output" {
					last["content"] = append(last["content"].([]any), map[string]any{"type": "text", "text": it.text})
					continue
				}
			}
			out = append(out, map[string]any{"type": "model_output", "content": []any{map[string]any{"type": "text", "text": it.text}}})
			continue
		}
		id := it.call.Get("id").String()
		if id == "" {
			*calls++
			id = fmt.Sprintf("call_%d", *calls)
			name := it.call.Get("name").String()
			open[name] = append(open[name], id)
		}
		args := codec.RawMessage(cmp.Or(rawOf(it.call.Get("args")), "{}"))
		step := map[string]any{"type": "function_call", "id": id, "name": it.call.Get("name").String(), "arguments": args}
		switch {
		case it.own != "":
			step["signature"] = it.own
			signed = true
		case !signed:
			step["signature"] = skipSignature
		}
		out = append(out, step)
	}
	return out
}

// userSteps is one user turn: its content, split wherever a tool answer comes.
func userSteps(parts []gjson.Result, calls *int, open map[string][]string) []any {
	var out []any
	var content []any
	flush := func() {
		if len(content) > 0 {
			out = append(out, map[string]any{"type": "user_input", "content": content})
		}
		content = nil
	}
	for _, p := range parts {
		if fr := p.Get("functionResponse"); fr.Exists() {
			flush()
			name := fr.Get("name").String()
			id := fr.Get("id").String()
			if id == "" {
				if q := open[name]; len(q) > 0 {
					id, open[name] = q[0], q[1:]
				} else {
					*calls++
					id = fmt.Sprintf("call_%d", *calls)
				}
			}
			out = append(out, map[string]any{"type": "function_result", "call_id": id, "name": name, "result": resultText(fr.Get("response")), "is_error": false})
			continue
		}
		if inline := firstObject(p, "inlineData", "inline_data"); inline.Get("data").String() != "" {
			content = append(content, media(cmp.Or(inline.Get("mimeType").String(), inline.Get("mime_type").String()), "data", inline.Get("data").String()))
			continue
		}
		if file := firstObject(p, "fileData", "file_data"); file.Exists() {
			if uri := cmp.Or(file.Get("fileUri").String(), file.Get("file_uri").String()); uri != "" {
				content = append(content, media(cmp.Or(file.Get("mimeType").String(), file.Get("mime_type").String()), "uri", uri))
				continue
			}
		}
		if t := p.Get("text"); t.Type == gjson.String && strings.TrimSpace(t.String()) != "" {
			content = append(content, map[string]any{"type": "text", "text": t.String()})
		}
	}
	flush()
	return out
}

// media is an image, audio, video or document part by its type.
func media(mime, key, value string) map[string]any {
	if mime == "" {
		mime = "application/octet-stream"
	}
	kind, _, _ := strings.Cut(mime, "/")
	typ := "document"
	if kind == "image" || kind == "audio" || kind == "video" {
		typ = kind
	}
	return map[string]any{"type": typ, "mime_type": mime, key: value}
}

// resultText is a tool answer as text. The translator nests the text under
// "result" once or twice, which is unwrapped; any other value is written as JSON.
func resultText(v gjson.Result) string {
	for v.IsObject() && len(v.Map()) == 1 && v.Get("result").Exists() {
		v = v.Get("result")
	}
	switch {
	case v.Type == gjson.String:
		return v.String()
	case !v.Exists() || v.Type == gjson.Null:
		return ""
	}
	return v.Raw
}

// realSignature reports a signature the model issued: not empty, not the skip
// marker, not one of the router's stand-ins and not a packed one.
func realSignature(sig string, placeholders []string) bool {
	return sig != "" && sig != skipSignature && !strings.HasPrefix(sig, packedPrefix) && !slices.Contains(placeholders, sig)
}

// pack makes a call's replay signature from the signed thoughts before it and
// its own signature.
func pack(thoughts []string, own string) string {
	if len(thoughts) == 0 && own == "" {
		return skipSignature
	}
	return packedPrefix + strings.Join(thoughts, ",") + ":" + own
}

// unpack reads a call's signature: the thoughts it carried and its own. A
// signature that is not packed is the call's own, when it is a real one.
func unpack(sig string, placeholders []string) (thoughts []string, own string) {
	rest, packed := strings.CutPrefix(sig, packedPrefix)
	if !packed {
		if realSignature(sig, placeholders) {
			return nil, sig
		}
		return nil, ""
	}
	list, ownPart, _ := strings.Cut(rest, ":")
	for t := range strings.SplitSeq(list, ",") {
		if realSignature(t, placeholders) {
			thoughts = append(thoughts, t)
		}
	}
	if realSignature(ownPart, placeholders) {
		own = ownPart
	}
	return thoughts, own
}
