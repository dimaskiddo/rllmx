package vercel

import (
	"context"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

const vercelCreditsURL = "https://ai-gateway.vercel.sh/v1/credits"

// Read gets the gateway's spend and the credit left. The service reports
// no monthly allowance, so the remaining share is taken against what the account
// has held in all: the balance plus what it has spent.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	raw, stop, early, earlyErr := r.GetOK(ctx, "Vercel AI Gateway", quota.Request{URL: vercelCreditsURL, Headers: quota.KeyedFor(e, a)})
	if stop {
		return early, earlyErr
	}
	return parseVercel(raw), nil
}

func parseVercel(raw []byte) quota.Reading {
	out := quota.Reading{Quotas: map[string]quota.Quota{}, Plan: "Pay-as-you-go"}
	data := gjson.ParseBytes(raw)
	left, spent := data.Get("balance").Float(), data.Get("total_used").Float()
	if left <= 0 && spent <= 0 {
		out.Message = "Vercel AI Gateway reported no credit allocation"
		return out
	}
	used := quota.Quota{Total: spent, RemainingPercentage: 100, Unlimited: true, DisplayName: "Used (USD)", Unit: "USD"}
	used.Used = spent
	out.Quotas["Used (USD)"] = used
	q := quota.Window(spent, left+spent, quota.StampOf(data.Get("period.until")))
	q.DisplayName, q.Unit = "Remaining (USD)", "USD"
	out.Quotas["Remaining (USD)"] = q
	return out
}
