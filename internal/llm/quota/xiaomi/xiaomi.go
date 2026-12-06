package xiaomi

import (
	"context"
	"net/http"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/executor/xiaomi"
	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// Read gets the desktop account's weekly window from its session
// cookie, or the cloud API's answer for a key. The key path is best effort: the
// service usually answers it with a refusal, which is not a fault here.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	region := quota.Stored(a.Conn, "region")
	pass := quota.Stored(a.Conn, "mimoPassToken")
	if pass != "" {
		if r.Cookies == nil {
			return quota.Reading{Message: "Xiaomi session reading is not available"}, nil
		}
		out, answered, err := xiaomiSession(ctx, r, region, pass, quota.Stored(a.Conn, "mimoUserId"), quota.Stored(a.Conn, "mimoCUserId"))
		if err != nil {
			return quota.Failed("Xiaomi MiMo", err)
		}
		if answered {
			return out, nil
		}
	}
	if a.Token == "" {
		return quota.Reading{Message: "Xiaomi MiMo has no session and no key"}, nil
	}
	code, raw, err := r.Do(ctx, quota.Request{URL: "https://aistudio.xiaomimimo.com/open-apis/v1/user/usage", Headers: map[string]string{
		"Authorization": quota.BearerHeader(a.Token), "X-Mimo-Source": "mimocode-cli",
	}})
	if err != nil {
		return quota.Failed("Xiaomi MiMo", err)
	}
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		return quota.Reading{Message: "Xiaomi MiMo needs the desktop session for this account"}, nil
	}
	if code != http.StatusOK {
		return quota.Answered("Xiaomi MiMo", code)
	}
	return parseXiaomi(raw), nil
}

// xiaomiSession asks for the cookie, retrying once with a fresh exchange when
// the cached one was refused. done=false carries a transport failure.
func xiaomiSession(ctx context.Context, r *quota.Reader, region, pass, uid, cuid string) (out quota.Reading, answered bool, err error) {
	for _, fresh := range []bool{false, true} {
		cookie, err := r.Cookies.Cookie(ctx, pass, uid, cuid, region, fresh)
		if err != nil {
			if fresh {
				return quota.Reading{}, false, err
			}
			continue
		}
		code, raw, err := r.Do(ctx, quota.Request{URL: xiaomi.MimoHost(region) + "/api/user/usage", Headers: map[string]string{
			"Cookie": cookie, "User-Agent": xiaomi.MimoUserAgent,
		}})
		if err != nil {
			return quota.Reading{}, false, err
		}
		if code == http.StatusUnauthorized || code == http.StatusForbidden {
			continue
		}
		if code != http.StatusOK {
			out, _ := quota.Answered("Xiaomi MiMo", code)
			return out, true, nil
		}
		return parseXiaomi(raw), true, nil
	}
	return quota.Reading{Message: "Xiaomi MiMo refused the session"}, true, nil
}

// parseXiaomi reads {code:0,data:{percent,resetAt|resetDate}}: percent is what
// is left of the weekly window.
func parseXiaomi(raw []byte) quota.Reading {
	out := quota.Reading{Quotas: map[string]quota.Quota{}}
	data := gjson.ParseBytes(raw)
	if code := data.Get("code"); code.Exists() && code.Int() != 0 {
		out.Message = "Xiaomi MiMo refused the reading"
		return out
	}
	body := data.Get("data")
	if !body.Get("percent").Exists() {
		out.Message = "Xiaomi MiMo reported no figure"
		return out
	}
	left := quota.ClampPercent(body.Get("percent").Float())
	reset := quota.StampOf(body.Get("resetAt"))
	if reset.IsZero() {
		reset = quota.StampOf(body.Get("resetDate"))
	}
	q := quota.Share(100-left, reset)
	q.DisplayName, q.Recurring = "Weekly", true
	out.Quotas["Weekly"] = q
	out.Plan = "Xiaomi MiMo Desktop"
	return out
}
