package deepseek

import (
	"context"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

const deepseekBalanceURL = "https://api.deepseek.com/user/balance"

// Read gets the account's balance. The service has no key-only window,
// so a connection with another auth type is not served.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	h := quota.KeyedFor(e, a)
	h["Content-Type"] = "application/json"
	raw, stop, early, earlyErr := r.GetOK(ctx, "DeepSeek", quota.Request{URL: deepseekBalanceURL, Headers: h})
	if stop {
		return early, earlyErr
	}
	return parseDeepSeek(raw), nil
}

func parseDeepSeek(raw []byte) quota.Reading {
	out := quota.Reading{Quotas: map[string]quota.Quota{}, Plan: "DeepSeek"}
	data := gjson.ParseBytes(raw)
	if data.Get("is_available").Exists() && !data.Get("is_available").Bool() {
		out.Plan = "DeepSeek (Insufficient Balance)"
	}
	for _, b := range data.Get("balance_infos").Array() {
		currency := b.Get("currency").String()
		if currency == "" {
			continue
		}
		q := quota.Balance(b.Get("total_balance").Float(), "USD", currency)
		q.DisplayName = "Balance (" + currency + ")"
		q.Unlimited = false
		out.Quotas["Balance ("+currency+")"] = q
	}
	if len(out.Quotas) == 0 {
		out.Message = "DeepSeek reported no balance"
	}
	return out
}
