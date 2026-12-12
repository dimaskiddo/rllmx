package opencode

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/tests/login"
)

const block = `{"flow":"device","dialect":"opencode","deviceUrl":"@/console/auth/device/code","tokenUrl":"@/console/auth/device/token","scope":"",` +
	`"endpoints":{"user":"@/console/api/user","orgs":"@/console/api/orgs"},"refresh":{"encoding":"json"}}`

func newRig(t *testing.T) *login.Login {
	t.Helper()
	return login.NewLogin(t, "oc", block, oauth.Dialects{Device: map[string]oauth.DeviceDialect{"opencode": {Start: Start, Poll: Poll}}})
}

const grant = `{"device_code":"DC","user_code":"ABCD-EFGH","verification_uri":"https://opencode.ai/console/device","verification_uri_complete":"https://opencode.ai/console/device?user_code=ABCD-EFGH","expires_in":300,"interval":2}`

func TestTheStartIsAJSONBodyThatAsksForTheOrganisationScope(t *testing.T) {
	r := newRig(t)
	r.F.On("/console/auth/device/code", login.OK(grant))
	s, err := r.Service.StartDevice(context.Background(), "oc", "bind")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.VerificationURI, "user_code=ABCD-EFGH") || s.UserCode != "ABCD-EFGH" {
		t.Fatalf("%+v", s)
	}
	hit := r.F.Last("/console/auth/device/code")
	if hit.Method != "POST" || !strings.HasPrefix(hit.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("%+v", hit)
	}
	body := gjson.Parse(hit.Body)
	if body.Get("client_id").String() != "client-oc" || body.Get("supports_org_scope").Type != gjson.True {
		t.Fatalf("the flag must be a JSON boolean: %s", hit.Body)
	}
}

func TestARelativeVerificationPageIsResolvedAgainstTheConsole(t *testing.T) {
	for name, tc := range map[string]struct{ base, ref, want string }{
		"an absolute path": {"https://opencode.ai/console/auth/device/code", "/console/device?user_code=A", "https://opencode.ai/console/device?user_code=A"},
		"an absolute page": {"https://opencode.ai/console/auth/device/code", "https://opencode.ai/console/device", "https://opencode.ai/console/device"},
		"a relative path":  {"https://opencode.ai/console/auth/device/code", "device", "https://opencode.ai/console/auth/device/device"},
		"nothing":          {"https://opencode.ai/console/auth/device/code", "", ""},
	} {
		if got := resolve(tc.base, tc.ref); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

func TestTheStartIsCheckedBeforeItIsShown(t *testing.T) {
	for name, tc := range map[string]struct {
		reply login.Reply
		class oauth.Class
	}{
		"a server error":         {login.Reply{Status: 502, Body: `x`}, oauth.ClassTransport},
		"a refusal":              {login.Reply{Status: 400, Body: `x`}, oauth.ClassRejected},
		"not an object":          {login.OK(`[]`), oauth.ClassMalformed},
		"no device code":         {login.OK(`{"user_code":"A","verification_uri":"https://opencode.ai/d"}`), oauth.ClassMalformed},
		"a page over plain http": {login.OK(`{"device_code":"D","user_code":"A","verification_uri":"http://opencode.ai/d"}`), oauth.ClassMalformed},
		"a control byte":         {login.OK("{\"device_code\":\"a\\u0000b\",\"user_code\":\"A\",\"verification_uri\":\"https://opencode.ai/d\"}"), oauth.ClassMalformed},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.F.On("/console/auth/device/code", tc.reply)
			if _, err := r.Service.StartDevice(context.Background(), "oc", "bind"); oauth.ClassOf(err) != tc.class {
				t.Fatalf("%v", err)
			}
		})
	}
}

func TestThePollAnswersByTheErrorNameLikeTheStandardOne(t *testing.T) {
	for name, tc := range map[string]struct {
		reply  login.Reply
		status string
		code   string
	}{
		"waiting":      {login.Reply{Status: 400, Body: `{"error":"authorization_pending"}`}, "pending", ""},
		"slow down":    {login.Reply{Status: 400, Body: `{"error":"slow_down"}`}, "pending", ""},
		"refused":      {login.Reply{Status: 400, Body: `{"error":"access_denied","error_description":"SECRET"}`}, "error", oauth.CodeDenied},
		"expired":      {login.Reply{Status: 400, Body: `{"error":"expired_token"}`}, "error", oauth.CodeExpired},
		"a bad answer": {login.OK(`<html>SECRET</html>`), "error", oauth.CodeRefused},
		"no token":     {login.OK(`{"token_type":"bearer"}`), "error", oauth.CodeRefused},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.F.On("/console/auth/device/code", login.OK(grant))
			r.F.On("/console/auth/device/token", tc.reply)
			p := r.Run(t, "oc")
			if p.Status != tc.status || p.Error != tc.code || strings.Contains(p.Error, "SECRET") {
				t.Fatalf("%+v", p)
			}
		})
	}
}

func TestASignInKeepsTheIdentityAndTheWorkspaceItReadsFromTheConsole(t *testing.T) {
	for name, tc := range map[string]struct {
		token, orgs  string
		org, orgName string
	}{
		"the org the token names":        {`{"access_token":"AT","refresh_token":"RT","expires_in":3600,"org_id":"o2"}`, `[{"id":"o1","name":"Alpha"},{"id":"o2","name":"Beta"}]`, "o2", "Beta"},
		"the first by name without one":  {`{"access_token":"AT","refresh_token":"RT"}`, `[{"id":"o2","name":"Beta"},{"id":"o1","name":"Alpha"}]`, "o1", "Alpha"},
		"no orgs":                        {`{"access_token":"AT","refresh_token":"RT"}`, `[]`, "", ""},
		"an org list that is not a list": {`{"access_token":"AT","refresh_token":"RT"}`, `{"error":"x"}`, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.F.On("/console/auth/device/code", login.OK(grant))
			r.F.On("/console/auth/device/token", login.OK(tc.token))
			r.F.On("/console/api/user", login.OK(`{"id":"u1","email":"a@b.example"}`))
			r.F.On("/console/api/orgs", login.OK(tc.orgs))
			if p := r.Run(t, "oc"); p.Status != "done" {
				t.Fatalf("%+v", p)
			}
			in := r.Accounts.Made(t)
			if in.Email != "a@b.example" || in.Fields["accessToken"] != `"AT"` || in.Fields["refreshToken"] != `"RT"` {
				t.Fatalf("%+v", in)
			}
			psd := login.PSD(t, in)
			if psd["authMethod"] != "oauth" || psd["accountId"] != "u1" || psd["server"] == "" {
				t.Fatalf("%v", psd)
			}
			if got, _ := psd["orgId"].(string); got != tc.org {
				t.Fatalf("orgId %q, want %q", got, tc.org)
			}
			if got, _ := psd["orgName"].(string); got != tc.orgName {
				t.Fatalf("orgName %q, want %q", got, tc.orgName)
			}
			if h := r.F.Last("/console/api/user"); h.Header.Get("Authorization") != "Bearer AT" {
				t.Fatalf("%v", h.Header)
			}
			poll := gjson.Parse(r.F.Last("/console/auth/device/token").Body)
			if poll.Get("grant_type").String() != "urn:ietf:params:oauth:grant-type:device_code" || poll.Get("device_code").String() != "DC" || poll.Get("client_id").String() != "client-oc" {
				t.Fatalf("%s", r.F.Last("/console/auth/device/token").Body)
			}
		})
	}
}

func TestAFailedIdentityLookupDoesNotLoseTheSignIn(t *testing.T) {
	r := newRig(t)
	r.F.On("/console/auth/device/code", login.OK(grant))
	r.F.On("/console/auth/device/token", login.OK(`{"access_token":"AT","refresh_token":"RT"}`))
	r.F.On("/console/api/user", login.Reply{Status: 500, Body: `x`})
	r.F.On("/console/api/orgs", login.OK(`<html>`))
	if p := r.Run(t, "oc"); p.Status != "done" {
		t.Fatalf("%+v", p)
	}
	in := r.Accounts.Made(t)
	if in.Fields["accessToken"] != `"AT"` || login.PSD(t, in)["authMethod"] != "oauth" {
		t.Fatalf("%+v", in)
	}
}

func TestACodeWithNoLifeOrIntervalGetsTheConsolesDefaults(t *testing.T) {
	r := newRig(t)
	r.F.On("/console/auth/device/code", login.OK(`{"device_code":"DC","user_code":"A","verification_uri":"https://opencode.ai/console/device"}`))
	e, _ := r.Reg.ByID("oc")
	flow, err := oauth.NewFlow(e, "client-oc")
	if err != nil {
		t.Fatal(err)
	}
	g, err := Start(context.Background(), r.Service.Tokens, flow, nil)
	if err != nil {
		t.Fatal(err)
	}
	if g.ExpiresIn != 10*time.Minute || g.Interval != 5*time.Second {
		t.Fatalf("life %v, interval %v", g.ExpiresIn, g.Interval)
	}
}

func TestAnIdentityFieldThatIsNotFitToStoreIsLeftOut(t *testing.T) {
	r := newRig(t)
	r.F.On("/console/auth/device/code", login.OK(grant))
	r.F.On("/console/auth/device/token", login.OK(`{"access_token":"AT","refresh_token":"RT","org_id":"o1"}`))
	r.F.On("/console/api/user", login.OK("{\"id\":\"u\\u0000x\",\"email\":\"a@b\\u0007.example\"}"))
	r.F.On("/console/api/orgs", login.OK(`[{"id":"o1","name":"`+strings.Repeat("n", 300)+`"}]`))
	if p := r.Run(t, "oc"); p.Status != "done" {
		t.Fatalf("%+v", p)
	}
	in := r.Accounts.Made(t)
	psd := login.PSD(t, in)
	if in.Email != "" || psd["accountId"] != nil || psd["orgName"] != nil || psd["orgId"] != "o1" {
		t.Fatalf("%q %v", in.Email, psd)
	}
}

func TestAnEmailWithASpaceInItIsNotKeptAsTheAccountAddress(t *testing.T) {
	r := newRig(t)
	r.F.On("/console/auth/device/code", login.OK(grant))
	r.F.On("/console/auth/device/token", login.OK(`{"access_token":"AT","refresh_token":"RT"}`))
	r.F.On("/console/api/user", login.OK(`{"id":"u1","email":"two words@x.example"}`))
	r.F.On("/console/api/orgs", login.OK(`[]`))
	if p := r.Run(t, "oc"); p.Status != "done" {
		t.Fatalf("%+v", p)
	}
	if in := r.Accounts.Made(t); in.Email != "" {
		t.Fatalf("%q", in.Email)
	}
}
