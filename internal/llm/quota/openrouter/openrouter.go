// Package openrouter reads an OpenRouter key's quota: credits and budget for a
// paid key, the daily free-model request counter for any key.
package openrouter

import (
	"context"
	"net/http"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

const (
	keyURL     = "https://openrouter.ai/api/v1/key"
	creditsURL = "https://openrouter.ai/api/v1/credits"
)

// Read gets the key's limits. A free key has no credits call and no budget of
// its own, only the daily free-request counter; a paid one adds credits and
// the effective budget.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	h := quota.KeyedFor(e, a)
	code, raw, err := r.Do(ctx, quota.Request{URL: keyURL, Headers: h})
	if err != nil {
		return quota.Failed("OpenRouter", err)
	}
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		return quota.Reading{Plan: "OpenRouter", Message: "OpenRouter authentication failed. Check the API key."}, nil
	}
	if code != http.StatusOK {
		return quota.Answered("OpenRouter", code)
	}
	out := parseKey(raw)
	if out.Message != "" {
		return out, nil
	}
	if out.Quotas["Credits"].Total == 0 && out.Quotas["Budget"].Total == 0 {
		if code, raw, err := r.Do(ctx, quota.Request{URL: creditsURL, Headers: h}); err == nil && code == http.StatusOK {
			addCredits(&out, raw)
		}
	}
	return out, nil
}

func parseKey(raw []byte) quota.Reading {
	out := quota.Reading{Quotas: map[string]quota.Quota{}, Plan: "OpenRouter"}
	data := gjson.ParseBytes(raw)
	if !data.IsObject() || !data.Get("data").IsObject() {
		out.Message = "OpenRouter usage response was not JSON."
		return out
	}
	key := data.Get("data")
	isFree := key.Get("is_free_tier").Bool()
	if !isFree {
		if b := key.Get("effective_budget"); b.IsObject() {
			limit := b.Get("limit_usd")
			if limit.Exists() && limit.Type == gjson.Number {
				used := b.Get("spend_usd").Float()
				reset := quota.StampOf(b.Get("resets_at"))
				q := quota.Window(used, limit.Float(), reset)
				q.DisplayName = "Budget"
				out.Quotas["Budget"] = q
			}
		}
	}
	if fr := key.Get("free_model_daily_requests"); fr.IsObject() {
		limit := fr.Get("limit")
		if limit.Exists() && limit.Type == gjson.Number {
			now := time.Now().UTC()
			next := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
			q := quota.Window(fr.Get("used").Float(), limit.Float(), next)
			q.DisplayName = "Free requests"
			out.Quotas["Free requests"] = q
		}
	}
	if !isFree {
		// The credits call fills this when the paid key answers it.
		out.Quotas["Credits"] = quota.Quota{}
	}
	return out
}

func addCredits(out *quota.Reading, raw []byte) {
	d := gjson.ParseBytes(raw)
	cd := d.Get("data")
	if !cd.IsObject() {
		cd = d
	}
	if !cd.IsObject() {
		return
	}
	total := cd.Get("total_credits").Float()
	used := cd.Get("total_usage").Float()
	if total <= 0 {
		return
	}
	q := quota.Window(used, total, time.Time{})
	q.DisplayName = "Credits"
	q.Credit, q.Unit, q.Currency = true, "USD", "USD"
	out.Quotas["Credits"] = q
}
