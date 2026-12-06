package glm

import (
	"context"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// glmUsageURL is the plan monitor, by region.
var glmUsageURL = map[string]string{
	"glm":    "https://api.z.ai/api/monitor/usage/quota/limit",
	"glm-cn": "https://open.bigmodel.cn/api/monitor/usage/quota/limit",
}

// Read gets a GLM coding plan's limits. A pasted key and a login's token are
// the same credential there, so both auth types are served.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	target, ok := glmUsageURL[providerOf(a, e)]
	if !ok {
		return quota.Reading{}, quota.ErrUnsupported
	}
	raw, stop, early, earlyErr := r.GetOK(ctx, "GLM", quota.Request{URL: target, Headers: quota.KeyedFor(e, a)})
	if stop {
		return early, earlyErr
	}
	return parseGLM(raw), nil
}

func parseGLM(raw []byte) quota.Reading {
	out := quota.Reading{Quotas: map[string]quota.Quota{}}
	data := gjson.GetBytes(raw, "data")
	for _, l := range data.Get("limits").Array() {
		kind := l.Get("type").String()
		if kind != "TOKENS_LIMIT" && kind != "CREDIT_LIMIT" {
			continue
		}
		number := l.Get("number").Float()
		key := "Session"
		switch {
		case l.Get("unit").Int() == 3:
			key = "Session (" + quota.NumberText(number) + "h)"
		case l.Get("unit").Int() == 6:
			key = "Weekly (7d)"
		case kind == "TOKENS_LIMIT":
			key = "Tokens"
		default:
			key = "Limit (" + quota.NumberText(number) + ")"
		}
		out.Quotas[key] = quota.Share(l.Get("percentage").Float(), quota.ParseReset(l.Get("nextResetTime")))
	}
	if level := data.Get("level").String(); level != "" {
		out.Plan = strings.ToUpper(level[:1]) + strings.ToLower(level[1:])
	}
	if len(out.Quotas) == 0 {
		out.Message = "GLM reported no quota"
	}
	return out
}

// providerOf names the provider a reading was asked for, from the connection.
func providerOf(a quota.Access, e upstream.Entry) string {
	if a.Conn.Provider != "" {
		return a.Conn.Provider
	}
	return e.ID
}
