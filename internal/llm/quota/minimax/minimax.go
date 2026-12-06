package minimax

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// miniMaxUsageURLs are the plan addresses, tried in order: the first that
// serves the key answers.
var miniMaxUsageURLs = map[string][]string{
	"minimax": {
		"https://www.minimax.io/v1/token_plan/remains",
		"https://api.minimax.io/v1/api/openplatform/coding_plan/remains",
	},
	"minimax-cn": {
		"https://www.minimaxi.com/v1/api/openplatform/coding_plan/remains",
		"https://api.minimaxi.com/v1/api/openplatform/coding_plan/remains",
	},
}

// Read gets a Token or Coding plan. The plan's count fields mean what
// is left on one address and what was spent on another, so the address decides.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	urls := miniMaxUsageURLs[a.Conn.Provider]
	if len(urls) == 0 {
		return quota.Reading{}, quota.ErrUnsupported
	}
	var last quota.Reading
	for i, target := range urls {
		code, raw, err := r.Do(ctx, quota.Request{URL: target, Headers: quota.KeyedFor(e, a)})
		if err != nil {
			return quota.Failed("MiniMax", err)
		}
		switch {
		case code == http.StatusUnauthorized || code == http.StatusForbidden:
			return quota.Reading{}, quota.ErrAuth
		case code == http.StatusNotFound || code == http.StatusMethodNotAllowed || code >= 500:
			last = quota.Reading{Message: "MiniMax answered " + quota.NumberText(float64(code))}
			if i < len(urls)-1 {
				continue
			}
			return last, nil
		case code != http.StatusOK:
			return quota.Answered("MiniMax", code)
		}
		out := parseMiniMax(raw, strings.Contains(target, "/coding_plan/remains"), r.Clock())
		if out.Message != "" && i < len(urls)-1 {
			last = out
			continue
		}
		return out, nil
	}
	return last, nil
}

func parseMiniMax(raw []byte, countIsRemaining bool, now time.Time) quota.Reading {
	out := quota.Reading{Quotas: map[string]quota.Quota{}}
	data := gjson.ParseBytes(raw)
	if status := data.Get("base_resp.status_code"); status.Exists() && status.Int() != 0 {
		// The key reached a plan it cannot use. The answer's message is left out:
		// it may echo the key.
		out.Message = "MiniMax refused the key for this plan"
		return out
	}
	for _, m := range data.Get("model_remains").Array() {
		name := m.Get("model_name").String()
		if name == "" {
			name = m.Get("modelName").String()
		}
		if name == "" {
			name = "unknown"
		}
		name = quota.MiniMaxName(name)
		for _, w := range []struct {
			window, total, used, left, remains, end string
		}{
			{"(5h)", "current_interval_total_count", "current_interval_usage_count", "current_interval_remaining_percent", "remains_time", "end_time"},
			{"(7d)", "current_weekly_total_count", "current_weekly_usage_count", "current_weekly_remaining_percent", "weekly_remains_time", "weekly_end_time"},
		} {
			total := quota.Field(m, w.total)
			left := m.Get(w.left)
			count := quota.Field(m, w.used)
			if total <= 0 && !left.Exists() {
				continue
			}
			reset := now.Add(time.Duration(quota.Field(m, w.remains)) * time.Millisecond)
			if quota.Field(m, w.remains) <= 0 {
				reset = quota.StampOf(m.Get(w.end))
			}
			var q quota.Quota
			switch {
			case total > 0:
				used := count
				if countIsRemaining {
					used = total - count
				}
				q = quota.Window(used, total, reset)
			default:
				q = quota.Share(100-quota.ClampPercent(left.Float()), reset)
			}
			q.DisplayName, q.Recurring = name+" "+w.window, true
			out.Quotas[name+" "+w.window] = q
		}
	}
	if len(out.Quotas) == 0 && out.Message == "" {
		out.Message = "MiniMax reported no quota"
	}
	return out
}
