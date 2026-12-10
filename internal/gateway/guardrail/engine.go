package guardrail

import (
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
)

// Engine compiles the saved policy once and hands the same one to every request
// until the document changes. It keeps the last policy that compiled, so a
// settings read that fails does not turn the checks off.
type Engine struct {
	cur atomic.Pointer[loaded]
	bad atomic.Pointer[failed]
}

type loaded struct {
	raw string
	p   *Policy
}

// failed is the last document that did not compile. Keeping it spares a bad
// document up to 32 regex compiles on every request.
type failed struct {
	raw  string
	err  error
	told atomic.Bool
}

// Policy returns the compiled form of a guardrails document, as stored.
func (e *Engine) Policy(raw string) (*Policy, error) {
	if l := e.cur.Load(); l != nil && l.raw == raw {
		return l.p, nil
	}
	if f := e.bad.Load(); f != nil && f.raw == raw {
		return nil, f.err
	}
	p, err := Parse([]byte(raw))
	if err != nil {
		e.bad.Store(&failed{raw: raw, err: err})
		return nil, err
	}
	e.cur.Store(&loaded{raw: raw, p: p})
	return p, nil
}

// FirstFailure is true once for each document that failed to compile, so the
// caller can say so without repeating it on every request.
func (e *Engine) FirstFailure(raw string) bool {
	f := e.bad.Load()
	return f != nil && f.raw == raw && f.told.CompareAndSwap(false, true)
}

// Last is the policy that last compiled, or nil when none has.
func (e *Engine) Last() *Policy {
	if l := e.cur.Load(); l != nil {
		return l.p
	}
	return nil
}

// Allow names the destinations a request may reach unchecked. The operator sets
// it in the environment; the dashboard cannot change it.
type Allow struct {
	Providers []string
	Models    []string
	Hosts     []string
	Nets      []netip.Prefix
}

// Exempt reports whether a request routed to this provider, model and endpoint
// goes out as it is. A host name is compared as written and never resolved.
func (a Allow) Exempt(provider, model, endpoint string) bool {
	provider, model = strings.ToLower(provider), strings.ToLower(model)
	if slices.Contains(a.Providers, provider) || slices.Contains(a.Models, model) || slices.Contains(a.Models, provider+"/"+model) {
		return true
	}
	if len(a.Hosts) == 0 && len(a.Nets) == 0 {
		return false
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if slices.Contains(a.Hosts, host) {
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	return slices.ContainsFunc(a.Nets, func(p netip.Prefix) bool { return p.Contains(addr) })
}
