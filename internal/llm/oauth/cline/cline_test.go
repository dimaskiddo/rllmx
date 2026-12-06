package cline

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/tests/login"
)

func clineCode(doc string) string { return base64.RawStdEncoding.EncodeToString([]byte(doc)) }

func TestClineCodeCarriesTheTokens(t *testing.T) {
	doc := `{"accessToken":"AT","refreshToken":"RT","email":"c@x.example","expiresAt":"2023-11-14T22:13:20Z","firstName":"C"}`
	now := time.Unix(1_700_000_000, 0)
	std := base64.StdEncoding.EncodeToString([]byte(doc))
	cases := map[string]string{
		"unpadded standard": clineCode(doc),
		"padded standard":   std,
		"url-safe":          strings.NewReplacer("+", "-", "/", "_").Replace(clineCode(doc)),
		"trailing junk":     clineCode(doc + "\x00\x00 junk"),
	}
	for name, code := range cases {
		tok, ok := clineTokens(code, now)
		if !ok || tok.Access != "AT" || tok.Refresh != "RT" || tok.Email != "c@x.example" || tok.ExpiresIn != 1 {
			t.Errorf("%s: %+v %v", name, tok, ok)
		}
	}
	tok, _ := clineTokens(clineCode(strings.Replace(doc, "2023-11-14T22:13:20Z", "2023-11-14T22:13:30Z", 1)), now)
	if tok.ExpiresIn != 10 {
		t.Fatalf("expiresIn %d, want 10", tok.ExpiresIn)
	}
}

func TestAClineCodeThatHoldsNoTokensIsNotOne(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	for name, code := range map[string]string{
		"empty":           "",
		"not base64":      "!!!",
		"not json":        clineCode("plain text"),
		"no access token": clineCode(`{"refreshToken":"x"}`),
		"an array":        clineCode(`[1]`),
		"a control byte":  clineCode(`{"accessToken":"a\u0000b"}`),
		"too long":        clineCode(`{"accessToken":"` + strings.Repeat("a", maxClineCode) + `"}`),
	} {
		if _, ok := clineTokens(code, now); ok {
			t.Errorf("%s was read as tokens", name)
		}
	}
}

func FuzzClineTokens(f *testing.F) {
	for _, s := range []string{"", "e30", clineCode(`{"accessToken":"a"}`), clineCode(`{"accessToken":"a","expiresAt":"x"}`), "////", "a=b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, code string) {
		tok, ok := clineTokens(code, time.Unix(1_700_000_000, 0))
		if ok && (tok.Access == "" || !oauth.CredentialText(tok.Access) || tok.ExpiresIn < 0) {
			t.Fatalf("accepted %q as %+v", code, tok)
		}
	})
}

// The token call a pasted code falls through to leaves as the runtime Cline's
// CLI runs on, like its refresh does, never as a browser.
func TestAClineCodeExchangeCarriesTheDeclaredUserAgent(t *testing.T) {
	var seen []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("User-Agent"))
		_, _ = io.WriteString(w, `{"data":{"accessToken":"AT","refreshToken":"RT","expiresAt":"2030-01-01T00:00:00Z"}}`)
	}))
	t.Cleanup(srv.Close)
	f := oauth.Flow{Provider: "cline", UserAgent: "Bun/1.4.2", OAuth: upstream.OAuth{TokenURL: srv.URL}}
	c := &oauth.TokenClient{HTTP: srv.Client(), Now: func() time.Time { return time.Unix(1_700_000_000, 0) }}
	if _, err := Exchange(context.Background(), c, f, oauth.CodeExchange{Code: "plain-code", Redirect: "http://localhost/cb"}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != "Bun/1.4.2" {
		t.Fatalf("the exchange carried %q", seen)
	}
}

func tokenTable() oauth.Dialects {
	return oauth.Dialects{Code: map[string]oauth.CodeDialect{"cline": {Exchange: Exchange, Refresh: Refresh}}}
}

func clineFlow(t *testing.T, id, url string) oauth.Flow {
	t.Helper()
	e, ok := login.Registry(t).ByID(id)
	if !ok {
		t.Fatal(id)
	}
	f, err := oauth.NewFlow(e, "")
	if err != nil {
		t.Fatal(err)
	}
	f.TokenURL, f.Refresh.URL = url+"/auth/token", url+"/auth/refresh"
	return f
}

func TestAClineCodeThatIsNotTokensIsTradedAtTheTokenAddress(t *testing.T) {
	rec := login.NewRecorder(t, 200, `{"success":true,"data":{"accessToken":"AT","refreshToken":"RT","expiresAt":"2023-11-14T22:14:20Z","userInfo":{"email":"u@x.example"}}}`)
	c := &oauth.TokenClient{Dialects: tokenTable(), HTTP: rec.Client(), Now: func() time.Time { return login.Epoch }}
	tok, err := c.Exchange(context.Background(), clineFlow(t, "cline", rec.URL), "OPAQUE", "https://gw.example/callback", "", "S")
	if err != nil || tok.Access != "AT" || tok.Refresh != "RT" || tok.Email != "u@x.example" || tok.ExpiresIn != 60 {
		t.Fatalf("%+v %v", tok, err)
	}
	var got map[string]string
	seen := rec.Seen()[0]
	if err := json.Unmarshal([]byte(seen.Body), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"grant_type": "authorization_code", "code": "OPAQUE", "client_type": "extension", "redirect_uri": "https://gw.example/callback"}
	if seen.Type != "application/json" || len(got) != len(want) {
		t.Fatalf("%+v %v", seen, got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}

func TestAClineLoginNeverCallsTheProviderWhenTheCodeHoldsTheTokens(t *testing.T) {
	rec := login.NewRecorder(t, 500, `{}`)
	c := &oauth.TokenClient{Dialects: tokenTable(), HTTP: rec.Client()}
	code := clineCode(`{"accessToken":"AT","refreshToken":"RT","email":"c@x.example"}`)
	tok, err := c.Exchange(context.Background(), clineFlow(t, "clinepass", rec.URL), code, "https://gw.example/callback", "", "S")
	if err != nil || tok.Access != "AT" || len(rec.Seen()) != 0 {
		t.Fatalf("%+v %v %d calls", tok, err, len(rec.Seen()))
	}
}

func TestAClineRenewalUsesItsOwnBodyAddressAndEnvelope(t *testing.T) {
	rec := login.NewRecorder(t, 200, `{"data":{"accessToken":"NEW","expiresAt":"2023-11-14T22:14:20Z"}}`)
	c := &oauth.TokenClient{Dialects: tokenTable(), HTTP: rec.Client(), Now: func() time.Time { return login.Epoch }}
	tok, err := c.Refresh(context.Background(), clineFlow(t, "cline", rec.URL), "OLD-RT", nil)
	if err != nil || tok.Access != "NEW" || tok.Refresh != "OLD-RT" || tok.ExpiresIn != 60 {
		t.Fatalf("%+v %v", tok, err)
	}
	seen := rec.Seen()[0]
	if seen.Path != "/auth/refresh" {
		t.Fatalf("renewal went to %s", seen.Path)
	}
	var got map[string]string
	_ = json.Unmarshal([]byte(seen.Body), &got)
	if got["refreshToken"] != "OLD-RT" || got["grantType"] != "refresh_token" || got["clientType"] != "extension" || len(got) != 3 {
		t.Fatalf("%v", got)
	}
}

func TestAClineRenewalThatIsRefusedIsAClass(t *testing.T) {
	rec := login.NewRecorder(t, 400, `{"error":"invalid_grant","note":"SECRET-TEXT"}`)
	c := &oauth.TokenClient{Dialects: tokenTable(), HTTP: rec.Client()}
	_, err := c.Refresh(context.Background(), clineFlow(t, "cline", rec.URL), "RT", nil)
	if oauth.ClassOf(err) != oauth.ClassInvalidGrant || strings.Contains(err.Error(), "SECRET-TEXT") {
		t.Fatalf("%v", err)
	}
}

func TestPastingAClineCallbackAddressFinishesTheLogin(t *testing.T) {
	accounts := &login.Accounts{}
	table := tokenTable()
	svc := &oauth.Service{
		Registry: login.Registry(t), ClientID: func(string) string { return "" },
		Sessions: oauth.NewSessions(), Tokens: &oauth.TokenClient{Dialects: table, Now: func() time.Time { return login.Epoch }},
		Now: func() time.Time { return login.Epoch }, Accounts: func() oauth.Accounts { return accounts }, Dialects: table,
	}
	s, _ := svc.Start(oauth.StartRequest{Provider: "cline", Bind: "b", PublicBase: "https://gw.example"})
	code := clineCode(`{"accessToken":"AT","refreshToken":"RT","email":"c@x.example","expiresAt":"2023-11-15T00:00:00Z"}`)
	in, err := oauth.ParseInput("https://gw.example/callback?code=" + url.QueryEscape(code) + "&state=" + s.State)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Complete(context.Background(), s.State, in, "b"); err != nil {
		t.Fatal(err)
	}
	got := accounts.Made(t)
	if got.Provider != "cline" || got.Email != "c@x.example" || got.Fields["accessToken"] != `"AT"` || got.Fields["refreshToken"] != `"RT"` {
		t.Fatalf("%+v", got)
	}
}
