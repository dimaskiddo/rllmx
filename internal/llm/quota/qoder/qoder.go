package qoder

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/qoder"
	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// qoderJob is a personal token's exchanged job token and when it stops being
// usable; the exchange is repeated shortly before that.

// Read gets one account's quota. A device login presents a bearer token;
// a pasted personal token is exchanged for a job token first.
func Read(ctx context.Context, r *quota.Reader, e upstream.Entry, a quota.Access) (quota.Reading, error) {
	base := qoder.OpenAPI[a.Conn.Provider]
	if base == "" {
		if url := e.OAuth.Endpoints[upstream.EndpointUser]; url != "" {
			base = strings.TrimSuffix(url, "/")
		}
	}
	if base == "" {
		return quota.Reading{}, quota.ErrUnsupported
	}
	token := a.Token
	if strings.HasPrefix(token, "pt-") {
		job, err := qoderJobToken(ctx, r, base, token)
		if err != nil {
			return quota.Failed("Qoder", err)
		}
		token = job
	}
	raw, stop, early, earlyErr := r.GetOK(ctx, "Qoder", quota.Request{URL: base + "/api/v2/quota/usage", Headers: map[string]string{
		"Authorization": quota.BearerHeader(token),
	}})
	if stop {
		return early, earlyErr
	}
	return parseQoder(raw), nil
}

// qoderJobToken exchanges a personal token once and keeps the answer until
// shortly before it expires.
func qoderJobToken(ctx context.Context, r *quota.Reader, base, personal string) (string, error) {
	if token, ok := r.CachedToken(qoderKey(base, personal), 5*time.Minute); ok {
		return token, nil
	}
	token, until, err := qoder.Exchange(ctx, func(ctx context.Context, method, url string, body []byte, headers map[string]string) (int, []byte, error) {
		return r.Do(ctx, quota.Request{Method: method, URL: url, Body: body, Headers: headers})
	}, base, personal)
	if err != nil {
		if errors.Is(err, qoder.ErrRefused) {
			return "", fmt.Errorf("%w: the personal token was refused", quota.ErrAuth)
		}
		return "", err
	}
	r.CacheToken(qoderKey(base, personal), token, until)
	return token, nil
}

// qoderKey names a personal token by its digest, so the token itself is never
// a map key.
func qoderKey(base, personal string) string {
	sum := sha256.Sum256([]byte(base + "|" + personal))
	return hex.EncodeToString(sum[:])
}

// parseQoder turns the account's pools into rows. A pool whose total is zero is
// left out; an expiry in year 9999 means the pool never expires.
func parseQoder(raw []byte) quota.Reading {
	out := quota.Reading{Quotas: map[string]quota.Quota{}}
	data := gjson.ParseBytes(raw)
	expires := data.Get("expiresAt").Int()
	var reset *time.Time
	if expires > 0 && expires != 253402214400000 {
		reset = quota.Stamp(time.UnixMilli(expires))
	}
	for _, pool := range []struct{ field, label string }{
		{"userQuota", "user"}, {"orgResourcePackage", "organization"}, {"addOnQuota", "addOn"},
	} {
		block := data.Get(pool.field)
		if !block.IsObject() {
			continue
		}
		total := block.Get("total").Float()
		if total <= 0 {
			continue
		}
		used := block.Get("used").Float()
		if remaining := block.Get("remaining"); remaining.Exists() {
			used = total - remaining.Float()
		}
		q := quota.Window(used, total, time.Time{})
		if reset != nil {
			q.ResetAt = reset
		}
		q.Unit = block.Get("unit").String()
		if q.Unit == "" {
			q.Unit = "credits"
		}
		q.DisplayName = pool.label
		out.Quotas[pool.label] = q
	}
	if len(out.Quotas) == 0 {
		out.Message = "Qoder reported no quota"
	}
	return out
}
