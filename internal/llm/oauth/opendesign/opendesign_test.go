package opendesign

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/tests/login"
)

const block = `{"flow":"device","dialect":"opendesign","noClient":true,"deviceUrl":"@/device","tokenUrl":"@/token","scope":"x",` +
	`"endpoints":{"current":"@/current","workspaces":"@/workspaces"}}`

const started = `{"deviceId":"DEV1","userCode":"ABCD-1234","activationUrl":"https://app.example/a","deviceSecret":"SECRET-1","pollIntervalSeconds":1}`

func rig(t *testing.T) *login.Login {
	t.Helper()
	r := login.NewLogin(t, "od", block, oauth.Dialects{Device: map[string]oauth.DeviceDialect{
		"opendesign": {Start: Start, Poll: Poll, Refresh: NoRefresh},
	}})
	r.Service.ClientID = func(string) string { return "" }
	r.F.On("/device", login.OK(started))
	return r
}

func TestAnApprovalStoresBothKeysAndTheOnlyWorkspace(t *testing.T) {
	r := rig(t)
	r.F.On("/token/DEV1/token", login.OK(`{"status":"approved","runtimeKey":"sk-amr-RT","controlKey":"vela_ctrl_CK","user":{"email":"a@example.com"}}`))
	r.F.On("/current", login.Reply{Status: 404, Body: `{}`})
	r.F.On("/workspaces", login.OK(`{"items":[{"workspaceId":"ws_1"}]}`))
	p := r.Run(t, "od")
	if p.Status != "done" {
		t.Fatalf("%+v", p)
	}
	in := r.Accounts.Made(t)
	psd := login.PSD(t, in)
	if in.Email != "a@example.com" || in.Fields["accessToken"] != `"sk-amr-RT"` ||
		psd["opendesignControlKey"] != "vela_ctrl_CK" || psd["opendesignWorkspaceId"] != "ws_1" {
		t.Fatalf("%+v %v", in, psd)
	}
	if _, has := in.Fields["refreshToken"]; has {
		t.Fatal("a refresh token was invented")
	}
	if got := r.F.Last("/device").Body; strings.Contains(got, "host") || !strings.Contains(got, `"cliVersion":"rllmx"`) {
		t.Fatalf("start body: %s", got)
	}
	if got := r.F.Last("/token/DEV1/token").Body; !strings.Contains(got, `"deviceSecret":"SECRET-1"`) {
		t.Fatalf("poll body: %s", got)
	}
	if strings.Contains(fmt.Sprintf("%+v", p), "SECRET-1") {
		t.Fatal("the device secret reached the browser answer")
	}
}

func TestSeveralWorkspacesAreNeverGuessed(t *testing.T) {
	for name, tc := range map[string]struct{ current, list login.Reply }{
		"two listed":       {login.Reply{Status: 404, Body: `{}`}, login.OK(`{"items":[{"workspaceId":"a"},{"workspaceId":"b"}]}`)},
		"none listed":      {login.Reply{Status: 404, Body: `{}`}, login.OK(`{"items":[]}`)},
		"a path in the id": {login.OK(`{"activeWorkspaceId":"../x"}`), login.Reply{Status: 404, Body: `{}`}},
	} {
		t.Run(name, func(t *testing.T) {
			r := rig(t)
			r.F.On("/token/DEV1/token", login.OK(`{"runtimeKey":"sk-amr-RT","controlKey":"vela_ctrl_CK"}`))
			r.F.On("/current", tc.current)
			r.F.On("/workspaces", tc.list)
			if p := r.Run(t, "od"); p.Status != "done" {
				t.Fatalf("%+v", p)
			}
			if id, has := login.PSD(t, r.Accounts.Made(t))["opendesignWorkspaceId"]; has {
				t.Fatalf("workspace %v was stored", id)
			}
		})
	}
}

func TestThePollIsReadByTheAnswerItGets(t *testing.T) {
	for name, tc := range map[string]struct {
		reply  login.Reply
		status string
		code   string
	}{
		"waiting":                   {login.OK(`{"status":"pending"}`), "pending", ""},
		"a server error":            {login.Reply{Status: 500, Body: `<html>SECRET</html>`}, "pending", ""},
		"not json":                  {login.OK(`<html>`), "pending", ""},
		"denied":                    {login.OK(`{"status":"denied"}`), "error", oauth.CodeDenied},
		"expired by status":         {login.Reply{Status: 410, Body: `{}`}, "error", oauth.CodeExpired},
		"expired by state":          {login.OK(`{"status":"expired"}`), "error", oauth.CodeExpired},
		"a control key on its own":  {login.OK(`{"controlKey":"vela_ctrl_CK"}`), "error", ""},
		"a key with a control byte": {login.OK("{\"runtimeKey\":\"a\\u0000b\"}"), "error", ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := rig(t)
			r.F.On("/token/DEV1/token", tc.reply)
			p := r.Run(t, "od")
			if p.Status != tc.status || (tc.code != "" && p.Error != tc.code) {
				t.Fatalf("%+v", p)
			}
			if strings.Contains(p.Error, "SECRET") {
				t.Fatal("provider text in the answer")
			}
		})
	}
}

func TestAStartIsCheckedBeforeItIsShown(t *testing.T) {
	for name, body := range map[string]string{
		"a plain http activation": `{"deviceId":"D","userCode":"U","activationUrl":"http://app.example/a","deviceSecret":"S"}`,
		"no device secret":        `{"deviceId":"D","userCode":"U","activationUrl":"https://app.example/a"}`,
		"no device id":            `{"userCode":"U","activationUrl":"https://app.example/a","deviceSecret":"S"}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := rig(t)
			r.F.On("/device", login.OK(body))
			if _, err := r.Service.StartDevice(context.Background(), "od", "bind"); err == nil {
				t.Fatal("a start nobody could finish was shown")
			}
		})
	}
}

func TestALoginIsNeverRenewed(t *testing.T) {
	if _, err := NoRefresh(context.Background(), nil, oauth.Flow{}, "x", nil); oauth.ClassOf(err) != oauth.ClassInvalidGrant {
		t.Fatalf("class %q", oauth.ClassOf(err))
	}
}
