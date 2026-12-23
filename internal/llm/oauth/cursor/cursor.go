// Package cursor renews a Cursor session: a refresh token that starts with
// session_rt_ is bound to a P-256 DPoP key, and a renewal signs its proof with
// that key.
package cursor

import (
	"context"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
)

// keyParam names the DPoP key an account's data records.
const keyParam = "dpopJwk"

// Refresh exchanges a session refresh token for new tokens. The token endpoint
// takes JSON and a DPoP proof, not a form.
func Refresh(ctx context.Context, c *oauth.TokenClient, f oauth.Flow, refreshToken string, _ map[string]string) (oauth.Tokens, error) {
	if !strings.HasPrefix(refreshToken, upstream.CursorRefreshPrefix) {
		return oauth.Tokens{}, &oauth.Error{Class: oauth.ClassInvalidGrant}
	}
	key, ok := oauth.ParseDPoPKey(oauth.Param(f, keyParam))
	if !ok {
		return oauth.Tokens{}, &oauth.Error{Class: oauth.ClassInvalidGrant}
	}
	jti, err := oauth.RandomJTI()
	if err != nil {
		return oauth.Tokens{}, &oauth.Error{Class: oauth.ClassTransport}
	}
	proof, err := key.Proof(f.TokenURL, jti, c.Clock().Unix(), "")
	if err != nil {
		return oauth.Tokens{}, &oauth.Error{Class: oauth.ClassMalformed}
	}
	body, err := codec.Marshal(map[string]string{"grant_type": "refresh_token", "refresh_token": refreshToken})
	if err != nil {
		return oauth.Tokens{}, &oauth.Error{Class: oauth.ClassMalformed}
	}
	status, raw, err := c.Send(ctx, "POST", f.TokenURL, body, map[string]string{"DPoP": proof, "Content-Type": "application/json"})
	if err != nil {
		return oauth.Tokens{}, err
	}
	if status < 200 || status > 299 {
		return oauth.Tokens{}, &oauth.Error{Class: oauth.RefusalClass(status, raw)}
	}
	if !gjson.ValidBytes(raw) {
		return oauth.Tokens{}, &oauth.Error{Class: oauth.ClassMalformed}
	}
	access := gjson.GetBytes(raw, "access_token").String()
	if access == "" {
		return oauth.Tokens{}, &oauth.Error{Class: oauth.ClassMalformed}
	}
	expires := gjson.GetBytes(raw, "expires_in").Int()
	if expires <= 0 {
		expires = 3600
	}
	return oauth.Tokens{Access: access, Refresh: gjson.GetBytes(raw, "refresh_token").String(), ExpiresIn: expires}, nil
}

// Exchange is never reached: Cursor has no code login, only an imported
// session. It refuses as an unreadable code.
func Exchange(context.Context, *oauth.TokenClient, oauth.Flow, oauth.CodeExchange) (oauth.Tokens, error) {
	return oauth.Tokens{}, &oauth.Error{Class: oauth.ClassRejected}
}
