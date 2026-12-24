package pipeline

import (
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/gateway/plan"
	"github.com/dimaskiddo/rllmx/internal/gateway/skill"
	"github.com/dimaskiddo/rllmx/internal/gateway/switcher"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

// Client tools, named by what the reference calls them.
const (
	ClientClaude   = "claude"
	ClientCodex    = "codex"
	ClientGemini   = "gemini-cli"
	ClientCopilot  = "github-copilot"
	ClientDeepSeek = "deepseek-tui"
)

// readHeaders are the only request headers the pipeline looks at. The handler
// copies these and nothing else into Input.Header, so no client header can
// reach an upstream, whatever a later change does with the input.
var readHeaders = []string{
	"User-Agent", "X-App", "X-Client", "Originator", "Anthropic-Beta", "Openai-Intent", "X-Initiator",
	"X-Claude-Code-Session-Id", "X-Session-Id", "Session-Id", "Session_id", "X-Amp-Thread-Id", "X-Client-Request-Id",
	"X-Claude-Code-Agent-Id", "X-Claude-Code-Parent-Agent-Id",
	"X-Claude-Code-Compaction", "X-Claude-Code-Request-Class",
	compactHeader, compactHeaderLegacy,
	saverBypassHeader, skill.BypassLocal, skill.BypassECC, plan.BypassHeader, switcher.BypassHeader, strictHeader,
	"Traceparent", "Tracestate",
}

// compactHeader names the model a Claude Code compaction request runs on; the
// legacy spelling is the reference's own header and is accepted too.
const (
	compactHeader       = "X-Rllmx-Compact-Model"
	compactHeaderLegacy = "X-9Router-Compact-Model"
)

// compactModelFor returns the model a Claude Code compaction request names, or
// "" for any other request. Only a Claude client on /v1/messages with a
// compaction trigger and class qualifies, and the value must be a plain model
// name of printable ASCII, no comma, at most 512 characters.
func compactModelFor(h http.Header, tool, path string) string {
	if tool != ClientClaude || !strings.HasSuffix(strings.TrimSuffix(path, "/"), "/messages") {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(h.Get("X-Claude-Code-Compaction"))) {
	case "auto", "manual", "reactive":
	default:
		return ""
	}
	if rc := strings.TrimSpace(h.Get("X-Claude-Code-Request-Class")); rc != "" && rc != "compaction" {
		return ""
	}
	model := strings.TrimSpace(h.Get(compactHeader))
	if model == "" {
		model = strings.TrimSpace(h.Get(compactHeaderLegacy))
	}
	if model == "" || len(model) > 512 || strings.ContainsAny(model, ",\r\n\t") {
		return ""
	}
	for i := 0; i < len(model); i++ {
		if model[i] < 0x20 || model[i] > 0x7e {
			return ""
		}
	}
	trimmed := strings.TrimSuffix(model, "[1m]")
	trimmed = strings.TrimSuffix(trimmed, "[1M]")
	if strings.TrimSpace(trimmed) == "" {
		return ""
	}
	return model
}

// Bounds on the client's anthropic-* headers that pass to an Anthropic-format
// upstream: they are an open list, so the count and each value are capped.
const (
	maxAnthropicHeaders     = 16
	maxAnthropicHeaderBytes = 2048
)

// PickHeaders copies the headers the pipeline reads.
func PickHeaders(h http.Header) http.Header {
	out := http.Header{}
	for _, name := range readHeaders {
		for _, v := range h.Values(name) {
			out.Add(name, v)
		}
	}
	for name, vals := range anthropicHeaders(h) {
		for _, v := range vals {
			out.Add(name, v)
		}
	}
	return out
}

// anthropicHeaders picks the client's anthropic-* headers that may reach an
// upstream. A name or value that is not a plain header is dropped, and the
// count and each value are capped, so a client cannot inject a line or grow
// the outgoing header set without bound.
func anthropicHeaders(h http.Header) http.Header {
	out := http.Header{}
	n := 0
	// Sorted, so the same flood keeps the same headers on every request.
	for _, name := range slices.Sorted(maps.Keys(h)) {
		if n >= maxAnthropicHeaders {
			break
		}
		vals := h[name]
		low := strings.ToLower(name)
		if !strings.HasPrefix(low, "anthropic-") || low == "anthropic-beta" || !upstream.HeaderName(name) {
			continue
		}
		kept := out[name]
		for _, v := range vals {
			if len(v) > maxAnthropicHeaderBytes || text.HasASCIIControl(v) || len(kept) >= 4 {
				continue
			}
			kept = append(kept, v)
		}
		if len(kept) > 0 {
			out[name] = kept
			n++
		}
	}
	return out
}

// clientTool says which command line tool sent a request, from its headers
// alone. It decides how the upstream body is shaped and is never used to grant
// access. The order is the reference's.
func clientTool(h http.Header, userAgent string) string {
	ua := strings.ToLower(userAgent)
	if ua == "" {
		ua = strings.ToLower(h.Get("User-Agent"))
	}
	switch {
	case strings.Contains(ua, "githubcopilotchat"),
		strings.EqualFold(strings.TrimSpace(h.Get("Openai-Intent")), "conversation-panel"),
		strings.EqualFold(strings.TrimSpace(h.Get("X-Initiator")), "user"):
		return ClientCopilot
	case strings.Contains(ua, "claude-cli"), strings.Contains(ua, "claude-code"),
		strings.EqualFold(strings.TrimSpace(h.Get("X-App")), "cli"):
		return ClientClaude
	case strings.Contains(ua, "gemini-cli"):
		return ClientGemini
	case strings.Contains(ua, "codex-tui"), strings.Contains(ua, "codex-cli"), strings.Contains(ua, "codex_cli_rs"),
		strings.Contains(ua, "codex desktop"),
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(h.Get("Originator"))), "codex_"):
		return ClientCodex
	case strings.Contains(ua, "deepseek-tui"):
		return ClientDeepSeek
	}
	return ""
}

const (
	maxClientBeta = 32
	maxBetaHeader = 2048
	maxRequestID  = 256
)

// claudeRequestHeaders are the per-request ids a native Claude Code client
// attaches. Device identity never passes: one account presents one machine
// whichever client sent the turn.
var claudeRequestHeaders = []string{"X-Client-Request-Id", "X-Claude-Code-Agent-Id", "X-Claude-Code-Parent-Agent-Id"}

var (
	claudeAgent    = regexp.MustCompile(`(?i)claude-cli/\d+\.\d+\.\d+\s+\(external,\s*([^,)]+)`)
	claudeEntrypts = map[string]bool{"cli": true, "sdk-cli": true, "sdk-ts": true, "claude-vscode": true}
)

// confirmedClaudeCode says a request really came from Claude Code: its
// X-App and a claude-cli user agent with a native entry point, the claude-code
// beta or a billing line, and a user id or a billing line. Any one of them is
// forgeable; the set is what the tool sends. It decides which headers pass and
// whose beta list is kept, never access.
func confirmedClaudeCode(h http.Header, body []byte) bool {
	m := claudeAgent.FindStringSubmatch(h.Get("User-Agent"))
	if m == nil || !claudeEntrypts[strings.ToLower(strings.TrimSpace(m[1]))] || !strings.EqualFold(strings.TrimSpace(h.Get("X-App")), "cli") {
		return false
	}
	billing := translate.BillingOf(body) != ""
	beta := slices.Contains(clientFlags(h), betaClaudeCode)
	if !beta && !billing {
		return false
	}
	return billing || claudeUserID(gjson.GetBytes(body, "metadata.user_id").String())
}

// claudeUserID is a user id Claude Code could have sent: the JSON form with a
// session, or the older "claude:" form.
func claudeUserID(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	if id[0] == '{' {
		return strings.TrimSpace(gjson.Get(id, "session_id").String()) != ""
	}
	return len(id) > 7 && strings.EqualFold(id[:7], "claude:")
}

// clientFlags reads the beta flags a client sent. A value over 2 KiB, a flag
// that is not a plain token and more than 32 flags are dropped, so a client can
// neither inject a header line nor grow the list without bound.
func clientFlags(h http.Header) []string {
	var out []string
	for _, v := range h.Values("Anthropic-Beta") {
		if len(v) > maxBetaHeader {
			continue
		}
		for _, f := range strings.Split(v, ",") {
			f = strings.TrimSpace(f)
			if upstream.BetaFlag(f) {
				out = append(out, f)
			}
			if len(out) >= maxClientBeta {
				return out
			}
		}
	}
	return out
}
