package translate

import (
	"slices"
	"strings"

	"rllmx/app/llm/routing"
	"rllmx/app/llm/upstream"
)

// ModelThinking are the two thinking settings a registry model may carry, in
// the grammar of a name suffix.
type ModelThinking struct {
	// Default applies only when the request asks for nothing.
	Default string
	// Fixed is decided by the model id and beats everything else.
	Fixed string
}

// ResolveThinking decides what thinking a request gets. The order is the model's
// fixed setting, then the name suffix, then the provider's override, then the
// client's own field, then the model's default. A model that does not reason
// gets none.
func ResolveThinking(suffix routing.Thinking, override, client Thinking, model ModelThinking, c upstream.Capability) Thinking {
	if !c.Reasoning {
		return Thinking{}
	}
	if t := fromSuffix(model.Fixed); t.Set() {
		return t
	}
	if suffix.Set() {
		return Thinking{Mode: suffix.Mode, Level: suffix.Level, Budget: suffix.Budget}
	}
	if override.Set() {
		return override
	}
	if client.Set() {
		return client
	}
	return fromSuffix(model.Default)
}

// ClampLevel moves a thinking level into the set a model serves, because an
// upstream answers a level outside it with a 400. A served level is kept; max and
// ultra read as the highest served; any other falls to the highest served level
// below it, and a level under the floor rises to it. With no set known the level
// is returned as it came.
func ClampLevel(level string, served []string) string {
	level = strings.ToLower(strings.TrimSpace(level))
	served = slices.DeleteFunc(slices.Clone(served), func(l string) bool { return l == "none" })
	if len(served) == 0 || slices.Contains(served, level) {
		return level
	}
	if level == "max" || level == "ultra" {
		return served[len(served)-1]
	}
	order := []string{"minimal", "low", "medium", "high", "xhigh"}
	at := slices.Index(order, level)
	if at < 0 {
		return served[0]
	}
	for i := at; i >= 0; i-- {
		if slices.Contains(served, order[i]) {
			return order[i]
		}
	}
	return served[0]
}

func fromSuffix(v string) Thinking {
	if v == "" {
		return Thinking{}
	}
	s := routing.ParseThinking(v)
	return Thinking{Mode: s.Mode, Level: s.Level, Budget: s.Budget}
}

// DropThinkingForPrefill removes thinking from a request whose last message is
// not the user's: a model asked to continue its own turn cannot also start a
// thinking block.
func DropThinkingForPrefill(r *Request) {
	if n := len(r.Messages); n > 0 && r.Messages[n-1].Role == RoleAssistant {
		r.Thinking = Thinking{}
	}
}

// ValidOverrideLevel reports a mode an operator may fix for a provider: the
// ones the provider page writes, and the only ones a stored override is read
// back as.
func ValidOverrideLevel(level string) bool {
	switch level {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max":
		return true
	}
	return false
}
