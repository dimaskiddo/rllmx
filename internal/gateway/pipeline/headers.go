package pipeline

import (
	"net/http"
	"slices"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// Anthropic beta flags the list is built from. The first group is always sent;
// the rest follow the model or something in the body.
const (
	betaOAuth             = "oauth-2025-04-20"
	betaContext1M         = "context-1m-2025-08-07"
	betaRedactThinking    = "redact-thinking-2026-02-12"
	betaMidSystem         = "mid-conversation-system-2026-04-07"
	betaMidOutputConfig   = "mid-conversation-output-config-2026-07-01"
	betaPerTurnControl    = "per-turn-control-2026-07-01"
	betaMidToolChanges    = "mid-conversation-tool-changes-2026-07-01"
	betaInlineTools       = "inline-tools-2026-09-15"
	betaClearAt           = "mid-conversation-system-clear-at-2026-08-21"
	betaDangerousToolUse  = "dangerous-tool-use-2026-09-03"
	betaAdvisorTool       = "advisor-tool-2026-03-01"
	betaAdvancedToolUse   = "advanced-tool-use-2025-11-20"
	betaEffort            = "effort-2025-11-24"
	betaServerFallback    = "server-side-fallback-2026-06-01"
	betaFallbackCredit    = "fallback-credit-2026-06-01"
	betaStructuredOutputs = "structured-outputs-2025-12-15"
	betaThinkingDisplay   = "thinking-display-updates-2026-08-18"
	betaThinkingBinding   = "thinking-binding-controls-2026-08-01"
	betaExtendedCache     = "extended-cache-ttl-2025-04-11"
	betaCacheEvict        = "prompt-caching-evict-2026-05-12"
	betaCacheDiagnosis    = "cache-diagnosis-2026-04-07"
	betaFastMode          = "fast-mode-2026-02-01"
	betaTiming            = "timing-2026-09-09"
	betaThinkingResume    = "thinking-resumption-2026-07-17"
	betaAFK               = "afk-mode-2026-01-31"
	betaClaudeCode        = "claude-code-20250219"
)

// knownBeta reports a flag this router understands: one the table above builds
// from, or one the provider's data names. A client that is not Claude Code may
// ask for these and nothing else.
func knownBeta(b *upstream.Beta, f string) bool {
	if b != nil && slices.Contains(b.Base, f) {
		return true
	}
	switch f {
	case betaOAuth, betaContext1M, betaRedactThinking, betaMidSystem, betaMidOutputConfig,
		betaPerTurnControl, betaMidToolChanges, betaInlineTools, betaClearAt, betaDangerousToolUse,
		betaAdvisorTool, betaAdvancedToolUse, betaEffort, betaServerFallback, betaFallbackCredit,
		betaStructuredOutputs, betaThinkingDisplay, betaThinkingBinding, betaExtendedCache,
		betaCacheEvict, betaCacheDiagnosis, betaFastMode, betaTiming, betaThinkingResume,
		betaAFK, betaClaudeCode:
		return true
	}
	return false
}

// betaInput is what the beta list of one Claude request depends on besides the
// model and the body.
type betaInput struct {
	// OAuth says the request carries a Claude login's token.
	OAuth bool
	// FirstParty says the request ends on the provider's own API.
	FirstParty bool
	// Native says the client is a confirmed Claude Code, which keeps its own list.
	Native bool
	// Client is the flags the client sent, already checked.
	Client []string
}

// betaList is the anthropic-beta value for one request. The provider's base
// flags always go; the rest follow the model, the body and what the client
// asked for, so the list matches the tool's current wire shape instead of a
// fixed superset. A confirmed native client starts from its own list, minus the
// redaction flag when it asks for summarized thinking, and the flags the model
// and the body call for are added to it. Order is kept and nothing repeats; a
// client flag the table does not know passes only from a confirmed native one.
func betaList(b *upstream.Beta, model string, body []byte, in betaInput) string {
	if b == nil {
		return strings.Join(dedupe(in.Client), ",")
	}
	flags := make([]string, 0, len(b.Base)+len(in.Client)+12)
	display := gjson.GetBytes(body, "thinking.display").String()
	if in.Native {
		for _, f := range in.Client {
			if f == betaRedactThinking && (display == "summarized" || display == "updates") {
				continue
			}
			flags = append(flags, f)
		}
		if in.OAuth && !slices.Contains(flags, betaOAuth) {
			at := slices.Index(flags, betaClaudeCode) + 1
			flags = slices.Insert(flags, at, betaOAuth)
		}
	}
	has := func(f string) bool { return slices.Contains(in.Client, f) }
	add := func(f string) {
		if !slices.Contains(flags, f) {
			flags = append(flags, f)
		}
	}
	when := func(f string, cond bool) {
		if cond || has(f) {
			add(f)
		}
	}

	m := canonicalModel(model)
	heavy := strings.HasPrefix(m, "claude-opus") || strings.HasPrefix(m, "claude-sonnet")
	sonnet5 := m == "claude-sonnet-5" || strings.HasPrefix(m, "claude-sonnet-5-")
	facts := readBody(body)
	mid := facts.midSystem || has(betaMidSystem)

	for _, f := range b.Base {
		if f == betaOAuth && !in.OAuth {
			continue
		}
		add(f)
	}
	if in.OAuth {
		add(betaOAuth)
	}
	when(betaContext1M, strings.Contains(strings.ToLower(model), "[1m]"))
	if mid {
		add(betaMidSystem)
	}
	when(betaMidToolChanges, !sonnet5 && (in.FirstParty && heavy || mid))
	when(betaMidOutputConfig, facts.outputConfig)
	when(betaPerTurnControl, m == "claude-opus-5-5" || strings.Contains(m, "fable-5-1"))
	when(betaInlineTools, in.FirstParty && heavy)
	when(betaAdvisorTool, in.FirstParty && heavy || toolNamed(body, "advisor_"))
	when(betaAdvancedToolUse, heavy || toolNamed(body, "tool_search"))
	when(betaClearAt, facts.clearAt)
	when(betaDangerousToolUse, gjson.GetBytes(body, "safeguards").Exists())
	when(betaEffort, heavy)
	when(betaServerFallback, gjson.GetBytes(body, "fallbacks").Exists())
	when(betaFallbackCredit, gjson.GetBytes(body, "fallback_credit_token").Exists() || in.OAuth && gjson.GetBytes(body, "fallbacks").Exists())
	when(betaStructuredOutputs, gjson.GetBytes(body, "output_config.format.type").String() == "json_schema" || gjson.GetBytes(body, "response_format").IsObject())
	when(betaThinkingBinding, gjson.GetBytes(body, "thinking.block_binding").Exists())
	if gjson.GetBytes(body, "thinking.type").String() != "disabled" {
		when(betaThinkingDisplay, display == "updates")
	}
	when(betaFastMode, gjson.GetBytes(body, "speed").String() == "fast")
	when(betaExtendedCache, in.OAuth || facts.hourTTL)
	when(betaCacheEvict, gjson.GetBytes(body, "evict_on_complete").Exists())
	when(betaCacheDiagnosis, gjson.GetBytes(body, "diagnostics").Exists())
	for _, f := range in.Client {
		if in.Native && f == betaRedactThinking && (display == "summarized" || display == "updates") {
			continue
		}
		// A client that is not Claude Code may ask only for a flag this router
		// knows; anything else would put a shape the real tool never sends on a
		// request disguised as it.
		if !in.Native && !knownBeta(b, f) {
			continue
		}
		add(f)
	}
	return strings.Join(flags, ",")
}

// canonicalModel is the model id without a context suffix or a provider prefix.
func canonicalModel(model string) string {
	m := strings.ToLower(model)
	if i := strings.LastIndexByte(m, '['); i >= 0 && strings.HasSuffix(m, "]") {
		m = m[:i]
	}
	if i := strings.LastIndexByte(m, '/'); i >= 0 {
		m = m[i+1:]
	}
	return m
}

// bodyFacts are what the beta list reads out of a request's messages and
// cache-control marks, found in one walk of the body.
type bodyFacts struct {
	midSystem    bool // a system turn after the first user turn, the only shape its beta is for
	outputConfig bool // a message that carries output_config
	clearAt      bool // a clear_at on a message or a content block
	hourTTL      bool // a one-hour cache_control anywhere
}

// readBody walks the system blocks, the tools and each message once.
func readBody(body []byte) bodyFacts {
	var f bodyFacts
	hour := func(v gjson.Result) bool { return v.Get("cache_control.ttl").String() == "1h" }
	gjson.GetBytes(body, "system").ForEach(func(_, b gjson.Result) bool {
		f.hourTTL = f.hourTTL || hour(b)
		return !f.hourTTL
	})
	if !f.hourTTL {
		gjson.GetBytes(body, "tools").ForEach(func(_, t gjson.Result) bool {
			f.hourTTL = f.hourTTL || hour(t)
			return !f.hourTTL
		})
	}
	sawUser := false
	gjson.GetBytes(body, "messages").ForEach(func(_, m gjson.Result) bool {
		// One pass over the message's own keys, so a long content array is walked
		// once and never searched for by path.
		m.ForEach(func(k, v gjson.Result) bool {
			switch k.String() {
			case "role":
				switch v.String() {
				case "user":
					sawUser = true
				case "system":
					f.midSystem = f.midSystem || sawUser
				}
			case "output_config":
				f.outputConfig = true
			case "clear_at":
				f.clearAt = f.clearAt || v.Type != gjson.Null
			case "content":
				v.ForEach(func(_, b gjson.Result) bool {
					if !b.IsObject() {
						return true
					}
					b.ForEach(func(bk, bv gjson.Result) bool {
						switch bk.String() {
						case "clear_at":
							f.clearAt = f.clearAt || bv.Type != gjson.Null
						case "cache_control":
							f.hourTTL = f.hourTTL || bv.Get("ttl").String() == "1h"
						}
						return true
					})
					return true
				})
			}
			return true
		})
		return true
	})
	return f
}

// toolNamed reports a tool whose type or name starts with, or for a tool search,
// contains the word.
func toolNamed(body []byte, word string) bool {
	for _, t := range gjson.GetBytes(body, "tools").Array() {
		typ, name := strings.ToLower(t.Get("type").String()), strings.ToLower(t.Get("name").String())
		if strings.HasPrefix(word, "advisor") {
			if strings.HasPrefix(typ, word) || strings.HasPrefix(name, word) {
				return true
			}
			continue
		}
		if strings.Contains(typ, word) || strings.Contains(name, word) {
			return true
		}
	}
	return false
}

func dedupe(in []string) []string {
	out := make([]string, 0, len(in))
	for _, f := range in {
		if f != "" && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// accountHeader reads the value of a login's account header from the first of
// the stored fields that holds one, in the connection's data or its provider
// specific data.
func accountHeader(conn repository.Connection, a *upstream.AccountHeader) string {
	return a.Value(conn.Data)
}

// nativeScope reports a Claude Messages client on an Anthropic-format endpoint
// that is not a provider login the router disguises as Claude Code: the
// API-key Anthropic entry or an Anthropic-typed node. Those upstreams take the
// client's fields and headers as sent. A disguised login keeps the translated
// path, because its request is rebuilt for the tool's own wire and its answer
// gets the client's tool names back; other Claude-format vendors keep it
// because their layers reject the client's fields.
func (c *call) nativeScope() bool {
	if c.format != translate.FormatClaude || c.dest.format != translate.FormatClaude {
		return false
	}
	if c.dest.node != nil {
		return c.dest.node.Type == upstream.NodeTypeAnthropic
	}
	return c.dest.provider == "anthropic" && (c.dest.entry.OAuth == nil || !c.dest.entry.OAuth.Disguise)
}

// withAnthropicHeaders clones an auth block and adds the client's anthropic-*
// headers, so a shared entry is never mutated.
func withAnthropicHeaders(a *upstream.Auth, in http.Header) *upstream.Auth {
	if a == nil {
		return nil
	}
	clone := *a
	clone.Headers = make(map[string]string, len(a.Headers)+len(in))
	for k, v := range a.Headers {
		clone.Headers[k] = v
	}
	// An Anthropic-format upstream takes the client's beta list as an open
	// list: its capabilities arrive as new values and must not be allowlisted.
	if beta := strings.Join(dedupe(clientFlags(in)), ","); beta != "" {
		clone.Headers["anthropic-beta"] = beta
	}
	for name, vals := range anthropicHeaders(in) {
		if len(vals) == 0 {
			continue
		}
		for k := range clone.Headers {
			if strings.EqualFold(k, name) {
				delete(clone.Headers, k)
			}
		}
		clone.Headers[name] = strings.Join(vals, ",")
	}
	return &clone
}

// anthropicResponseHeaders picks the upstream response headers a Claude Code
// client reads: retry timing, retryability and the unified rate-limit window.
func anthropicResponseHeaders(h http.Header) http.Header {
	out := http.Header{}
	for name, vals := range h {
		low := strings.ToLower(name)
		if low != "retry-after" && low != "x-should-retry" && !strings.HasPrefix(low, "anthropic-ratelimit-") {
			continue
		}
		var kept []string
		for _, v := range vals {
			if len(v) <= maxAnthropicHeaderBytes && !text.HasASCIIControl(v) {
				kept = append(kept, v)
			}
		}
		if len(kept) > 0 {
			out[name] = kept
		}
	}
	return out
}

// answerHeaders are the upstream response headers a Claude Code client reads,
// for a call in native scope. Any other call passes none, so a vendor's own
// rate-limit headers never describe the router.
func (c *call) answerHeaders(h http.Header) http.Header {
	if !c.nativeScope() {
		return nil
	}
	return anthropicResponseHeaders(h)
}
