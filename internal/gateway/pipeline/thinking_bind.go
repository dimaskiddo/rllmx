package pipeline

import (
	"cmp"
	"context"
	"net/http"
	"regexp"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// thinkingTracked reports a destination whose reasoning is remembered. A Claude
// one is tracked on the provider's own API only, because only Anthropic's own
// signatures are worth keeping; a gateway that merely speaks the format signs
// nothing the router can vouch for. A Chat Completions upstream is tracked when it
// wants its reasoning text back with the tool calls (DeepSeek, Kimi), and Codex
// because it wants the encrypted item it issued.
func (c *call) thinkingTracked(d destination) bool {
	if d.node != nil || d.entry.ID == "" {
		return false
	}
	switch d.format {
	case translate.FormatClaude:
		return c.officialBase(d)
	case translate.FormatOpenAI:
		return cmp.Or(d.entry.Transport.ReasoningInject, upstream.ModelReasoningScope(d.model)) != ""
	case translate.FormatResponses:
		return d.entry.Executor == upstream.ExecutorCodex && !c.serverHoldsHistory()
	}
	return false
}

// serverHoldsHistory reports a Responses call whose conversation lives upstream
// or is being compacted: its turns are not the ones a later request replays.
func (c *call) serverHoldsHistory() bool {
	return strings.HasSuffix(c.in.Path, "/compact") ||
		gjson.GetBytes(c.in.Body, "previous_response_id").Exists() || gjson.GetBytes(c.in.Body, "conversation").Exists()
}

// bindThinking gives the translation context the store of signed thinking for
// this destination and the tap that fills it. Nothing is installed without a
// cache or for a destination that is not tracked, so every other route reads and
// writes exactly what it did before.
func (c *call) bindThinking(ctx context.Context, d destination) {
	c.thinking = nil
	c.forgetHeard()
	if !c.thinkingTracked(d) {
		return
	}
	b := c.p.d.Thinking
	store := newThinkingStore(c.replays(ctx), c.in.Caller.ID, d.provider, d.model, b.Turns, b.Issued)
	if store == nil {
		return
	}
	c.thinking = store
	c.tctx.Signed = store
	c.tctx.OnThinking = c.hearThinking
	c.tctx.OnToolUse = c.hearToolUse
	c.tctx.Warn = c.p.noteDroppedFormat
}

// maxWarnedPrefixes bounds the signature formats named in the log.
const maxWarnedPrefixes = 100

// noteDroppedFormat logs, once per four-character prefix, a signature that was
// dropped because neither the router nor the upstream vouches for it, so a new
// signature format is noticed. Never more than the prefix is logged.
func (p *Pipeline) noteDroppedFormat(prefix string) {
	if p.d.Log == nil || prefix == "" {
		return
	}
	p.warnMu.Lock()
	_, seen := p.warned[prefix]
	fresh := !seen && len(p.warned) < maxWarnedPrefixes
	if fresh {
		if p.warned == nil {
			p.warned = map[string]struct{}{}
		}
		p.warned[prefix] = struct{}{}
	}
	p.warnMu.Unlock()
	if !fresh {
		return
	}
	p.d.Log.Warnf("claude: dropped a thinking block whose signature starts %q and is not a form this router knows", logName(prefix))
}

// forgetHeard drops what an attempt heard, so an answer that failed and moved on to
// another account leaves nothing in the turn that account answers.
func (c *call) forgetHeard() { c.heard, c.segments = nil, nil }

// hearThinking and hearToolUse are the taps of one attempt. A turn is the blocks
// heard before a call and the call itself, so each call closes a segment.
func (c *call) hearThinking(b translate.ThinkingBlock) {
	// A client that speaks the Claude format replays its own blocks, so only the
	// signature is kept for it.
	if c.format == translate.FormatClaude && b.Type != "reasoning" {
		b.Text = ""
	}
	c.heard = append(c.heard, b)
}

func (c *call) hearToolUse(id string) {
	if id == "" {
		return
	}
	c.segments = append(c.segments, translate.ThinkingSegment{ToolUseID: id, Blocks: c.heard})
	c.heard = nil
}

// streamTap passes the pump what a same-format Claude stream needs read: the
// pump forwards that stream as it came, so the codec reader never sees it.
func (c *call) streamTap() (func(translate.ThinkingBlock), func(string)) {
	if c.thinking == nil {
		return nil, nil
	}
	return c.hearThinking, c.hearToolUse
}

// rememberThinking stores what the answer said, once it is accepted. A client
// that speaks the Claude format replays its own blocks, so only the signatures
// are kept for it; any other client gets the turn kept under the tool calls that
// follow it. A thinking block heard after the last call belongs to no call and is
// not part of a turn that can be sent back.
func (c *call) rememberThinking() {
	if c.thinking == nil {
		return
	}
	segs, tail := c.segments, c.heard
	c.forgetHeard()
	for _, seg := range segs {
		for _, b := range seg.Blocks {
			if b.Type == "thinking" {
				c.thinking.Issued(b.Signature)
			}
		}
	}
	for _, b := range tail {
		if b.Type == "thinking" {
			c.thinking.Issued(b.Signature)
		}
	}
	if (c.format == translate.FormatClaude && c.dest.format == translate.FormatClaude) || len(tail) > 0 {
		return
	}
	// Anthropic and Codex bind a block to the account it was issued to.
	c.thinking.conn = c.row.ConnectionID
	c.thinking.RememberSegments(segs)
}

// restoreThinking writes the Claude body again for the account that will send it,
// when the store holds blocks for a turn of this request, or when the body already
// carries blocks put back for an earlier attempt: those belong to that account and
// are refused anywhere else. A request with nothing to restore keeps the body
// written once before the account was known, so the common path pays one lookup
// per tool turn and no rewrite.
func (c *call) restoreThinking(conn repository.Connection) error {
	carried := len(c.tctx.Restored) > 0
	c.tctx.Connection = ""
	if c.thinking == nil || c.req == nil || !(carried || c.storeHoldsATurn(conn.ID)) {
		return nil
	}
	codec, ok := translate.Lookup(c.dest.format)
	if !ok {
		return nil
	}
	c.tctx.Connection, c.tctx.Restored = conn.ID, nil
	body, err := c.writeBody(c.dest, codec)
	if err != nil {
		return err
	}
	c.body = body
	return nil
}

// storeHoldsATurn reports a request with an assistant turn that called a tool and
// carries no reasoning of its own, whose calls the store has a turn for under this
// account: the only turn a stored block can be put in.
func (c *call) storeHoldsATurn(connID string) bool {
	for _, m := range c.req.Messages {
		if m.Role != translate.RoleAssistant || len(m.ToolCalls) == 0 || m.Reasoning != "" || m.ReasoningSignature != "" || len(m.Thinking) > 0 {
			continue
		}
		ids := make([]string, len(m.ToolCalls))
		for i, tc := range m.ToolCalls {
			ids[i] = tc.ID
		}
		if _, ok := c.thinking.Restore(ids, connID); ok {
			return true
		}
	}
	return false
}

// thinkingRefusals are the two answers Anthropic gives to a signed thinking
// block it will not take back: the signature is not its own, or a block of the
// last assistant message was changed. The quotes around the names vary with the
// surface that relays the error, so they are optional.
var thinkingRefusals = []*regexp.Regexp{
	regexp.MustCompile("(?i)invalid\\s+[`'\"]?signature[`'\"]?\\s+in\\s+[`'\"]?thinking[`'\"]?\\s+block"),
	regexp.MustCompile("(?i)thinking[`'\"]?\\s+or\\s+[`'\"]?redacted_thinking[`'\"]?\\s+blocks\\s+in\\s+the\\s+latest\\s+assistant\\s+message\\s+cannot\\s+be\\s+modified"),
}

func thinkingRefused(message string) bool {
	for _, re := range thinkingRefusals {
		if re.MatchString(message) {
			return true
		}
	}
	return false
}

// withoutRestoredThinking reports whether to send once more: the answer was a
// 400 that names a thinking block, and this request carried blocks the router put
// back. It forgets those turns, so the next send leaves them out and a block the
// client sent itself is never taken out. try sends once more and does not ask
// again, so a second refusal is the answer.
func (c *call) withoutRestoredThinking(e executor.UpstreamError) bool {
	if c.thinking == nil || e.Status != http.StatusBadRequest || len(c.tctx.Restored) == 0 {
		return false
	}
	if !thinkingRefused(e.Message) {
		return false
	}
	// The store no longer holds these turns, and the body that was refused still
	// carries them, so the send that follows writes it again without them.
	c.thinking.Forget(c.tctx.Restored)
	if c.p.d.Log != nil {
		c.p.d.Log.Warnf("claude/%s rejected restored thinking, resending without it", logName(c.dest.model))
	}
	return true
}
