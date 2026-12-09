package gemini

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html/charset"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
)

// geminiSchemaFields are the only keys a Gemini function declaration's schema
// may carry. Anything else, a vendor extension or a keyword from a later draft,
// draws "Unknown name ...: Cannot find field" and fails the whole request, so the
// schema is rebuilt from this list instead of stripped of a list of bad names.
var geminiSchemaFields = translate.Set(
	"type", "description", "enum", "items", "properties", "required",
	"nullable", "minimum", "maximum", "pattern", "propertyOrdering",
)

// geminiSchemaTypes are the types the schema proto knows.
var geminiSchemaTypes = translate.Set("string", "number", "integer", "boolean", "object", "array")

// maxSchemaDepth bounds how deep a schema is walked, so a hostile or cyclic-looking
// document costs a fixed amount of work.
const maxSchemaDepth = 64

// emptySchema is what a missing or unreadable schema becomes.
var emptySchema = codec.RawMessage(`{"type":"object","properties":{"reason":{"type":"string","description":"Brief explanation of why you are calling this tool"}},"required":["reason"]}`)

// CleanGeminiSchema rewrites a JSON Schema to the subset Gemini accepts. allOf
// is merged, anyOf and oneOf collapse to their best non-null member, a type
// list keeps one type, a tuple becomes its item schema, and then every node is
// rebuilt from the allowed keys only: the type is read or inferred, an enum is a
// list of strings and only on a string, a pattern only on a string, bounds only
// on a number, items only on an array, properties and required only on an object,
// and required and propertyOrdering name only properties that exist. An object
// with no properties gets a single "reason" property, because Gemini refuses an
// empty one. Keys are emitted sorted, so equal schemas encode to equal bytes.
func CleanGeminiSchema(raw codec.RawMessage) codec.RawMessage {
	tree, ok := cleanTree(raw, true)
	if !ok {
		return emptySchema
	}
	out, err := codec.Marshal(tree)
	if err != nil {
		return emptySchema
	}
	return out
}

// CleanGeminiResponseSchema is CleanGeminiSchema for a response format. Gemini
// refuses an object with no properties and a placeholder would be answered, so
// a schema that holds one, or cannot be read, reports false and the caller asks
// for JSON with no schema.
func CleanGeminiResponseSchema(raw codec.RawMessage) (codec.RawMessage, bool) {
	tree, ok := cleanTree(raw, false)
	if !ok || hasEmptyObject(tree, 0) {
		return nil, false
	}
	out, err := codec.Marshal(tree)
	if err != nil {
		return nil, false
	}
	return out, true
}

// hasEmptyObject reports an object node with no properties anywhere in a cleaned
// schema.
func hasEmptyObject(n map[string]any, depth int) bool {
	if depth > maxSchemaDepth {
		return true
	}
	if n["type"] == "object" {
		props, _ := asMap(n["properties"])
		if len(props) == 0 {
			return true
		}
	}
	empty := false
	children(n, func(sub map[string]any) {
		empty = empty || hasEmptyObject(sub, depth+1)
	})
	return empty
}

// cleanTree is the cleaned schema as a tree, so a caller can inspect it before
// it is encoded.
func cleanTree(raw codec.RawMessage, placeholder bool) (translate.Obj, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var v any
	if codec.Unmarshal(raw, &v) != nil {
		return nil, false
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, false
	}
	m = mergeAllOf(m, 0)
	collapseAnyDeep(m, 0)
	flattenTypeLists(m, 0)
	tuplesToItems(m, 0)
	return finalizeSchema(m, 0, placeholder), true
}

// asMap reads a schema node held either as parsed JSON or as a tree the
// finalizer built.
func asMap(v any) (map[string]any, bool) {
	switch m := v.(type) {
	case map[string]any:
		return m, true
	case translate.Obj:
		return m, true
	}
	return nil, false
}

// children calls visit on each sub-schema of n: the property schemas, the item
// schema and the members of the combining keywords. A properties map is a
// collection of schemas and never a schema itself, so a property named "type"
// or "required" is a property.
func children(n map[string]any, visit func(map[string]any)) {
	if props, ok := asMap(n["properties"]); ok {
		for _, sub := range props {
			if sm, ok := asMap(sub); ok {
				visit(sm)
			}
		}
	}
	if im, ok := asMap(n["items"]); ok {
		visit(im)
	}
	for _, key := range []string{"allOf", "anyOf", "oneOf", "prefixItems"} {
		if list, ok := n[key].([]any); ok {
			for _, sub := range list {
				if sm, ok := sub.(map[string]any); ok {
					visit(sm)
				}
			}
		}
	}
}

// collapseAnyDeep replaces anyOf and oneOf by the best member that is not null,
// at every depth: an object beats an array, which beats a scalar.
func collapseAnyDeep(n map[string]any, depth int) {
	if depth > maxSchemaDepth {
		return
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		list, ok := n[key].([]any)
		if !ok {
			continue
		}
		var members []map[string]any
		for _, item := range list {
			if sub, ok := item.(map[string]any); ok && sub["type"] != "null" {
				members = append(members, sub)
			}
		}
		if len(members) == 0 {
			continue
		}
		best, score := members[0], -1
		for _, sub := range members {
			if sc := memberScore(sub); sc > score {
				best, score = sub, sc
			}
		}
		delete(n, key)
		for k, val := range best {
			if k != "__proto__" {
				n[k] = val
			}
		}
	}
	children(n, func(sub map[string]any) { collapseAnyDeep(sub, depth+1) })
}

func memberScore(n map[string]any) int {
	t, _ := n["type"].(string)
	switch {
	case t == "object" || n["properties"] != nil:
		return 3
	case t == "array" || n["items"] != nil:
		return 2
	case t != "" && t != "null":
		return 1
	}
	return 0
}

// flattenTypeLists turns a type list into one type: structure decides first, then
// a string beats a number, an integer and a boolean.
func flattenTypeLists(n map[string]any, depth int) {
	if depth > maxSchemaDepth {
		return
	}
	if list, ok := n["type"].([]any); ok {
		var types []string
		for _, t := range list {
			if s, ok := t.(string); ok && s != "null" {
				types = append(types, s)
			}
		}
		has := func(t string) bool {
			for _, x := range types {
				if x == t {
					return true
				}
			}
			return false
		}
		items, _ := n["items"].(map[string]any)
		switch {
		case len(types) == 0:
			n["type"] = "string"
		case len(types) == 1:
			n["type"] = types[0]
		case n["properties"] != nil && has("object"):
			n["type"] = "object"
		case has("array") && len(items) > 0 && items["type"] != nil:
			n["type"] = "array"
		default:
			n["type"] = types[0]
			for _, t := range []string{"string", "number", "integer", "boolean"} {
				if has(t) {
					n["type"] = t
					break
				}
			}
		}
	}
	children(n, func(sub map[string]any) { flattenTypeLists(sub, depth+1) })
}

// tuplesToItems turns prefixItems into items: Gemini cannot express a tuple, and
// an array with no items is refused.
func tuplesToItems(n map[string]any, depth int) {
	if depth > maxSchemaDepth {
		return
	}
	if list, ok := n["prefixItems"].([]any); ok && len(list) > 0 {
		var variants []any
		for _, item := range list {
			if sub, ok := item.(map[string]any); ok && sub["type"] != "null" {
				variants = append(variants, sub)
			}
		}
		if _, has := n["items"]; !has {
			switch len(variants) {
			case 0:
			case 1:
				n["items"] = variants[0]
			default:
				n["items"] = map[string]any{"anyOf": variants}
				collapseAnyDeep(n["items"].(map[string]any), depth+1)
			}
		}
		delete(n, "prefixItems")
	}
	children(n, func(sub map[string]any) { tuplesToItems(sub, depth+1) })
}

// finalizeSchema rebuilds one node from the allowed keys.
func finalizeSchema(n map[string]any, depth int, placeholder bool) translate.Obj {
	out := translate.Obj{}
	var enum []any
	switch {
	case isList(n["enum"]):
		enum = n["enum"].([]any)
	case n["const"] != nil:
		enum = []any{n["const"]}
	}
	typ := ""
	if s, ok := n["type"].(string); ok {
		typ = strings.ToLower(s)
	}
	props, _ := n["properties"].(map[string]any)
	items, _ := n["items"].(map[string]any)
	switch {
	case geminiSchemaTypes[typ]:
	case props != nil:
		typ = "object"
	case items != nil:
		typ = "array"
	case enum != nil:
		typ = "string"
	case !hasAllowedKey(n):
		typ = "object"
	default:
		typ = "string"
	}
	out["type"] = typ
	if d, ok := n["description"].(string); ok {
		out["description"] = d
	}
	if b, ok := n["nullable"].(bool); ok {
		out["nullable"] = b
	}
	if typ == "string" && len(enum) > 0 {
		strs := make([]any, len(enum))
		for i, e := range enum {
			if e == nil {
				strs[i] = "null"
				continue
			}
			strs[i] = fmt.Sprint(e)
		}
		out["enum"] = strs
	}
	if p, ok := n["pattern"].(string); ok && typ == "string" {
		out["pattern"] = p
	}
	if typ == "number" || typ == "integer" {
		for _, k := range []string{"minimum", "maximum"} {
			if f, ok := n[k].(float64); ok {
				out[k] = f
			}
		}
	}
	if typ == "array" {
		if len(items) == 0 || depth >= maxSchemaDepth {
			out["items"] = translate.Obj{"type": "string"}
		} else {
			out["items"] = finalizeSchema(items, depth+1, placeholder)
		}
	}
	if typ != "object" {
		return out
	}
	cleaned := translate.Obj{}
	if depth < maxSchemaDepth {
		for name, sub := range props {
			if sm, ok := sub.(map[string]any); ok {
				cleaned[name] = finalizeSchema(sm, depth+1, placeholder)
			} else {
				cleaned[name] = translate.Obj{"type": "string"}
			}
		}
	}
	if len(cleaned) == 0 {
		if !placeholder {
			return out
		}
		out["properties"] = translate.Obj{"reason": translate.Obj{"type": "string", "description": "Brief explanation of why you are calling this tool"}}
		out["required"] = []any{"reason"}
		return out
	}
	out["properties"] = cleaned
	for _, field := range []string{"required", "propertyOrdering"} {
		if names := existingNames(n[field], cleaned); len(names) > 0 {
			out[field] = names
		}
	}
	return out
}

func isList(v any) bool {
	l, ok := v.([]any)
	return ok && len(l) > 0
}

func hasAllowedKey(n map[string]any) bool {
	for k := range n {
		if geminiSchemaFields[k] {
			return true
		}
	}
	return false
}

// existingNames keeps the names in v that are properties, once each, in order.
func existingNames(v any, props translate.Obj) []any {
	list, _ := v.([]any)
	var out []any
	seen := map[string]bool{}
	for _, item := range list {
		name, ok := item.(string)
		if !ok || seen[name] {
			continue
		}
		if _, exists := props[name]; exists {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

// mergeAllOf folds the members of allOf into the node: their properties and
// required lists are united, and any other key they carry is kept when the node
// has none of its own.
func mergeAllOf(n map[string]any, depth int) map[string]any {
	if depth > maxSchemaDepth {
		return n
	}
	if list, ok := n["allOf"].([]any); ok {
		merged := map[string]any{}
		for k, v := range n {
			if k != "allOf" {
				merged[k] = v
			}
		}
		for _, item := range list {
			sub, ok := item.(map[string]any)
			if !ok {
				continue
			}
			sub = mergeAllOf(sub, depth+1)
			for k, v := range sub {
				switch k {
				case "properties":
					props, _ := merged["properties"].(map[string]any)
					if props == nil {
						props = map[string]any{}
					}
					if sp, ok := v.(map[string]any); ok {
						for name, sc := range sp {
							props[name] = sc
						}
					}
					merged["properties"] = props
				case "required":
					a, _ := merged["required"].([]any)
					if b, ok := v.([]any); ok {
						merged["required"] = append(a, b...)
					}
				default:
					if _, exists := merged[k]; !exists {
						merged[k] = v
					}
				}
			}
		}
		n = merged
	}
	// A merge builds a new map, so each child is written back, the members of the
	// combining keywords included: an allOf can sit inside an anyOf.
	for _, key := range []string{"anyOf", "oneOf", "prefixItems"} {
		if list, ok := n[key].([]any); ok {
			for i, item := range list {
				if sm, ok := item.(map[string]any); ok {
					list[i] = mergeAllOf(sm, depth+1)
				}
			}
		}
	}
	if props, ok := n["properties"].(map[string]any); ok {
		for name, sc := range props {
			if sm, ok := sc.(map[string]any); ok {
				props[name] = mergeAllOf(sm, depth+1)
			}
		}
	}
	if im, ok := n["items"].(map[string]any); ok {
		n["items"] = mergeAllOf(im, depth+1)
	}
	return n
}

// SanitizeGeminiName makes a function name Gemini accepts: it starts with a
// letter or underscore, holds letters, digits and _ . : -, and is at most 64
// characters.
func SanitizeGeminiName(name string) string {
	if name == "" {
		return "_unknown"
	}
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '.', r == ':', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	s := b.String()
	if c := s[0]; !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_') {
		s = "_" + s
	}
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

// maxInlineText bounds a decoded inline text payload.
const maxInlineText = 4 << 20

// textLikeMedia reports an inline payload the model should read as text: a text
// file, JSON, XML or YAML, with or without a vendor suffix.
func textLikeMedia(mt string) bool {
	m, _, _ := strings.Cut(mt, ";")
	m = strings.ToLower(strings.TrimSpace(m))
	return strings.HasPrefix(m, "text/") || m == "application/json" || strings.HasSuffix(m, "+json") ||
		m == "application/xml" || strings.HasSuffix(m, "+xml") || m == "application/yaml" || m == "application/x-yaml"
}

// inlineCharset reads the charset a media type names, UTF-8 when it names none.
func inlineCharset(mt string) string {
	// The offset is only valid in the string it was found in: lower-casing can
	// change a rune's byte length.
	mt = strings.ToLower(mt)
	i := strings.Index(mt, "charset=")
	if i < 0 {
		return "utf-8"
	}
	v := strings.TrimLeft(mt[i+len("charset="):], ` "'`)
	if j := strings.IndexAny(v, `; "'`); j >= 0 {
		v = v[:j]
	}
	return v
}

// decodeInlineText reads base64 text in the charset the media type names. A bad
// payload, an unknown charset or bytes that are not that charset fail, so the
// request is refused rather than sent with a guess.
func decodeInlineText(mt, data string) (string, bool) {
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil || len(raw) > maxInlineText {
		return "", false
	}
	name := strings.ToLower(inlineCharset(mt))
	if name == "utf-8" || name == "utf8" {
		if !utf8.Valid(raw) {
			return "", false
		}
		return string(raw), true
	}
	// The decoder knows the charsets a platform's own client decodes, which is
	// the set a native client can have sent.
	reader, err := charset.NewReaderLabel(name, bytes.NewReader(raw))
	if err != nil {
		return "", false
	}
	decoded, err := io.ReadAll(io.LimitReader(reader, maxInlineText+1))
	if err != nil || len(decoded) > maxInlineText || !utf8.Valid(decoded) {
		return "", false
	}
	return string(decoded), true
}
