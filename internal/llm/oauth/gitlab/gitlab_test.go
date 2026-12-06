package gitlab

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/tests/login"
)

func service(t *testing.T, hc *http.Client, clients map[string]string) (*oauth.Service, *login.Accounts) {
	t.Helper()
	accounts := &login.Accounts{}
	table := oauth.Dialects{Hooks: map[string]oauth.Hook{"gitlab": Account}}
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

func TestGitLabTakesItsApplicationFromTheRequestAndNoOneElseDoes(t *testing.T) {
	svc, _ := service(t, nil, map[string]string{"claude": "C"})
	if _, err := svc.Start(oauth.StartRequest{Provider: "gitlab", Bind: "b", PublicBase: "https://gw.example"}); err != oauth.ErrApp {
		t.Fatalf("gitlab without an application: %v", err)
	}
	if _, err := svc.Start(oauth.StartRequest{Provider: "claude", Bind: "b", RouterPort: 1, Local: true, App: &oauth.App{BaseURL: "https://git.example", ClientID: "x"}}); err != oauth.ErrApp {
		t.Fatalf("claude with an application: %v", err)
	}
	for name, app := range map[string]*oauth.App{
		"http":          {BaseURL: "http://git.example", ClientID: "x"},
		"a path":        {BaseURL: "https://git.example/sub", ClientID: "x"},
		"userinfo":      {BaseURL: "https://u:p@git.example", ClientID: "x"},
		"a query":       {BaseURL: "https://git.example?a=b", ClientID: "x"},
		"a trailing /":  {BaseURL: "https://git.example/", ClientID: "x"},
		"no id":         {BaseURL: "https://git.example"},
		"a spaced id":   {BaseURL: "https://git.example", ClientID: "a b"},
		"a long secret": {BaseURL: "https://git.example", ClientID: "x", ClientSecret: strings.Repeat("s", 257)},
	} {
		if _, err := svc.Start(oauth.StartRequest{Provider: "gitlab", Bind: "b", PublicBase: "https://gw.example", App: app}); err != oauth.ErrApp {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAGitLabLoginUsesItsOwnServerAndSealsTheSecret(t *testing.T) {
	rec := login.NewRecorder(t, 200, `{"access_token":"AT","refresh_token":"RT","expires_in":7200,"username":"ann","email":"ann@x.example","name":"Ann"}`)
	svc, accounts := service(t, rec.Client(), nil)
	app := &oauth.App{BaseURL: rec.URL, ClientID: "APP-ID", ClientSecret: "APP-SECRET"}
	s, err := svc.Start(oauth.StartRequest{Provider: "gitlab", Bind: "b", PublicBase: "https://gw.example", App: app})
	if err != nil {
		t.Fatal(err)
	}
	if u := mustQuery(t, s.AuthURL); !strings.HasPrefix(s.AuthURL, rec.URL+"/oauth/authorize?") || u.Get("client_id") != "APP-ID" || strings.Contains(s.AuthURL, "APP-SECRET") {
		t.Fatalf("%s", s.AuthURL)
	}
	if _, err := svc.Complete(context.Background(), s.State, oauth.Input{Code: "CODE", State: s.State}, "b"); err != nil {
		t.Fatal(err)
	}
	seen := rec.Seen()
	form, _ := url.ParseQuery(seen[0].Body)
	if seen[0].Path != "/oauth/token" || form.Get("client_secret") != "APP-SECRET" || form.Get("client_id") != "APP-ID" || form.Get("redirect_uri") != "https://gw.example/callback" {
		t.Fatalf("%+v %v", seen[0], form)
	}
	if seen[1].Path != "/api/v4/user" || seen[1].Auth != "Bearer AT" {
		t.Fatalf("%+v", seen[1])
	}
	got := accounts.Made(t)
	if got.Email != "ann@x.example" || got.AuthType != "oauth" {
		t.Fatalf("%+v", got)
	}
	for _, want := range []string{`"baseUrl":"` + rec.URL + `"`, `"clientId":"APP-ID"`, `"clientSecret":"APP-SECRET"`, `"authKind":"oauth"`, `"username":"ann"`} {
		if !strings.Contains(got.PSD, want) {
			t.Errorf("provider data lacks %s: %s", want, got.PSD)
		}
	}
}

func TestAGitLabLoginWithoutASecretSendsNone(t *testing.T) {
	rec := login.NewRecorder(t, 200, `{"access_token":"AT","refresh_token":"RT"}`)
	svc, accounts := service(t, rec.Client(), nil)
	s, _ := svc.Start(oauth.StartRequest{Provider: "gitlab", Bind: "b", PublicBase: "https://gw.example", App: &oauth.App{BaseURL: rec.URL, ClientID: "APP-ID"}})
	if _, err := svc.Complete(context.Background(), s.State, oauth.Input{Code: "CODE"}, "b"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rec.Seen()[0].Body, "client_secret") || strings.Contains(accounts.Made(t).PSD, "clientSecret") {
		t.Fatalf("%s | %s", rec.Seen()[0].Body, accounts.Made(t).PSD)
	}
}

func TestThePATRouteChecksTheTokenAgainstTheServerItNames(t *testing.T) {
	rec := login.NewRecorder(t, 200, `{"username":"ann","email":"ann@x.example","name":"Ann"}`)
	svc, accounts := service(t, rec.Client(), nil)
	id, err := svc.ConnectToken(context.Background(), "gitlab", rec.URL, "glpat-1234")
	if err != nil || id == "" {
		t.Fatalf("%q %v", id, err)
	}
	if seen := rec.Seen(); seen[0].Path != "/api/v4/user" || seen[0].Auth != "Bearer glpat-1234" {
		t.Fatalf("%+v", seen[0])
	}
	got := accounts.Made(t)
	if got.Fields["accessToken"] != `"glpat-1234"` || got.Fields["refreshToken"] != "" || got.Fields["expiresAt"] != "" || got.Email != "ann@x.example" ||
		!strings.Contains(got.PSD, `"authKind":"personal_access_token"`) || !strings.Contains(got.PSD, `"baseUrl":"`+rec.URL+`"`) {
		t.Fatalf("%+v", got)
	}
}

func TestThePATRouteRefusesWhatItShouldNotCall(t *testing.T) {
	rec := login.NewRecorder(t, 401, `{"message":"401 Unauthorized"}`)
	svc, accounts := service(t, rec.Client(), map[string]string{"claude": "C"})
	for name, tc := range map[string]struct{ provider, base, token string }{
		"a rejected token":       {"gitlab", rec.URL, "glpat-1"},
		"an address with a path": {"gitlab", rec.URL + "/sub", "glpat-1"},
		"plain http":             {"gitlab", "http://git.example", "glpat-1"},
		"no token":               {"gitlab", rec.URL, ""},
		"a control character":    {"gitlab", rec.URL, "a\nb"},
		"a provider with no PAT": {"claude", rec.URL, "t"},
	} {
		if _, err := svc.ConnectToken(context.Background(), tc.provider, tc.base, tc.token); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := svc.ConnectToken(context.Background(), "claude", rec.URL, "t"); err != oauth.ErrUnsupported {
		t.Errorf("a provider with no PAT: %v, want the unsupported error", err)
	}
	if len(accounts.All()) != 0 {
		t.Fatalf("%d accounts were stored", len(accounts.All()))
	}
	if len(rec.Seen()) != 1 {
		t.Fatalf("%d calls reached the server, want only the rejected token's", len(rec.Seen()))
	}
}
