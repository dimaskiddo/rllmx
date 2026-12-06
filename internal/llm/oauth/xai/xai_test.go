package xai

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/tests/login"
)

// newLoginRig is the shared rig with this package's steps.
func newLoginRig(t *testing.T, id, block string) *login.Login {
	t.Helper()
	return login.NewLogin(t, id, block, oauth.Dialects{Hooks: map[string]oauth.Hook{"grokCli": Grok, "xai": Xai}})
}

func TestExtraStartParametersAreSentAndTheClientIDIsNotDuplicated(t *testing.T) {
	r := newLoginRig(t, "grk", login.DeviceBlock+`,"params":[{"name":"referrer","value":"grok-build"}]}`)
	r.F.On("/device", login.OK(`{"device_code":"DC","verification_uri":"https://v.example/x"}`))
	r.F.On("/token", login.OK(`{"access_token":"AT"}`))
	r.Run(t, "grk")
	body := r.F.Last("/device").Body
	for _, want := range []string{"referrer=grok-build", "client_id=client-grk", "scope=s"} {
		if !strings.Contains(body, want) {
			t.Errorf("start body %q lacks %q", body, want)
		}
	}
}

func TestAGrokLoginNamesTheAccountFromTheTokensAndNeverFromTheSubject(t *testing.T) {
	r := newLoginRig(t, "grk", login.DeviceBlock+`,"params":[{"name":"referrer","value":"grok-build"}],"hook":"grokCli","endpoints":{"user":"@/user"},"callHeaders":{"x-grok-client-version":"1.0.44"}}`)
	r.F.On("/device", login.OK(`{"device_code":"DC","verification_uri":"https://v.example/x"}`))
	id := jwtFor(`{"sub":"subject-id-1234"}`)
	r.F.On("/token", login.OK(`{"access_token":"`+jwtFor(`{"sub":"subject-id-1234"}`)+`","refresh_token":"RT","id_token":"`+id+`","expires_in":600}`))
	r.F.On("/user", login.OK(`{"email":"profile@x.test","userId":"U-1","subscriptionTier":"super","hasGrokCodeAccess":true}`))
	if p := r.Run(t, "grk"); p.Status != "done" {
		t.Fatalf("%+v", p)
	}
	in := r.Accounts.Made(t)
	psd := login.PSD(t, in)
	if in.Email != "profile@x.test" || psd["email"] != "profile@x.test" || psd["userId"] != "U-1" || psd["subscriptionTier"] != "super" || psd["hasGrokCodeAccess"] != true {
		t.Fatalf("%+v %s", in, in.PSD)
	}
	if in.Fields["idToken"] == "" {
		t.Fatal("the id token is not stored at the top level")
	}
	if h := r.F.Last("/user"); h.Header.Get("X-Grok-Client-Version") != "1.0.44" || h.Header.Get("Authorization") == "" {
		t.Fatalf("%v", h.Header)
	}
}

func TestAGrokEmailComesFromTheIDTokenFirstThenTheAccessTokenThenTheProfile(t *testing.T) {
	cases := map[string]struct {
		id, access, profile, want string
	}{
		"the id token":            {`{"email":"id@x.test"}`, `{"email":"at@x.test"}`, `{"email":"p@x.test"}`, "id@x.test"},
		"its user name":           {`{"preferred_username":"name@x.test"}`, ``, `{}`, "name@x.test"},
		"the access token":        {`{"sub":"s"}`, `{"email":"at@x.test"}`, `{"email":"p@x.test"}`, "at@x.test"},
		"the profile":             {`{"sub":"s"}`, `{"sub":"s"}`, `{"email":"p@x.test"}`, "p@x.test"},
		"nothing but a subject":   {`{"sub":"only-a-subject"}`, `{"sub":"only-a-subject"}`, `{}`, ""},
		"an address with a space": {`{"email":"a b@x.test"}`, ``, `{}`, ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newLoginRig(t, "grk", login.DeviceBlock+`,"hook":"grokCli","endpoints":{"user":"@/user"}}`)
			r.F.On("/device", login.OK(`{"device_code":"DC","verification_uri":"https://v.example/x"}`))
			access := "plain-access"
			if tc.access != "" {
				access = jwtFor(tc.access)
			}
			r.F.On("/token", login.OK(`{"access_token":"`+access+`","id_token":"`+jwtFor(tc.id)+`"}`))
			r.F.On("/user", login.OK(tc.profile))
			if p := r.Run(t, "grk"); p.Status != "done" {
				t.Fatalf("%+v", p)
			}
			if got := r.Accounts.Made(t).Email; got != tc.want {
				t.Fatalf("email %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAGrokLoginStillConnectsWhenTheProfileFails(t *testing.T) {
	r := newLoginRig(t, "grk", login.DeviceBlock+`,"hook":"grokCli","endpoints":{"user":"@/user"}}`)
	r.F.On("/device", login.OK(`{"device_code":"DC","verification_uri":"https://v.example/x"}`))
	r.F.On("/token", login.OK(`{"access_token":"AT","refresh_token":"RT"}`))
	r.F.On("/user", login.Reply{Status: 500, Body: `x`})
	if p := r.Run(t, "grk"); p.Status != "done" {
		t.Fatalf("%+v", p)
	}
}

// jwtFor is a token whose middle part is the given JSON.
func jwtFor(payload string) string {
	return "h." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".s"
}

func service(t *testing.T, hc *http.Client, clients map[string]string) (*oauth.Service, *login.Accounts) {
	t.Helper()
	accounts := &login.Accounts{}
	table := oauth.Dialects{Hooks: map[string]oauth.Hook{"xai": Xai, "grokCli": Grok}}
	now := func() time.Time { return login.Epoch }
	return &oauth.Service{
		Registry: login.Registry(t), ClientID: func(p string) string { return clients[p] },
		Sessions: oauth.NewSessions(), Tokens: &oauth.TokenClient{Dialects: table, HTTP: hc, Now: now},
		Now: now, Accounts: func() oauth.Accounts { return accounts }, Dialects: table,
	}, accounts
}

func mustQuery(t *testing.T, raw string) url.Values {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}

func TestXAIAuthorizeAddressAndRedirect(t *testing.T) {
	svc, _ := service(t, nil, map[string]string{"xai": "XAI-ID"})
	// no listener: the port may be busy, and paste mode is what the dashboard shows then
	s, err := svc.Start(oauth.StartRequest{Provider: "xai", Bind: "b", Local: true, RouterPort: 20128})
	if err != nil {
		t.Fatal(err)
	}
	if s.Redirect != "http://127.0.0.1:56121/callback" {
		t.Fatalf("redirect %s", s.Redirect)
	}
	u, _ := url.Parse(s.AuthURL)
	q := u.Query()
	if u.Host != "auth.x.ai" || q.Get("client_id") != "XAI-ID" || q.Get("code_challenge_method") != "S256" ||
		q.Get("plan") != "generic" || q.Get("referrer") != "cli-proxy-api" || q.Get("state") != s.State {
		t.Fatalf("%s", s.AuthURL)
	}
	nonce := q.Get("nonce")
	if len(nonce) != 32 || strings.Trim(nonce, "0123456789abcdef") != "" {
		t.Fatalf("nonce %q", nonce)
	}
	// the nonce parameter comes after the standard ones and before plan
	order := []string{"response_type", "client_id", "redirect_uri", "scope", "code_challenge", "code_challenge_method", "nonce", "plan", "referrer", "state"}
	last := -1
	for _, k := range order {
		i := strings.Index(s.AuthURL, "&"+k+"=")
		if k == "response_type" {
			i = strings.Index(s.AuthURL, "?"+k+"=")
		}
		if i < 0 || i < last {
			t.Fatalf("%s is out of order in %s", k, s.AuthURL)
		}
		last = i
	}
	again, _ := svc.Start(oauth.StartRequest{Provider: "xai", Bind: "b", Local: true, RouterPort: 20128})
	if v := mustQuery(t, again.AuthURL).Get("nonce"); v == nonce {
		t.Fatal("two logins share a nonce")
	}
}

func TestXAINamesTheAccountFromItsClaimsAndNeverFromTheSubject(t *testing.T) {
	jwt := func(claims string) string {
		return "h." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".s"
	}
	cases := []struct {
		name string
		t    oauth.Tokens
		want string
	}{
		{"id token email", oauth.Tokens{ID: jwt(`{"email":"a@x.example","sub":"s1"}`)}, "a@x.example"},
		{"preferred username", oauth.Tokens{ID: jwt(`{"preferred_username":"u@x.example","sub":"s1"}`)}, "u@x.example"},
		{"access token", oauth.Tokens{Access: jwt(`{"email":"b@x.example"}`)}, "b@x.example"},
		{"subject only", oauth.Tokens{ID: jwt(`{"sub":"s1"}`)}, ""},
		{"a space in the address", oauth.Tokens{ID: jwt(`{"email":"a b@x.example"}`)}, ""},
	}
	for _, tc := range cases {
		acc, err := Xai(context.Background(), nil, oauth.Flow{}, tc.t, nil)
		if err != nil || acc.Email != tc.want {
			t.Errorf("%s: %q %v, want %q", tc.name, acc.Email, err, tc.want)
		}
	}
}

func TestAFullXAILoginSendsNoSecretAndStoresTheAccount(t *testing.T) {
	rec := login.NewRecorder(t, 200, `{"access_token":"AT","refresh_token":"RT","expires_in":3600,"id_token":"h.`+base64.RawURLEncoding.EncodeToString([]byte(`{"email":"x@x.example"}`))+`.s"}`)
	svc, accounts := service(t, login.Reroute(rec.Server), map[string]string{"xai": "XAI-ID"})
	s, err := svc.Start(oauth.StartRequest{Provider: "xai", Bind: "b", Local: true, RouterPort: 20128})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Complete(context.Background(), s.State, oauth.Input{Code: "CODE", State: s.State}, "b"); err != nil {
		t.Fatal(err)
	}
	form, _ := url.ParseQuery(rec.Seen()[0].Body)
	if form.Get("client_id") != "XAI-ID" || form.Get("redirect_uri") != "http://127.0.0.1:56121/callback" || form.Get("code_verifier") == "" || form.Has("client_secret") {
		t.Fatalf("%v", form)
	}
	if got := accounts.Made(t); got.Email != "x@x.example" || got.Fields["accessToken"] != `"AT"` {
		t.Fatalf("%+v", got)
	}
}
