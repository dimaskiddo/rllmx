package opencode

import (
	"context"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// openCodeUsageURL is the plan address of each OpenCode service.
var openCodeUsageURL = map[string]string{
	"opencode-go":  "https://opencode.ai/inference/go/v1/usage",
	"opencode-zen": "https://opencode.ai/zen/v1/usage",
}

var openCodeWindows = []struct{ key, label string }{
	{"rolling", "Rolling"},
	{"weekly", "Weekly"},
	{"monthly", "Monthly"},
}

// Read gets an OpenCode plan's three windows.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	target, ok := openCodeUsageURL[a.Conn.Provider]
	if !ok {
		return quota.Reading{}, quota.ErrUnsupported
	}
	raw, stop, early, earlyErr := r.GetOK(ctx, "OpenCode", quota.Request{URL: target, Headers: quota.KeyedFor(e, a)})
	if stop {
		return early, earlyErr
	}
	out := quota.Reading{Quotas: map[string]quota.Quota{}, Plan: a.Conn.Provider}
	for _, w := range openCodeWindows {
		q := gjson.GetBytes(raw, "usage."+w.key)
		if !q.Exists() {
			continue
		}
		row := quota.Share(q.Get("percent").Float(), quota.StampOf(q.Get("resetsAt")))
		row.DisplayName, row.Recurring = w.label, true
		out.Quotas[w.label] = row
	}
	if len(out.Quotas) == 0 {
		out.Message = "OpenCode reported no quota"
	}
	return out, nil
}
