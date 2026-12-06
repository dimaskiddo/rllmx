package codex

import (
	"context"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

const codexUsageURL = "https://chatgpt.com/backend-api/wham/usage"

// Read gets the account's windows: the session and weekly pair, then the
// review and spark pairs when the plan reports them.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	raw, stop, early, earlyErr := r.GetOK(ctx, "Codex", quota.Request{URL: codexUsageURL, Headers: quota.CodexHeaders(e, a)})
	if stop {
		return early, earlyErr
	}
	return parse(raw), nil
}

func parse(raw []byte) quota.Reading {
	out := quota.Reading{Quotas: map[string]quota.Quota{}, Plan: "Codex"}
	data := gjson.ParseBytes(raw)
	if plan := data.Get("plan_type").String(); plan != "" {
		out.Plan = plan
	}
	pairs := []struct{ prefix, path string }{
		{"", "rate_limit"},
		{"review", "code_review_rate_limit"},
		{"spark", "spark_rate_limit"},
	}
	for _, p := range pairs {
		snap := data.Get(p.path)
		if !snap.Exists() {
			continue
		}
		addWindows(out.Quotas, p.prefix, snap)
	}
	// A plan may name its other limits instead, one entry per meter.
	for _, entry := range data.Get("additional_rate_limits").Array() {
		name := entry.Get("limit_name").String()
		if name == "" {
			name = entry.Get("metered_feature").String()
		}
		if name == "" {
			continue
		}
		addWindows(out.Quotas, prefix(name), entry)
	}
	if count := data.Get("rate_limit_reset_credits.available_count"); count.Exists() {
		out.ResetCredits = &quota.ResetCredits{AvailableCount: int(count.Int())}
	}
	if len(out.Quotas) == 0 {
		out.Message = "Codex reported no quota"
	}
	return out
}

// addWindows adds a pair of windows under their prefix.
func addWindows(quotas map[string]quota.Quota, prefix string, snap gjson.Result) {
	if body := snap.Get("rate_limit"); body.IsObject() {
		snap = body
	}
	for _, w := range []struct{ field, label string }{
		{"primary_window", "session"},
		{"secondary_window", "weekly"},
	} {
		v := snap.Get(w.field)
		if !v.Exists() {
			v = snap.Get(w.field[:len(w.field)-len("_window")])
		}
		if !v.IsObject() {
			continue
		}
		label := w.label
		if prefix != "" {
			label = prefix + " " + label
		}
		q := quota.Share(v.Get("used_percent").Float(), quota.StampOf(v.Get("reset_at")))
		q.DisplayName, q.Recurring = strings.ToUpper(label[:1])+label[1:], true
		quotas[label] = q
	}
}

// prefix turns a meter's name into a row prefix.
func prefix(name string) string {
	id := strings.ToLower(name)
	switch {
	case strings.Contains(id, "review"):
		return "review"
	case strings.Contains(id, "spark"):
		return "spark"
	}
	return strings.ReplaceAll(id, "_", "-")
}
