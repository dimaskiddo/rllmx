package pipeline

import (
	"context"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/gateway/switcher"
	"github.com/dimaskiddo/rllmx/internal/llm/routing"
)

// autoSwitch moves a request for a watched model or combo to its configured
// second model or combo once the task it belongs to has sent the rule's limit of
// requests. The count is read from the request, so there is no state to keep.
// It leaves the request exactly as it arrived on every other path, so a missing
// setting or an unreachable target never refuses one.
func (c *call) autoSwitch(ctx context.Context) {
	if c.in.Internal || c.p == nil || c.p.d.Settings == nil || c.p.d.Resolver == nil || c.req == nil {
		return
	}
	if c.headerOff(switcher.BypassHeader) || c.rules.Reroute != "" {
		return
	}
	doc, err := c.p.d.Settings.Effective(ctx)
	if err != nil {
		return
	}
	s := switcher.Read(doc)
	if len(s.Rules) == 0 {
		return
	}
	asked, err := c.p.d.Resolver.Resolve(ctx, c.req.Model)
	if err != nil {
		return
	}
	idx := -1
	for i, r := range s.Rules {
		if watches(r.Model, c.req.Model, asked) {
			idx = i
			break
		}
	}
	if idx < 0 {
		return
	}
	r := s.Rules[idx]
	if switcher.TaskSteps(c.req) < r.Limit {
		return
	}
	// A key is moved only between two things it may call. One that may not call
	// the watched model is left to be refused for it, not served by the second.
	if !c.reachable(ctx, c.req.Model) || !c.reachable(ctx, r.Target) {
		return
	}
	if c.p.d.Log != nil {
		c.p.d.Log.Debugf("auto-switch: %s -> %s key=%s", c.req.Model, r.Target, c.in.Caller.ID)
	}
	c.req.Model, c.requested, c.switchedTo = r.Target, r.Target, r.Target
}

// watches reports whether a rule's model names what was asked: the name as asked
// (a combo's name included), a model's provider/model form, or its bare id when
// the rule names no provider. A combo's members are not looked into.
func watches(rule, asked string, t routing.Target) bool {
	if rule == asked || rule == t.Provider+"/"+t.Model {
		return true
	}
	return !strings.Contains(rule, "/") && rule == t.Model
}
