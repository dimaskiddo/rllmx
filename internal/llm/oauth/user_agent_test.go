package oauth_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/network"
	"github.com/dimaskiddo/rllmx/tests/login"
)

// A login's calls leave as the runtime its provider's CLI runs on, and with no
// user agent at all when the data says the CLI sends none.
func TestALoginsCallsLeaveAsTheProvidersRuntime(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fields string
		want   string
		absent bool
	}{
		{name: "declared", fields: `"userAgent":"Bun/1.4.4"`, want: "Bun/1.4.4"},
		{name: "none", fields: `"userAgent":"none"`, absent: true},
		{name: "undeclared", want: network.EdgeUserAgent()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := login.NewLoginWith(t, "kim", tc.fields, deviceBlock+`,"refresh":{"encoding":"form","leadSeconds":300}}`, oauth.Dialects{})
			r.F.On("/device", login.OK(`{"device_code":"DC","verification_uri":"https://v.example/x"}`))
			r.F.On("/token", login.OK(`{"access_token":"AT","refresh_token":"RT","expires_in":3600}`))
			if p := r.Run(t, "kim"); p.Status != "done" {
				t.Fatalf("%+v", p)
			}
			for _, path := range []string{"/device", "/token"} {
				got := r.F.Last(path).Header.Values("User-Agent")
				if tc.absent {
					if len(got) != 0 {
						t.Fatalf("%s carried %q", path, got)
					}
					continue
				}
				if len(got) != 1 || got[0] != tc.want {
					t.Fatalf("%s carried %q, want %q", path, got, tc.want)
				}
			}
		})
	}
}

// The code exchange is a token call too, so it carries the same runtime identity
// as the renewal does.
func TestACodeExchangeLeavesAsTheProvidersRuntime(t *testing.T) {
	var seen []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("User-Agent"))
		_, _ = io.WriteString(w, `{"access_token":"a","refresh_token":"r","expires_in":3600}`)
	}))
	t.Cleanup(srv.Close)
	f := oauth.Flow{Provider: "p", ClientID: "c", UserAgent: "node",
		OAuth: upstream.OAuth{Flow: upstream.FlowCode, TokenURL: srv.URL, Exchange: upstream.EncodingForm}}
	c := &oauth.TokenClient{HTTP: srv.Client()}
	if _, err := c.Exchange(context.Background(), f, "CODE", "http://localhost:1/cb", "VER", "STATE"); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != "node" {
		t.Fatalf("the exchange carried %q", seen)
	}
}
