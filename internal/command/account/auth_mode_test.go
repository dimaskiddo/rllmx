package account_test

import (
	"context"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/command/account"
	"github.com/dimaskiddo/rllmx/tests/cli"
)

// authModeSettings is the stored row after one command run, with secrets opened.
func authModeSettings(t *testing.T, r *cli.Rig) map[string]string {
	t.Helper()
	d, err := r.St.Settings().Effective(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, key := range []string{"authMode", "ssoType", "oidcIssuerUrl", "oidcClientId", "oidcClientSecret"} {
		v, _ := d.GetString(key)
		out[key] = v
	}
	return out
}

func authModeRun(t *testing.T, opts map[string]string, answers ...string) (*cli.Rig, *cli.AuthConsole, error) {
	t.Helper()
	r := cli.NewRig(t)
	c := &cli.AuthConsole{Opts: opts, Secrets: answers}
	return r, c, (&account.AuthMode{R: r.Runtime()}).Run(c)
}

func TestAuthModeSetsThePasswordForm(t *testing.T) {
	r, c, err := authModeRun(t, map[string]string{"mode": "password"})
	if err != nil {
		t.Fatal(err)
	}
	if got := authModeSettings(t, r)["authMode"]; got != "password" {
		t.Fatalf("authMode = %q", got)
	}
	if !strings.Contains(c.Output(), "sign-in offered: password") {
		t.Fatalf("output %q", c.Output())
	}
}

func TestAuthModeConfiguresOIDCInOneStep(t *testing.T) {
	r, c, err := authModeRun(t, map[string]string{
		"mode": "oidc", "issuer": "https://idp.example.com", "client-id": "cid",
	}, "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	got := authModeSettings(t, r)
	if got["authMode"] != "oidc" || got["oidcIssuerUrl"] != "https://idp.example.com" || got["oidcClientId"] != "cid" || got["oidcClientSecret"] != "s3cret" {
		t.Fatalf("settings = %v", got)
	}
	if !strings.Contains(c.Output(), "sign-in offered: OIDC") {
		t.Fatalf("output %q", c.Output())
	}
	var raw []string
	if err := r.St.SQ.DB.Select(&raw, `SELECT "data" FROM "settings" WHERE "id" = 1`); err != nil {
		t.Fatal(err)
	}
	if len(raw) != 1 || strings.Contains(raw[0], "s3cret") {
		t.Fatal("the client secret is stored in plain text")
	}
}

func TestAuthModeKeepsAStoredSecretAndAsksForNone(t *testing.T) {
	r := cli.NewRig(t)
	first := &cli.AuthConsole{Opts: map[string]string{"mode": "oidc", "issuer": "https://idp.example.com", "client-id": "cid"}, Secrets: []string{"s3cret"}}
	if err := (&account.AuthMode{R: r.Runtime()}).Run(first); err != nil {
		t.Fatal(err)
	}
	c := &cli.AuthConsole{Opts: map[string]string{"mode": "oidc"}}
	if err := (&account.AuthMode{R: r.Runtime()}).Run(c); err != nil {
		t.Fatalf("a stored secret was not reused: %v", err)
	}
	if got := authModeSettings(t, r)["oidcClientSecret"]; got != "s3cret" {
		t.Fatalf("secret = %q", got)
	}
}

// What the command reports must be what the server then offers. Both read the
// same Usable rules, so a row discovery would refuse keeps the password form in
// the report instead of promising a button that cannot finish.
// A secret belongs to one client at one provider. Keeping it after either
// changes would turn the password form off for a login that can never finish.
func TestAuthModeAsksForTheSecretWhenTheClientChanges(t *testing.T) {
	first := map[string]string{"mode": "oidc", "issuer": "https://idp.example.com", "client-id": "cid"}
	for name, change := range map[string]map[string]string{
		"new issuer":    {"mode": "oidc", "issuer": "https://other.example.com"},
		"new client id": {"mode": "oidc", "client-id": "cid2"},
	} {
		r := cli.NewRig(t)
		if err := (&account.AuthMode{R: r.Runtime()}).Run(&cli.AuthConsole{Opts: first, Secrets: []string{"old-secret"}}); err != nil {
			t.Fatal(err)
		}
		c := &cli.AuthConsole{Opts: change, Secrets: []string{"new-secret"}}
		if err := (&account.AuthMode{R: r.Runtime()}).Run(c); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(c.Secrets) != 0 {
			t.Errorf("%s: the stored secret was reused for a different client", name)
		}
		if got := authModeSettings(t, r)["oidcClientSecret"]; got != "new-secret" {
			t.Errorf("%s: secret = %q", name, got)
		}
	}
}

func TestAuthModeSameClientAgainKeepsTheStoredSecret(t *testing.T) {
	r := cli.NewRig(t)
	opts := map[string]string{"mode": "oidc", "issuer": "https://idp.example.com", "client-id": "cid"}
	if err := (&account.AuthMode{R: r.Runtime()}).Run(&cli.AuthConsole{Opts: opts, Secrets: []string{"s3cret"}}); err != nil {
		t.Fatal(err)
	}
	again := map[string]string{"mode": "oidc", "issuer": "https://idp.example.com/", "client-id": "cid"}
	if err := (&account.AuthMode{R: r.Runtime()}).Run(&cli.AuthConsole{Opts: again}); err != nil {
		t.Fatalf("the same client asked for its secret again: %v", err)
	}
}

func TestAuthModeBothOffersEveryConfiguredSingleSignOn(t *testing.T) {
	r, c, err := authModeRun(t, map[string]string{
		"mode": "both", "issuer": "https://idp.example.com", "client-id": "cid",
	}, "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	if got := authModeSettings(t, r)["authMode"]; got != "both" {
		t.Fatalf("authMode = %q", got)
	}
	if !strings.Contains(c.Output(), "sign-in offered: OIDC") || strings.Contains(c.Output(), "offered: password") {
		t.Fatalf("output %q", c.Output())
	}
}

func TestAuthModeLeavesThePasswordFormOnWhenTheSSOIsNotConfigured(t *testing.T) {
	_, c, err := authModeRun(t, map[string]string{"mode": "saml"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.Output(), "offered: password") {
		t.Fatalf("output %q", c.Output())
	}
	if len(c.Errors) == 0 || !strings.Contains(strings.Join(c.Errors, "\n"), "not configured") {
		t.Fatalf("warnings %v", c.Errors)
	}
}

func TestAuthModeAsksForTheMode(t *testing.T) {
	r, _, err := authModeRun(t, map[string]string{}, "password")
	if err != nil {
		t.Fatal(err)
	}
	if got := authModeSettings(t, r)["authMode"]; got != "password" {
		t.Fatalf("authMode = %q", got)
	}
}

func TestAuthModeRefusesWhatTheSettingsAPIWould(t *testing.T) {
	tests := map[string]map[string]string{
		"unknown mode":     {"mode": "magic"},
		"bad sso type":     {"mode": "sso", "sso-type": "oauth"},
		"oidc unset":       {"mode": "oidc"},
		"issuer not https": {"mode": "oidc", "issuer": "http://idp.example.com", "client-id": "cid"},
	}
	for name, opts := range tests {
		t.Run(name, func(t *testing.T) {
			r, _, err := authModeRun(t, opts)
			if err == nil {
				t.Fatal("the value was accepted")
			}
			d, err := r.St.Settings().Get(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := d.GetRaw("authMode"); ok {
				t.Fatal("a refused run wrote the mode")
			}
		})
	}
}

func TestAuthModeWithoutATerminalCannotAskForTheSecret(t *testing.T) {
	r := cli.NewRig(t)
	r.TTY = false
	c := &cli.AuthConsole{Opts: map[string]string{
		"mode": "oidc", "issuer": "https://idp.example.com", "client-id": "cid",
	}}
	err := (&account.AuthMode{R: r.Runtime()}).Run(c)
	if err == nil || !strings.Contains(err.Error(), "terminal") {
		t.Fatalf("err = %v", err)
	}
	d, err := r.St.Settings().Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := d.GetRaw("authMode"); ok {
		t.Fatal("a refused run wrote the mode")
	}
}
