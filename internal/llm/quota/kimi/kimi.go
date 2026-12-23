package kimi

import (
	"context"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

const kimiUsageURL = "https://api.kimi.com/coding/v1/usages"

// Read gets a Kimi coding plan. A pasted key travels raw in x-api-key; a
// login's token goes as a bearer and names the device it was made for.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	// Only a Kimi Code key has the coding-plan usage endpoint; a Moonshot
	// Platform key goes to another host and has no quota.
	if a.Conn.AuthType == "apikey" && e.PlatformKey(a.Token) {
		return quota.Reading{Plan: "Kimi", Message: "Moonshot Platform keys have no quota endpoint. Sign in with Kimi Code to see plan usage."}, nil
	}
	h := quota.Identity(e)
	if a.Conn.AuthType == "oauth" || a.Conn.AuthType == "access_token" {
		quota.Bearer(h, a.Token)
		if e.OAuth != nil && e.OAuth.Account != nil {
			if id := e.OAuth.Account.Value(a.Conn.Data); id != "" {
				h[e.OAuth.Account.Name] = id
			}
		}
	} else {
		h = quota.Keyed(e, h, a.Token)
	}
	raw, stop, early, earlyErr := r.GetOK(ctx, "Kimi", quota.Request{URL: kimiUsageURL, Headers: h})
	if stop {
		return early, earlyErr
	}
	return parseKimi(raw), nil
}

func parseKimi(raw []byte) quota.Reading {
	out := quota.Reading{Quotas: map[string]quota.Quota{}, Plan: "Kimi Coding"}
	data := gjson.ParseBytes(raw)
	for _, u := range []gjson.Result{data.Get("usage"), data.Get("Usage")} {
		total := u.Get("limit").Float()
		if total <= 0 {
			total = u.Get("Limit").Float()
		}
		if total <= 0 {
			continue
		}
		used := u.Get("used").Float()
		if used == 0 {
			used = u.Get("Used").Float()
		}
		reset := u.Get("resetTime")
		if !reset.Exists() {
			reset = u.Get("ResetTime")
		}
		q := quota.Window(used, total, quota.StampOf(reset))
		q.DisplayName = "Weekly"
		out.Quotas["Weekly"] = q
		break
	}
	// A plan reports several named rate limits; each keeps its own row, and the
	// tightest of them names a row by its own index so none overwrites another.
	for i, item := range data.Get("limits").Array() {
		d := item.Get("detail")
		total := d.Get("limit").Float()
		if total <= 0 {
			total = d.Get("Limit").Float()
		}
		if total <= 0 {
			continue
		}
		remaining := d.Get("remaining").Float()
		if remaining == 0 {
			remaining = d.Get("Remaining").Float()
		}
		reset := d.Get("resetTime")
		if !reset.Exists() {
			reset = d.Get("reset_at")
		}
		if !reset.Exists() {
			reset = d.Get("resetAt")
		}
		key := "Limit " + quota.NumberText(float64(i+1))
		name := item.Get("name").String()
		if name == "" {
			name = item.Get("displayName").String()
		}
		if name != "" {
			key = name
		}
		q := quota.Window(total-remaining, total, quota.StampOf(reset))
		q.DisplayName = name
		q.Recurring = true
		out.Quotas[key] = q
	}
	if plan := data.Get("user.membership.level").String(); plan != "" {
		out.Plan = kimiPlan(plan)
	}
	if len(out.Quotas) == 0 {
		out.Message = "Kimi reported no quota"
	}
	return out
}

// kimiPlan turns a membership level into the name the service sells it under.
func kimiPlan(level string) string {
	switch level {
	case "LEVEL_BASIC":
		return "Kimi Moderato"
	case "LEVEL_STANDARD":
		return "Kimi Allegretto"
	case "LEVEL_PRO":
		return "Kimi Allegro"
	}
	return "Kimi Coding"
}
