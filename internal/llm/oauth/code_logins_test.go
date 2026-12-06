package oauth_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/cline"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/gitlab"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/xai"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

func clineTable() oauth.Dialects {
	return oauth.Dialects{
		Code:  map[string]oauth.CodeDialect{"cline": {Exchange: cline.Exchange, Refresh: cline.Refresh}},
		Hooks: map[string]oauth.Hook{"xai": xai.Xai, "grokCli": xai.Grok, "gitlab": gitlab.Account},
	}
}

// codeService is a login service over the shipped registry. Its HTTP client
// sends every call to host, a test server, whatever address the data names, so
// the real data files are what runs.
func codeService(t *testing.T, reg *upstream.Registry, hc *http.Client, clients map[string]string) (*oauth.Service, *fakeAccounts) {
	t.Helper()
	accounts := &fakeAccounts{}
	return &oauth.Service{
		Registry: reg, ClientID: func(p string) string { return clients[p] },
		Sessions: oauth.NewSessions(), Tokens: &oauth.TokenClient{Dialects: clineTable(), HTTP: hc, Now: func() time.Time { return time.Unix(1_700_000_000, 0) }},
		Now:      func() time.Time { return time.Unix(1_700_000_000, 0) },
		Accounts: func() oauth.Accounts { return accounts },
		Dialects: clineTable(),
	}, accounts
}

func TestThePublicRedirectIsTheGatewayAddressOrRefused(t *testing.T) {
	svc, _ := codeService(t, registry(t), nil, nil)
	app := &oauth.App{BaseURL: "https://git.example", ClientID: "app-id"}
	s, err := svc.Start(oauth.StartRequest{Provider: "gitlab", Bind: "b", Local: false, RouterPort: 20128, PublicBase: "https://gw.example", App: app})
	if err != nil {
		t.Fatal(err)
	}
	if s.Redirect != "https://gw.example/callback" || s.Paste {
		t.Fatalf("%+v", s)
	}
	if _, err := svc.Start(oauth.StartRequest{Provider: "gitlab", Bind: "b", RouterPort: 20128, App: app}); err != oauth.ErrPublicBase {
		t.Fatalf("no public base: %v", err)
	}
}

func TestParseInputKeepsAPlusThatFormDecodingTurnedIntoASpace(t *testing.T) {
	in, err := oauth.ParseInput("https://gw.example/callback?code=ab+cd/ef&state=S")
	if err != nil || in.Code != "ab+cd/ef" {
		t.Fatalf("%+v %v", in, err)
	}
	for _, bad := range []string{"ab cd", "ab\ncd", "ab\tcd", "ab\x00cd", "https://gw.example/callback?code=ab%0Acd"} {
		if _, err := oauth.ParseInput(bad); err == nil {
			t.Fatalf("%q was accepted", bad)
		}
	}
	long := strings.Repeat("a", 12<<10)
	if in, err := oauth.ParseInput("https://gw.example/callback?code=" + long + "&state=S"); err != nil || len(in.Code) != len(long) {
		t.Fatalf("a code of two JWTs was refused: %v", err)
	}
	if _, err := oauth.ParseInput("https://gw.example/callback?code=" + strings.Repeat("a", 17<<10)); err == nil {
		t.Fatal("an oversized code was accepted")
	}
}

func TestEveryNonceIsUnique(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		n, err := oauth.NewNonce()
		if err != nil || len(n) != 32 || seen[n] {
			t.Fatalf("%q %v", n, err)
		}
		seen[n] = true
	}
}
