package synthetic

import (
	"context"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

const syntheticQuotasURL = "https://api.synthetic.new/v2/quotas"

// Read gets the two request buckets and the weekly credit pool. The
// pool publishes only the share still available, so it is shown as a bar out of
// 100 rather than as a count the API does not give.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	raw, stop, early, earlyErr := r.GetOK(ctx, "Synthetic", quota.Request{URL: syntheticQuotasURL, Headers: quota.KeyedFor(e, a)})
	if stop {
		return early, earlyErr
	}
	return parseSynthetic(raw), nil
}

func parseSynthetic(raw []byte) quota.Reading {
	out := quota.Reading{Quotas: map[string]quota.Quota{}, Plan: "Synthetic"}
	data := gjson.ParseBytes(raw)
	for _, b := range []struct{ name, path string }{{"Subscription", "subscription"}, {"Search (Hourly)", "search.hourly"}} {
		bucket := data.Get(b.path)
		total := bucket.Get("limit").Float()
		if total <= 0 {
			continue
		}
		used := min(total, max(0, bucket.Get("requests").Float()))
		out.Quotas[b.name] = quota.Window(used, total, quota.StampOf(bucket.Get("renewsAt")))
	}
	if left := data.Get("planWeeklyLimit.percentRemaining"); left.Type == gjson.Number || (left.Type == gjson.String && left.String() != "") {
		out.Quotas["Weekly"] = quota.Share(100-quota.ClampPercent(left.Float()), quota.StampOf(data.Get("planWeeklyLimit.nextRegenAt")))
	}
	if len(out.Quotas) == 0 {
		out.Message = "Synthetic reported no quota for this key"
	}
	return out
}
