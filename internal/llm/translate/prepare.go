package translate

import (
	"slices"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// Prepare applies the concerns that hold for every upstream, in the order the
// rest depends on: thinking first (it decides token headroom), then what the
// model cannot read, then the shape of tool calls. Format-specific preparation
// (Claude cache markers, Gemini turn order) happens inside the codec that
// writes that format.
func Prepare(r *Request, c *Ctx) {
	// A field the hub does not model belongs to the format it came from; written
	// into another one it is at best ignored and at worst refused.
	if c.ClientFormat != c.TargetFormat {
		r.Extra = nil
	}
	DropForeignHostedTools(r, c.ClientFormat, c.TargetFormat)
	if c.Thinking.Set() {
		r.Thinking = c.Thinking
	}
	DropThinkingForPrefill(r)
	StripUnreadable(r, c.Caps)
	EnsureToolIDs(r)
	FixMissingToolResults(r)
	AdjustMaxTokens(r, c.Caps)
}

// DropForeignHostedTools removes the hosted tools a request carries when the
// upstream speaks a different tool wire than the client did. A server tool is a
// declaration for the wire it was written on (an Anthropic server tool does
// nothing on an OpenAI body, and the upstream refuses the unknown type), so it
// is passed on only inside one family: Anthropic's, or OpenAI's two APIs.
func DropForeignHostedTools(r *Request, client, target string) {
	if SameToolWire(client, target) {
		return
	}
	kept := r.Tools[:0:0]
	for _, t := range r.Tools {
		if len(t.Raw) == 0 {
			kept = append(kept, t)
		}
	}
	r.Tools = kept
	// A choice that names a tool this request no longer carries would tell the
	// upstream to call a function it was never sent.
	if tc := r.ToolChoice; tc != nil && tc.Mode == "tool" && !slices.ContainsFunc(kept, func(t Tool) bool { return t.Name == tc.Name }) {
		r.ToolChoice = &ToolChoice{Mode: "auto"}
	}
}

// SameToolWire reports whether two formats declare hosted tools the same way.
func SameToolWire(a, b string) bool {
	if a == b {
		return true
	}
	family := func(f string) string {
		switch f {
		case FormatClaude:
			return "anthropic"
		case FormatOpenAI, FormatResponses:
			return "openai"
		}
		return f
	}
	return family(a) == family(b)
}

// Finish writes the final upstream body: the parameter rules run last, on the
// bytes, so they see everything an injection added.
func Finish(body []byte, rules []upstream.ParamRule) []byte { return ApplyParams(body, rules) }
