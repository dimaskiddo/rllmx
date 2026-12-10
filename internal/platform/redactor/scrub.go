// Package redactor removes secrets from what is logged. The slog handler runs
// every message and field through it, so no secret reaches a sink.
package redactor

import (
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"time"
)

// Redacted replaces a value that must not be logged.
const Redacted = "[redacted]"

// maxDepth bounds the walk through nested values. Below it everything is
// replaced, which also ends a map that contains itself.
const maxDepth = 16

// sensitiveKeys are matched as substrings of a key after lower-casing and
// turning '-' into '_'.
var sensitiveKeys = []string{
	"authorization", "cookie", "token", "password", "secret",
	"api_key", "apikey", "verifier", "credential", "private_key", "session",
}

// Pattern is one named secret shape. The id names it for the request
// guardrail, which holds the same table to its detectors.
type Pattern struct {
	ID string
	Re *regexp.Regexp
}

// Secrets are the secret shapes recognizable without context, most specific
// first so a vendor key is named before the generic sk- shape would claim it.
var Secrets = []Pattern{
	{"private_key", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY(?: BLOCK)?-----[\s\S]*?(?:-----END [A-Z ]*PRIVATE KEY(?: BLOCK)?-----|\z)`)},
	{"aws_access_key", regexp.MustCompile(`\b(?:AKIA|ASIA|AGPA|AIDA|AROA|ANPA|ANVA|AIPA)[A-Z0-9]{16}\b`)},
	{"github_token", regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36,255}|github_pat_[A-Za-z0-9_]{22,255})`)},
	{"gitlab_token", regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}`)},
	{"slack_token", regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`)},
	{"slack_webhook", regexp.MustCompile(`https://hooks\.slack\.com/services/T[A-Za-z0-9]+/B[A-Za-z0-9]+/[A-Za-z0-9]+`)},
	{"stripe_key", regexp.MustCompile(`\b[sr]k_(?:live|test)_[A-Za-z0-9]{16,}`)},
	{"anthropic_key", regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{16,}`)},
	{"openai_key", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}`)},
	{"jwt", regexp.MustCompile(`eyJ[\w-]+\.[\w-]+\.[\w-]+`)},
	{"gcp_api_key", regexp.MustCompile(`AIza[\w-]{20,}`)},
}

// bearer is looser than any request detector: a log line is scrubbed on a
// short token too, where a prompt would read "bearer token" as prose.
var bearer = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]+`)

var (
	queryKey = regexp.MustCompile(`(?i)((?:^|[?&])(?:key|code|code_verifier|access_token|refresh_token|id_token|client_secret)=)[^&\s"]+`)
	userInfo = regexp.MustCompile(`(://)[^/\s:@]+:[^/\s@]+@`)
)

var (
	// queryTrace is the SQL logger's prefix. Its statement has every
	// bound value inlined, so the literals are masked and the shape stays.
	queryTrace = regexp.MustCompile(`^\[[\d.]+ms\] \[rows:[^\]]*\] `)
	sqlLiteral = regexp.MustCompile(`'(?:[^']|'')*'`)
)

// SensitiveName reports whether a key names a secret.
func SensitiveName(name string) bool {
	name = strings.ReplaceAll(strings.ToLower(name), "-", "_")
	for _, k := range sensitiveKeys {
		if strings.Contains(name, k) {
			return true
		}
	}
	return false
}

// Scrub removes the secrets that have a recognizable shape from text: the
// Secrets table, bearer tokens, secret query parameters and the credentials in
// a URL.
func Scrub(s string) string {
	if queryTrace.MatchString(s) {
		s = replace(sqlLiteral, s, "'"+Redacted+"'")
	}
	for _, p := range Secrets {
		s = replace(p.Re, s, Redacted)
	}
	s = replace(bearer, s, Redacted)
	s = replace(queryKey, s, "${1}"+Redacted)
	return replace(userInfo, s, "${1}"+Redacted+"@")
}

// replace is ReplaceAllString that hands the text back as it is when the
// pattern finds nothing. Most log lines hold no secret, and a replace that
// builds a new string for each of a dozen patterns copies every one of them.
func replace(re *regexp.Regexp, s, repl string) string {
	if !re.MatchString(s) {
		return s
	}
	return re.ReplaceAllString(s, repl)
}

// Value returns v without secrets. A sensitive key hides any value except a
// number, a boolean, a duration or a time, so counters such as max_tokens stay
// readable. Maps and slices are copied, never changed.
func Value(key string, v any) any {
	return walk(key, v, 0)
}

// Map returns m with every value passed through Value under its own key.
func Map(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	return walkMap(m, 0)
}

func walk(key string, v any, depth int) any {
	if exempt(v) {
		return v
	}
	if depth >= maxDepth || SensitiveName(key) {
		return Redacted
	}
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		return Scrub(x)
	case error:
		return Scrub(x.Error())
	case []byte:
		return Scrub(string(x))
	case map[string]any:
		return walkMap(x, depth+1)
	case map[string]string:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = walk(k, e, depth+1)
		}
		return out
	case http.Header:
		return walkHeader(x)
	case map[string][]string:
		return walkHeader(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = walk(key, e, depth+1)
		}
		return out
	case []string:
		out := make([]string, len(x))
		for i, e := range x {
			out[i] = Scrub(e)
		}
		return out
	}
	return viaText(v)
}

func walkMap(m map[string]any, depth int) map[string]any {
	out := make(map[string]any, len(m))
	for k, e := range m {
		out[k] = walk(k, e, depth)
	}
	return out
}

func walkHeader(h map[string][]string) map[string]any {
	out := make(map[string]any, len(h))
	for k, vs := range h {
		if SensitiveName(k) {
			out[k] = Redacted
			continue
		}
		scrubbed := make([]string, len(vs))
		for i, e := range vs {
			scrubbed[i] = Scrub(e)
		}
		out[k] = scrubbed
	}
	return out
}

func exempt(v any) bool {
	switch v.(type) {
	case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64, time.Duration, time.Time:
		return true
	}
	return false
}

// viaText handles any other type through the text a handler would print for
// it. A byte slice of a named type, such as json.RawMessage, is read as text:
// printed as numbers it would hide a secret from the patterns.
func viaText(v any) any {
	var text string
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.Slice && rv.Type().Elem().Kind() == reflect.Uint8 {
		text = string(rv.Bytes())
		return Scrub(text)
	}
	text = fmt.Sprint(v)
	if scrubbed := Scrub(text); scrubbed != text {
		return scrubbed
	}
	return v
}
