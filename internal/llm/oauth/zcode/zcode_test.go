package zcode

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/tests/login"
)

const zcodeBlock = `{"flow":"device","dialect":"zcode","noClient":true,"deviceUrl":"@/init","tokenUrl":"@/poll","scope":"-",` +
	`"endpoints":{"businessLogin":"@/login","api":"@"}}`

func table() oauth.Dialects {
	return oauth.Dialects{Device: map[string]oauth.DeviceDialect{"zcode": {Start: Start, Poll: Poll}}}
}

func FuzzZCodeLocation(f *testing.F) {
	for _, s := range []string{`{}`, `{"organizations":[]}`, `{"organizations":[{"organizationId":"o","projects":[{"projectId":"p"}]}]}`, `[`, `{"organizations":[{"organizationId":"../","projects":[{"projectId":"p"}]}]}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		org, project, ok := zcodeLocation(gjson.ParseBytes(raw))
		if ok && (!zcodeID.MatchString(org) || !zcodeID.MatchString(project)) {
			t.Fatalf("accepted %q %q", org, project)
		}
	})
}

func zcodeRig(t *testing.T) *login.Login {
	t.Helper()
	r := login.NewLogin(t, "gl", zcodeBlock, table())
	r.F.On("/init", login.OK(`{"code":0,"data":{"flow_id":"F-1","authorize_url":"https://z.example/auth?f=1","poll_interval_sec":2,"expires_at":`+strconv.FormatInt(r.Now.Add(5*time.Minute).Unix(), 10)+`}}`))
	r.F.On("/poll/F-1", login.OK(`{"data":{"status":"ready","token":"JWT","zai":{"access_token":"ZAT"},"user":{"name":"Zed","user_id":"u1","email":"z@x.test"}}}`))
	r.F.On("/login", login.OK(`{"code":0,"data":{"access_token":"BIZ"}}`))
	r.F.On("/api/biz/customer/getCustomerInfo", login.OK(`{"code":0,"data":{"organizations":[`+
		`{"organizationId":"o-team","organizationName":"x","projects":[{"projectId":"p-team","projectType":"2"}]},`+
		`{"organizationId":"o-1","organizationName":"Other","projects":[{"projectId":"p-9","projectName":"x"}]},`+
		`{"organizationId":"o-2","organizationName":"默认机构","projects":[{"projectId":"p-a","projectName":"x"},{"projectId":"p-b","projectName":"默认项目"}]}]}}`))
	return r
}

const zcodeKeys = "/api/biz/v1/organization/o-2/projects/p-b/api_keys"

func TestAZCodeLoginEndsWithThePlanKeyAndStoresNothingElse(t *testing.T) {
	r := zcodeRig(t)
	r.F.On(zcodeKeys, login.OK(`{"code":0,"data":[{"name":"other","apiKey":"nope"},{"name":"zcode-api-key","apiKey":"AK"}]}`))
	r.F.On(zcodeKeys+"/copy/AK", login.OK(`{"code":0,"data":{"secretKey":"SK"}}`))
	s, err := r.Service.StartDevice(context.Background(), "gl", "bind")
	if err != nil || s.State == "" || s.Interval != 2 || s.VerificationURI != "https://z.example/auth?f=1" {
		t.Fatalf("%+v %v", s, err)
	}
	init := r.F.Last("/init")
	token := strings.TrimPrefix(init.Header.Get("Authorization"), "Bearer ")
	if len(token) != 64 || gjson.Get(init.Body, "provider").String() != "zai" {
		t.Fatalf("%+v", init)
	}
	r.Advance(3 * time.Second)
	p := r.Service.PollDevice(context.Background(), s.State, "bind")
	if p.Status != "done" {
		t.Fatalf("%+v", p)
	}
	if got := r.F.Last("/poll/F-1").Header.Get("Authorization"); got != "Bearer "+token {
		t.Fatalf("the poll token changed: %q", got)
	}
	if got := r.F.Last("/login").Body; gjson.Get(got, "token").String() != "ZAT" {
		t.Fatalf("%s", got)
	}
	in := r.Accounts.Made(t)
	if in.Fields["accessToken"] != `"AK.SK"` || in.Email != "z@x.test" {
		t.Fatalf("%+v", in)
	}
	if _, has := in.Fields["refreshToken"]; has {
		t.Fatal("a refresh token was stored")
	}
	if strings.Contains(in.PSD, "JWT") || strings.Contains(in.PSD, "BIZ") || strings.Contains(in.PSD, "ZAT") {
		t.Fatalf("a Z.ai token was kept: %s", in.PSD)
	}
	if psd := login.PSD(t, in); psd["username"] != "Zed" || psd["userId"] != "u1" {
		t.Fatalf("%v", psd)
	}
	if r.F.Count(zcodeKeys) != 1 {
		t.Fatal("the key list was read more than once")
	}
}

func TestAZCodeLoginMakesTheKeyWhenMissing(t *testing.T) {
	r := zcodeRig(t)
	r.F.On(zcodeKeys, login.OK(`{"code":0,"data":[]}`), login.OK(`{"code":0,"data":{"apiKey":"NEW"}}`))
	r.F.On(zcodeKeys+"/copy/NEW", login.OK(`{"code":0,"data":{"secretKey":"S"}}`))
	if p := r.Run(t, "gl"); p.Status != "done" {
		t.Fatalf("%+v", p)
	}
	if got := r.F.Last(zcodeKeys); got.Method != "POST" || gjson.Get(got.Body, "name").String() != "zcode-api-key" {
		t.Fatalf("%+v", got)
	}
}

func TestAZCodeLoginRefusesAnythingThatCouldChangeAPathAndStoresNothing(t *testing.T) {
	for name, mutate := range map[string]func(r *login.Login){
		"a project id with a slash": func(r *login.Login) {
			r.F.On("/api/biz/customer/getCustomerInfo", login.OK(`{"code":0,"data":{"organizations":[{"organizationId":"o","projects":[{"projectId":"../x","projectName":"default"}]}]}}`))
		},
		"an api key with a slash": func(r *login.Login) {
			r.F.On(zcodeKeys, login.OK(`{"code":0,"data":[{"name":"zcode-api-key","apiKey":"a/b"}]}`))
		},
		"a key with a dot": func(r *login.Login) {
			r.F.On(zcodeKeys, login.OK(`{"code":0,"data":[{"name":"zcode-api-key","apiKey":"a.b"}]}`))
		},
		"a business refusal":      func(r *login.Login) { r.F.On("/login", login.OK(`{"code":401,"msg":"SECRET"}`)) },
		"a business server error": func(r *login.Login) { r.F.On("/login", login.Reply{Status: 500, Body: "SECRET"}) },
		"no personal project": func(r *login.Login) {
			r.F.On("/api/biz/customer/getCustomerInfo", login.OK(`{"code":0,"data":{"organizations":[{"organizationId":"o","projects":[{"projectId":"p","projectType":"2"}]}]}}`))
		},
		"no secret": func(r *login.Login) {
			r.F.On(zcodeKeys, login.OK(`{"code":0,"data":[{"name":"zcode-api-key","apiKey":"AK"}]}`))
			r.F.On(zcodeKeys+"/copy/AK", login.OK(`{"code":0,"data":{}}`))
		},
		"a failed flow": func(r *login.Login) { r.F.On("/poll/F-1", login.OK(`{"data":{"status":"failed"}}`)) },
	} {
		t.Run(name, func(t *testing.T) {
			r := zcodeRig(t)
			r.F.On(zcodeKeys, login.OK(`{"code":0,"data":[{"name":"zcode-api-key","apiKey":"AK"}]}`))
			r.F.On(zcodeKeys+"/copy/AK", login.OK(`{"code":0,"data":{"secretKey":"SK"}}`))
			mutate(r)
			p := r.Run(t, "gl")
			if p.Status != "error" || strings.Contains(p.Error, "SECRET") || len(r.Accounts.All()) != 0 {
				t.Fatalf("%+v, %d stored", p, len(r.Accounts.All()))
			}
		})
	}
}

func TestAZCodePollWaitsOnPendingAndOnAnUnknownStatus(t *testing.T) {
	for _, body := range []string{`{"data":{"status":"pending"}}`, `{"data":{"status":"weird"}}`, `{"code":"0","data":{}}`} {
		r := zcodeRig(t)
		r.F.On("/poll/F-1", login.OK(body))
		if p := r.Run(t, "gl"); p.Status != "pending" {
			t.Errorf("%s: %+v", body, p)
		}
	}
}

func TestAZCodeStartIsCheckedBeforeItIsShown(t *testing.T) {
	for name, reply := range map[string]login.Reply{
		"a bad flow id":  login.OK(`{"data":{"flow_id":"a/b","authorize_url":"https://z.example/a"}}`),
		"an http page":   login.OK(`{"data":{"flow_id":"f","authorize_url":"http://z.example/a"}}`),
		"a failure":      login.OK(`{"code":500,"msg":"SECRET"}`),
		"no data":        login.OK(`{}`),
		"a server error": {Status: 500, Body: "SECRET"},
	} {
		r := zcodeRig(t)
		r.F.On("/init", reply)
		if _, err := r.Service.StartDevice(context.Background(), "gl", "bind"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDeviceStateNeverLeavesTheServer(t *testing.T) {
	r := zcodeRig(t)
	r.F.On("/init", login.OK(`{"code":0,"data":{"flow_id":"F-1","authorize_url":"https://z.example/auth"}}`))
	s, _ := r.Service.StartDevice(context.Background(), "gl", "bind")
	token := strings.TrimPrefix(r.F.Last("/init").Header.Get("Authorization"), "Bearer ")
	raw, _ := json.Marshal(s)
	if strings.Contains(string(raw), token) {
		t.Fatal("the poll token reached the browser answer")
	}
}
