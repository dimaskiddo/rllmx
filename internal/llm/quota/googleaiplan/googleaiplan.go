// Package googleaiplan reads the shared monthly allowance of a Google AI Ultra
// plan account. Every plan model draws on the same buckets, so the first model
// that answers describes the whole account.
package googleaiplan

import (
	"context"
	"net/http"
	"net/url"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

const (
	quotaBase   = "https://generativelanguage.googleapis.com/v1alpha/models"
	quotaMethod = ":getUsagePerUserQuota"
	planName    = "Google AI Ultra"
)

// Read asks each plan model's per-user quota until one answers with buckets.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	h := quota.BearerFor(e, a)
	models := make([]string, 0, len(e.Models))
	for _, m := range e.Models {
		if m.Kind == "" || m.Kind == upstream.KindLLM {
			models = append(models, m.ID)
		}
	}
	var firstStatus int
	for _, id := range models {
		target := quotaBase + "/" + url.PathEscape(id) + quotaMethod
		code, raw, err := r.Do(ctx, quota.Request{URL: target, Headers: h})
		if err != nil {
			return quota.Failed(planName, err)
		}
		if code == http.StatusUnauthorized {
			return quota.Reading{Plan: planName, Message: "Google AI Ultra authentication failed. Reconnect the account."}, nil
		}
		if code != http.StatusOK {
			if firstStatus == 0 {
				firstStatus = code
			}
			continue
		}
		if rows := rowsOf(id, raw); len(rows) > 0 {
			return quota.Reading{Plan: planName, Quotas: rows}, nil
		}
	}
	if firstStatus == http.StatusForbidden {
		return quota.Reading{Plan: planName, Message: "This Google account doesn't have an eligible Google AI Ultra plan."}, nil
	}
	if firstStatus != 0 {
		return quota.Answered(planName, firstStatus)
	}
	return quota.Reading{Plan: planName, Message: "Google AI Ultra returned no quota data."}, nil
}

// rowsOf turns one model's quotaItems into rows. A missing percentage means the
// allowance is spent.
func rowsOf(model string, raw []byte) map[string]quota.Quota {
	out := map[string]quota.Quota{}
	for i, item := range gjson.GetBytes(raw, "quotaItems").Array() {
		if !item.IsObject() {
			continue
		}
		remaining := item.Get("remainingPercentage").Float()
		if !item.Get("remainingPercentage").Exists() {
			remaining = 0
		}
		typ := item.Get("type").String()
		key := model
		if typ != "" && typ != "tokens" {
			key = model + ":" + typ
		}
		if _, dup := out[key]; dup && typ == "" {
			key = model + "#" + string(rune('0'+i))
		}
		q := quota.Share(100-quota.ClampPercent(remaining), quota.StampOf(item.Get("resetTime")))
		q.DisplayName = model
		out[key] = q
	}
	return out
}
