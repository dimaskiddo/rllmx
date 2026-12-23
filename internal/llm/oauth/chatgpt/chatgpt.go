// Package chatgpt is the "Sign in with ChatGPT" login: a code login whose client
// is registered on each sign-in, whose ID token is checked against the issuer's
// published keys, and whose renewal waits for the time the issuer names.
package chatgpt

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/access/oidc"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
)

const (
	// planScope is the grant that bills requests to the plan.
	planScope = "chatgpt.tokens.use.direct"
	// clientParam and earliestParam name the account data a renewal needs.
	clientParam   = "clientId"
	earliestParam = "earliestRefreshAt"
	maxEarliest   = 64
)

// issuedClient is the shape of the client id the issuer registers for a sign-in.
var issuedClient = regexp.MustCompile(`^oaiapp_[A-Za-z0-9_-]{1,200}$`)

// RenewParams are the account fields a renewal reads.
func RenewParams() map[string]string {
	return map[string]string{clientParam: clientParam, earliestParam: earliestParam}
}

// Exchange trades a code for tokens under the client id the callback carried,
// since the one the browser was sent with is only a placeholder. The ID token
// must verify against the issuer's keys and answer this sign-in's nonce, and the
// grant must include the plan scope.
func Exchange(ctx context.Context, c *oauth.TokenClient, f oauth.Flow, in oauth.CodeExchange) (oauth.Tokens, error) {
	if !issuedClient.MatchString(in.ClientID) {
		return oauth.Tokens{}, &oauth.Error{Class: oauth.ClassMalformed}
	}
	t, raw, err := post(ctx, c, f, map[string]string{
		"grant_type": "authorization_code", "client_id": in.ClientID, "code": in.Code,
		"code_verifier": in.Verifier, "redirect_uri": in.Redirect, "resource": oauth.Param(f, "resource"),
	})
	if err != nil {
		return oauth.Tokens{}, err
	}
	if !slices.Contains(strings.Fields(t.Scope), planScope) || t.ID == "" {
		return oauth.Tokens{}, &oauth.Error{Class: oauth.ClassRejected}
	}
	set, err := keys(ctx, c, f)
	if err != nil {
		return oauth.Tokens{}, err
	}
	claims, err := oidc.VerifyIDToken(t.ID, set, f.Endpoints[upstream.EndpointIssuer], oidc.Expect{
		ClientID: in.ClientID, Nonce: oauth.ChallengeNonce(oidc.Challenge(in.Verifier)), AccessToken: t.Access, Now: c.Clock(),
	})
	if err != nil || !oauth.CredentialText(claims.Subject) {
		return oauth.Tokens{}, &oauth.Error{Class: oauth.ClassMalformed}
	}
	t.Email = oauth.CleanEmail(claims.Email)
	t.PSD = oauth.JSONObject(map[string]string{
		"issuer": claims.Issuer, "subject": claims.Subject, clientParam: in.ClientID, earliestParam: earliestText(raw),
	})
	return t, nil
}

// Refresh renews under the client id the account was issued. Before the time the
// issuer named, it makes no call and fails as a transport error, which leaves the
// stored token in use.
func Refresh(ctx context.Context, c *oauth.TokenClient, f oauth.Flow, refreshToken string, _ map[string]string) (oauth.Tokens, error) {
	id := oauth.Param(f, clientParam)
	if !issuedClient.MatchString(id) {
		return oauth.Tokens{}, &oauth.Error{Class: oauth.ClassInvalidGrant}
	}
	if until, ok := earliestAt(oauth.Param(f, earliestParam)); ok && until.After(c.Clock()) {
		return oauth.Tokens{}, &oauth.Error{Class: oauth.ClassTransport}
	}
	t, raw, err := post(ctx, c, f, map[string]string{
		"grant_type": "refresh_token", "client_id": id, "refresh_token": refreshToken, "resource": oauth.Param(f, "resource"),
	})
	if err != nil {
		return oauth.Tokens{}, err
	}
	if t.ExpiresIn <= 0 {
		return oauth.Tokens{}, &oauth.Error{Class: oauth.ClassMalformed}
	}
	t.PSD = oauth.JSONObject(map[string]string{earliestParam: earliestText(raw)})
	return t, nil
}

// post sends one form to the token address. A server fault is a transport
// problem; any other refusal is told apart by the code it carries.
func post(ctx context.Context, c *oauth.TokenClient, f oauth.Flow, fields map[string]string) (oauth.Tokens, []byte, error) {
	status, raw, err := c.Post(ctx, f.TokenURL, upstream.EncodingForm, fields, f.UserAgentHeaders())
	if err != nil {
		return oauth.Tokens{}, nil, err
	}
	if status < 200 || status > 299 {
		return oauth.Tokens{}, nil, &oauth.Error{Class: oauth.RefusalClass(status, raw)}
	}
	t, err := oauth.ParseTokens(raw)
	if err != nil || !oauth.BearerText(t.Access) {
		return oauth.Tokens{}, nil, &oauth.Error{Class: oauth.ClassMalformed}
	}
	return t, raw, nil
}

// keys reads the issuer's published signing keys.
func keys(ctx context.Context, c *oauth.TokenClient, f oauth.Flow) (*jose.JSONWebKeySet, error) {
	status, raw, err := c.Get(ctx, f.Endpoints[upstream.EndpointJWKS], f.UserAgentHeaders())
	if err != nil {
		return nil, err
	}
	if status < 200 || status > 299 {
		return nil, &oauth.Error{Class: oauth.StatusClass(status)}
	}
	set := new(jose.JSONWebKeySet)
	if codec.Unmarshal(raw, set) != nil || len(set.Keys) == 0 {
		return nil, &oauth.Error{Class: oauth.ClassMalformed}
	}
	return set, nil
}

// earliestText is the time the answer named, as text: the issuer writes it as a
// count of seconds or as a date.
func earliestText(raw []byte) string {
	v := gjson.GetBytes(raw, "earliest_refresh_at")
	switch v.Type {
	case gjson.Number:
		return strconv.FormatInt(v.Int(), 10)
	case gjson.String:
		if s := strings.TrimSpace(v.String()); len(s) <= maxEarliest {
			return s
		}
	}
	return ""
}

func earliestAt(s string) (time.Time, bool) {
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return time.Unix(n, 0), true
	}
	t, err := time.Parse(time.RFC3339, s)
	return t, err == nil
}
