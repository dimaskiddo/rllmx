package oauth

import (
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

func TestAClineLoginHasNoPKCEAndSendsNoClientID(t *testing.T) {
	reg, err := upstream.Default()
	if err != nil {
		t.Fatal(err)
	}
	svc := &Service{Registry: reg, ClientID: func(string) string { return "" }, Sessions: NewSessions()}
	s, err := svc.Start(StartRequest{Provider: "cline", Bind: "b", PublicBase: "https://gw.example"})
	if err != nil {
		t.Fatal(err)
	}
	want := "https://api.cline.bot/api/v1/auth/authorize?client_type=extension&callback_url=https%3A%2F%2Fgw.example%2Fcallback&redirect_uri=https%3A%2F%2Fgw.example%2Fcallback&state=" + s.State
	if s.AuthURL != want {
		t.Fatalf("\n got %s\nwant %s", s.AuthURL, want)
	}
	for _, banned := range []string{"client_id", "code_challenge", "response_type", "scope"} {
		if strings.Contains(s.AuthURL, banned) {
			t.Errorf("the address holds %s", banned)
		}
	}
	e, _ := svc.Sessions.m[s.State]
	if e == nil || e.Verifier != "" {
		t.Fatal("a code login kept a verifier")
	}
}
