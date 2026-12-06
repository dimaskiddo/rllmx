package freebuff

import (
	"context"
	"net/http"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

const freebuffSessionURL = "https://www.codebuff.com/api/v1/freebuff/session"

// Read gets the free session's per-model limits. recentCount is
// fractional and includes the running session's own reservation.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	h := quota.BearerFor(e, a)
	h["User-Agent"] = "codebuff-cli/0.0.138"
	code, raw, err := r.Do(ctx, quota.Request{URL: freebuffSessionURL, Headers: h})
	if err != nil {
		return quota.Failed("Freebuff", err)
	}
	switch code {
	case http.StatusNotFound:
		return quota.Reading{Quotas: map[string]quota.Quota{}, Plan: "Freebuff", Message: "Freebuff reported no session quota"}, nil
	case http.StatusOK:
	default:
		return quota.Answered("Freebuff", code)
	}
	out := quota.Reading{Quotas: map[string]quota.Quota{}, Plan: "Freebuff"}
	data := gjson.ParseBytes(raw)
	if data.Get("status").String() == "active" && data.Get("rateLimit").IsObject() {
		name := data.Get("model").String()
		if name == "" {
			name = "session"
		}
		out.Quotas[name] = freebuffRow(data.Get("rateLimit"), name)
	}
	data.Get("rateLimitsByModel").ForEach(func(model, rl gjson.Result) bool {
		out.Quotas[model.String()] = freebuffRow(rl, model.String())
		return true
	})
	if len(out.Quotas) == 0 {
		out.Message = "Freebuff reported no quota"
	}
	return out, nil
}

func freebuffRow(rl gjson.Result, name string) quota.Quota {
	q := quota.Window(rl.Get("recentCount").Float(), rl.Get("limit").Float(), quota.StampOf(rl.Get("resetAt")))
	q.DisplayName, q.Recurring = name, true
	return q
}
