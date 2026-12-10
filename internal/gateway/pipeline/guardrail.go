package pipeline

import (
	"context"
	"errors"
	"net/http"

	"github.com/dimaskiddo/rllmx/internal/gateway/guardrail"
	"github.com/dimaskiddo/rllmx/internal/llm/stream"
)

// guardKey is the settings row's key for the guardrail document.
const guardKey = "guardrails"

// GuardMeter counts what the guardrails found and refused. A rule that is not a
// built-in detector is counted as custom.
type GuardMeter interface {
	Guardrail(rule string, custom bool, action string, n int)
	GuardrailRefusal(reason string)
}

// Guardrail is the outbound guardrail's wiring: the policy cache and the places a
// request may go unchecked.
type Guardrail struct {
	Engine *guardrail.Engine
	Allow  guardrail.Allow
	Meter  GuardMeter
}

// guardState is what one request's guardrail check left behind.
type guardState struct {
	policy *guardrail.Policy
	vault  *guardrail.Vault
	// found is what the first scan hit, before any destination was chosen.
	found guardrail.Findings
	// keep leaves the placeholders in an answer, for a panel member whose text
	// goes to a judge and not to the client.
	keep    bool
	note    string
	rewrote bool
}

// guardrails checks the request once before it is routed. It rewrites nothing:
// each destination is rewritten as it is built, because a combo member reads the
// client's body again. A block is decided there too, so a destination the
// operator exempted can still answer. What fails here is a request the check
// cannot vouch for.
func (c *call) guardrails(ctx context.Context) (Output, bool) {
	g := c.p.d.Guard
	if g == nil || g.Engine == nil || c.p.d.Settings == nil || c.req == nil {
		return Output{}, true
	}
	p, err := c.guardPolicy(ctx)
	if err != nil {
		g.refuse("unavailable", c)
		return c.fail(http.StatusServiceUnavailable, "guardrail", "The request cannot be checked right now"), false
	}
	if !p.Active() {
		return Output{}, true
	}
	// The vault exists before any panel member is copied, so every member and
	// the judge number their placeholders from one table.
	c.guard.policy, c.guard.vault = p, guardrail.NewVault()
	found, err := guardrail.Scan(c.req, p)
	if err != nil && p.Enforcing() {
		return c.guardRefuse(err), false
	}
	c.guard.found = found
	c.countGuard(found)
	return Output{}, true
}

// guardPolicy reads the policy. A settings read that fails uses the last policy
// that compiled; with none, an enforcing check cannot be told from none, so it
// refuses instead of letting the request through.
func (c *call) guardPolicy(ctx context.Context) (*guardrail.Policy, error) {
	g := c.p.d.Guard
	doc, err := c.p.d.Settings.Effective(ctx)
	if err != nil {
		c.guardWarn("cannot be read", err)
		return c.guardLast(err)
	}
	raw, _ := doc.GetRaw(guardKey)
	p, err := g.Engine.Policy(raw)
	if err != nil {
		if g.Engine.FirstFailure(raw) {
			c.guardWarn("do not compile", err)
		}
		return c.guardLast(err)
	}
	return p, nil
}

// guardLast is the last policy that compiled, or the failure when none has.
func (c *call) guardLast(err error) (*guardrail.Policy, error) {
	if last := c.p.d.Guard.Engine.Last(); last != nil {
		return last, nil
	}
	return nil, err
}

// guardWarn says a check is running on an old policy, or on none: the admin
// cannot tell otherwise. The error is the parser's and names no pattern.
func (c *call) guardWarn(what string, err error) {
	if c.p.d.Log != nil {
		c.p.d.Log.Warnf("pipeline: the guardrail settings %s: %v", what, err)
	}
}

func (c *call) guardRefuse(err error) Output {
	reason := "unsafe"
	if errors.Is(err, guardrail.ErrLimit) {
		reason = "limit"
	}
	c.p.d.Guard.refuse(reason, c)
	msg := "The request cannot be checked for secrets and personal data"
	if reason == "limit" {
		msg = "The request is too large to be checked for secrets and personal data"
	}
	return c.fail(http.StatusBadRequest, "guardrail", msg)
}

func (g *Guardrail) refuse(reason string, c *call) {
	if g.Meter != nil {
		g.Meter.GuardrailRefusal(reason)
	}
	if c.p.d.Log != nil {
		c.p.d.Log.Infof("id=%s GUARDRAIL refused (%s)", logName(c.in.RequestID), reason)
	}
}

// applyGuardrail rewrites the request in hand for the destination it is built
// for, or refuses it. A destination the operator exempted gets the request as
// it is.
func (c *call) applyGuardrail(d destination) (Output, bool) {
	p := c.guard.policy
	if !p.Active() || c.req == nil {
		return Output{}, true
	}
	if c.p.d.Guard.Allow.Exempt(d.provider, d.model, c.url()) {
		c.guard.note = " · GUARD exempt"
		return Output{}, true
	}
	// A policy that only detects cannot change the request, so the first look
	// already said everything an apply would.
	found := c.guard.found
	if p.Enforcing() {
		var err error
		if found, err = guardrail.Apply(c.req, p, c.guard.vault); err != nil {
			return c.guardRefuse(err), false
		}
	}
	if b, ok := found.Blocking(); ok {
		c.p.d.Guard.refuse("block", c)
		return c.fail(http.StatusBadRequest, "guardrail", "Request blocked by the guardrails: it carries "+categoryWord(b.Category)), false
	}
	c.guard.note = " · GUARD " + found.Names()
	c.guard.rewrote = c.guard.rewrote || found.Rewrites()
	return Output{}, true
}

func categoryWord(category string) string {
	switch category {
	case guardrail.CategorySecret:
		return "a secret"
	case guardrail.CategoryPII:
		return "personal data"
	}
	return "text a rule forbids"
}

// countGuard records the rules the first look found, once per request: a combo
// member or a panel copy reads the body again and must not count it again.
func (c *call) countGuard(found guardrail.Findings) {
	m := c.p.d.Guard.Meter
	if m == nil {
		return
	}
	for _, f := range found {
		m.Guardrail(f.Rule, f.Category == guardrail.CategoryCustom, string(f.Action), f.Count)
	}
}

// guardedAnswer is true when this answer's text carries placeholders that must
// go back to what they stand for.
func (c *call) guardedAnswer() bool {
	return c.guard.vault.Len() > 0 && !c.guard.keep
}

// guardRestore is the stream's restorer, or nil when the request masked nothing.
func (c *call) guardRestore() stream.Restorer {
	if !c.guardedAnswer() {
		return nil
	}
	return c.guard.vault
}

// guardDone releases the secrets once the request is over.
func (c *call) guardDone() { c.guard.vault.Drop() }

// guardFeature is the name the usage row carries when a request was rewritten.
func (c *call) guardFeature() string {
	if c.guard.rewrote {
		return "guardrail"
	}
	return ""
}

// guardHolds is true when the request carries something an enforcing policy
// will rewrite or refuse. Its prompt must not reach a cache key or an embedder.
func (c *call) guardHolds() bool {
	return c.guard.policy.Enforcing() && len(c.guard.found) > 0
}
