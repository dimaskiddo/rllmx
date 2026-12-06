package grokcli

import (
	"context"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

const (
	grokBillingURL = "https://cli-chat-proxy.grok.com/v1/billing?format=credits"
	grokUserURL    = "https://cli-chat-proxy.grok.com/v1/user?include=subscription"
)

// Read gets the CLI's billing period and the weekly credit share. The
// account's own headers are sent, since the service is the CLI's.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	h := quota.BearerFor(e, a)
	h["User-Agent"] = "grok-shell/1.0.44 (linux; x86_64)"
	h["x-xai-token-auth"] = "xai-grok-cli"
	h["x-grok-client-identifier"] = "grok-shell"
	h["x-grok-client-version"] = "1.0.44"
	h["x-grok-client-mode"] = "headless"
	for _, f := range []struct{ header, field string }{{"x-email", "email"}, {"x-userid", "userId"}} {
		if v := quota.Stored(a.Conn, f.field); v != "" {
			h[f.header] = v
		}
	}
	billing, stop, early, earlyErr := r.GetOK(ctx, "Grok", quota.Request{URL: grokBillingURL, Headers: h})
	if stop {
		return early, earlyErr
	}
	out := parseGrokBilling(billing)
	// The user record names the plan; a failure there says nothing about the
	// limits, so it is not reported.
	if user, ok := r.TryOK(ctx, quota.Request{URL: grokUserURL, Headers: h}); ok {
		if name := grokPlan(user); name != "" {
			out.Plan = name
		}
	}
	if len(out.Quotas) == 0 {
		out.Message = "Grok reported no quota"
	}
	return out, nil
}

// parseGrokBilling reads the billing answer, which wraps its fields in `val`.
func parseGrokBilling(raw []byte) quota.Reading {
	out := quota.Reading{Quotas: map[string]quota.Quota{}, Plan: "Grok"}
	data := gjson.ParseBytes(raw)
	if v := data.Get("val"); v.IsObject() {
		data = v
	}
	reset := quota.StampOf(data.Get("billingPeriodEnd"))
	if reset.IsZero() {
		reset = quota.StampOf(data.Get("currentPeriod.end"))
	}
	if limit := quota.Field(data, "monthly_limit"); limit > 0 {
		used := quota.Field(data, "included_used")
		if used == 0 {
			used = quota.Field(data, "total_used")
		}
		out.Quotas["Monthly included"] = quota.Named(quota.Window(used, limit, reset), "Monthly included")
	}
	if cap := quota.Field(data, "on_demand_cap"); cap > 0 {
		out.Quotas["On-demand"] = quota.Named(quota.Window(quota.Field(data, "on_demand_used"), cap, reset), "On-demand")
	}
	if left := quota.Field(data, "prepaid_balance"); left > 0 {
		q := quota.Balance(left, "USD", "$")
		out.Quotas["Prepaid"] = quota.Named(q, "Prepaid")
	}
	if pct := gjson.Get(data.Raw, "creditUsagePercent"); pct.Exists() {
		out.Quotas["Weekly SuperGrok"] = quota.Named(quota.Share(pct.Float(), reset), "Weekly SuperGrok")
	}
	return out
}

// grokPlan reads the subscription's name from the user record.
func grokPlan(raw []byte) string {
	data := gjson.ParseBytes(raw)
	if v := data.Get("val"); v.IsObject() {
		data = v
	}
	for _, path := range []string{"subscription.name", "subscription.plan", "subscription.tier"} {
		if name := data.Get(path).String(); name != "" {
			return name
		}
	}
	return ""
}
