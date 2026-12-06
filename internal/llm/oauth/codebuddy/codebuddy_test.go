package codebuddy

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/tests/login"
)

const codebuddyBlock = `{"flow":"device","dialect":"codebuddy","noClient":true,"deviceUrl":"@/state","tokenUrl":"@/token","scope":"-",` +
	`"params":[{"name":"platform","value":"CLI"}],"callHeaders":{"X-Domain":"d.example"},"refresh":{"encoding":"json","leadSeconds":300,"url":"@/refresh"}}`

func table() oauth.Dialects {
	return oauth.Dialects{Device: map[string]oauth.DeviceDialect{"codebuddy": {Start: Start, Poll: Poll, Refresh: Refresh}}}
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

func TestACodeBuddyLoginPollsByStateAndWaitsOnTheBusyCode(t *testing.T) {
	r := login.NewLogin(t, "cb", codebuddyBlock, table())
	r.F.On("/state", login.OK(`{"code":0,"data":{"state":"ST ATE&1","authUrl":"https://auth.example/login?s=1"}}`))
	r.F.On("/token", login.OK(`{"code":11217,"msg":"RETRY"}`), login.OK(`{"code":0,"data":{"accessToken":"AT","refreshToken":"RT","expiresIn":7200}}`))
	s, err := r.Service.StartDevice(context.Background(), "cb", "bind")
	if err != nil || s.VerificationURI != "https://auth.example/login?s=1" || s.UserCode != "" || s.Interval != 5 {
		t.Fatalf("%+v %v", s, err)
	}
	start := r.F.Last("/state")
	if start.Query != "platform=CLI" || start.Body != "{}" || start.Header.Get("X-No-Authorization") != "true" || start.Header.Get("X-Domain") != "d.example" {
		t.Fatalf("start %+v", start)
	}
	r.Advance(6 * time.Second)
	if p := r.Service.PollDevice(context.Background(), s.State, "bind"); p.Status != "pending" {
		t.Fatalf("%+v", p)
	}
	r.Advance(6 * time.Second)
	p := r.Service.PollDevice(context.Background(), s.State, "bind")
	if p.Status != "done" {
		t.Fatalf("%+v", p)
	}
	poll := r.F.Last("/token")
	if poll.Method != "GET" || poll.Query != "state=ST+ATE%261" || poll.Header.Get("X-No-User-Id") != "true" {
		t.Fatalf("poll %+v", poll)
	}
	in := r.Accounts.Made(t)
	if in.Fields["accessToken"] != `"AT"` || in.Fields["refreshToken"] != `"RT"` || in.Fields["expiresIn"] != "7200" {
		t.Fatalf("%+v", in.Fields)
	}
}

func TestACodeBuddyAnswerIsCheckedAndNeverShown(t *testing.T) {
	for name, tc := range map[string]struct {
		reply login.Reply
		class oauth.Class
	}{
		"a refused code":     {login.OK(`{"code":500,"msg":"SECRET"}`), oauth.ClassMalformed},
		"no state":           {login.OK(`{"code":0,"data":{"authUrl":"https://a.example/x"}}`), oauth.ClassMalformed},
		"a plain http page":  {login.OK(`{"code":0,"data":{"state":"s","authUrl":"http://a.example/x"}}`), oauth.ClassMalformed},
		"a server error":     {login.Reply{Status: 500, Body: "SECRET"}, oauth.ClassTransport},
		"not an object":      {login.OK(`[]`), oauth.ClassMalformed},
		"a state with a NUL": {login.OK("{\"code\":0,\"data\":{\"state\":\"a\\u0000\",\"authUrl\":\"https://a.example/x\"}}"), oauth.ClassMalformed},
	} {
		t.Run(name, func(t *testing.T) {
			r := login.NewLogin(t, "cb", codebuddyBlock, table())
			r.F.On("/state", tc.reply)
			_, err := r.Service.StartDevice(context.Background(), "cb", "bind")
			if oauth.ClassOf(err) != tc.class {
				t.Fatalf("%v", err)
			}
		})
	}
}

func TestACodeBuddyPollEndsOnAnythingButTheBusyCode(t *testing.T) {
	for name, tc := range map[string]struct {
		reply login.Reply
		want  string
	}{
		"another code":        {login.OK(`{"code":1,"msg":"SECRET"}`), oauth.CodeRefused},
		"a server error":      {login.Reply{Status: 503, Body: "SECRET"}, "transport"},
		"zero without tokens": {login.OK(`{"code":0,"data":{}}`), oauth.CodeRefused},
		"no code":             {login.OK(`{"data":{"accessToken":"AT"}}`), oauth.CodeRefused},
	} {
		t.Run(name, func(t *testing.T) {
			r := login.NewLogin(t, "cb", codebuddyBlock, table())
			r.F.On("/state", login.OK(`{"code":0,"data":{"state":"s","authUrl":"https://a.example/x"}}`))
			r.F.On("/token", tc.reply)
			p := r.Run(t, "cb")
			if p.Status != "error" || p.Error != tc.want || strings.Contains(p.Error, "SECRET") {
				t.Fatalf("%+v", p)
			}
		})
	}
}

func TestACodeBuddyRenewalSendsTheRefreshTokenInAHeader(t *testing.T) {
	r := login.NewLogin(t, "cb", codebuddyBlock, table())
	f := flowOf(t, r, "cb", "")
	r.F.On("/refresh", login.OK(`{"code":0,"data":{"accessToken":"AT2","expiresIn":100}}`))
	tok, err := r.Service.Tokens.Refresh(context.Background(), f, "RT", oauth.CallHeaders(f, ""))
	if err != nil || tok.Access != "AT2" || tok.Refresh != "RT" || tok.ExpiresIn != 100 {
		t.Fatalf("%+v %v", tok, err)
	}
	h := r.F.Last("/refresh")
	if h.Header.Get("X-Refresh-Token") != "RT" || h.Header.Get("X-Auth-Refresh-Source") != "plugin" || h.Body != "{}" || h.Header.Get("X-Domain") != "d.example" {
		t.Fatalf("%+v", h)
	}
	for name, tc := range map[string]struct {
		reply login.Reply
		class oauth.Class
	}{
		"a 401 kills the sign-in":         {login.Reply{Status: 401, Body: "x"}, oauth.ClassInvalidGrant},
		"a refusal in the body is not":    {login.OK(`{"code":9,"msg":"invalid_grant"}`), oauth.ClassRejected},
		"a server error":                  {login.Reply{Status: 500, Body: "x"}, oauth.ClassTransport},
		"a code zero with no token":       {login.OK(`{"code":0,"data":{}}`), oauth.ClassMalformed},
		"an answer that is not an object": {login.OK(`[]`), oauth.ClassMalformed},
	} {
		r.F.On("/refresh", tc.reply)
		if _, err := r.Service.Tokens.Refresh(context.Background(), f, "RT", nil); oauth.ClassOf(err) != tc.class {
			t.Errorf("%s: %v", name, err)
		}
	}
}
