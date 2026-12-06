package claude

import (
	"context"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

const claudeUsageURL = "https://api.anthropic.com/api/oauth/usage?cedar_ember=1"

// Read gets a Claude Code login's windows. The service answers a spent window
// as a number used out of 100, and names a model's own weekly window in either
// the top-level keys or the limits list.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	h := r.ClaudeHeaders(quota.BearerFor(e, a))
	raw, stop, early, earlyErr := r.GetOK(ctx, "Claude", quota.Request{URL: claudeUsageURL, Headers: h})
	if stop {
		return early, earlyErr
	}
	return parse(raw), nil
}

func parse(raw []byte) quota.Reading {
	out := quota.Reading{Quotas: map[string]quota.Quota{}, Plan: "Claude Code"}
	data := gjson.ParseBytes(raw)
	if w := data.Get("five_hour"); quota.UtilWindow(w) {
		out.Quotas["Session (5h)"] = quota.Named(quota.Share(w.Get("utilization").Float(), quota.StampOf(w.Get("resets_at"))), "Session (5h)")
	}
	if w := data.Get("seven_day"); quota.UtilWindow(w) {
		out.Quotas["Weekly (7d)"] = quota.Named(quota.Share(w.Get("utilization").Float(), quota.StampOf(w.Get("resets_at"))), "Weekly (7d)")
	}
	data.ForEach(func(key, w gjson.Result) bool {
		name, ok := strings.CutPrefix(key.String(), "seven_day_")
		if !ok || !quota.UtilWindow(w) {
			return true
		}
		label := "Weekly " + name + " (7d)"
		out.Quotas[label] = quota.Named(quota.Share(w.Get("utilization").Float(), quota.StampOf(w.Get("resets_at"))), label)
		return true
	})
	for _, limit := range data.Get("limits").Array() {
		if limit.Get("kind").String() != "weekly_scoped" {
			continue
		}
		name := strings.ToLower(strings.TrimSpace(limit.Get("scope.model.display_name").String()))
		if name == "" || !limit.Get("percent").Exists() {
			continue
		}
		label := "Weekly " + name + " (7d)"
		out.Quotas[label] = quota.Named(quota.Share(limit.Get("percent").Float(), quota.StampOf(limit.Get("resets_at"))), label)
	}
	out.ResetCredits = grants(data.Get("cedar_ember"))
	if len(out.Quotas) == 0 {
		out.Message = "Claude reported no quota"
	}
	return out
}

// grants reads the free refills an account holds. Every grant is listed, paused
// and spent ones included, so the page can say why one cannot be used; only the
// usable ones count.
func grants(block gjson.Result) *quota.ResetCredits {
	if !block.Get("eligible").Bool() || !block.Get("grants").IsArray() {
		return nil
	}
	out := &quota.ResetCredits{
		NextGrantID:    block.Get("next_grant_id").String(),
		CooldownUntil:  quota.Stamp(quota.StampOf(block.Get("cooldown_until"))),
		WeeklyResetsAt: quota.Stamp(quota.StampOf(block.Get("weekly_resets_at"))),
	}
	for _, g := range block.Get("grants").Array() {
		id := g.Get("id").String()
		if id == "" {
			continue
		}
		left := int(g.Get("resets_left").Int())
		paused := g.Get("paused").Bool()
		c := quota.Credit{
			ID: id, Label: g.Get("label").String(),
			ResetsLeft: left, ResetsTotal: int(g.Get("resets_total").Int()),
			Paused: paused, UsableNow: g.Get("usable_now").Bool(),
			UseRequiresLimit: g.Get("use_requires_limit").Bool(),
			StartsAt:         quota.Stamp(quota.StampOf(g.Get("starts_at"))),
			EndsAt:           quota.Stamp(quota.StampOf(g.Get("ends_at"))),
		}
		for _, clear := range g.Get("clears").Array() {
			if v := clear.String(); v != "" {
				c.Clears = append(c.Clears, v)
			}
		}
		if !paused && left > 0 {
			out.AvailableCount += left
		}
		out.Credits = append(out.Credits, c)
	}
	if out.AvailableCount == 0 {
		return nil
	}
	if out.NextGrantID != "" {
		for i := range out.Credits {
			if out.Credits[i].ID == out.NextGrantID {
				out.ExpiresAt = out.Credits[i].EndsAt
				break
			}
		}
	}
	return out
}
