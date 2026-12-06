package geminicli

import (
	"context"
	"net/http"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// googleCodeURL is the Cloud Code service's address, by method.
const (
	googleCodeLoad  = "https://cloudcode-pa.googleapis.com/v1internal:loadCodeAssist"
	googleCodeQuota = "https://cloudcode-pa.googleapis.com/v1internal:retrieveUserQuota"
)

// Read gets a Gemini CLI account's per-model allowance. The project is
// the one the login stored, or the one the service names.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	h := quota.BearerFor(e, a)
	project, tier := quota.Stored(a.Conn, "projectId"), ""
	if project == "" {
		raw, stop, early, earlyErr := r.GetOK(ctx, "Gemini CLI", quota.Request{Method: http.MethodPost, URL: googleCodeLoad, Headers: h,
			Body: []byte(`{"metadata":{"ideType":"ANTIGRAVITY"}}`)})
		if stop {
			return early, earlyErr
		}
		project = quota.CodeAssistProject(raw)
		tier = gjson.GetBytes(raw, "currentTier.name").String()
	}
	raw, stop, early, earlyErr := r.GetOK(ctx, "Gemini CLI", quota.Request{Method: http.MethodPost, URL: googleCodeQuota, Headers: h, Body: quota.ProjectBody(project)})
	if stop {
		return early, earlyErr
	}
	out := quota.Reading{Quotas: map[string]quota.Quota{}, Plan: tier}
	if out.Plan == "" {
		out.Plan = "Free"
	}
	for _, b := range gjson.GetBytes(raw, "buckets").Array() {
		id := b.Get("modelId").String()
		if id == "" {
			continue
		}
		q := quota.Share(100-quota.ClampPercent(b.Get("remainingFraction").Float()*100), quota.StampOf(b.Get("resetTime")))
		q.DisplayName, q.Recurring = id, true
		out.Quotas[id] = q
	}
	if len(out.Quotas) == 0 {
		out.Message = "Gemini CLI reported no quota"
	}
	return out, nil
}
