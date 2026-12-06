package clinepass

import (
	"context"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

const clineUsageURL = "https://api.cline.bot/api/v1/users/me/plan/usage-limits"

var clineWindows = map[string]string{
	"five_hour": "Session (5h)",
	"weekly":    "Weekly (7d)",
	"monthly":   "Monthly",
}

// Read gets a Cline plan's windows. A login's token is a WorkOS token and
// goes with its marker; a pasted key goes as it is. Both rules are the data
// file's.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	h := quota.Identity(e)
	if a.Conn.AuthType == "oauth" || a.Conn.AuthType == "access_token" {
		// The usage call is the product's own, so it names itself as the client.
		h["Authorization"] = "Bearer " + upstream.WorkOSToken(a.Token)
		h["HTTP-Referer"] = "https://cline.bot"
		h["X-Title"] = "Cline"
	} else {
		h = quota.Keyed(e, h, a.Token)
	}
	raw, stop, early, earlyErr := r.GetOK(ctx, "Cline", quota.Request{URL: clineUsageURL, Headers: h})
	if stop {
		return early, earlyErr
	}
	out := quota.Reading{Quotas: map[string]quota.Quota{}, Plan: "Cline"}
	for _, l := range gjson.GetBytes(raw, "data.limits").Array() {
		label, ok := clineWindows[l.Get("type").String()]
		if !ok {
			continue
		}
		q := quota.Share(l.Get("percentUsed").Float(), quota.StampOf(l.Get("resetsAt")))
		q.DisplayName, q.Recurring = label, true
		out.Quotas[label] = q
	}
	if len(out.Quotas) == 0 {
		out.Message = "Cline reported no quota"
	}
	return out, nil
}
