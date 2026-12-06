package antigravity

import (
	"context"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// antigravityLabels name the shared buckets the selector also reads.
var antigravityLabels = map[string]string{
	quota.GeminiSession:    "Gemini session (5h)",
	quota.GeminiWeekly:     "Gemini weekly (7d)",
	quota.ArgonSession:     "Argon session (5h)",
	quota.ArgonWeekly:      "Argon weekly (7d)",
	quota.ClaudeGPTSession: "Claude and GPT session (5h)",
	quota.ClaudeGPTWeekly:  "Claude and GPT weekly (7d)",
}

// Read asks the same calls the account selector's gate reads, so one
// account is never reported differently by the two.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	f, ok := quota.FetcherFor(e, r.Client)
	if !ok {
		return quota.Reading{}, quota.ErrUnsupported
	}
	snap, err := f.Read(ctx, a.Token)
	if err != nil {
		return quota.Reading{}, err
	}
	return snapshotReading(snap), nil
}

// snapshotReading turns the selector's buckets into the rows a dashboard shows.
func snapshotReading(snap quota.Snapshot) quota.Reading {
	out := quota.Reading{Quotas: map[string]quota.Quota{}}
	for name, b := range snap {
		if name == "" {
			continue
		}
		label, ok := antigravityLabels[name]
		if !ok {
			label = strings.ToUpper(name[:1]) + name[1:]
		}
		q := quota.Share(100-b.Remaining, b.ResetAt)
		q.DisplayName, q.Recurring = label, true
		out.Quotas[label] = q
	}
	if len(out.Quotas) == 0 {
		out.Message = "Antigravity reported no quota"
	}
	return out
}
