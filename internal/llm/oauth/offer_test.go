package oauth_test

import (
	"errors"
	"reflect"
	"testing"
	"testing/fstest"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/dialects"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

func TestOfferMatchesNewFlow(t *testing.T) {
	cases := []struct {
		name     string
		entry    upstream.Entry
		clientID string
		want     oauth.Offer
		wantOK   bool
	}{
		{
			name:  "an entry without a login",
			entry: upstream.Entry{ID: "plain"},
		},
		{
			name:     "a device login with a client id",
			entry:    upstream.Entry{ID: "x", OAuth: &upstream.OAuth{Flow: upstream.FlowDevice}},
			clientID: "client-x",
			want:     oauth.Offer{Flow: upstream.FlowDevice, Reconnect: true, Enabled: true},
			wantOK:   true,
		},
		{
			name:   "a device login this deployment has not configured",
			entry:  upstream.Entry{ID: "x", OAuth: &upstream.OAuth{Flow: upstream.FlowDevice}},
			want:   oauth.Offer{Flow: upstream.FlowDevice, Reconnect: true},
			wantOK: true,
		},
		{
			name:   "an import login needs no client id",
			entry:  upstream.Entry{ID: "x", OAuth: &upstream.OAuth{Flow: upstream.FlowImport, Fields: []string{"machineId"}}},
			want:   oauth.Offer{Flow: upstream.FlowImport, Fields: []string{"machineId"}, Enabled: true},
			wantOK: true,
		},
		{
			name:   "a login that brings its own application",
			entry:  upstream.Entry{ID: "x", OAuth: &upstream.OAuth{Flow: upstream.FlowCode, AppFromAccount: true, PAT: true}},
			want:   oauth.Offer{Flow: upstream.FlowCode, AppFromAccount: true, PAT: true, Enabled: true},
			wantOK: true,
		},
		{
			name:   "a login whose provider cannot refresh an account in place",
			entry:  upstream.Entry{ID: "x", OAuth: &upstream.OAuth{Flow: upstream.FlowCodePKCE, NoClient: true, NoReconnect: true}},
			want:   oauth.Offer{Flow: upstream.FlowCodePKCE, Enabled: true},
			wantOK: true,
		},
		{
			name:   "a login the provider runs without a client",
			entry:  upstream.Entry{ID: "x", OAuth: &upstream.OAuth{Flow: upstream.FlowCode, NoClient: true, Bulk: true}},
			want:   oauth.Offer{Flow: upstream.FlowCode, Bulk: true, Reconnect: true, Enabled: true},
			wantOK: true,
		},
		{
			name: "a code login with a paste and two variants",
			entry: upstream.Entry{ID: "x", OAuth: &upstream.OAuth{
				Flow: upstream.FlowCodePKCE, Dialect: "kiro-social", NoClient: true,
			}},
			want: oauth.Offer{
				Flow: upstream.FlowCodePKCE, Reconnect: true,
				Variants: []string{upstream.VariantGoogle, upstream.VariantGitHub},
				Enabled:  true,
			},
			wantOK: true,
		},
		{
			name: "a code login naming a step this build lacks",
			entry: upstream.Entry{ID: "x", OAuth: &upstream.OAuth{
				Flow: upstream.FlowCodePKCE, Dialect: "absent", NoClient: true,
			}},
			want:   oauth.Offer{Flow: upstream.FlowCodePKCE, Reconnect: true, Enabled: true},
			wantOK: true,
		},
	}

	s := oauth.Service{Dialects: dialects.Default()}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s.ClientID = func(string) string { return c.clientID }
			got, ok := s.Offer(c.entry)
			if ok != c.wantOK {
				t.Fatalf("offered = %v, want %v", ok, c.wantOK)
			}
			if !ok {
				return
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("offer:\n got %+v\nwant %+v", got, c.want)
			}
			_, err := oauth.NewFlow(c.entry, c.clientID)
			if enabled := !errors.Is(err, oauth.ErrDisabled); enabled != got.Enabled {
				t.Fatalf("enabled = %v while NewFlow said %v", got.Enabled, err)
			}
		})
	}
}

func TestOfferWithNoRegistryOrClientReader(t *testing.T) {
	e := upstream.Entry{ID: "x", OAuth: &upstream.OAuth{Flow: upstream.FlowDevice}}
	got, ok := (&oauth.Service{}).Offer(e)
	if !ok || got.Enabled {
		t.Fatalf("got %+v, offered %v; want a switched-off offer", got, ok)
	}
}

// A login with no client setting and no noClient flag can never start: the
// flow is refused as switched off, whatever the operator configures.
func TestNoShippedLoginIsSwitchedOffWithNoSettingToTurnItOn(t *testing.T) {
	configurable := map[string]bool{
		"claude": true, "codex": true, "github": true, "kimi": true, "muse": true, "nous": true, "xai": true,
		"grok-cli": true, "minimax-code": true, "minimax-code-global": true, "gemini-cli": true, "antigravity": true,
		"opencode-go": true, "opencode-zen": true, "google-ai-plan": true, "chatgpt": true,
	}
	for _, e := range registry(t).All() {
		if e.OAuth == nil || configurable[e.ID] {
			continue
		}
		if _, err := oauth.NewFlow(e, ""); errors.Is(err, oauth.ErrDisabled) {
			t.Errorf("%s: its login needs a client id nothing can set; mark it noClient", e.ID)
		}
	}
}

// The dashboard's button and the server's refusal are one rule, so a provider
// the page does not offer a reconnect for is refused by the API as well.
func TestTheOfferAndTheStartRoutesAgreeOnEveryShippedLogin(t *testing.T) {
	reg, err := upstream.Default()
	if err != nil {
		t.Fatal(err)
	}
	svc := &oauth.Service{Registry: reg, ClientID: func(string) string { return "cid" }, Sessions: oauth.NewSessions(), Now: time.Now}
	checked := 0
	for _, e := range reg.All() {
		if e.OAuth == nil {
			continue
		}
		offer, ok := svc.Offer(e)
		if !ok {
			continue
		}
		var app *oauth.App
		if e.OAuth.AppFromAccount {
			app = &oauth.App{BaseURL: "https://git.example", ClientID: "app-id"}
		}
		_, err := svc.Start(oauth.StartRequest{Provider: e.ID, Bind: "b", Local: true, RouterPort: 20128, Reconnect: "c1", App: app})
		if refused := errors.Is(err, oauth.ErrNoReconnect); refused == offer.Reconnect {
			t.Errorf("%s: the offer says reconnect=%v and Start answered %v", e.ID, offer.Reconnect, err)
		}
		if offer.Reconnect != e.OAuth.RenewsInPlace() {
			t.Errorf("%s: the offer and RenewsInPlace disagree", e.ID)
		}
		checked++
	}
	if checked < 10 {
		t.Fatalf("only %d logins were compared", checked)
	}
}

// A login that brings its own application with the account, and says nothing
// about noReconnect, is still one the API refuses to reconnect: the page does not
// offer it and the two must not differ.
func TestALoginWithItsOwnApplicationRefusesAReconnectWithoutAFlag(t *testing.T) {
	reg, err := upstream.Load(fstest.MapFS{
		"data/own.json": {Data: []byte(`{"id":"own","category":"oauth","transport":{"baseUrl":"https://x.example/v1","format":"openai"},"models":[],` +
			`"oauth":{"flow":"code-pkce","authorizeUrl":"https://a.example/authorize","tokenUrl":"https://a.example/token","scope":"s","redirect":"public","exchange":"form","appFromAccount":true,"refresh":{"encoding":"form","leadSeconds":300}}}`)},
	}, "data")
	if err != nil {
		t.Fatal(err)
	}
	svc := &oauth.Service{Registry: reg, ClientID: func(string) string { return "cid" }, Sessions: oauth.NewSessions(), Now: time.Now}
	e, _ := reg.ByID("own")
	if offer, _ := svc.Offer(e); offer.Reconnect {
		t.Fatal("the page offers a reconnect")
	}
	app := &oauth.App{BaseURL: "https://git.example", ClientID: "app-id"}
	_, err = svc.Start(oauth.StartRequest{Provider: "own", Bind: "b", RouterPort: 20128, PublicBase: "https://gw.example", Reconnect: "c1", App: app})
	if !errors.Is(err, oauth.ErrNoReconnect) {
		t.Fatalf("the API accepted a reconnect the page does not offer: %v", err)
	}
}
