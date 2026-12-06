package zed

import (
	"context"
	"net/http"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/llm/zed"
)

// Read gets the account's own record, which the service's client reads with
// the "user token" scheme rather than a bearer.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	c := r.Zed
	if c == nil {
		c = &zed.Client{HTTP: r.Client}
	}
	code, raw, err := c.Profile(ctx, a.Conn)
	if err != nil {
		return quota.Failed("Zed", err)
	}
	if code != http.StatusOK {
		return quota.Answered("Zed", code)
	}
	return parseZed(raw), nil
}

func parseZed(raw []byte) quota.Reading {
	out := quota.Reading{Quotas: map[string]quota.Quota{}, Plan: "Zed"}
	data := gjson.ParseBytes(raw)
	period := quota.StampOf(data.Get("plan.subscription_period.ended_at"))
	if id := data.Get("plan.name").String(); id != "" {
		out.Plan = id
	}
	rows := []struct{ path, label string }{
		{"plan.usage.edit_predictions", "Edit Predictions"},
		{"plan.usage.model_requests", "Hosted Model Requests"},
	}
	for _, row := range rows {
		u := data.Get(row.path)
		if !u.Exists() {
			continue
		}
		total, unlimited := zedLimit(u.Get("limit"))
		if total <= 0 && !unlimited {
			continue
		}
		q := quota.Window(u.Get("used").Float(), total, period)
		q.Unlimited = q.Unlimited || unlimited
		q.DisplayName = row.label
		out.Quotas[row.label] = q
	}
	if len(out.Quotas) == 0 {
		out.Message = "Zed reported no quota"
	}
	return out
}

// zedLimit reads a limit the service gives as a number, as "unlimited", or as
// {"limited": n}.
func zedLimit(v gjson.Result) (float64, bool) {
	switch {
	case v.Type == gjson.String && v.String() == "unlimited":
		return 0, true
	case v.IsObject():
		return v.Get("limited").Float(), false
	}
	return v.Float(), false
}
