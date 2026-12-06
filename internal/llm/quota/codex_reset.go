package quota

import (
	"context"
	"net/http"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/platform/cache"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

const (
	codexCreditsURL = "https://chatgpt.com/backend-api/wham/rate-limit-reset-credits"
	codexConsumeURL = "https://chatgpt.com/backend-api/wham/rate-limit-reset-credits/consume"
)

// CodexCreditsKey is the refill list's cache key, beside the reading's own.
func CodexCreditsKey(id string) string { return id + "/credits" }

// CodexCredits lists the refills an account holds.
func (r *Reader) CodexCredits(ctx context.Context, conn repository.Connection) (ResetCredits, error) {
	if r.Cache != nil {
		if raw, hit := r.Cache.Get(cache.Quota, CodexCreditsKey(conn.ID)); hit {
			var out ResetCredits
			if codec.Unmarshal(raw, &out) == nil {
				return out, nil
			}
		}
	}
	entry, _ := r.Entry(conn.Provider)
	access, err := r.Credential(ctx, conn)
	if err != nil {
		return ResetCredits{}, err
	}
	code, raw, err := r.Do(ctx, Request{URL: codexCreditsURL, Headers: CodexHeaders(entry, access)})
	if err != nil {
		return ResetCredits{}, err
	}
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		return ResetCredits{}, ErrAuth
	}
	if code != http.StatusOK {
		return ResetCredits{}, ErrRefused
	}
	out := ResetCredits{}
	data := gjson.ParseBytes(raw)
	out.AvailableCount = int(FirstOf(data, "available_count", "availableCount").Int())
	for _, c := range data.Get("credits").Array() {
		out.Credits = append(out.Credits, Credit{
			Status:    c.Get("status").String(),
			GrantedAt: Stamp(StampOf(FirstOf(c, "granted_at", "grantedAt"))),
			ExpiresAt: Stamp(StampOf(FirstOf(c, "expires_at", "expiresAt"))),
		})
	}
	if r.Cache != nil {
		if raw, mErr := codec.Marshal(out); mErr == nil {
			r.Cache.Set(cache.Quota, CodexCreditsKey(conn.ID), raw, readTTL)
		}
	}
	return out, nil
}

// CodexConsume spends one reset credit and returns what the service says it
// reset. The request id is made here, so a retried call is a new spend only when
// the caller asks again.
func (r *Reader) CodexConsume(ctx context.Context, conn repository.Connection) (ConsumeResult, error) {
	entry, _ := r.Entry(conn.Provider)
	access, err := r.Credential(ctx, conn)
	if err != nil {
		return ConsumeResult{}, err
	}
	id := dialect.NewID()
	body, err := codec.Marshal(map[string]string{"redeem_request_id": id})
	if err != nil {
		return ConsumeResult{}, err
	}
	code, raw, err := r.Do(ctx, Request{Method: http.MethodPost, URL: codexConsumeURL, Headers: CodexHeaders(entry, access), Body: body})
	if err != nil {
		return ConsumeResult{}, err
	}
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		return ConsumeResult{}, ErrAuth
	}
	out := ConsumeResult{RedeemRequestID: id, Status: code}
	data := gjson.ParseBytes(raw)
	out.Code = data.Get("code").String()
	out.WindowsReset = int(data.Get("windows_reset").Int())
	out.Message = UpstreamText(data.Get("message").String())
	out.Reset = code/100 == 2 && (out.Code == "reset" || out.WindowsReset > 0)
	// Any accepted spend may have consumed a credit, so both cached answers go.
	if code/100 == 2 {
		r.forget(conn.ID)
	}
	return out, nil
}
