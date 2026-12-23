package saver

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/gateway/saver/caveman"
	"github.com/dimaskiddo/rllmx/internal/gateway/saver/headroom"
	"github.com/dimaskiddo/rllmx/internal/gateway/saver/ponytail"
	"github.com/dimaskiddo/rllmx/internal/gateway/saver/prompt"
	"github.com/dimaskiddo/rllmx/internal/gateway/saver/rtk"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

// Compressor is the Headroom client, owned by its own package.
type Compressor = headroom.Compressor

// Headroom is the sidecar's setting, owned by its own package.
type Headroom = headroom.Options

// On reports whether any saver is enabled.
func (o Options) On() bool {
	return o.RTK || o.Headroom.Enabled || o.Caveman.Enabled || o.Ponytail.Enabled || o.Custom.Enabled
}

// Options is one request's saver configuration, read from the settings row.
type Options struct {
	RTK      bool
	Headroom Headroom
	Caveman  Prompt
	Ponytail Prompt
	Custom   Custom
}

// Prompt is one built-in prompt saver. Mode is "always" or "smart"; smart
// injects only when the latest user message is about the saver's topic.
type Prompt struct {
	Enabled bool
	Level   string
	Mode    string
}

// Custom is the operator's own system prompt.
type Custom struct {
	Enabled bool
	Text    string
	// Pairs are user/assistant examples the active preset prepends after the
	// leading system turns. They are skipped when the conversation opens on a
	// tool result or uses a server-side conversation id.
	Pairs []Pair
}

// Pair is one example exchange a custom prompt preset carries.
type Pair struct {
	User      string `json:"user"`
	Assistant string `json:"assistant"`
}

// Preset is one named custom prompt: a system text and its example pairs.
type Preset struct {
	Name   string `json:"name"`
	System string `json:"system"`
	Pairs  []Pair `json:"pairs"`
}

// PromptConfig is the stored set of presets and the name of the active one.
type PromptConfig struct {
	Active  string   `json:"active"`
	Presets []Preset `json:"presets"`
}

// Stats is what one request's savers did, for the redacting log line.
type Stats struct {
	Saved   int
	Filters []string
	Prompts []string
	// Levels names the level each injected prompt ran at, as "caveman=full".
	Levels []string
	// CustomChars is the length of the injected custom prompt, never its text.
	CustomChars int
	Headroom    bool
	Note        string
	// Skipped names the savers that were on but had nothing to act on, so a
	// request's log line says why one is absent.
	Skipped []string
}

// Changed reports whether anything was rewritten.
func (s Stats) Changed() bool {
	return s.Saved > 0 || len(s.Prompts) > 0 || s.Headroom || s.Note != ""
}

// Line renders the log line: counts and names only, never prompt text and never
// the sidecar's address.
func (s Stats) Line() string {
	var parts []string
	if len(s.Filters) > 0 {
		parts = append(parts, "rtk="+strings.Join(s.Filters, "+")+" saved="+strconv.Itoa(s.Saved)+"B")
	}
	if s.Headroom {
		parts = append(parts, "headroom=on")
	}
	if s.Note != "" {
		parts = append(parts, "headroom="+s.Note)
	}
	if len(s.Prompts) > 0 {
		parts = append(parts, "prompts="+strings.Join(s.Prompts, "+"))
	}
	return strings.Join(parts, " ")
}

// Names is the compact list the usage row keeps: which savers acted, never how
// much text they held.
func (s Stats) Names() string {
	parts := make([]string, 0, len(s.Filters)+len(s.Prompts)+1)
	parts = append(parts, s.Filters...)
	if s.Headroom || s.Note != "" {
		parts = append(parts, "headroom")
	}
	return strings.Join(append(parts, s.Prompts...), ",")
}

// The two prompt topics, each package's data paired with the shared scorer. They
// are scored together, because the reference weighs a term by how many topics
// use it.
var (
	cavemanTopic  = prompt.Topic{Name: "caveman", Description: caveman.Description, Triggers: caveman.Triggers, Keywords: caveman.Keywords, Threshold: caveman.Threshold}
	ponytailTopic = prompt.Topic{Name: "ponytail", Description: ponytail.Description, Triggers: ponytail.Triggers, Keywords: ponytail.Keywords, Threshold: ponytail.Threshold}
)

// saverTopics are the topics a smart mode scores against.
var saverTopics = []prompt.Topic{cavemanTopic, ponytailTopic}

// Apply runs every enabled saver on the hub request in the reference's order:
// tool output, the sidecar, then the prompts. It never returns an error: a step
// that cannot run leaves the request as it was.
func Apply(ctx context.Context, comp *Compressor, r *translate.Request, o Options) Stats {
	var st Stats
	if r == nil {
		return st
	}
	if o.RTK {
		applyRTK(r, &st)
	}
	if o.Headroom.Enabled && comp != nil {
		res := comp.Apply(ctx, r, o.Headroom)
		st.Headroom = res.Compressed
		st.Note = res.Note
	}
	query := ""
	if o.Caveman.Mode == "smart" || o.Ponytail.Mode == "smart" {
		query = prompt.LatestUser(r)
	}
	applyPrompt(r, o.Caveman, caveman.Level, cavemanTopic, query, "caveman", &st)
	applyPrompt(r, o.Ponytail, ponytail.Level, ponytailTopic, query, "ponytail", &st)
	if o.Custom.Enabled {
		if text := strings.TrimSpace(o.Custom.Text); r.AppendSystem(text) {
			st.Prompts = append(st.Prompts, "custom")
			st.CustomChars = len(text)
		}
		if injectPairs(r, o.Custom.Pairs) > 0 && !slices.Contains(st.Prompts, "custom") {
			st.Prompts = append(st.Prompts, "custom")
		}
	}
	return st
}

// applyRTK compacts the text of every successful tool result in place. A result
// is matched to the tool that made it through the call id, so a Read tool's
// output, which a later Edit must match byte for byte, is never rewritten.
func applyRTK(r *translate.Request, st *Stats) {
	seen := map[string]bool{}
	names := toolNames(r.Messages)
	for i := range r.Messages {
		m := &r.Messages[i]
		if m.Role != translate.RoleTool || m.Error {
			continue
		}
		tool := names[m.ToolCallID]
		for j := range m.Content {
			part := &m.Content[j]
			if part.Type != translate.PartText {
				continue
			}
			out, name := rtk.Compress(part.Text, tool)
			if name == "" {
				continue
			}
			st.Saved += len(part.Text) - len(out)
			part.Text = out
			if !seen[name] {
				seen[name] = true
				st.Filters = append(st.Filters, name)
			}
		}
	}
	if len(st.Filters) == 0 {
		st.Skipped = append(st.Skipped, "rtk")
	}
}

// toolNames maps each tool call id of the conversation to the tool's name.
func toolNames(msgs []translate.Message) map[string]string {
	names := map[string]string{}
	for _, m := range msgs {
		for _, c := range m.ToolCalls {
			if c.ID != "" && c.Name != "" {
				names[c.ID] = cmp.Or(c.Declared, c.Name)
			}
		}
	}
	return names
}

// injectPairs prepends the preset's example exchanges after the leading
// system turns, unless the conversation opens on a tool result or is a
// server-side conversation. It returns how many pairs were added.
func injectPairs(r *translate.Request, pairs []Pair) int {
	if len(pairs) == 0 {
		return 0
	}
	start := 0
	for start < len(r.Messages) && r.Messages[start].Role == translate.RoleSystem {
		start++
	}
	if start < len(r.Messages) {
		first := r.Messages[start]
		if first.Role == translate.RoleTool {
			return 0
		}
	}
	if alreadyHasPairs(r.Messages, start, pairs) {
		return 0
	}
	add := make([]translate.Message, 0, len(pairs)*2)
	for _, p := range pairs {
		add = append(add, translate.Message{Role: translate.RoleUser, Content: translate.TextPart(p.User)},
			translate.Message{Role: translate.RoleAssistant, Content: translate.TextPart(p.Assistant)})
	}
	r.Messages = append(append(slices.Clone(r.Messages[:start]), add...), r.Messages[start:]...)
	return len(pairs)
}

func alreadyHasPairs(msgs []translate.Message, start int, pairs []Pair) bool {
	if start+len(pairs)*2 > len(msgs) {
		return false
	}
	for i, p := range pairs {
		if msgs[start+2*i].Role != translate.RoleUser || msgs[start+2*i].Text() != p.User ||
			msgs[start+2*i+1].Role != translate.RoleAssistant || msgs[start+2*i+1].Text() != p.Assistant {
			return false
		}
	}
	return true
}

// applyPrompt injects one configured prompt, honouring its activation mode. The
// scorer weighs a term by how many topics use it, so the peers travel with it.
func applyPrompt(r *translate.Request, p Prompt, level func(string) string, t prompt.Topic, query, label string, st *Stats) {
	text := level(p.Level)
	if !p.Enabled || text == "" {
		return
	}
	if p.Mode == "smart" && !t.Match(query, saverTopics...) {
		st.Skipped = append(st.Skipped, label)
		return
	}
	if r.AppendSystem(text) {
		st.Prompts = append(st.Prompts, label)
		st.Levels = append(st.Levels, label+"="+p.Level)
	}
}
