package cursor

import (
	"context"
	"net/http"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/executor/cursor"
	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

const (
	cursorPeriodURL = "https://api2.cursor.sh/aiserver.v1.DashboardService/GetCurrentPeriodUsage"
	cursorAuthURL   = "https://api2.cursor.sh/auth/usage"
)

// Read gets the current billing period, then the per-model counts when
// the period answer carries no rows. The identity headers are the executor's own,
// so the account is asked the way it is charged.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	h := cursor.Headers(a.Token, quota.Stored(a.Conn, "machineId"))
	code, raw, err := r.Do(ctx, quota.Request{Method: http.MethodPost, URL: cursorPeriodURL, Headers: h, Body: []byte(`{}`)})
	if err != nil {
		return quota.Failed("Cursor", err)
	}
	if code == http.StatusOK {
		if out := parseCursorPeriod(raw); len(out.Quotas) > 0 {
			return out, nil
		}
	}
	raw, stop, early, earlyErr := r.GetOK(ctx, "Cursor", quota.Request{URL: cursorAuthURL, Headers: quota.BearerFor(e, a)})
	if stop {
		return early, earlyErr
	}
	out := parseCursorModels(raw)
	if out.Message == "" && gjson.ValidBytes(raw) {
		out.Plan = cursorPlan(ctx, r, h)
	}
	return out, nil
}

// cursorPlan names the subscription, which the usage answers leave out.
func cursorPlan(ctx context.Context, r *quota.Reader, h map[string]string) string {
	code, raw, err := r.Do(ctx, quota.Request{Method: http.MethodPost,
		URL:     "https://api2.cursor.sh/aiserver.v1.DashboardService/GetPlanInfo",
		Headers: h, Body: []byte(`{}`)})
	if err != nil || code != http.StatusOK {
		return "Cursor"
	}
	if name := gjson.GetBytes(raw, "planInfo.planName").String(); name != "" {
		return name
	}
	return "Cursor"
}

func parseCursorPeriod(raw []byte) quota.Reading {
	out := quota.Reading{Quotas: map[string]quota.Quota{}, Plan: "Cursor"}
	data := gjson.ParseBytes(raw)
	reset := quota.StampOf(data.Get("billingCycleEnd"))
	plan := data.Get("planUsage")
	if limit := plan.Get("limit").Float(); limit > 0 {
		spent := plan.Get("includedSpend").Float()
		if spent == 0 {
			spent = plan.Get("totalSpend").Float()
		}
		q := quota.Window(spent, limit, reset)
		q.DisplayName, q.Unit = "Plan (USD)", "USD"
		out.Quotas["Plan (USD)"] = q
	} else if used := plan.Get("totalPercentUsed"); used.Exists() {
		out.Quotas["Included usage (%)"] = quota.Named(quota.Share(used.Float(), reset), "Included usage (%)")
	}
	for _, w := range []struct{ path, label string }{
		{"planUsage.autoPercentUsed", "Auto models (%)"},
		{"planUsage.apiPercentUsed", "Named models (%)"},
	} {
		if v := data.Get(w.path); v.Exists() {
			out.Quotas[w.label] = quota.Named(quota.Share(v.Float(), reset), w.label)
		}
	}
	spend := data.Get("spendLimitUsage")
	for _, w := range []struct{ limit, used, label string }{
		{"individualLimit", "individualUsed", "On-demand (USD)"},
		{"pooledLimit", "pooledUsed", "Team on-demand (USD)"},
	} {
		total := spend.Get(w.limit).Float()
		if total <= 0 {
			continue
		}
		q := quota.Window(spend.Get(w.used).Float(), total, reset)
		q.DisplayName, q.Unit = w.label, "USD"
		out.Quotas[w.label] = q
	}
	return out
}

func parseCursorModels(raw []byte) quota.Reading {
	out := quota.Reading{Quotas: map[string]quota.Quota{}, Plan: "Cursor"}
	gjson.ParseBytes(raw).ForEach(func(model, v gjson.Result) bool {
		if !v.IsObject() {
			return true
		}
		total := v.Get("maxRequestUsage").Float()
		if total <= 0 {
			return true
		}
		label := model.String() + " requests"
		out.Quotas[label] = quota.Named(quota.Window(v.Get("numRequests").Float(), total, quota.StampOf(v.Get("startOfMonth"))), label)
		return true
	})
	if len(out.Quotas) == 0 {
		out.Message = "Cursor reported no quota"
	}
	return out
}
