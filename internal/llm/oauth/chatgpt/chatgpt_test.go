package chatgpt

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/tests/login"
)

const block = `{"flow":"code-pkce","dialect":"chatgpt","authorizeUrl":"https://a.example/auth","tokenUrl":"@/token",` +
	`"scope":"openid chatgpt.tokens.use.direct","redirect":"local","exchange":"form",` +
	`"params":[{"name":"resource","value":"https://api.openai.com/v1"}],` +
	`"endpoints":{"jwks":"@/jwks","issuer":"https://auth.example"},"refresh":{"encoding":"form"}}`

func rig(t *testing.T, params ...upstream.Param) (*login.Login, oauth.Flow) {
	t.Helper()
	r := login.NewLogin(t, "cg", block, oauth.Dialects{Code: map[string]oauth.CodeDialect{
		"chatgpt": {Exchange: Exchange, Refresh: Refresh, RenewParams: RenewParams()},
	}})
	f, err := oauth.FlowFor(r.Reg, r.Service.ClientID, nil, "cg")
	if err != nil {
		t.Fatal(err)
	}
	f.Params = append(append(f.Params[:0:0], f.Params...), params...)
	return r, f
}

func TestARenewalBeforeTheTimeTheIssuerNamedMakesNoCall(t *testing.T) {
	r, f := rig(t,
		upstream.Param{Name: clientParam, Value: "oaiapp_abc"},
		upstream.Param{Name: earliestParam, Value: strconv.FormatInt(login.Epoch.Unix()+600, 10)})
	_, err := r.Service.Tokens.Refresh(context.Background(), f, "RT1", nil)
	if oauth.ClassOf(err) != oauth.ClassTransport || r.F.Count("/token") != 0 {
		t.Fatalf("class %q, %d calls", oauth.ClassOf(err), r.F.Count("/token"))
	}
}

func TestARenewalWithoutAnIssuedClientEndsTheAccount(t *testing.T) {
	r, f := rig(t, upstream.Param{Name: clientParam, Value: "dynamic_agent_client"})
	_, err := r.Service.Tokens.Refresh(context.Background(), f, "RT1", nil)
	if oauth.ClassOf(err) != oauth.ClassInvalidGrant || r.F.Count("/token") != 0 {
		t.Fatalf("class %q, %d calls", oauth.ClassOf(err), r.F.Count("/token"))
	}
}

func TestARenewalSendsTheIssuedClientAndKeepsTheNextEarliestTime(t *testing.T) {
	r, f := rig(t, upstream.Param{Name: clientParam, Value: "oaiapp_abc"})
	r.F.On("/token", login.OK(`{"access_token":"AT2","expires_in":3600,"earliest_refresh_at":1700003000}`))
	tok, err := r.Service.Tokens.Refresh(context.Background(), f, "RT1", nil)
	if err != nil || tok.Access != "AT2" || tok.Refresh != "RT1" {
		t.Fatalf("%+v %v", tok, err)
	}
	body := r.F.Last("/token").Body
	for _, want := range []string{"client_id=oaiapp_abc", "grant_type=refresh_token", "resource="} {
		if !strings.Contains(body, want) {
			t.Errorf("%q missing from %s", want, body)
		}
	}
	if !strings.Contains(tok.PSD, `"earliestRefreshAt":"1700003000"`) {
		t.Fatalf("%s", tok.PSD)
	}
}

func TestAnExchangeNeedsTheClientTheCallbackCarried(t *testing.T) {
	r, f := rig(t)
	for _, id := range []string{"", "dynamic_agent_client", "oaiapp_"} {
		_, err := r.Service.Tokens.ExchangeFrom(context.Background(), f, oauth.CodeExchange{Code: "C", Verifier: "V", Redirect: "http://localhost/cb", ClientID: id}, "s")
		if oauth.ClassOf(err) != oauth.ClassMalformed {
			t.Errorf("client %q: %v", id, err)
		}
	}
	if r.F.Count("/token") != 0 {
		t.Fatal("a code was spent under a client nobody issued")
	}
}

func TestAnExchangeWithoutThePlanScopeIsRefused(t *testing.T) {
	r, f := rig(t)
	r.F.On("/token", login.OK(`{"access_token":"AT","id_token":"x.y.z","scope":"openid email","expires_in":3600}`))
	_, err := r.Service.Tokens.ExchangeFrom(context.Background(), f, oauth.CodeExchange{Code: "C", Verifier: "V", Redirect: "http://localhost/cb", ClientID: "oaiapp_abc"}, "s")
	if oauth.ClassOf(err) != oauth.ClassRejected || r.F.Count("/jwks") != 0 {
		t.Fatalf("class %q, %d key reads", oauth.ClassOf(err), r.F.Count("/jwks"))
	}
}

func TestAKeySetWithNoUsableKeyIsMalformed(t *testing.T) {
	r, f := rig(t)
	r.F.On("/token", login.OK(`{"access_token":"AT","id_token":"x.y.z","scope":"openid chatgpt.tokens.use.direct","expires_in":3600}`))
	r.F.On("/jwks", login.OK(`{"keys":[{"kty":"OKP","crv":"X25519","kid":"x","x":"AAAA"}]}`))
	_, err := r.Service.Tokens.ExchangeFrom(context.Background(), f, oauth.CodeExchange{Code: "C", Verifier: "V", Redirect: "http://localhost/cb", ClientID: "oaiapp_abc"}, "s")
	if oauth.ClassOf(err) != oauth.ClassMalformed || r.F.Count("/jwks") != 1 {
		t.Fatalf("class %q, %d key reads", oauth.ClassOf(err), r.F.Count("/jwks"))
	}
}
