package google

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/access/oidc"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/tests/login"
)

const planBlock = `{"flow":"code-pkce","authorizeUrl":"https://accounts.example/auth","tokenUrl":"@/token","scope":"openid email profile ` + quotaScope + `",` +
	`"redirect":"local","exchange":"form","dialect":"google-ai-plan","params":[{"name":"access_type","value":"offline"},{"name":"prompt","value":"consent"},` +
	`{"name":"nonce","value":"{challengeNonce}"}],"refresh":{"encoding":"form"}}`

func planRig(t *testing.T) (*login.Login, oauth.Flow) {
	t.Helper()
	r := login.NewLogin(t, "gp", planBlock, oauth.Dialects{Code: map[string]oauth.CodeDialect{"google-ai-plan": {Exchange: AIPlanExchange, Refresh: AIPlanRefresh}}})
	r.Service.ClientSecret = func(string) string { return "SECRET-1" }
	f, err := oauth.FlowFor(r.Reg, r.Service.ClientID, r.Service.ClientSecret, "gp")
	if err != nil {
		t.Fatal(err)
	}
	return r, f
}

const verifier = "verifier-for-the-plan-login"

// idToken is a Google ID token with the claims the login checks; the signature
// is not read.
func idToken(r *login.Login, mod func(map[string]any)) string {
	claims := map[string]any{
		"iss": "https://accounts.google.com", "aud": "client-gp", "exp": r.Now.Unix() + 3600,
		"nonce": oauth.ChallengeNonce(oidc.Challenge(verifier)), "sub": "1234", "email": "[REDACTED:EMAIL]",
	}
	if mod != nil {
		mod(claims)
	}
	raw, _ := jsonMarshal(claims)
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"RS256"}`)) + "." + enc(raw) + ".sig"
}

func tokenBody(id string, mod func(map[string]any)) string {
	m := map[string]any{"access_token": "AT1", "refresh_token": "RT1", "expires_in": 3599, "scope": "openid " + quotaScope, "id_token": id, "refresh_token_expires_in": 604800}
	if mod != nil {
		mod(m)
	}
	raw, _ := jsonMarshal(m)
	return string(raw)
}

func refreshed(access string) string {
	return fmt.Sprintf(`{"access_token":%q,"expires_in":3599,"scope":"openid %s"}`, access, quotaScope)
}

func exchange(t *testing.T, r *login.Login, f oauth.Flow) (oauth.Tokens, error) {
	t.Helper()
	return r.Service.Tokens.Exchange(context.Background(), f, "CODE-1", "http://localhost:20128/callback", verifier, "st")
}

func decode(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("%q: %v", s, err)
	}
	return b
}

func claimsOf(t *testing.T, proof string) gjson.Result {
	t.Helper()
	return gjson.ParseBytes(decode(t, strings.Split(proof, ".")[1]))
}

func TestThePlanLoginSendsAChallengeAndANonceTiedToIt(t *testing.T) {
	_, f := planRig(t)
	got := f.URL("http://localhost:20128/callback", "ST", oidc.Challenge(verifier), "RANDOM")
	for _, want := range []string{"access_type=offline", "prompt=consent", "code_challenge_method=S256", "nonce=" + oauth.ChallengeNonce(oidc.Challenge(verifier)), "state=ST"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q missing from %s", want, got)
		}
	}
}

func TestTheExchangeBindsTheGrantToANewKeyAndProvesItWithARefresh(t *testing.T) {
	r, f := planRig(t)
	r.F.On("/token",
		login.OK(tokenBody(idToken(r, nil), nil)),
		login.Reply{Status: 400, Body: `{"error":"use_dpop_nonce"}`, Header: map[string]string{"DPoP-Nonce": "N1"}},
		login.OK(refreshed("AT2")))
	tok, err := exchange(t, r, f)
	if err != nil {
		t.Fatal(err)
	}
	if tok.Access != "AT2" || tok.Refresh != "RT1" || tok.Email != "[REDACTED:EMAIL]" || tok.ExpiresIn != 3599 {
		t.Fatalf("%+v", tok)
	}
	psd := gjson.Parse(tok.PSD)
	key, ok := oauth.ParseDPoPKey(psd.Get("dpopJwk").Raw)
	if !ok || psd.Get("sub").String() != "1234" || psd.Get("dpopNonce").String() != "N1" || psd.Get("refreshExpiresAt").String() == "" {
		t.Fatalf("%s", tok.PSD)
	}
	if r.F.Count("/token") != 3 {
		t.Fatalf("%d token calls", r.F.Count("/token"))
	}
	first := r.F.Last("/token")
	_ = first
	// The key in the account is the one the code was proved with.
	pub := gjson.ParseBytes(decode(t, strings.Split(r.F.Last("/token").Header.Get("DPoP"), ".")[0])).Get("jwk")
	if pub.Get("x").String() != key.X || pub.Get("y").String() != key.Y {
		t.Fatalf("the refresh proof came from another key: %s", pub.Raw)
	}
}

func TestTheCodeProofCarriesTheCodesDigestAndNoNonceAndIsNeverRetried(t *testing.T) {
	r, f := planRig(t)
	r.F.On("/token", login.Reply{Status: 400, Body: `{"error":"use_dpop_nonce"}`, Header: map[string]string{"DPoP-Nonce": "N1"}})
	if _, err := exchange(t, r, f); oauth.ClassOf(err) != oauth.ClassRejected {
		t.Fatalf("%v", err)
	}
	if r.F.Count("/token") != 1 {
		t.Fatalf("a single-use code was sent %d times", r.F.Count("/token"))
	}
	hit := r.F.Last("/token")
	claims := claimsOf(t, hit.Header.Get("DPoP"))
	if claims.Get("jti").String() != oauth.CodeJTI("CODE-1") || claims.Get("nonce").Exists() || claims.Get("htm").String() != "POST" {
		t.Fatalf("%s", claims.Raw)
	}
	for _, want := range []string{"grant_type=authorization_code", "code=CODE-1", "code_verifier=" + verifier, "client_secret=SECRET-1", "client_id=client-gp"} {
		if !strings.Contains(hit.Body, want) {
			t.Errorf("%q missing from %s", want, hit.Body)
		}
	}
}

func TestAnExchangeIsRefusedWhenGoogleGaveBackSomethingElse(t *testing.T) {
	for name, tc := range map[string]struct {
		id   func(map[string]any)
		body func(map[string]any)
	}{
		"no refresh token":    {nil, func(m map[string]any) { delete(m, "refresh_token") }},
		"no id token":         {nil, func(m map[string]any) { delete(m, "id_token") }},
		"the scope is absent": {nil, func(m map[string]any) { m["scope"] = "openid email" }},
		"another issuer":      {func(c map[string]any) { c["iss"] = "https://evil.example" }, nil},
		"another audience":    {func(c map[string]any) { c["aud"] = "other" }, nil},
		"an old token":        {func(c map[string]any) { c["exp"] = 1_700_000_000 - 3600 }, nil},
		"another nonce":       {func(c map[string]any) { c["nonce"] = "x" }, nil},
		"no subject":          {func(c map[string]any) { c["sub"] = "" }, nil},
		"no expiry":           {nil, func(m map[string]any) { delete(m, "expires_in") }},
	} {
		t.Run(name, func(t *testing.T) {
			r, f := planRig(t)
			r.F.On("/token", login.OK(tokenBody(idToken(r, tc.id), tc.body)), login.OK(refreshed("AT2")))
			if _, err := exchange(t, r, f); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestAnIDTokenThatIsStillInsideItsSkewIsAccepted(t *testing.T) {
	r, f := planRig(t)
	r.F.On("/token", login.OK(tokenBody(idToken(r, func(c map[string]any) { c["exp"] = r.Now.Unix() - 30 }), nil)), login.OK(refreshed("AT2")))
	if _, err := exchange(t, r, f); err != nil {
		t.Fatal(err)
	}
}

func refreshFlow(t *testing.T, r *login.Login, f oauth.Flow, key oauth.DPoPKey, nonce string) oauth.Flow {
	t.Helper()
	f.Params = append(append(f.Params[:0:0], f.Params...), upstreamParam("dpopJwk", key.JSON()), upstreamParam("dpopNonce", nonce))
	return f
}

func TestARefreshProvesTheGrantWithTheStoredKeyAndNonce(t *testing.T) {
	r, f := planRig(t)
	key, _ := oauth.NewDPoPKey()
	r.F.On("/token", login.OK(`{"access_token":"AT9","refresh_token":"RT9","expires_in":100}`))
	tok, err := r.Service.Tokens.Refresh(context.Background(), refreshFlow(t, r, f, key, "N0"), "RT1", nil)
	if err != nil || tok.Access != "AT9" || tok.Refresh != "RT9" {
		t.Fatalf("%+v %v", tok, err)
	}
	hit := r.F.Last("/token")
	claims := claimsOf(t, hit.Header.Get("DPoP"))
	if claims.Get("nonce").String() != "N0" || claims.Get("jti").String() == oauth.CodeJTI("RT1") || claims.Get("iat").Int() != r.Now.Unix() {
		t.Fatalf("%s", claims.Raw)
	}
	for _, want := range []string{"grant_type=refresh_token", "refresh_token=RT1", "client_secret=SECRET-1"} {
		if !strings.Contains(hit.Body, want) {
			t.Errorf("%q missing from %s", want, hit.Body)
		}
	}
}

func TestARefreshKeepsTheOldRefreshTokenWhenGoogleSendsNone(t *testing.T) {
	r, f := planRig(t)
	key, _ := oauth.NewDPoPKey()
	r.F.On("/token", login.OK(refreshed("AT9")))
	tok, err := r.Service.Tokens.Refresh(context.Background(), refreshFlow(t, r, f, key, ""), "RT1", nil)
	if err != nil || tok.Refresh != "RT1" {
		t.Fatalf("%+v %v", tok, err)
	}
}

func TestARefreshRetriesOnceWithTheNonceGoogleNamesAndNoMore(t *testing.T) {
	r, f := planRig(t)
	key, _ := oauth.NewDPoPKey()
	nonce := func(n string) login.Reply {
		return login.Reply{Status: 400, Body: `{"error":"use_dpop_nonce"}`, Header: map[string]string{"DPoP-Nonce": n}}
	}
	r.F.On("/token", nonce("N1"), login.OK(refreshed("AT9")))
	if tok, err := r.Service.Tokens.Refresh(context.Background(), refreshFlow(t, r, f, key, ""), "RT1", nil); err != nil || tok.Access != "AT9" {
		t.Fatalf("%+v %v", tok, err)
	}
	if got := claimsOf(t, r.F.Last("/token").Header.Get("DPoP")).Get("nonce").String(); got != "N1" {
		t.Fatalf("the retry carried nonce %q", got)
	}
	r2, f2 := planRig(t)
	r2.F.On("/token", nonce("N1"), nonce("N2"), nonce("N3"))
	if _, err := r2.Service.Tokens.Refresh(context.Background(), refreshFlow(t, r2, f2, key, ""), "RT1", nil); err == nil {
		t.Fatal("a second nonce demand was followed")
	}
	if r2.F.Count("/token") != 2 {
		t.Fatalf("%d calls, want the first and one retry", r2.F.Count("/token"))
	}
}

func TestARefreshReadsGooglesClockOnceWhenItsProofIsRefusedAsSkewed(t *testing.T) {
	r, f := planRig(t)
	key, _ := oauth.NewDPoPKey()
	skew := login.Reply{Status: 400, Body: `{"error":"invalid_dpop_proof"}`, Header: map[string]string{"Date": "Tue, 14 Nov 2023 22:28:20 GMT"}}
	r.F.On("/token", skew, login.OK(refreshed("AT9")))
	if _, err := r.Service.Tokens.Refresh(context.Background(), refreshFlow(t, r, f, key, ""), "RT1", nil); err != nil {
		t.Fatal(err)
	}
	if got := claimsOf(t, r.F.Last("/token").Header.Get("DPoP")).Get("iat").Int(); got != 1700000900 {
		t.Fatalf("the retried proof is stamped %d, not Google's own time", got)
	}
	r2, f2 := planRig(t)
	r2.F.On("/token", skew)
	if _, err := r2.Service.Tokens.Refresh(context.Background(), refreshFlow(t, r2, f2, key, ""), "RT1", nil); err == nil || r2.F.Count("/token") != 2 {
		t.Fatalf("%v after %d calls", err, r2.F.Count("/token"))
	}
}

func TestARefreshEndsTheGrantOnlyForTheCodesThatEndIt(t *testing.T) {
	for name, tc := range map[string]struct {
		reply login.Reply
		class oauth.Class
	}{
		"a dead grant":        {login.Reply{Status: 400, Body: `{"error":"invalid_grant"}`}, oauth.ClassInvalidGrant},
		"an unauthorized app": {login.Reply{Status: 401, Body: `{"error":"unauthorized_client"}`}, oauth.ClassInvalidGrant},
		"another refusal":     {login.Reply{Status: 400, Body: `{"error":"invalid_request"}`}, oauth.ClassRejected},
		"an outage":           {login.Reply{Status: 503, Body: `x`}, oauth.ClassTransport},
		"not json":            {login.OK(`<html>`), oauth.ClassMalformed},
		"no expiry":           {login.OK(`{"access_token":"A"}`), oauth.ClassMalformed},
	} {
		t.Run(name, func(t *testing.T) {
			r, f := planRig(t)
			key, _ := oauth.NewDPoPKey()
			r.F.On("/token", tc.reply)
			_, err := r.Service.Tokens.Refresh(context.Background(), refreshFlow(t, r, f, key, ""), "RT1", nil)
			if oauth.ClassOf(err) != tc.class {
				t.Fatalf("%v", err)
			}
		})
	}
}

func TestAnAccountWithoutAUsableKeyCannotBeRenewed(t *testing.T) {
	r, f := planRig(t)
	r.F.On("/token", login.OK(refreshed("AT9")))
	_, err := r.Service.Tokens.Refresh(context.Background(), refreshFlow(t, r, f, oauth.DPoPKey{}, ""), "RT1", nil)
	if oauth.ClassOf(err) != oauth.ClassInvalidGrant || r.F.Count("/token") != 0 {
		t.Fatalf("%v after %d calls", err, r.F.Count("/token"))
	}
}

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

func upstreamParam(name, value string) upstream.Param {
	return upstream.Param{Name: name, Value: value}
}

// The nonce Google last named is kept with the account, so the next renewal does
// not pay a refused call to learn it again.
func TestARefreshReturnsTheNonceGoogleRotatedAndNothingWhenItDidNot(t *testing.T) {
	r, f := planRig(t)
	key, _ := oauth.NewDPoPKey()
	rotated := login.Reply{Status: 200, Body: refreshed("AT9"), Header: map[string]string{"DPoP-Nonce": "N1"}}
	r.F.On("/token", rotated, login.OK(refreshed("AT9")))
	tok, err := r.Service.Tokens.Refresh(context.Background(), refreshFlow(t, r, f, key, "N0"), "RT1", nil)
	if err != nil || gjson.Get(tok.PSD, "dpopNonce").String() != "N1" {
		t.Fatalf("%+v %v", tok, err)
	}
	tok, err = r.Service.Tokens.Refresh(context.Background(), refreshFlow(t, r, f, key, "N1"), "RT1", nil)
	if err != nil || tok.PSD != "" {
		t.Fatalf("a nonce that did not change is not written again: %+v %v", tok, err)
	}
}

func TestAnExchangeAnsweredWithABadBodyIsMalformedNotRejected(t *testing.T) {
	r, f := planRig(t)
	r.F.On("/token", login.OK(`<html>`))
	_, err := exchange(t, r, f)
	if oauth.ClassOf(err) != oauth.ClassMalformed {
		t.Fatalf("%v", err)
	}
}
