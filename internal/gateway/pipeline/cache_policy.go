package pipeline

import (
	"net/http"
	"path"
	"slices"
	"strconv"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

// CachePolicyHeader names the position of the rule that covered a response.
const CachePolicyHeader = "X-Rllm-Cache-Policy"

// Cache modes a policy may name.
const (
	modeOff      = "off"
	modeExact    = "exact"
	modeSemantic = "semantic"
)

// The request kinds a policy may exclude.
const (
	excludeTools       = "tools"
	excludeTemperature = "nonzero-temperature"
	excludeAttachments = "attachments"
	excludeToolResults = "tool-results"
	excludeThinking    = "thinking"
)

// MaxCachePolicies bounds the rule list the settings row may hold.
const MaxCachePolicies = 32

// CachePolicy is one rule over the cache: which requests it covers and what the
// cache does for them. A field left empty matches everything.
type CachePolicy struct {
	// Route is the client API: chat, messages, responses, gemini or ollama.
	Route string `json:"route,omitempty"`
	// Model is a glob over the model the client asked for, or the one it was
	// routed to (provider/model), whichever matches.
	Model string `json:"model,omitempty"`
	// Mode is off, exact or semantic. Semantic never exceeds what the global
	// setting allows.
	Mode string `json:"mode"`
	// Threshold overrides the similarity threshold for this rule, 0.8 to 0.99.
	Threshold float64 `json:"threshold,omitempty"`
	// TTLSeconds overrides the entry lifetime for this rule.
	TTLSeconds int `json:"ttlSeconds,omitempty"`
	// Exclude lists request kinds this rule never serves from the cache.
	Exclude []string `json:"exclude,omitempty"`
}

// cachePolicyRoutes maps a client format to the route name a policy uses.
var cachePolicyRoutes = map[string]string{
	translate.FormatOpenAI:    "chat",
	translate.FormatClaude:    "messages",
	translate.FormatResponses: "responses",
	translate.FormatGemini:    "gemini",
	translate.FormatOllama:    "ollama",
}

// CachePolicyRoutes lists the route names a policy may use.
func CachePolicyRoutes() []string {
	return []string{"chat", "messages", "responses", "gemini", "ollama"}
}

// CachePolicyExcludes lists the request kinds a policy may exclude.
func CachePolicyExcludes() []string {
	return []string{excludeTools, excludeTemperature, excludeAttachments, excludeToolResults, excludeThinking}
}

// ValidCachePolicy reports whether a rule is well formed; the settings write
// refuses a list with one that is not.
func ValidCachePolicy(p CachePolicy) bool {
	if p.Route != "" && !slices.Contains(CachePolicyRoutes(), p.Route) {
		return false
	}
	if len(p.Model) > 128 || text.HasASCIIControl(p.Model) {
		return false
	}
	if p.Model != "" {
		if _, err := path.Match(p.Model, ""); err != nil {
			return false
		}
	}
	switch p.Mode {
	case modeOff, modeExact, modeSemantic:
	default:
		return false
	}
	if p.Threshold != 0 && (p.Threshold < minThreshold || p.Threshold > maxThreshold) {
		return false
	}
	if p.TTLSeconds < 0 || p.TTLSeconds > int(maxCacheTTL.Seconds()) {
		return false
	}
	if len(p.Exclude) > len(CachePolicyExcludes()) {
		return false
	}
	for _, e := range p.Exclude {
		if !slices.Contains(CachePolicyExcludes(), e) {
			return false
		}
	}
	return true
}

// matches reports whether a rule covers a request on this route for these model
// names. A glob that does not parse matches nothing.
func (p CachePolicy) matches(route string, models ...string) bool {
	if p.Route != "" && p.Route != route {
		return false
	}
	if p.Model == "" {
		return true
	}
	for _, m := range models {
		if ok, err := path.Match(p.Model, m); err == nil && ok {
			return true
		}
	}
	return false
}

// firstPolicy is the first rule that covers the request, and its position, or
// -1 when none does. The first match wins, so an operator orders the list from
// the specific to the general.
func firstPolicy(list []CachePolicy, route string, models ...string) (CachePolicy, int) {
	for i, p := range list {
		if p.matches(route, models...) {
			return p, i
		}
	}
	return CachePolicy{}, -1
}

// excluded reports whether the request is a kind the rule excludes. The kinds
// are read from the hub request the client sent, so a rule sees what the client
// asked for and not what a saver or a skill added.
func excluded(p CachePolicy, r *translate.Request) bool {
	return slices.ContainsFunc(p.Exclude, func(kind string) bool { return requestIs(kind, r) })
}

func requestIs(kind string, r *translate.Request) bool {
	switch kind {
	case excludeTools:
		return len(r.Tools) > 0
	case excludeTemperature:
		t := r.Params.Temperature
		return t != nil && *t != 0
	case excludeAttachments:
		for _, m := range r.Messages {
			for _, p := range m.Content {
				if p.Type != translate.PartText {
					return true
				}
			}
		}
	case excludeToolResults:
		for _, m := range r.Messages {
			if m.Role == translate.RoleTool || len(m.ToolCalls) > 0 {
				return true
			}
		}
	case excludeThinking:
		return r.Thinking.Set() && r.Thinking.Mode != "none"
	}
	return false
}

// ReadPolicies reads the policy list from the setting's raw JSON. A malformed
// list or entry is left out, never half read: an unreadable rule must not turn
// a cache the operator narrowed into one that is wide open, so on any problem
// every entry the list holds is refused instead. The settings write uses this
// same reader, so what it accepts is exactly what a request later reads.
func ReadPolicies(v gjson.Result) (out []CachePolicy, bad bool) {
	list := v.Get("policies")
	if !list.Exists() {
		return nil, false
	}
	if !list.IsArray() || len(list.Array()) > MaxCachePolicies {
		return nil, true
	}
	for _, e := range list.Array() {
		p, ok := readPolicy(e)
		if !ok {
			return nil, true
		}
		out = append(out, p)
	}
	return out, false
}

func readPolicy(e gjson.Result) (CachePolicy, bool) {
	if !e.IsObject() {
		return CachePolicy{}, false
	}
	var p CachePolicy
	seen := map[string]bool{}
	known := true
	e.ForEach(func(k, _ gjson.Result) bool {
		switch name := k.String(); name {
		case "route", "model", "mode", "threshold", "ttlSeconds", "exclude":
			// Two readers take a different one of two equal keys, so the rule
			// is refused rather than read by whichever parser looks first.
			known = !seen[name]
			seen[name] = true
		default:
			known = false
		}
		return known
	})
	if !known {
		return CachePolicy{}, false
	}
	for _, f := range []struct {
		key string
		dst *string
	}{{"route", &p.Route}, {"model", &p.Model}, {"mode", &p.Mode}} {
		if v := e.Get(f.key); v.Exists() {
			if v.Type != gjson.String {
				return CachePolicy{}, false
			}
			*f.dst = v.String()
		}
	}
	if v := e.Get("threshold"); v.Exists() {
		if v.Type != gjson.Number {
			return CachePolicy{}, false
		}
		p.Threshold = v.Float()
	}
	if v := e.Get("ttlSeconds"); v.Exists() {
		if v.Type != gjson.Number || v.Float() != float64(v.Int()) {
			return CachePolicy{}, false
		}
		p.TTLSeconds = int(v.Int())
	}
	if v := e.Get("exclude"); v.Exists() {
		if !v.IsArray() {
			return CachePolicy{}, false
		}
		for _, x := range v.Array() {
			if x.Type != gjson.String {
				return CachePolicy{}, false
			}
			p.Exclude = append(p.Exclude, x.String())
		}
	}
	return p, ValidCachePolicy(p)
}

// carriesWork reports a conversation whose meaning is not in its last user
// text: a tool result, a tool call, or an attachment. Two requests with the
// same sentence and different results behind it are different questions, so the
// similarity layer never answers one from the other.
func carriesWork(r *translate.Request) bool {
	return requestIs(excludeToolResults, r) || requestIs(excludeAttachments, r)
}

// applyPolicy narrows the cache settings by the first rule that covers this
// request. serve is false when the request must not touch the cache at all:
// the rule says off, an excluded kind is present, or the rule list could not be
// read. The rule's own threshold and lifetime replace the global ones, and
// "exact" turns the similarity layer off for the request. The settings are
// returned as a copy; the shared projection is never changed.
func (c *call) applyPolicy(s cacheSettings) (out cacheSettings, serve bool) {
	c.cachePolicy = -1
	if s.PoliciesBad {
		c.noteCache("", "bypass")
		return s, false
	}
	if len(s.Policies) == 0 {
		return s, true
	}
	route := cachePolicyRoutes[c.format]
	p, i := firstPolicy(s.Policies, route, c.asked, c.requested, c.dest.provider+"/"+c.dest.model)
	if i < 0 {
		return s, true
	}
	c.cachePolicy = i
	if p.Mode == modeOff {
		c.noteCache("", "bypass")
		return s, false
	}
	if excluded(p, c.req) {
		c.noteCache("", "bypass")
		return s, false
	}
	if p.TTLSeconds > 0 {
		s.TTL = time.Duration(p.TTLSeconds) * time.Second
	}
	if p.Mode == modeExact {
		s.Semantic.Enabled = false
	}
	if p.Threshold > 0 {
		s.Semantic.Threshold = p.Threshold
	}
	return s, true
}

// noteCache records what the cache did for this request, for the response
// header and the counter. The first outcome stands: a combo's later member does
// not rewrite what the client's request already was.
func (c *call) noteCache(layer, result string) {
	if c.cacheResult != "" {
		return
	}
	c.cacheLayer, c.cacheResult = layer, result
}

// countCache records the one lookup outcome this request had. A request the
// cache never considered (it asked for nothing, or the cache is off) counts
// nothing, so the counter measures the cache's own decisions.
func (c *call) countCache() {
	if c.p.d.CacheMeter == nil || c.in.Internal {
		return
	}
	result, layer := c.cacheResult, c.cacheLayer
	if result == "" && c.cacheKey != "" {
		// Consulted, answered by a provider, and stored: a miss on every layer
		// that looked.
		result = cacheMiss
		layer = "exact"
		if len(c.cacheVec) > 0 {
			layer = "semantic"
		}
	}
	if result == "" {
		return
	}
	if layer == "" {
		layer = "exact"
	}
	c.p.d.CacheMeter.Lookup(layer, result)
}

// policyHeader says which rule covered the response, for a client debugging why
// an answer was or was not cached. It names a position, never the rule's text.
func (c *call) policyHeader(h http.Header) {
	if c.cachePolicy >= 0 && (c.cacheResult != "" || c.cacheKey != "") {
		h.Set(CachePolicyHeader, strconv.Itoa(c.cachePolicy))
	}
}
