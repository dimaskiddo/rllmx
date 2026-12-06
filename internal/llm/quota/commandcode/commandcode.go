package commandcode

import (
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

const commandCodeBase = "https://api.commandcode.ai"

// Read gets the account's credits and its two windows. The identity
// headers are the CLI's, from the provider's data file.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	h := quota.KeyedFor(e, a)
	h["Accept"] = "application/json"
	raw, stop, early, earlyErr := r.GetOK(ctx, "Command Code", quota.Request{URL: commandCodeBase + "/alpha/whoami?limits=1", Headers: h})
	if stop {
		return early, earlyErr
	}
	org := gjson.GetBytes(raw, "org.id").String()
	credits, stop, early, earlyErr := r.GetOK(ctx, "Command Code", quota.Request{URL: commandCodeURL("/alpha/billing/credits", org), Headers: h})
	if stop {
		return early, earlyErr
	}
	out := quota.Reading{Quotas: map[string]quota.Quota{}, Plan: "Command Code"}
	var period time.Time
	if subs, ok := r.TryOK(ctx, quota.Request{URL: commandCodeURL("/alpha/billing/subscriptions", org), Headers: h}); ok {
		if name := gjson.GetBytes(subs, "data.planId").String(); name != "" {
			out.Plan = name
		}
		period = quota.StampOf(gjson.GetBytes(subs, "data.currentPeriodEnd"))
	}
	out.Quotas["Credits"] = commandCodeCredits(credits, period)
	data := gjson.ParseBytes(credits)
	for _, w := range []struct{ path, label string }{
		{"windowLimits.fiveHour", "Session (5h)"},
		{"windowLimits.weekly", "Weekly"},
	} {
		v := data.Get(w.path)
		if !v.IsObject() {
			continue
		}
		q := quota.Window(v.Get("used").Float(), v.Get("cap").Float(), quota.StampOf(v.Get("resetAt")))
		q.DisplayName, q.Recurring = w.label, true
		out.Quotas[w.label] = q
	}
	return out, nil
}

// commandCodeCredits is the credit balance the account holds. The plan's cap is
// not in the answer, so the row is a balance and not a window.
func commandCodeCredits(raw []byte, reset time.Time) quota.Quota {
	data := gjson.ParseBytes(raw).Get("credits")
	left := data.Get("monthlyCredits").Float() + data.Get("purchasedCredits").Float() + data.Get("freeCredits").Float()
	q := quota.Balance(left, "credits", "")
	q.ResetAt = quota.Stamp(reset)
	q.DisplayName = "Credits"
	return q
}

// commandCodeURL adds the organisation to a billing address.
func commandCodeURL(path, org string) string {
	if org == "" {
		return commandCodeBase + path
	}
	return commandCodeBase + path + "?orgId=" + url.QueryEscape(strings.TrimSpace(org))
}
