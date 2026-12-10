package metrics

import (
	"slices"
	"strconv"
	"sync"
)

// The guardrail series. The rule label is a built-in detector id or "custom", so
// an admin's rule names never become label values and the series count stays
// fixed.
var (
	guardActions  = [...]string{"detect", "redact", "mask", "block"}
	guardRefusals = [...]string{"block", "limit", "unsafe", "unavailable"}
)

type guardCounts struct {
	mu       sync.Mutex
	rules    []string
	findings map[[2]string]uint64
	refusals map[string]uint64
}

// GuardrailRules sets the rule ids the findings family writes. It runs once at
// start, before any request.
func (r *Registry) GuardrailRules(ids []string) {
	if r == nil {
		return
	}
	g := &r.guard
	g.mu.Lock()
	g.rules = append(slices.Clone(ids), "custom")
	g.mu.Unlock()
}

// Guardrail counts matches of one rule under one action. A rule that is not
// built in is counted as "custom". Nil-safe.
func (r *Registry) Guardrail(rule string, custom bool, action string, n int) {
	if r == nil || n <= 0 || !slices.Contains(guardActions[:], action) {
		return
	}
	g := &r.guard
	g.mu.Lock()
	defer g.mu.Unlock()
	if custom || !slices.Contains(g.rules, rule) {
		rule = "custom"
	}
	if g.findings == nil {
		g.findings = map[[2]string]uint64{}
	}
	g.findings[[2]string{rule, action}] += uint64(n)
}

// GuardrailRefusal counts a request the guardrails refused, by reason. Nil-safe.
func (r *Registry) GuardrailRefusal(reason string) {
	if r == nil || !slices.Contains(guardRefusals[:], reason) {
		return
	}
	g := &r.guard
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.refusals == nil {
		g.refusals = map[string]uint64{}
	}
	g.refusals[reason]++
}

func (r *Registry) writeGuardrail(out *writer) {
	g := &r.guard
	g.mu.Lock()
	findings := make([]sample, 0, len(g.rules)*len(guardActions))
	for _, rule := range g.rules {
		for _, action := range guardActions {
			findings = append(findings, sample{
				labels: pair("rule", rule) + pair("action", action),
				value:  strconv.FormatUint(g.findings[[2]string{rule, action}], 10),
			})
		}
	}
	refusals := make([]sample, 0, len(guardRefusals))
	for _, reason := range guardRefusals {
		refusals = append(refusals, sample{labels: pair("reason", reason), value: strconv.FormatUint(g.refusals[reason], 10)})
	}
	g.mu.Unlock()
	out.family("rllmx_guardrail_findings", "counter", "Matches of the outbound guardrails by rule and action. Custom rules share the rule \"custom\".", findings)
	out.family("rllmx_guardrail_refusals", "counter", "Requests the guardrails refused, by reason: block, limit, unsafe or unavailable.", refusals)
}
