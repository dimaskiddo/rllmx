package groq

import (
	"context"
	"net/http"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// groqModelsURL answers a model list; the rate limits ride on its headers.
const groqModelsURL = "https://api.groq.com/openai/v1/models"

// Read gets the rate limits Groq puts on the answer's headers. The body is
// drained and dropped: the list itself is not a quota.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	code, header, _, err := r.DoFull(ctx, quota.Request{URL: groqModelsURL, Headers: quota.KeyedFor(e, a)})
	if err != nil {
		return quota.Failed("Groq", err)
	}
	if code != http.StatusOK {
		return quota.Answered("Groq", code)
	}
	out := quota.Reading{Quotas: map[string]quota.Quota{}, Plan: "Groq"}
	for _, w := range []struct{ label, limit, remaining, reset string }{
		{"Requests", "x-ratelimit-limit-requests", "x-ratelimit-remaining-requests", "x-ratelimit-reset-requests"},
		{"Tokens", "x-ratelimit-limit-tokens", "x-ratelimit-remaining-tokens", "x-ratelimit-reset-tokens"},
	} {
		total, left := header.Get(w.limit), header.Get(w.remaining)
		if total == "" || left == "" {
			continue
		}
		limit, ok1 := quota.Atof(total)
		remaining, ok2 := quota.Atof(left)
		if !ok1 || !ok2 {
			continue
		}
		row := quota.Window(limit-remaining, limit, durationFrom(header.Get(w.reset), r.Clock()))
		row.DisplayName, row.Recurring = w.label, true
		out.Quotas[w.label] = row
	}
	if len(out.Quotas) == 0 {
		out.Message = "Groq reported no quota"
	}
	return out, nil
}

// durationFrom reads a Go-style duration ("2m59.56s") as a reset time.
func durationFrom(s string, now time.Time) time.Time {
	if s == "" {
		return time.Time{}
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return time.Time{}
	}
	return now.Add(d)
}
