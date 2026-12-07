package quota

import (
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// Named sets a row's label.
func Named(q Quota, label string) Quota {
	q.DisplayName = label
	return q
}

// NumberText prints a count the way a label reads it.
func NumberText(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// Field reads a count given under either spelling of its name.
func Field(m gjson.Result, snake string) float64 {
	if v := m.Get(snake); v.Exists() {
		return v.Float()
	}
	return m.Get(Camel(snake)).Float()
}

// Camel turns a snake_case field name into the camelCase spelling a service
// sometimes sends instead.
func Camel(s string) string {
	parts := strings.Split(s, "_")
	for i := 1; i < len(parts); i++ {
		if parts[i] != "" {
			parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
		}
	}
	return strings.Join(parts, "")
}

// MiniMaxName is the plan series a model belongs to, as the client labels it.
func MiniMaxName(raw string) string {
	switch raw {
	case "MiniMax-M*", "general":
		return "M-series"
	}
	return raw
}

// UtilWindow reports a window the service measured against 100.
func UtilWindow(w gjson.Result) bool {
	return w.IsObject() && w.Get("utilization").Type == gjson.Number
}

// FirstOf reads the first of several spellings a field may take.
func FirstOf(v gjson.Result, names ...string) gjson.Result {
	for _, name := range names {
		if field := v.Get(name); field.Exists() {
			return field
		}
	}
	return gjson.Result{}
}

// ClaudeHeaders adds the headers every call to the Claude OAuth API carries.
func (r *Reader) ClaudeHeaders(h map[string]string) map[string]string {
	h["anthropic-beta"] = "oauth-2025-04-20"
	h["anthropic-version"] = "2023-06-01"
	h["User-Agent"] = "claude-cli/" + r.Agents.Version("claude") + " (external, cli)"
	h["X-Stainless-Arch"], h["X-Stainless-Os"] = upstream.StainlessArch(), upstream.StainlessOS()
	return h
}

// CodexHeaders are the CLI's own: its identity, the account header from the
// entry's mapping, and the bearer token.
func CodexHeaders(e upstream.Entry, a Access) map[string]string {
	h := BearerFor(e, a)
	if e.OAuth != nil && e.OAuth.Account != nil {
		if v := e.OAuth.Account.Value(a.Conn.Data); v != "" {
			h[e.OAuth.Account.Name] = v
		}
	}
	h["OpenAI-Beta"], h["originator"] = "codex-1", "codex_cli_rs"
	return h
}

// qoderJob is a job token and the moment it stops being good.
type qoderJob struct {
	token string
	until time.Time
}

// CachedToken answers a kept job token that is still good for at least minTTL.
func (r *Reader) CachedToken(key string, minTTL time.Duration) (string, bool) {
	r.qoderMu.Lock()
	defer r.qoderMu.Unlock()
	job, ok := r.qoderJobs[key]
	if !ok || !job.until.After(r.Clock().Add(minTTL)) {
		return "", false
	}
	return job.token, true
}

// CacheToken keeps a job token until it expires and drops the ones that already
// have, so the map holds only live tokens.
func (r *Reader) CacheToken(key, token string, until time.Time) {
	now := r.Clock()
	r.qoderMu.Lock()
	defer r.qoderMu.Unlock()
	for k, job := range r.qoderJobs {
		if !job.until.After(now) {
			delete(r.qoderJobs, k)
		}
	}
	if !until.After(now) {
		return
	}
	if r.qoderJobs == nil {
		r.qoderJobs = map[string]qoderJob{}
	}
	r.qoderJobs[key] = qoderJob{token: token, until: until}
}
