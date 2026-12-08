package quota

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/platform/cache"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

const (
	claudeProfileURL = "https://api.anthropic.com/api/oauth/profile"
	claudeResetURL   = "https://api.anthropic.com/api/organizations/"
)

// grantID is the shape a reset grant id has.
var grantID = regexp.MustCompile(`^[a-z0-9_-]{1,40}$`)

// ClaudeReset spends one free refill. It refills the limits the grant names and
// cannot be undone.
func (r *Reader) ClaudeReset(ctx context.Context, conn repository.Connection, grant string) (ResetResult, error) {
	if !grantID.MatchString(grant) {
		return ResetResult{}, ErrInvalidGrant
	}
	entry, _ := r.Entry(conn.Provider)
	access, err := r.Credential(ctx, conn)
	if err != nil {
		return ResetResult{}, err
	}
	h := r.ClaudeHeaders(Bearer(Identity(entry), access.Token))
	h["Content-Type"] = "application/json"
	code, raw, err := r.Do(ctx, Request{URL: claudeProfileURL, Headers: h})
	if err != nil {
		return ResetResult{}, err
	}
	org := gjson.GetBytes(raw, "organization.uuid").String()
	if code != http.StatusOK || org == "" {
		return ResetResult{Status: code, Message: "Cannot resolve the organization"}, nil
	}
	body, err := codec.Marshal(map[string]string{
		"program": "cedar_ember", "grant_id": grant, "request_id": dialect.NewID(),
	})
	if err != nil {
		return ResetResult{}, err
	}
	target := claudeResetURL + url.PathEscape(org) + "/reset_rate_limits"
	code, raw, err = r.Do(ctx, Request{Method: http.MethodPost, URL: target, Headers: h, Body: body})
	if err != nil {
		return ResetResult{}, err
	}
	out := ResetResult{Status: code}
	data := gjson.ParseBytes(raw)
	out.Result = UpstreamText(data.Get("result").String())
	out.Reason = UpstreamText(data.Get("reason").String())
	out.ResetsLeft = int(data.Get("resets_left").Int())
	out.Message = UpstreamText(data.Get("error.message").String())
	out.OK = code/100 == 2 && out.Result == "reset"
	// The limits the grant refilled are not what the cache holds any more.
	r.forget(conn.ID)
	return out, nil
}

// The cache keys of one login's account lookup, each followed by the connection
// id and a digest of the token the lookup used. A new token reads new keys, so a
// reconnect can never be answered with the account it replaced, on this instance
// or another.
const (
	accountUUIDKey  = "uuid:"
	accountFreshKey = "fresh:"
	accountRetryKey = "retry:"
)

const (
	// claudeAccountFresh is how long a reported account uuid is trusted before it
	// is asked for again; claudeAccountRetry is the wait after a failed lookup;
	// claudeAccountKeep is how long a uuid stays known when later lookups fail.
	claudeAccountFresh = 12 * time.Hour
	claudeAccountRetry = 5 * time.Minute
	claudeAccountKeep  = 30 * 24 * time.Hour
	claudeAccountWait  = 5 * time.Second
)

// ClaudeAccountUUID is the uuid the provider reports for the login that owns
// token. It is read once per connection and kept, so a request can name the real
// account without asking on every call. It answers "" when the provider has not
// said, and the caller then uses a stable stand-in; a failed lookup is not
// repeated before claudeAccountRetry, and an uuid already known survives it.
func (r *Reader) ClaudeAccountUUID(ctx context.Context, connID, token string) string {
	if r == nil || r.Cache == nil || connID == "" || token == "" {
		return ""
	}
	who := connID + ":" + tokenDigest(token)
	known := func() string {
		raw, _ := r.Cache.Get(cache.ClaudeAccount, accountUUIDKey+who)
		return string(raw)
	}
	if _, wait := r.Cache.Get(cache.ClaudeAccount, accountRetryKey+who); wait {
		return known()
	}
	raw, err := r.Cache.Load(ctx, cache.ClaudeAccount, accountFreshKey+who, claudeAccountFresh, func(ctx context.Context) ([]byte, error) {
		uuid, err := r.fetchClaudeAccount(ctx, token)
		if err != nil {
			return nil, err
		}
		r.Cache.Set(cache.ClaudeAccount, accountUUIDKey+who, []byte(uuid), claudeAccountKeep)
		return []byte(uuid), nil
	})
	if err != nil {
		r.Cache.Set(cache.ClaudeAccount, accountRetryKey+who, []byte("1"), claudeAccountRetry)
		return known()
	}
	return string(raw)
}

// tokenDigest names a token in a cache key without keeping it there.
func tokenDigest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:8])
}

func (r *Reader) fetchClaudeAccount(ctx context.Context, token string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, claudeAccountWait)
	defer cancel()
	entry, _ := r.Entry("claude")
	h := r.ClaudeHeaders(Bearer(Identity(entry), token))
	code, raw, err := r.Do(ctx, Request{URL: claudeProfileURL, Headers: h})
	if err != nil {
		return "", err
	}
	uuid := gjson.GetBytes(raw, "account.uuid").String()
	if code != http.StatusOK || !text.IsUUID(uuid) {
		return "", errNoAccountUUID
	}
	return uuid, nil
}

var (
	errNoAccountUUID = errors.New("quota: the profile named no account uuid")
)
