package stream

import (
	"strings"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

// Restorer turns the placeholders a request was masked with back into the
// values they stand for. The request's vault implements it.
type Restorer interface {
	Replace(text string) string
	// ReplaceArgs restores inside a JSON string, so tool-call arguments stay valid.
	ReplaceArgs(text string) string
	// Prefix is what every placeholder starts with.
	Prefix() string
	// MaxToken is the longest a placeholder can be.
	MaxToken() int
}

// holdback restores placeholders in a stream whose deltas split them anywhere.
// It keeps back only a trailing piece that could still grow into a placeholder,
// never more than one placeholder's length per field, and gives it up when the
// text diverges or the stream ends.
type holdback struct {
	r         Restorer
	text      string
	reasoning string
	args      map[int]string
	// custom is the calls whose arguments are raw text: a Responses custom tool
	// call says so on its first delta only, and its text is no JSON string.
	custom map[int]bool
}

func newHoldback(r Restorer) *holdback {
	return &holdback{r: r, args: map[int]string{}, custom: map[int]bool{}}
}

func (h *holdback) argsReplace(idx int) func(string) string {
	if h.custom[idx] {
		return h.r.Replace
	}
	return h.r.ReplaceArgs
}

// apply restores the chunk in place. A chunk that ends the answer carries what
// was still held.
func (h *holdback) apply(ch *translate.Chunk) {
	ch.Text = h.feed(&h.text, ch.Text, h.r.Replace)
	ch.Reasoning = h.feed(&h.reasoning, ch.Reasoning, h.r.Replace)
	for i := range ch.ToolCalls {
		d := &ch.ToolCalls[i]
		if d.Custom {
			h.custom[d.Index] = true
		}
		pending := h.args[d.Index]
		d.Arguments = h.feed(&pending, d.Arguments, h.argsReplace(d.Index))
		h.args[d.Index] = pending
	}
	if ch.FinishReason != "" {
		h.drain(ch)
	}
}

// drain adds everything still held to the chunk, restored as far as it can be.
func (h *holdback) drain(ch *translate.Chunk) {
	ch.Text += h.r.Replace(h.text)
	ch.Reasoning += h.r.Replace(h.reasoning)
	h.text, h.reasoning = "", ""
	for idx, p := range h.args {
		if p != "" {
			ch.ToolCalls = append(ch.ToolCalls, translate.ToolCallDelta{Index: idx, Arguments: h.argsReplace(idx)(p)})
		}
		delete(h.args, idx)
		delete(h.custom, idx)
	}
}

// rest is a chunk of what is still held, for the end of a stream.
func (h *holdback) rest() (translate.Chunk, bool) {
	var ch translate.Chunk
	h.drain(&ch)
	return ch, ch.Text != "" || ch.Reasoning != "" || len(ch.ToolCalls) > 0
}

// feed returns what can go to the client now and keeps the rest in pending.
func (h *holdback) feed(pending *string, in string, replace func(string) string) string {
	if in == "" && *pending == "" {
		return ""
	}
	s := *pending + in
	cut := h.holdFrom(s)
	*pending = s[cut:]
	return replace(s[:cut])
}

// holdFrom is where the held tail of s starts: the first position whose rest
// is the start of a placeholder that has not closed yet, or len(s).
func (h *holdback) holdFrom(s string) int {
	open, limit := h.r.Prefix(), h.r.MaxToken()
	for i := max(0, len(s)-limit+1); i < len(s); i++ {
		if s[i] != open[0] {
			continue
		}
		t := s[i:]
		if strings.HasPrefix(open, t) || (strings.HasPrefix(t, open) && !strings.Contains(t, ">>") && len(t) < limit) {
			return i
		}
	}
	return len(s)
}
