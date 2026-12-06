package nous

import (
	"context"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/store/dialect"
)

// nousAccount mints the agent key chat requests use. It is best effort: the
// access token works as the key when the mint fails.
func Account(ctx context.Context, c *oauth.TokenClient, f oauth.Flow, t oauth.Tokens, h map[string]string) (oauth.Account, error) {
	key, until, id, _ := mintAgentKey(ctx, c, f, t.Access, h)
	if key == "" {
		return oauth.Account{}, nil
	}
	psd := map[string]string{}
	oauth.SetText(psd, "agentKeyId", id)
	if !until.IsZero() {
		psd["agentKeyExpiresAt"] = dialect.FormatTimestamp(until)
	}
	return oauth.Account{APIKey: key, ExpiresAt: until, PSD: oauth.JSONObject(psd)}, nil
}

// mintAgentKey asks for an agent key. It returns an empty key on any failure,
// and says why: a service that could not be reached is told apart from one that
// refused, so a renewal does not read an outage as a dead login.
func mintAgentKey(ctx context.Context, c *oauth.TokenClient, f oauth.Flow, access string, h map[string]string) (key string, until time.Time, id string, err error) {
	target := f.Endpoints[upstream.EndpointAgentKey]
	if target == "" {
		return "", time.Time{}, "", &oauth.Error{Class: oauth.ClassMalformed}
	}
	status, raw, err := c.PostJSON(ctx, target, `{"min_ttl_seconds":7200}`, oauth.WithEntry(h, "Authorization", "Bearer "+access))
	switch {
	case err != nil:
		return "", time.Time{}, "", &oauth.Error{Class: oauth.ClassTransport}
	case status >= 500:
		// The service is down, not the login: a 5xx is not a refusal, as the
		// Copilot mint reads it.
		return "", time.Time{}, "", &oauth.Error{Class: oauth.ClassTransport}
	case status < 200 || status > 299:
		return "", time.Time{}, "", &oauth.Error{Class: oauth.ClassRejected}
	case !gjson.ValidBytes(raw):
		return "", time.Time{}, "", &oauth.Error{Class: oauth.ClassMalformed}
	}
	key = gjson.GetBytes(raw, "api_key").String()
	if !oauth.CredentialText(key) {
		return "", time.Time{}, "", &oauth.Error{Class: oauth.ClassMalformed}
	}
	return key, timeField(gjson.GetBytes(raw, "expires_at")), oauth.ProfileText(raw, "key_id"), nil
}

// timeField reads a time given as an RFC 3339 string or Unix seconds, or zero.
func timeField(v gjson.Result) time.Time {
	switch v.Type {
	case gjson.String:
		if t, err := time.Parse(time.RFC3339, v.String()); err == nil {
			return t
		}
	case gjson.Number:
		if n := v.Int(); n > 0 {
			return time.Unix(n, 0)
		}
	}
	return time.Time{}
}
