package google

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/access/oidc"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
)

const (
	// quotaScope is the grant a plan login must come back with.
	quotaScope = "https://www.googleapis.com/auth/generative-language.peruserquota"
	// idTokenSkew is how far past its expiry an ID token is still read, for a
	// clock that runs a little apart from Google's.
	idTokenSkew = 60
	// planKeyParam and planNonceParam name the key and the nonce an account
	// renews with, which the account's own data recorded.
	planKeyParam   = "dpopJwk"
	planNonceParam = "dpopNonce"
)

// Google's two names for the issuer of an ID token.
var googleIssuers = []string{"https://accounts.google.com", "accounts.google.com"}

// AIPlanRenewParams are the account fields a renewal needs from the login.
func AIPlanRenewParams() map[string]string {
	return map[string]string{planKeyParam: planKeyParam, planNonceParam: planNonceParam}
}

// AIPlanExchange trades a code for tokens bound to a device key made for this
// sign-in. The proof of a code is the code's own digest and carries no nonce, and
// a single-use code is never sent twice. The ID token's claims are read and
// checked, not its signature: it arrives over TLS from the token endpoint. A
// refresh follows at once, so a key or a proof that does not work fails now and
// not an hour later.
func AIPlanExchange(ctx context.Context, c *oauth.TokenClient, f oauth.Flow, in oauth.CodeExchange) (oauth.Tokens, error) {
	key, err := oauth.NewDPoPKey()
	if err != nil {
		return oauth.Tokens{}, &oauth.Error{Class: oauth.ClassTransport}
	}
	proof, err := key.Proof(f.TokenURL, oauth.CodeJTI(in.Code), c.Clock().Unix(), "")
	if err != nil {
		return oauth.Tokens{}, &oauth.Error{Class: oauth.ClassMalformed}
	}
	fields := map[string]string{"grant_type": "authorization_code", "code": in.Code, "code_verifier": in.Verifier, "redirect_uri": in.Redirect}
	res, err := planPost(ctx, c, f, fields, proof)
	if err != nil {
		return oauth.Tokens{}, err
	}
	tok, ok := planTokens(res)
	if !ok {
		return oauth.Tokens{}, &oauth.Error{Class: planClass(res)}
	}
	granted := strings.Fields(res.body.Get("scope").String())
	if tok.Refresh == "" || tok.ID == "" || !slices.Contains(granted, quotaScope) {
		return oauth.Tokens{}, &oauth.Error{Class: oauth.ClassMalformed}
	}
	id, ok := checkIDToken(tok.ID, f.ClientID, oauth.ChallengeNonce(oidc.Challenge(in.Verifier)), c.Clock())
	if !ok {
		return oauth.Tokens{}, &oauth.Error{Class: oauth.ClassMalformed}
	}
	renewed, nonce, err := renew(ctx, c, f, key, "", tok.Refresh)
	if err != nil {
		return oauth.Tokens{}, err
	}
	psd := map[string]any{"sub": id.sub, planKeyParam: key}
	if nonce != "" {
		psd[planNonceParam] = nonce
	}
	if n := res.body.Get("refresh_token_expires_in").Int(); n > 0 {
		psd["refreshExpiresAt"] = c.Clock().Add(time.Duration(n) * time.Second).UTC().Format(time.RFC3339)
	}
	raw, err := codec.Marshal(psd)
	if err != nil {
		return oauth.Tokens{}, &oauth.Error{Class: oauth.ClassMalformed}
	}
	return oauth.Tokens{Access: renewed.Access, Refresh: renewed.Refresh, ExpiresIn: renewed.ExpiresIn, Scope: tok.Scope, Email: id.email, PSD: string(raw)}, nil
}

// AIPlanRefresh renews with the key the grant is bound to. A nonce Google named
// that differs from the stored one comes back as account data to keep.
func AIPlanRefresh(ctx context.Context, c *oauth.TokenClient, f oauth.Flow, refreshToken string, _ map[string]string) (oauth.Tokens, error) {
	key, ok := oauth.ParseDPoPKey(oauth.Param(f, planKeyParam))
	if !ok {
		// Without the key the grant cannot be redeemed: the account signs in again.
		return oauth.Tokens{}, &oauth.Error{Class: oauth.ClassInvalidGrant}
	}
	stored := oauth.Param(f, planNonceParam)
	tok, nonce, err := renew(ctx, c, f, key, stored, refreshToken)
	if err == nil && nonce != "" && nonce != stored {
		raw, merr := codec.Marshal(map[string]string{planNonceParam: nonce})
		if merr == nil {
			tok.PSD = string(raw)
		}
	}
	return tok, err
}

// renew redeems a refresh token with proofs from key. A server that wants a nonce
// is answered once with the one it names, and a proof refused for a skewed clock
// is made again once on the time the answer's Date header gives. It returns the
// nonce the server last named.
func renew(ctx context.Context, c *oauth.TokenClient, f oauth.Flow, key oauth.DPoPKey, nonce, refreshToken string) (oauth.Tokens, string, error) {
	var offset time.Duration
	nonceRetried, clockRetried := false, false
	for {
		jti, err := oauth.RandomJTI()
		if err != nil {
			return oauth.Tokens{}, nonce, &oauth.Error{Class: oauth.ClassTransport}
		}
		proof, err := key.Proof(f.TokenURL, jti, c.Clock().Add(offset).Unix(), nonce)
		if err != nil {
			return oauth.Tokens{}, nonce, &oauth.Error{Class: oauth.ClassInvalidGrant}
		}
		res, err := planPost(ctx, c, f, map[string]string{"grant_type": "refresh_token", "refresh_token": refreshToken}, proof)
		if err != nil {
			return oauth.Tokens{}, nonce, err
		}
		next := nonce
		if n := res.header.Get("DPoP-Nonce"); n != "" {
			next = n
		}
		if tok, ok := planTokens(res); ok {
			if tok.Refresh == "" {
				tok.Refresh = refreshToken
			}
			return tok, next, nil
		}
		code := res.body.Get("error").String()
		switch {
		case res.status == http.StatusBadRequest && code == "use_dpop_nonce" && next != "" && next != nonce && !nonceRetried:
			nonceRetried, nonce = true, next
		case res.status == http.StatusBadRequest && code == "invalid_dpop_proof" && !clockRetried && serverTime(res.header) != 0:
			clockRetried = true
			offset = time.Unix(serverTime(res.header), 0).Sub(c.Clock())
		case code == "invalid_grant" || code == "unauthorized_client":
			return oauth.Tokens{}, next, &oauth.Error{Class: oauth.ClassInvalidGrant}
		default:
			return oauth.Tokens{}, next, &oauth.Error{Class: planClass(res)}
		}
	}
}

// planAnswer is one token call's answer.
type planAnswer struct {
	status int
	header http.Header
	body   gjson.Result
}

// planPost sends one token call with its proof and the client's own identity.
func planPost(ctx context.Context, c *oauth.TokenClient, f oauth.Flow, fields map[string]string, proof string) (planAnswer, error) {
	fields["client_id"] = f.ClientID
	if f.ClientSecret != "" {
		fields["client_secret"] = f.ClientSecret
	}
	status, header, raw, err := c.PostFormWithHeaders(ctx, f.TokenURL, fields, map[string]string{"DPoP": proof})
	if err != nil {
		return planAnswer{}, err
	}
	return planAnswer{status: status, header: header, body: gjson.ParseBytes(raw)}, nil
}

// planTokens reads a token answer, which must carry an access token and a
// positive lifetime.
func planTokens(a planAnswer) (oauth.Tokens, bool) {
	if a.status < 200 || a.status > 299 {
		return oauth.Tokens{}, false
	}
	t, err := oauth.ParseTokens([]byte(a.body.Raw))
	return t, err == nil && oauth.BearerText(t.Access) && t.ExpiresIn > 0
}

// planClass says what a failed answer means: a server fault is a transport
// problem, an answer that is not JSON is malformed, any other refusal is one.
func planClass(a planAnswer) oauth.Class {
	switch {
	case a.status >= http.StatusInternalServerError:
		return oauth.ClassTransport
	case !a.body.IsObject():
		return oauth.ClassMalformed
	case a.status >= 200 && a.status <= 299:
		return oauth.ClassMalformed
	}
	return oauth.ClassRejected
}

// serverTime is the Unix time in the answer's Date header, or 0.
func serverTime(h http.Header) int64 {
	t, err := http.ParseTime(h.Get("Date"))
	if err != nil {
		return 0
	}
	return t.Unix()
}

type planIdentity struct{ sub, email string }

// checkIDToken reads the claims of an ID token and reports whether they are the
// ones this login asked for: Google's issuer, this client, an unexpired token,
// this login's nonce and a subject.
func checkIDToken(token, clientID, nonce string, now time.Time) (planIdentity, bool) {
	c, ok := oauth.Claims(token)
	if !ok {
		return planIdentity{}, false
	}
	exp := c.Get("exp")
	sub := c.Get("sub").String()
	ok = slices.Contains(googleIssuers, c.Get("iss").String()) && c.Get("aud").String() == clientID && clientID != "" &&
		exp.Type == gjson.Number && exp.Int()+idTokenSkew >= now.Unix() &&
		c.Get("nonce").String() == nonce && oauth.CredentialText(sub)
	if !ok {
		return planIdentity{}, false
	}
	return planIdentity{sub: sub, email: oauth.CleanEmail(c.Get("email").String())}, true
}
