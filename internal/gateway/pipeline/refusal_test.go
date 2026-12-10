package pipeline

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/gateway/combo"
	"github.com/dimaskiddo/rllmx/internal/gateway/conversation"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
)

func refusalReply(status int, msg string) tests.Reply {
	return tests.Reply{Status: status, ContentType: "application/json", Body: `{"error":{"message":"` + msg + `"}}`}
}

// lockedKeys lists the lock fields a connection carries.
func lockedKeys(t *testing.T, r *rig, id string) []string {
	t.Helper()
	c, _, err := r.st.Connections().Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	gjson.Parse(c.Data).ForEach(func(k, _ gjson.Result) bool {
		if strings.HasPrefix(k.String(), "modelLock_") {
			keys = append(keys, k.String())
		}
		return true
	})
	return keys
}

func TestARefusedRequestEndsTheComboAndReachesTheClient(t *testing.T) {
	r := comboRig(t, []string{"forced/fm", "wire/short"},
		refusalReply(400, "this prompt was refused"),
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != 400 || !strings.Contains(string(out.Body), "this prompt was refused") {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if n := len(r.up.Calls()); n != 1 {
		t.Fatalf("%d upstream calls, want the refusing member only", n)
	}
	if row := r.last(); row.Provider != "forced" || row.ErrorClass != "invalid_request" {
		t.Fatalf("%+v", row)
	}
}

func TestARefusalLeavesTheProviderServingTheNextRequest(t *testing.T) {
	r := comboRig(t, []string{"forced/fm", "wire/short"},
		refusalReply(400, "this prompt was refused"),
		tests.Reply{ContentType: "application/json", Body: okJSON})
	first := r.conn("forced", "k1")
	r.conn("wire", "k3")
	r.p.d.Grace = combo.NewGrace()
	if out, _ := r.do("/v1/chat/completions", comboAsk); out.Status != 400 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if keys := lockedKeys(t, r, first.ID); len(keys) != 0 {
		t.Fatalf("a refusal locked the account: %v", keys)
	}
	if recs := r.hlt.all(); len(recs) != 0 {
		t.Fatalf("a refusal counted against the provider: %+v", recs)
	}
	out, _ := r.do("/v1/chat/completions", comboAsk)
	calls := r.up.Calls()
	if out.Status != 200 || len(calls) != 2 || gjson.GetBytes(calls[1].Body, "model").String() != "fm" {
		t.Fatalf("the next request did not go to the same member first: %d %s", out.Status, out.Body)
	}
}

func TestARefusalIsAnsweredInEveryClientFormat(t *testing.T) {
	for path, body := range map[string]string{
		"/v1/messages":                         `{"model":"chain","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`,
		"/v1beta/models/chain:generateContent": `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
		"/v1/responses":                        `{"model":"chain","input":"hi"}`,
	} {
		r := comboRig(t, []string{"forced/fm", "wire/short"},
			refusalReply(400, "refused"),
			tests.Reply{ContentType: "application/json", Body: okJSON})
		r.conn("forced", "k1")
		r.conn("wire", "k3")
		out, _ := r.do(path, body)
		if out.Status != 400 || !strings.Contains(string(out.Body), "refused") || len(r.up.Calls()) != 1 {
			t.Errorf("%s: %d %s after %d calls", path, out.Status, out.Body, len(r.up.Calls()))
		}
	}
}

func TestAModelThatCannotFitThePromptPassesItOnWithoutALock(t *testing.T) {
	for _, tt := range []struct {
		status int
		msg    string
	}{
		{400, "prompt is too long: 300000 tokens"},
		{400, "This model's maximum context length is 8192 tokens"},
		{413, "request too large"},
		{400, "this model does not support image input"},
	} {
		r := comboRig(t, []string{"forced/fm", "wire/short"},
			refusalReply(tt.status, tt.msg),
			tests.Reply{ContentType: "application/json", Body: okJSON})
		first := r.conn("forced", "k1")
		r.conn("wire", "k3")
		out, _ := r.do("/v1/chat/completions", comboAsk)
		if out.Status != 200 || len(r.up.Calls()) != 2 {
			t.Errorf("%d %q: %d %s", tt.status, tt.msg, out.Status, out.Body)
		}
		if keys := lockedKeys(t, r, first.ID); len(keys) != 0 {
			t.Errorf("%q locked %v", tt.msg, keys)
		}
		for _, rec := range r.hlt.all() {
			if !rec.ok {
				t.Errorf("%q counted against the provider: %+v", tt.msg, rec)
			}
		}
	}
}

func TestAnAccountFailureOnA400StillMovesTheComboOn(t *testing.T) {
	r := comboRig(t, []string{"forced/fm", "wire/short"},
		refusalReply(400, "Your credit balance is too low"),
		tests.Reply{ContentType: "application/json", Body: okJSON})
	first := r.conn("forced", "k1")
	r.conn("wire", "k3")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != 200 || len(r.up.Calls()) != 2 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if keys := lockedKeys(t, r, first.ID); len(keys) == 0 {
		t.Fatal("the account with no credit was not locked")
	}
}

func TestAnUpstreamSafetyBlockEndsTheComboAtAnyStatus(t *testing.T) {
	for _, tt := range []struct {
		status int
		msg    string
		client int
	}{
		{400, "content_filter: the response was filtered", 400},
		{403, "Input was flagged by moderation", 400},
		{422, "your prompt violates our usage policies", 422},
	} {
		r := comboRig(t, []string{"forced/fm", "wire/short"},
			refusalReply(tt.status, tt.msg),
			tests.Reply{ContentType: "application/json", Body: okJSON})
		first := r.conn("forced", "k1")
		r.conn("wire", "k3")
		out, _ := r.do("/v1/chat/completions", comboAsk)
		if out.Status != tt.client || !strings.Contains(string(out.Body), tt.msg) || len(r.up.Calls()) != 1 {
			t.Errorf("%d: %d %s after %d calls", tt.status, out.Status, out.Body, len(r.up.Calls()))
		}
		if keys := lockedKeys(t, r, first.ID); len(keys) != 0 {
			t.Errorf("%d locked %v", tt.status, keys)
		}
		if recs := r.hlt.all(); len(recs) != 0 {
			t.Errorf("%d counted against the provider: %+v", tt.status, recs)
		}
	}
}

func TestAPlainForbiddenStillMovesTheComboOn(t *testing.T) {
	r := comboRig(t, []string{"forced/fm", "wire/short"},
		refusalReply(403, "forbidden"),
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	if out, _ := r.do("/v1/chat/completions", comboAsk); out.Status != 200 || len(r.up.Calls()) != 2 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
}

func TestASafetyBlockOnALoginIsNotRenewedAndResent(t *testing.T) {
	r := newRig(t, refusalReply(403, "Input was flagged by moderation"), tests.Reply{ContentType: "application/json", Body: claudeMsg})
	f := r.withRefresher(&fakeRefresher{renewTo: "AT-2"})
	r.login("a@x.test", "AT-1", "RT-1")
	out, _ := r.do("/v1/chat/completions", subBody)
	if out.Status != 400 || len(r.up.Calls()) != 1 || f.renew != 0 {
		t.Fatalf("%d %s: %d calls, renew %d", out.Status, out.Body, len(r.up.Calls()), f.renew)
	}
}

func TestANestedComboWhoseMemberRefusesEndsTheOuterWalk(t *testing.T) {
	r := nestedRig(t, `{}`,
		[]repository.Combo{
			{Name: "chain", Models: []string{"inner", "wire/short"}},
			{Name: "inner", Models: []string{"forced/fm"}},
		},
		refusalReply(400, "refused"),
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != 400 || len(r.up.Calls()) != 1 {
		t.Fatalf("%d %s after %d calls", out.Status, out.Body, len(r.up.Calls()))
	}
}

func TestAnInStreamRefusalBeforeAnyContentEndsTheCombo(t *testing.T) {
	r := comboRig(t, []string{"forced/fm", "wire/short"},
		tests.Reply{ContentType: "text/event-stream", Chunks: []string{
			`data: {"error":{"type":"invalid_request_error","message":"the prompt was refused"}}` + "\n\n",
		}},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	first := r.conn("forced", "k1")
	r.conn("wire", "k3")
	out, _ := r.do("/v1/chat/completions", comboStreamAsk)
	if out.Status != http.StatusBadRequest || !strings.Contains(string(out.Body), "the prompt was refused") || len(r.up.Calls()) != 1 {
		t.Fatalf("%d %s after %d calls", out.Status, out.Body, len(r.up.Calls()))
	}
	if keys := lockedKeys(t, r, first.ID); len(keys) != 0 {
		t.Fatalf("an in-stream refusal locked %v", keys)
	}
	if recs := r.hlt.all(); len(recs) != 0 {
		t.Fatalf("an in-stream refusal counted against the provider: %+v", recs)
	}
}

func TestAnInStreamOverloadStillMovesTheComboOn(t *testing.T) {
	r := comboRig(t, []string{"forced/fm", "wire/short"},
		tests.Reply{ContentType: "text/event-stream", Chunks: []string{
			`data: {"error":{"type":"overloaded_error","message":"busy"}}` + "\n\n",
		}},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	if out, _ := r.do("/v1/chat/completions", comboStreamAsk); out.Status != 200 || len(r.up.Calls()) != 2 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
}

func TestARefusedMemberKeepsTheSessionsSmartChoice(t *testing.T) {
	const session = "claude:11111111-2222-3333-4444-555555555555"
	r := comboRig(t, []string{"forced/fm", "gem/g-vision"}, refusalReply(400, "refused"))
	r.conn("forced", "k1")
	r.conn("gem", "k2")
	r.p.d.Rotation = combo.NewRotation()
	r.p.d.Sticky = combo.NewSticky()
	r.p.d.Sessions = &conversation.Store{}
	r.p.d.Settings = tests.Settings{JSON: `{"comboStrategies":{"chain":{"fallbackStrategy":"smart","routerModel":"nonexistent/router-model"}}}`}
	r.p.d.Sticky.Put("chain", session, "forced/fm", time.Now())
	body := `{"model":"chain","messages":[{"role":"user","content":"hi"}],"metadata":{"user_id":"user_1_session_11111111-2222-3333-4444-555555555555"}}`
	if out, _ := r.do("/v1/chat/completions", body); out.Status != http.StatusBadRequest {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if got := r.p.d.Sticky.Get("chain", session, time.Now()); got != "forced/fm" {
		t.Fatalf("a refused request made the session forget its model: %q", got)
	}
}

func TestAnInStreamPolicyBlockBeforeAnyContentEndsTheCombo(t *testing.T) {
	r := comboRig(t, []string{"forced/fm", "wire/short"},
		tests.Reply{ContentType: "text/event-stream", Chunks: []string{
			`data: {"error":{"type":"permission_error","message":"blocked as violative"}}` + "\n\n",
		}},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	first := r.conn("forced", "k1")
	r.conn("wire", "k3")
	out, _ := r.do("/v1/chat/completions", comboStreamAsk)
	if out.Status != http.StatusBadRequest || !strings.Contains(string(out.Body), "violative") || len(r.up.Calls()) != 1 {
		t.Fatalf("%d %s after %d calls", out.Status, out.Body, len(r.up.Calls()))
	}
	if keys := lockedKeys(t, r, first.ID); len(keys) != 0 {
		t.Fatalf("a policy block locked %v", keys)
	}
}

func TestAClaudeLoginsRequestScoped429StillMovesTheComboOn(t *testing.T) {
	r := comboRig(t, []string{"sub/claude-x", "wire/short"},
		tests.Reply{Status: 429, ContentType: "application/json", Body: `{"error":{"message":"model limit"}}`},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	one := r.token("sub", "a@x.test", oauthToken+"-1", "")
	r.conn("wire", "k3")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != 200 || len(r.up.Calls()) != 2 {
		t.Fatalf("%d %s after %d calls", out.Status, out.Body, len(r.up.Calls()))
	}
	if keys := lockedKeys(t, r, one.ID); len(keys) != 0 {
		t.Fatalf("a model limit locked %v", keys)
	}
}

func TestAProviderWithNoCredentialRefusesTheRequestToo(t *testing.T) {
	r := comboRig(t, []string{"free/fm", "wire/short"},
		refusalReply(400, "this prompt was refused"),
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("wire", "k3")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != 400 || len(r.up.Calls()) != 1 {
		t.Fatalf("%d %s after %d calls", out.Status, out.Body, len(r.up.Calls()))
	}
}

func TestAComboReadsARefusalAndWhatItIsNot(t *testing.T) {
	cases := []struct {
		name string
		f    accountFail
		want memberClass
	}{
		{"an upstream refusal", accountFail{status: 400, text: "refused", refused: true}, memberRefused},
		{"a refusal on a 422", accountFail{status: 422, text: "refused", refused: true}, memberRefused},
		{"a safety block that arrived as a 403", accountFail{status: 403, text: "flagged by moderation", refused: true}, memberRefused},
		{"a prompt too long", accountFail{status: 400, text: "Prompt is too long", refused: true}, memberSkip},
		{"a body too large", accountFail{status: 413, text: "too large", refused: true}, memberSkip},
		{"a 4xx the router made", accountFail{status: 400, text: "The combo member cannot be built"}, memberSkip},
		{"a missing model", accountFail{status: 404, text: "gone", refused: true}, memberFallback},
		{"a 429", accountFail{status: 429}, memberFallback},
		{"a 429 a Claude login judged request-scoped", accountFail{status: 429, text: "model limit", refused: true}, memberFallback},
		{"a 401 judged request-scoped", accountFail{status: 401, text: "x", refused: true}, memberFallback},
		{"a 402 judged request-scoped", accountFail{status: 402, text: "x", refused: true}, memberFallback},
	}
	for _, tt := range cases {
		if got := classifyMember(&tt.f); got != tt.want {
			t.Errorf("%s: class %d, want %d", tt.name, got, tt.want)
		}
	}
}

func TestAnInStreamRefusalAfterContentIsNotCountedAgainstTheModel(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "text/event-stream", Chunks: []string{
		sseChunks()[0],
		`data: {"error":{"type":"invalid_request_error","message":"the prompt was refused"}}` + "\n\n",
	}})
	r.conn(nodeID, "k1")
	r.do("/v1/chat/completions", `{"model":"`+nodeID+`/m","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if recs := r.hlt.all(); len(recs) != 0 {
		t.Fatalf("a request-scoped refusal opened the model's breaker: %+v", recs)
	}
}

func TestAnInStreamOverloadAfterContentIsCountedAgainstTheModel(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "text/event-stream", Chunks: []string{
		sseChunks()[0],
		`data: {"error":{"type":"overloaded_error","message":"busy"}}` + "\n\n",
	}})
	r.conn(nodeID, "k1")
	r.do("/v1/chat/completions", `{"model":"`+nodeID+`/m","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if recs := r.hlt.all(); len(recs) != 1 || recs[0].ok {
		t.Fatalf("a model fault was not counted: %+v", recs)
	}
}
