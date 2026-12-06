package account

import (
	"testing"

	"github.com/dimaskiddo/rllmx/internal/store/document"
)

func TestAuthModeReportsWhatTheServerWouldOffer(t *testing.T) {
	for name, c := range map[string]struct {
		row                  string
		password, oidc, saml bool
	}{
		"oidc complete": {
			`{"authMode":"oidc","oidcIssuerUrl":"https://idp.example.com","oidcClientId":"c","oidcClientSecret":"s"}`,
			false, true, false,
		},
		"oidc issuer with a path": {
			`{"authMode":"oidc","oidcIssuerUrl":"https://idp.example.com/t","oidcClientId":"c","oidcClientSecret":"s"}`,
			true, false, false,
		},
		"saml without an idp entity id": {
			`{"authMode":"saml","samlEntryPoint":"https://idp.example.com/sso","samlCert":"x"}`,
			true, false, false,
		},
		"password": {`{"authMode":"password"}`, true, false, false},
	} {
		d, err := document.ParseDoc(c.row)
		if err != nil {
			t.Fatal(err)
		}
		got := resolveMode(d)
		if got.Password != c.password || got.OIDC != c.oidc || got.SAML != c.saml {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
