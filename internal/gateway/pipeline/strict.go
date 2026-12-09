package pipeline

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

// strictHeader asks for strict translation on one request. It can only tighten:
// the operator's setting is a floor a client cannot lower.
const strictHeader = "X-Rllm-Strict"

// strictOn reports whether this request must be refused rather than lose
// content: the operator's setting, or the client's header. The router's own
// calls (the plan, a probe, a smart choice) are never strict, because a refusal
// there would fail a request the client did not make.
func (c *call) strictOn(ctx context.Context) bool {
	if c.in.Internal || c.p == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(c.in.Header.Get(strictHeader)), "on") {
		return true
	}
	if c.p.d.Settings == nil {
		return false
	}
	doc, err := c.p.d.Settings.Effective(ctx)
	return err == nil && doc.Bool("strictTranslationEnabled", false)
}

// checkLosses measures what the destination cannot carry from the request as
// the client sent it, before the writer's own preparation replaces media with a
// line of text. In strict mode a loss that changes the answer refuses the
// request; otherwise every loss is remembered so the route line can say so.
func (c *call) checkLosses(ctx context.Context, d destination) (Output, bool) {
	c.dropped = translate.Losses(c.req, c.format, d.format, c.tctx.Caps)
	if len(c.dropped) == 0 || !c.strictOn(ctx) {
		return Output{}, true
	}
	refused := translate.Refusable(c.dropped)
	if len(refused) == 0 {
		return Output{}, true
	}
	msg := logName(d.provider+"/"+d.model) + " cannot carry " + lossNames(refused) +
		"; resend without it, or use a model that supports it"
	return c.fail(http.StatusBadRequest, "invalid_request", msg), false
}

// reported is what the route line and the span say was left out. A Claude
// destination keeps only a thinking block Anthropic signed, so reasoning that
// crossed from another wire is always left out and no client can act on it;
// naming it on every turn is noise.
func (c *call) reported() []translate.Loss {
	if c.dest.format != translate.FormatClaude {
		return c.dropped
	}
	return slices.DeleteFunc(slices.Clone(c.dropped), func(l translate.Loss) bool { return l == translate.LossReasoning })
}

// droppedNote is the route line's account of what was left out, naming kinds
// and never content.
func (c *call) droppedNote() string {
	losses := c.reported()
	if len(losses) == 0 {
		return ""
	}
	return " · DROPPED " + lossNames(losses)
}

// lossNames lists the kinds of content a destination left out, by kind only.
func lossNames(losses []translate.Loss) string {
	names := make([]string, len(losses))
	for i, l := range losses {
		names[i] = string(l)
	}
	return strings.Join(names, ", ")
}
