package translate

import (
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

// ApplyParams runs the parameter rules over a final upstream body, which is why
// it takes bytes: it is the last step, after every injection, on every pair, so
// a rule is stated once and holds on every route. An unreadable body is
// returned unchanged. The body is edited in place, so key order, number text
// and unknown fields keep their bytes.
func ApplyParams(body []byte, rules []upstream.ParamRule) []byte {
	if len(rules) == 0 || !gjson.ValidBytes(body) || !IsObject(body) {
		return body
	}
	for _, rule := range rules {
		for _, f := range rule.Drop {
			body = deleteTop(body, f)
		}
		for from, to := range rule.Rename {
			v, ok := topField(body, from)
			if !ok {
				continue
			}
			body = deleteTop(body, from)
			if _, taken := topField(body, to); !taken {
				body = setTop(body, to, v.Raw)
			}
		}
		for path, value := range rule.Defaults {
			body = defaultField(body, path, value)
		}
		if len(rule.DropMessageFields) > 0 || rule.FlattenContent {
			body = rewriteMessages(body, rule)
		}
		if rule.CoerceSchemaNumbers {
			body = coerceToolSchemaNumbers(body)
		}
		if rule.CapOutput > 0 {
			for _, key := range []string{"max_tokens", "max_completion_tokens"} {
				// Only a whole number is capped: a fractional or exponent form is
				// not a valid limit and is left for the upstream to refuse.
				if v, ok := topField(body, key); ok && v.Type == gjson.Number {
					if n, err := strconv.ParseInt(v.Raw, 10, 64); err == nil && n > int64(rule.CapOutput) {
						body = setTop(body, key, strconv.Itoa(rule.CapOutput))
					}
				}
			}
		}
	}
	return body
}

// defaultField sets a dotted path to value (a JSON value) when the client left
// it absent, null or blank. A parent on the way that is not an object is
// replaced by one, because the upstream reads the field there or not at all.
func defaultField(body []byte, path string, value codec.RawMessage) []byte {
	if v := gjson.GetBytes(body, path); v.Exists() && v.Type != gjson.Null && (v.Type != gjson.String || strings.TrimSpace(v.String()) != "") {
		return body
	}
	if i := strings.LastIndexByte(path, '.'); i > 0 {
		if parent := gjson.GetBytes(body, path[:i]); parent.Exists() && !parent.IsObject() {
			if next, err := sjson.SetRawBytes(body, path[:i], []byte("{}")); err == nil {
				body = next
			}
		}
	}
	raw := strings.TrimSpace(string(value))
	if !strings.HasPrefix(raw, "\"") {
		// already a JSON value (number, bool, object)
		if next, err := sjson.SetRawBytes(body, path, []byte(raw)); err == nil {
			return next
		}
		return body
	}
	var s string
	if codec.Unmarshal([]byte(raw), &s) != nil {
		return body
	}
	if next, err := sjson.SetBytes(body, path, s); err == nil {
		return next
	}
	return body
}

// numericSchemaKeyword names a constraint that is a number in JSON Schema.
var numericSchemaKeyword = regexp.MustCompile(`^(min|max)(imum|Length|Items|Properties)$|^multipleOf$`)

// coerceToolSchemaNumbers walks every tool's schema and turns a numeric
// constraint that arrived as a string into a number. An upstream that validates
// loosely answers such a schema with an empty completion instead of an error.
// exclusiveMinimum and exclusiveMaximum are left alone: a boolean in one draft
// and a number in the next, and coercing the boolean would make it 0 or 1.
func coerceToolSchemaNumbers(body []byte) []byte {
	tools := gjson.GetBytes(body, "tools")
	if !tools.IsArray() {
		return body
	}
	for i, t := range tools.Array() {
		for _, path := range []string{"function.parameters", "parameters", "input_schema"} {
			node := t.Get(path)
			if !node.IsObject() {
				continue
			}
			if next, changed := coerceSchemaNode(node.Raw, 0); changed {
				body, _ = sjson.SetRawBytes(body, "tools."+strconv.Itoa(i)+"."+path, []byte(next))
			}
		}
	}
	return body
}

// coerceSchemaNode rewrites one schema node and everything under it, whatever
// the keyword that holds a sub-schema, depth-bounded. It reports whether it
// changed anything.
func coerceSchemaNode(raw string, depth int) (string, bool) {
	if depth > 64 {
		return raw, false
	}
	node := gjson.Parse(raw)
	out, changed := raw, false
	set := func(path, value string) {
		if next, err := sjson.SetRawBytes([]byte(out), path, []byte(value)); err == nil {
			out, changed = string(next), true
		}
	}
	node.ForEach(func(k, v gjson.Result) bool {
		key := text.EscapePath(k.String())
		switch {
		case node.IsObject() && v.Type == gjson.String && numericSchemaKeyword.MatchString(k.String()):
			if f, err := strconv.ParseFloat(strings.TrimSpace(v.String()), 64); err == nil && !math.IsInf(f, 0) && !math.IsNaN(f) {
				set(key, strconv.FormatFloat(f, 'f', -1, 64))
			}
		case v.IsObject() || v.IsArray():
			if next, ok := coerceSchemaNode(v.Raw, depth+1); ok {
				if node.IsArray() {
					key = k.String()
				}
				set(key, next)
			}
		}
		return true
	})
	return out, changed
}

// SortedRaw wraps raw fields so they encode with sorted keys.
func SortedRaw(m map[string]codec.RawMessage) Obj {
	o := make(Obj, len(m))
	for k, v := range m {
		o[k] = v
	}
	return o
}

// topField reads a field of the top-level object by its exact name, whatever
// characters the name holds.
func topField(body []byte, name string) (gjson.Result, bool) {
	var found gjson.Result
	gjson.ParseBytes(body).ForEach(func(k, v gjson.Result) bool {
		if k.String() == name {
			found = v
			return false
		}
		return true
	})
	return found, found.Exists()
}

// deleteTop removes a top-level field by its exact name. A path would read a
// dot, a star or a hash in the name as syntax.
func deleteTop(body []byte, name string) []byte {
	if _, ok := topField(body, name); !ok {
		return body
	}
	if next, err := sjson.DeleteBytes(body, text.EscapePath(name)); err == nil {
		return next
	}
	return body
}

func setTop(body []byte, name, raw string) []byte {
	if next, err := sjson.SetRawBytes(body, text.EscapePath(name), []byte(raw)); err == nil {
		return next
	}
	return body
}

// rewriteMessages edits the assistant messages and flattens text-only content,
// one message at a time, and writes the array back once.
func rewriteMessages(body []byte, rule upstream.ParamRule) []byte {
	msgs := gjson.GetBytes(body, "messages")
	if !msgs.IsArray() {
		return body
	}
	list := msgs.Array()
	for _, m := range list {
		// A body whose messages are not all objects is not one a rule can
		// reason about, so none of it is rewritten. A null stays null; the map
		// version turned it into an empty object.
		if !m.IsObject() && m.Type != gjson.Null {
			return body
		}
	}
	var out strings.Builder
	last, changed := 0, false
	for _, m := range list {
		if !m.IsObject() {
			continue
		}
		raw := m.Raw
		if m.Get("role").String() == "assistant" {
			for _, f := range rule.DropMessageFields {
				if _, ok := topField([]byte(raw), f); ok {
					if next, err := sjson.Delete(raw, text.EscapePath(f)); err == nil {
						raw = next
					}
				}
			}
		}
		if rule.FlattenContent {
			if text, ok := flatText(gjson.Get(raw, "content")); ok {
				if next, err := sjson.Set(raw, "content", text); err == nil {
					raw = next
				}
			}
		}
		if raw == m.Raw {
			continue
		}
		if !changed {
			out.Grow(len(msgs.Raw) + 64)
			changed = true
		}
		start := m.Index - msgs.Index
		out.WriteString(msgs.Raw[last:start])
		out.WriteString(raw)
		last = start + len(m.Raw)
	}
	if !changed {
		return body
	}
	out.WriteString(msgs.Raw[last:])
	next, err := sjson.SetRawBytes(body, "messages", []byte(out.String()))
	if err != nil {
		return body
	}
	return next
}

// flatText joins a content array made only of text parts. Any other part, or an
// empty array, leaves the content as it is.
func flatText(content gjson.Result) (string, bool) {
	if !content.IsArray() {
		return "", false
	}
	var b strings.Builder
	n := 0
	for _, p := range content.Array() {
		if p.Get("type").String() != "text" {
			return "", false
		}
		b.WriteString(p.Get("text").String())
		n++
	}
	return b.String(), n > 0
}
