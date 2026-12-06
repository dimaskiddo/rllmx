package minimax

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/access/oidc"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/tests/login"
)

const minimaxBlock = `{"flow":"device","dialect":"minimax","deviceUrl":"@/device","tokenUrl":"@/token","scope":"agent.default",` +
	`"params":[{"name":"audience","value":"agent-backend"}],"refresh":{"encoding":"form","leadSeconds":600,"fields":{"scope":"agent.default","audience":"agent-backend"}}}`

func table() oauth.Dialects {
	return oauth.Dialects{Device: map[string]oauth.DeviceDialect{"minimax": {Start: Start, Poll: Poll}}}
}

func formOf(t *testing.T, body string) url.Values {
	t.Helper()
	v, err := url.ParseQuery(body)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func FuzzMiniMaxGrant(f *testing.F) {
	for _, s := range []string{`{}`, `{"user_code":"u","verification_uri":"https://a.example/x","expired_in":1}`, `{"device_code":"d","user_code":"u","verification_uri":"https://a.example/x","interval":-5,"expires_in":99999999999}`, `[`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		body := gjson.ParseBytes(raw)
		if d := minimaxDeadline(body, time.Unix(1_700_000_000, 0)); d <= 0 || d > 30*time.Minute {
			t.Fatalf("life %v", d)
		}
		for _, by := range []bool{true, false} {
			if i := minimaxInterval(body, by); i < time.Second || i > time.Minute {
				t.Fatalf("interval %v", i)
			}
		}
	})
}

func TestAMiniMaxLoginSendsAChallengeAndProvesItOnThePoll(t *testing.T) {
	r := login.NewLogin(t, "mm", minimaxBlock, table())
	r.F.On("/device", login.OK(`{"device_code":"DC","user_code":"UC","verification_uri":"https://a.example/p","verification_uri_complete":"https://a.example/p?c=UC","expires_in":300,"interval":4}`))
	r.F.On("/token", login.OK(`{"access_token":"AT","refresh_token":"RT","expires_in":3600}`))
	s, err := r.Service.StartDevice(context.Background(), "mm", "bind")
	if err != nil || s.VerificationURI != "https://a.example/p?c=UC" || s.Interval != 4 || s.ExpiresIn != 300 || s.UserCode != "UC" {
		t.Fatalf("%+v %v", s, err)
	}
	start := formOf(t, r.F.Last("/device").Body)
	if start.Get("client_id") != "client-mm" || start.Get("scope") != "agent.default" || start.Get("audience") != "agent-backend" || start.Get("code_challenge_method") != "S256" {
		t.Fatalf("%v", start)
	}
	r.Advance(5 * time.Second)
	if p := r.Service.PollDevice(context.Background(), s.State, "bind"); p.Status != "done" {
		t.Fatalf("%+v", p)
	}
	poll := formOf(t, r.F.Last("/token").Body)
	if poll.Get("device_code") != "DC" || poll.Has("user_code") || poll.Get("grant_type") != "urn:ietf:params:oauth:grant-type:device_code" || oidc.Challenge(poll.Get("code_verifier")) != start.Get("code_challenge") {
		t.Fatalf("%v", poll)
	}
}

func TestAMiniMaxLoginWithoutADeviceCodePollsWithTheUserCode(t *testing.T) {
	r := login.NewLogin(t, "mm", minimaxBlock, table())
	r.F.On("/device", login.OK(`{"user_code":"UC","verification_uri":"https://a.example/p","expired_in":`+strconv.FormatInt(r.Now.Add(10*time.Minute).UnixMilli(), 10)+`,"interval":5000}`))
	r.F.On("/token", login.OK(`{"status":"pending"}`))
	s, err := r.Service.StartDevice(context.Background(), "mm", "bind")
	if err != nil || s.Interval != 5 || s.ExpiresIn < 590 || s.ExpiresIn > 600 {
		t.Fatalf("%+v %v", s, err)
	}
	r.Advance(6 * time.Second)
	if p := r.Service.PollDevice(context.Background(), s.State, "bind"); p.Status != "pending" {
		t.Fatalf("%+v", p)
	}
	poll := formOf(t, r.F.Last("/token").Body)
	if poll.Get("user_code") != "UC" || poll.Has("device_code") {
		t.Fatalf("%v", poll)
	}
}

func TestAMiniMaxPollReadsItsStatusWordsAndErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		reply  login.Reply
		status string
		code   string
	}{
		"pending":       {login.OK(`{"status":"pending"}`), "pending", ""},
		"slow down":     {login.OK(`{"status":"slow_down"}`), "pending", ""},
		"denied":        {login.OK(`{"status":"denied"}`), "error", oauth.CodeDenied},
		"expired":       {login.OK(`{"status":"expired"}`), "error", oauth.CodeExpired},
		"standard form": {login.Reply{Status: 400, Body: `{"error":"authorization_pending"}`}, "pending", ""},
		"standard deny": {login.Reply{Status: 400, Body: `{"error":"access_denied"}`}, "error", oauth.CodeDenied},
		"an unknown":    {login.OK(`{"status":"weird","error_description":"SECRET"}`), "error", oauth.CodeRefused},
		"no token":      {login.OK(`{"foo":1}`), "error", oauth.CodeRefused},
		"server error":  {login.Reply{Status: 502, Body: "SECRET"}, "error", "transport"},
	} {
		t.Run(name, func(t *testing.T) {
			r := login.NewLogin(t, "mm", minimaxBlock, table())
			r.F.On("/device", login.OK(`{"device_code":"DC","user_code":"UC","verification_uri":"https://a.example/p"}`))
			r.F.On("/token", tc.reply)
			p := r.Run(t, "mm")
			if p.Status != tc.status || p.Error != tc.code {
				t.Fatalf("%+v", p)
			}
		})
	}
}

func TestAMiniMaxTokenWithoutALifetimeGetsAnHour(t *testing.T) {
	r := login.NewLogin(t, "mm", minimaxBlock, table())
	r.F.On("/device", login.OK(`{"device_code":"DC","user_code":"UC","verification_uri":"https://a.example/p"}`))
	r.F.On("/token", login.OK(`{"access_token":"AT","refresh_token":"RT"}`))
	if p := r.Run(t, "mm"); p.Status != "done" {
		t.Fatalf("%+v", p)
	}
	if r.Accounts.Made(t).Fields["expiresIn"] != "3600" {
		t.Fatalf("%v", r.Accounts.Made(t).Fields)
	}
}

func TestAMiniMaxRenewalCarriesTheDataFieldsAndAClientsOwnCannotBeOverridden(t *testing.T) {
	r := login.NewLogin(t, "mm", minimaxBlock, table())
	f := flowOf(t, r, "mm", "client-mm")
	r.F.On("/token", login.OK(`{"access_token":"AT2","refresh_token":"RT2","expires_in":3600}`))
	if _, err := r.Service.Tokens.Refresh(context.Background(), f, "RT", nil); err != nil {
		t.Fatal(err)
	}
	v := formOf(t, r.F.Last("/token").Body)
	if v.Get("scope") != "agent.default" || v.Get("audience") != "agent-backend" || v.Get("grant_type") != "refresh_token" || v.Get("client_id") != "client-mm" || v.Get("refresh_token") != "RT" {
		t.Fatalf("%v", v)
	}
	bad := `{"id":"x","category":"oauth","transport":{"baseUrl":"https://x.example/v1/chat/completions"},"models":[],"oauth":` +
		strings.Replace(minimaxBlock, `"scope":"agent.default","audience"`, `"client_id":"x","audience"`, 1) + `}`
	bad = strings.Replace(bad, `"fields":{"scope"`, `"fields":{"client_id":"x","scope"`, 1)
	bad = strings.ReplaceAll(bad, "@", "https://x.example")
	if _, err := upstream.Load(fstest.MapFS{"data/x.json": {Data: []byte(bad)}}, "data"); err == nil {
		t.Fatal("a refresh field named like the client id was accepted")
	}
}

func flowOf(t *testing.T, r *login.Login, id, client string) oauth.Flow {
	t.Helper()
	e, ok := r.Reg.ByID(id)
	if !ok {
		t.Fatal("no such provider")
	}
	f, err := oauth.NewFlow(e, client)
	if err != nil {
		t.Fatal(err)
	}
	return f
}
