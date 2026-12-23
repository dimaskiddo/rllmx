package pipeline

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/gateway/account"
	"github.com/dimaskiddo/rllmx/internal/gateway/combo"
	"github.com/dimaskiddo/rllmx/internal/gateway/conversation"
	"github.com/dimaskiddo/rllmx/internal/llm/routing"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
)

// comboRig is a rig whose resolver serves one combo over the given members, with
// a connection for every provider named.
func comboRig(t *testing.T, members []string, steps ...tests.Reply) *rig {
	t.Helper()
	r := newRig(t, steps...)
	r.p.d.Resolver = &routing.Resolver{Registry: r.p.d.Registry, Snapshot: routing.NewSnapshot(source{
		combos:       []string{"chain"},
		comboMembers: []repository.Combo{{Name: "chain", Models: members}},
	}, nil)}
	return r
}

const comboAsk = `{"model":"chain","messages":[{"role":"user","content":"hi"}]}`

const comboStreamAsk = `{"model":"chain","stream":true,"messages":[{"role":"user","content":"hi"}]}`

func TestAComboMemberThatAnswersEndsTheSearch(t *testing.T) {
	r := comboRig(t, []string{"forced/fm", "gem/g-vision"},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("forced", "k1")
	r.conn("gem", "k2")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != 200 || gjson.GetBytes(out.Body, "choices.0.message.content").String() != "hello" {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if calls := len(r.up.Calls()); calls != 1 {
		t.Fatalf("%d upstream calls, want the first member only", calls)
	}
	if row := r.last(); row.ComboName != "chain" || row.Provider != "forced" || row.Attempt != 1 {
		t.Fatalf("%+v", row)
	}
}

// claudeSilentTurn is a Claude stream the model ended with no text: reasoning
// then message_delta end_turn. It is the turn, not an empty answer.
const claudeSilentTurn = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-x\",\"content\":[],\"usage\":{\"input_tokens\":3,\"output_tokens\":0}}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"hm\"}}\n\n" +
	"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
	"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

// A Claude turn with no text still answered, so the walk stops there instead of
// spending the next member's prompt.
func TestAComboMemberThatFinishedWithNoTextAnswers(t *testing.T) {
	r := comboRig(t, []string{"sub/claude-x", "forced/fm"},
		tests.Reply{ContentType: "text/event-stream", Body: claudeSilentTurn})
	r.token("sub", "a@x.test", oauthToken, "")
	r.conn("forced", "k1")
	out, rec := r.do("/v1/messages", `{"model":"chain","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	if out.Status != 200 || !strings.Contains(rec.Body.String(), "message_stop") {
		t.Fatalf("%d %s", out.Status, rec.Body.String())
	}
	if calls := len(r.up.Calls()); calls != 1 {
		t.Fatalf("%d upstream calls, want the first member only", calls)
	}
	if row := r.last(); row.Provider != "sub" || row.Model != "claude-x" {
		t.Fatalf("%+v", row)
	}
}

// A member the walk leaves says so, with the member it moves to, so an answer
// from a later model does not read as the first one serving.
func TestASkippedComboMemberIsLogged(t *testing.T) {
	r := comboRig(t, []string{"gem/g-vision", "forced/fm"},
		tests.Reply{ContentType: "text/event-stream", Body: "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"\"}]}}]}\n\n"},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("gem", "k2")
	r.conn("forced", "k1")
	if out, _ := r.do("/v1/chat/completions", comboStreamAsk); out.Status != 200 {
		t.Fatalf("%d", out.Status)
	}
	var found bool
	for _, line := range r.log.Lines() {
		if strings.Contains(line, "gem/g-vision skipped (empty)") && strings.Contains(line, "next forced/fm") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no skip line: %q", r.log.Lines())
	}
}

// Each member counts its own account attempts, so the second member's first
// account is try 1, not the count the first member left behind.
func TestAComboCountsAttemptsPerMember(t *testing.T) {
	fail := tests.Reply{Status: http.StatusInternalServerError, ContentType: "application/json", Body: `{"error":{"message":"boom"}}`}
	r := comboRig(t, []string{"wire/short", "forced/fm"}, fail, fail,
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("wire", "k1")
	r.conn("wire", "k2")
	r.conn("forced", "k3")
	if out, _ := r.do("/v1/chat/completions", comboAsk); out.Status != 200 {
		t.Fatalf("%d", out.Status)
	}
	if row := r.last(); row.Provider != "forced" || row.Attempt != 1 {
		t.Fatalf("%+v", row)
	}
}

func TestAComboSkipsAMemberItCannotReach(t *testing.T) {
	// The first member names a provider the registry does not have; the second
	// answers.
	r := comboRig(t, []string{"nowhere/gpt-x", "forced/fm"},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("forced", "k1")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != 200 || gjson.GetBytes(out.Body, "choices.0.message.content").String() != "hello" {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := r.last(); row.Provider != "forced" {
		t.Fatalf("%+v", row)
	}
}

func TestAComboLeavesOneUsageRowWhateverItTried(t *testing.T) {
	r := comboRig(t, []string{"nowhere/gpt-x", "forced/fm"},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("forced", "k1")
	if out, _ := r.do("/v1/chat/completions", comboAsk); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if rows := len(r.rows.All()); rows != 1 {
		t.Fatalf("%d usage rows, want exactly one", rows)
	}
}

func TestAComboOfProvidersWithNoAccountRefusesTheRequest(t *testing.T) {
	// The members resolve, but neither provider has a connection: the search ends
	// with the first member's own refusal, not a 200.
	r := comboRig(t, []string{"nowhere/gpt-x", "elsewhere/gpt-x"})
	if out, _ := r.do("/v1/chat/completions", comboAsk); out.Status >= 200 && out.Status < 300 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
}

func TestAComboThatNamesItselfIsRefused(t *testing.T) {
	r := newRig(t)
	r.p.d.Resolver = &routing.Resolver{Registry: r.p.d.Registry, Snapshot: routing.NewSnapshot(source{
		combos:       []string{"loop"},
		comboMembers: []repository.Combo{{Name: "loop", Models: []string{"forced/fm", "loop"}}},
	}, nil)}
	out, _ := r.do("/v1/chat/completions", `{"model":"loop","messages":[{"role":"user","content":"hi"}]}`)
	if out.Status != 400 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
}

func TestAComboReadsAMemberFailure(t *testing.T) {
	cases := map[int]memberClass{
		400: memberRefused, 422: memberRefused,
		401: memberFallback, 402: memberFallback, 403: memberFallback, 404: memberFallback, 429: memberFallback,
		502: memberRetry, 503: memberRetry, 504: memberRetry,
		500: memberFallback, 505: memberFallback,
	}
	for status, want := range cases {
		if got := classifyMember(&accountFail{status: status, refused: status == 400 || status == 422}); got != want {
			t.Errorf("%d: class %d, want %d", status, got, want)
		}
	}
	if got := classifyMember(&accountFail{status: 400}); got != memberSkip {
		t.Errorf("a 400 the router made is class %d, want a skip", got)
	}
	if got := classifyMember(&accountFail{status: 404, class: "no_account"}); got != memberFallback {
		t.Errorf("a member with no account is class %d, want fallback", got)
	}
}

func TestAnUnreadableSettingLeavesAComboInDeclaredOrder(t *testing.T) {
	// The strategy comes from the settings row; with none, the first member is
	// tried first and answers, so the row names it.
	r := comboRig(t, []string{"forced/fm", "gem/g-vision"},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("forced", "k1")
	r.conn("gem", "k2")
	r.p.d.Rotation = combo.NewRotation()
	if out, _ := r.do("/v1/chat/completions", comboAsk); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := r.last(); row.Provider != "forced" {
		t.Fatalf("%+v", row)
	}
}

func TestAFallbackComboKeepsItsDeclaredOrder(t *testing.T) {
	// gem is listed first but cannot answer in this rig, so a fallback combo
	// always reaches forced; the assertion is that the order did not rotate it to
	// the front on a later request.
	r := comboRig(t, []string{"gem/g-vision", "forced/fm"},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("forced", "k1")
	r.conn("gem", "k2")
	r.p.d.Rotation = combo.NewRotation()
	r.p.d.Settings = tests.Settings{JSON: `{"comboStrategy":"fallback"}`}
	for range 2 {
		if out, _ := r.do("/v1/chat/completions", comboAsk); out.Status != 200 {
			t.Fatalf("%d %s", out.Status, out.Body)
		}
		if got := r.last().Provider; got != "forced" {
			t.Fatalf("the fallback order moved: %s", got)
		}
	}
}

func TestAComboStrategyFromSettingsRotatesTheStart(t *testing.T) {
	// gem is listed first but cannot answer in this rig; forced answers. With
	// round-robin the second request starts at forced and stops after one call;
	// with fallback it starts at gem again and needs two.
	r := comboRig(t, []string{"gem/g-vision", "forced/fm"},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("forced", "k1")
	r.conn("gem", "k2")
	r.p.d.Rotation = combo.NewRotation()
	r.p.d.Settings = tests.Settings{JSON: `{"comboStrategy":"round-robin"}`}
	for i, want := range []int{2, 1} {
		before := len(r.up.Calls())
		if out, _ := r.do("/v1/chat/completions", comboAsk); out.Status != 200 {
			t.Fatalf("turn %d: %d %s", i, out.Status, out.Body)
		}
		if got := len(r.up.Calls()) - before; got != want {
			t.Fatalf("turn %d made %d upstream calls, want %d: the settings strategy was not read", i, got, want)
		}
	}
}

func TestAFallbackStrategyFromSettingsKeepsTheStart(t *testing.T) {
	r := comboRig(t, []string{"gem/g-vision", "forced/fm"},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("forced", "k1")
	r.conn("gem", "k2")
	r.p.d.Rotation = combo.NewRotation()
	r.p.d.Settings = tests.Settings{JSON: `{"comboStrategy":"fallback"}`}
	for i := range 2 {
		before := len(r.up.Calls())
		if out, _ := r.do("/v1/chat/completions", comboAsk); out.Status != 200 {
			t.Fatalf("turn %d: %d %s", i, out.Status, out.Body)
		}
		if got := len(r.up.Calls()) - before; got != 2 {
			t.Fatalf("turn %d made %d upstream calls, want 2: fallback did not keep the start", i, got)
		}
	}
}

func TestAComboMovesOnWhenAMemberHasNoConnection(t *testing.T) {
	// wire is in the registry but has no connection here; forced answers. The
	// no-account answer must not be mistaken for the member's answer.
	r := comboRig(t, []string{"wire/short", "forced/fm"},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("forced", "k1")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != 200 || gjson.GetBytes(out.Body, "choices.0.message.content").String() != "hello" {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := r.last(); row.Provider != "forced" {
		t.Fatalf("the second member should have answered: %+v", row)
	}
}

func TestASmartComboKeepsTheOrderWhenTheRouterIsNotAvailable(t *testing.T) {
	// The policy names a router model this deployment cannot reach; the request
	// still answers through the declared order.
	r := comboRig(t, []string{"forced/fm", "gem/g-vision"},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("forced", "k1")
	r.conn("gem", "k2")
	r.p.d.Rotation = combo.NewRotation()
	r.p.d.Sticky = combo.NewSticky()
	r.p.d.Settings = tests.Settings{JSON: `{"comboStrategies":{"chain":{"fallbackStrategy":"smart","routerModel":"nonexistent/router-model"}}}`}
	if out, _ := r.do("/v1/chat/completions", comboAsk); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := r.last(); row.Provider != "forced" {
		t.Fatalf("the declared order was lost: %+v", row)
	}
}

// fusionRig serves a combo through the fusion strategy over the given members.
func fusionRig(t *testing.T, settings string, members []string, steps ...tests.Reply) *rig {
	t.Helper()
	r := comboRig(t, members, steps...)
	r.p.d.Rotation = combo.NewRotation()
	r.p.d.Sticky = combo.NewSticky()
	r.p.d.Settings = tests.Settings{JSON: settings}
	return r
}

const fusionAsk = `{"model":"chain","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}]}`

func TestAFusionPanelQuorumAnswers(t *testing.T) {
	// Both members answer (every reply is a JSON answer, so the panel's call
	// order does not matter); the quorum is met and the judge combines them.
	r := fusionRig(t, `{"comboStrategies":{"chain":{"fallbackStrategy":"fusion","judgeModel":"wire/short"}}}`,
		[]string{"forced/fm", "wire/short"},
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	out, _ := r.do("/v1/chat/completions", fusionAsk)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if rows := len(r.rows.All()); rows != 1 {
		t.Fatalf("%d usage rows, want exactly one", rows)
	}
	// The judge asked wire by name: its model appears in an upstream body, with
	// the anonymised answers and without a model attribution for the panel.
	// The judge is the only call whose body carries the panel's answers, and it
	// runs wire's model (upstream id `vendor/long-name`) with the client's tools.
	sawJudge, sawAnonymised, sawTools := false, false, false
	for _, c := range r.up.Calls() {
		body := string(c.Body)
		if !strings.Contains(body, "=== PANEL RESPONSES ===") {
			continue
		}
		sawJudge = strings.Contains(body, `"model":"vendor/long-name"`)
		// The answers are numbered with no model named beside them.
		sawAnonymised = strings.Contains(body, "[Source 1]"+`\`+"nhello")
		sawTools = strings.Contains(body, `"tools"`)
	}
	if !sawJudge {
		t.Fatal("the judge was not asked with the policy's model")
	}
	if !sawAnonymised {
		t.Fatal("the judge did not see the anonymised answers")
	}
	if !sawTools {
		t.Fatal("the judge lost the client's tools")
	}
	// The panel members were asked without tools: no panel body carries them.
	for _, c := range r.up.Calls() {
		body := string(c.Body)
		if strings.Contains(body, "=== PANEL RESPONSES ===") {
			continue // the judge keeps its tools on purpose
		}
		if strings.Contains(body, `"tools"`) {
			t.Fatalf("a panel member saw the client's tools: %s", body)
		}
	}
}

func TestAFusionWithNoAnswerIsAServiceError(t *testing.T) {
	r := fusionRig(t, `{"comboStrategies":{"chain":{"fallbackStrategy":"fusion"}}}`,
		[]string{"nowhere/gpt-x", "elsewhere/gpt-x"})
	out, _ := r.do("/v1/chat/completions", fusionAsk)
	if out.Status != http.StatusServiceUnavailable || !strings.Contains(string(out.Body), "All fusion panel models failed") {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
}

func TestAFusionOfOneMemberNamesItInTheRow(t *testing.T) {
	r := fusionRig(t, `{"comboStrategies":{"chain":{"fallbackStrategy":"fusion"}}}`, []string{"forced/fm"},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := r.last(); row.Provider != "forced" || row.Model != "fm" {
		t.Fatalf("a one-member fusion row names the combo: %+v", row)
	}
}

func TestAFailedFusionAnswerNamesItsMember(t *testing.T) {
	r := fusionRig(t, `{"comboStrategies":{"chain":{"fallbackStrategy":"fusion"}}}`, []string{"forced/fm"},
		tests.Reply{Status: 429, Body: `{"error":{"message":"slow down"}}`})
	r.conn("forced", "k1")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status < 400 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := r.last(); row.Provider != "forced" || row.Model != "fm" {
		t.Fatalf("the failed fusion answer does not name its member: %+v", row)
	}
}

func TestAFusionWithOneAnswerRerunsThatMemberWithoutAJudge(t *testing.T) {
	// Only forced answers; the judge is named as wire, which must never be called
	// when a single answer has to be re-run with the client's own request.
	r := fusionRig(t, `{"comboStrategies":{"chain":{"fallbackStrategy":"fusion","judgeModel":"wire/short"}}}`,
		[]string{"forced/fm", "gem/g-vision"},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("forced", "k1")
	r.conn("gem", "k2")
	r.conn("wire", "k3")
	out, _ := r.do("/v1/chat/completions", fusionAsk)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	for _, c := range r.up.Calls() {
		if strings.Contains(string(c.Body), `"model":"short"`) {
			t.Fatalf("the judge was called for a single answer: %s", c.Body)
		}
	}
}

func TestTheJudgeIsThePolicyModelOrTheFirstMember(t *testing.T) {
	r := comboRig(t, []string{"forced/fm", "wire/short"})
	c := &call{p: r.p}
	first := routing.Member{Provider: "forced", Model: "fm"}
	got := c.judgeMember(context.Background(), combo.Policy{JudgeModel: "wire/short"}, first)
	if got.Provider != "wire" || got.Model != "short" {
		t.Fatalf("the named judge was lost: %+v", got)
	}
	got = c.judgeMember(context.Background(), combo.Policy{}, first)
	if got != first {
		t.Fatalf("without a judge the first member answers: %+v", got)
	}
	// A judge name resolves like any other model name, so its provider and model
	// come from the resolver; only an empty name falls back to the first member.
	got = c.judgeMember(context.Background(), combo.Policy{JudgeModel: "wire/short"}, routing.Member{Provider: "forced", Model: "fm"})
	if got.Provider != "wire" {
		t.Fatalf("the judge's provider was not resolved: %+v", got)
	}
}

func TestAComboMovesOnWhenTheFirstMemberAnswersNothing(t *testing.T) {
	// The first member's answer carries no content; the second answers.
	r := comboRig(t, []string{"forced/fm", "wire/short"},
		tests.Reply{ContentType: "application/json", Body: `{"choices":[]}`},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != 200 || gjson.GetBytes(out.Body, "choices.0.message.content").String() != "hello" {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := r.last(); row.Provider != "wire" {
		t.Fatalf("the empty answer was kept: %+v", row)
	}
	if rows := len(r.rows.All()); rows != 1 {
		t.Fatalf("%d usage rows", rows)
	}
}

func TestAnEarlierRefusalOutranksAnEmptyLastMember(t *testing.T) {
	// The first member refuses the request, which is kept as a candidate answer;
	// the last member answers with no content, and the refusal is still the
	// answer the client gets, as the reference does.
	r := comboRig(t, []string{"wire/short", "forced/fm"},
		tests.Reply{Status: 400, Body: `{"error":{"message":"bad"}}`},
		tests.Reply{ContentType: "application/json", Body: `{"choices":[]}`})
	r.conn("wire", "k3")
	r.conn("forced", "k1")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != http.StatusBadRequest {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := r.last(); row.Provider != "wire" || row.Model != "short" {
		t.Fatalf("the refusal's row does not name it: %+v", row)
	}
}

func TestAComboReturnsAnEmptyAnswerThatIsTheLastMember(t *testing.T) {
	r := comboRig(t, []string{"forced/fm"},
		tests.Reply{ContentType: "application/json", Body: `{"choices":[]}`})
	r.conn("forced", "k1")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != 502 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
}

func TestAComboMovesOnWhenTheFirstMembersAccountsAreLocked(t *testing.T) {
	// A 429 locks the first member's only account; the next member answers
	// instead of the lock ending the search.
	r := comboRig(t, []string{"forced/fm", "wire/short"},
		tests.Reply{Status: 429, Body: `{"error":{"message":"slow down"}}`},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != 200 || gjson.GetBytes(out.Body, "choices.0.message.content").String() != "hello" {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	row := r.last()
	if row.Provider != "wire" || row.ErrorClass != "none" {
		t.Fatalf("the row names the failed member or its class: %+v", row)
	}
}

func TestAComboThatFailsEverywhereAnswersAFailureNotASuccess(t *testing.T) {
	r := comboRig(t, []string{"forced/fm", "gem/g-vision"},
		tests.Reply{Status: 429, Body: `{"error":{"message":"first"}}`},
		tests.Reply{Status: 401, Body: `{"error":{"message":"second"}}`})
	r.conn("forced", "k1")
	r.conn("gem", "k2")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status < 400 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if calls := len(r.up.Calls()); calls != 2 {
		t.Fatalf("%d upstream calls, want both members tried", calls)
	}
	row := r.last()
	if row.Provider != "gem" || row.Model != "g-vision" {
		t.Fatalf("the row does not name the member whose failure answered: %+v", row)
	}
}

func TestAComboReturningAnEarlierRefusalNamesThatMember(t *testing.T) {
	// The first member refuses the request (kept as the answer), the second
	// fails as a fallback: the row must name the member whose failure answers,
	// not the one tried after it, nor that one's account.
	r := comboRig(t, []string{"forced/fm", "wire/short"},
		tests.Reply{Status: 400, Body: `{"error":{"message":"bad"}}`},
		tests.Reply{Status: 429, Body: `{"error":{"message":"slow down"}}`})
	forced := r.conn("forced", "k1")
	r.conn("wire", "k3")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status < 400 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := r.last(); row.Provider != "forced" || row.Model != "fm" || row.ConnectionID != forced.ID {
		t.Fatalf("the row names the member tried after the answer or its account: %+v", row)
	}
}

func TestAComboMemberWithNoAccountNamesNoAccount(t *testing.T) {
	// The first member reaches an account and fails; the second has none to
	// reach, so its answer must not carry the first member's account.
	r := comboRig(t, []string{"forced/fm", "nowhere/gpt-x"},
		tests.Reply{Status: 429, Body: `{"error":{"message":"slow down"}}`})
	r.conn("forced", "k1")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != http.StatusNotFound {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	row := r.last()
	if row.Provider != "nowhere" || row.ConnectionID != "" {
		t.Fatalf("the row is not the bare refusal of the member that had no account: %+v", row)
	}
}

func TestAComboOfOneMediaMemberAnswersAnErrorNotStatusZero(t *testing.T) {
	r := comboRig(t, []string{"forced/fm-img"})
	r.conn("forced", "k1")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status < 400 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
}

func TestAFusionRowCarriesThePanelsAndTheJudgesSpend(t *testing.T) {
	r := fusionRig(t, `{"comboStrategies":{"chain":{"fallbackStrategy":"fusion","judgeModel":"wire/short"}}}`,
		[]string{"forced/fm", "wire/short"},
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	out, _ := r.do("/v1/chat/completions", fusionAsk)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	row := r.last()
	if row.ComboName != "chain" || row.Provider != "wire" || row.Model != "short" {
		t.Fatalf("the row does not name the combo and the judge: %+v", row)
	}
	// Two panel answers and the judge, ten and five tokens each.
	if row.PromptTokens != 30 || row.CompletionTokens != 15 {
		t.Fatalf("the row holds %d + %d tokens, want the three calls' 30 + 15", row.PromptTokens, row.CompletionTokens)
	}
}

func TestAGlobalFusionComboServesWithNoEntryOfItsOwn(t *testing.T) {
	r := fusionRig(t, `{"comboStrategy":"fusion"}`, []string{"forced/fm", "wire/short"},
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	if out, _ := r.do("/v1/chat/completions", fusionAsk); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
}

func TestTheRowKeepsTheClassOfTheFailureTheClientGets(t *testing.T) {
	// The first member refuses the request (kept as the answer); the second
	// fails on its credentials. The client gets the refusal, so the row must
	// carry the refusal's class, not the later member's.
	r := comboRig(t, []string{"forced/fm", "gem/g-vision"},
		tests.Reply{Status: 400, Body: `{"error":{"message":"bad"}}`},
		tests.Reply{Status: 401, Body: `{"error":{"message":"no"}}`})
	r.conn("forced", "k1")
	r.conn("gem", "k2")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != 400 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := r.last(); row.ErrorClass != "invalid_request" {
		t.Fatalf("the row's class is %q, want the refusal's", row.ErrorClass)
	}
}

func TestThePanelQuorumIsAtLeastTwoAndNeverMoreThanThePanel(t *testing.T) {
	for _, tt := range []struct{ min, members, want int }{
		{0, 5, 2}, {1, 5, 2}, {2, 5, 2}, {3, 5, 3}, {9, 5, 5}, {3, 2, 2},
	} {
		if got := panelQuorum(combo.Policy{MinPanel: tt.min}, tt.members); got != tt.want {
			t.Errorf("min %d of %d members: quorum %d, want %d", tt.min, tt.members, got, tt.want)
		}
	}
}

func TestARetryWaitsOutAShortCooldownAndEndsOnALongOneOrTheLastMember(t *testing.T) {
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	c := &call{p: &Pipeline{d: Deps{Now: func() time.Time { return now }}}}
	out := Output{Status: http.StatusServiceUnavailable}
	fail := func(after time.Duration) *accountFail {
		f := &accountFail{status: http.StatusServiceUnavailable}
		if after != 0 {
			f.resetAt = now.Add(after)
		}
		return f
	}
	for name, tt := range map[string]struct {
		after time.Duration
		last  bool
		stop  bool
	}{
		"no cooldown, more members":     {0, false, false},
		"no cooldown, the last member":  {0, true, true},
		"a short cooldown goes on":      {time.Millisecond, false, false},
		"a short cooldown, last member": {time.Millisecond, true, true},
		"a long cooldown ends it":       {settleCooldown + time.Second, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			got, stop := c.settleRetry(context.Background(), fail(tt.after), out, tt.last)
			if stop != tt.stop {
				t.Fatalf("stop = %v, want %v", stop, tt.stop)
			}
			if stop && got.Status != out.Status {
				t.Fatalf("the answer changed: %d", got.Status)
			}
		})
	}
}

func TestARetryWaitThatTheClientEndsAnswersClosed(t *testing.T) {
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	c := &call{p: &Pipeline{d: Deps{Now: func() time.Time { return now }}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, stop := c.settleRetry(ctx, &accountFail{status: 503, resetAt: now.Add(time.Second)}, Output{Status: 503}, false)
	if !stop || got.Status != statusClientClosed {
		t.Fatalf("%d stop=%v", got.Status, stop)
	}
}

// A single model that cannot read what the turn carries gets the configured
// fallback models tried first, and keeps its own place behind them.
func TestASoloModelTakesTheCapacityAdapter(t *testing.T) {
	const on = `{"capacityAdapter":{"vision":{"enabled":true,"models":["gem/g-vision"]}}}`
	// A model the tables call text-only: a model they never mention is tried with
	// the image first, so it would not need the adapter.
	body := imageBody("forced/deepseek-chat", "data:image/png;base64,iVBORw0KGgo=")

	r := newRig(t, tests.Reply{ContentType: "application/json", Body: geminiOK})
	r.conn("forced", "k1")
	r.conn("gem", "k2")
	r.p.d.Settings = settingsRow{raw: on}
	out, _ := r.do("/v1/chat/completions", body)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := r.last(); row.Provider != "gem" || row.Model != "g-vision" {
		t.Fatalf("the adapter did not answer: %+v", row)
	}

	r = newRig(t, tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	r.conn("gem", "k2")
	r.p.d.Settings = settingsRow{raw: `{}`}
	out, _ = r.do("/v1/chat/completions", body)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := r.last(); row.Provider != "forced" {
		t.Fatalf("the adapter ran with the switch off: %+v", row)
	}
}

// A combo whose members are all text-only sends an image turn to the configured
// vision adapter, ahead of its own members.
func TestAComboWithNoVisionMemberTakesTheAdapter(t *testing.T) {
	r := comboRig(t, []string{"forced/deepseek-chat", "wire/deepseek-chat"}, tests.Reply{ContentType: "application/json", Body: geminiOK})
	r.conn("gem", "k2")
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	r.p.d.Settings = settingsRow{raw: `{"capacityAdapter":{"vision":{"enabled":true,"models":["gem/g-vision"]}}}`}
	body := imageBody("chain", "data:image/png;base64,iVBORw0KGgo=")
	out, _ := r.do("/v1/chat/completions", body)
	if out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := r.last(); row.Provider != "gem" || row.ComboName != "chain" {
		t.Fatalf("%+v", row)
	}
}

// The panel's own hard timeout is not the account's fault: the members it
// cancelled must not carry a lock, or a slow panel would spend an account.
func TestAPanelTimeoutLocksNoAccount(t *testing.T) {
	r := fusionRig(t, `{"comboStrategies":{"chain":{"fallbackStrategy":"fusion","fusionTuning":{"panelHardTimeoutMs":50}}}}`,
		[]string{"forced/fm", "wire/short"},
		tests.Reply{ContentType: "application/json", Hang: true})
	a := r.conn("forced", "k1")
	b := r.conn("wire", "k3")
	out, _ := r.run("/v1/chat/completions", fusionAsk)
	if out.Status < 400 {
		t.Fatalf("a hung panel answered %d %s", out.Status, out.Body)
	}
	for _, id := range []string{a.ID, b.ID} {
		if r.lockedFor(id, "fm") || r.lockedFor(id, "short") {
			t.Fatal("the panel's timeout locked the account it cancelled")
		}
	}
}

// A member that reports usage and then fails delivered no answer, so the next
// member answers: the usage alone does not commit the stream.
func TestAComboMovesOnWhenAMemberFailsAfterReportingTokens(t *testing.T) {
	usage := `data: {"id":"chatcmpl-abc12345","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}` + "\n\n"
	r := comboRig(t, []string{"forced/fm", "wire/short"},
		tests.Reply{ContentType: "text/event-stream", Chunks: []string{usage}, Pause: 2 * time.Second},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	out, rec := r.do("/v1/chat/completions", comboStreamAsk)
	if !out.Streamed || !strings.Contains(rec.Body.String(), `"content":"hel"`) {
		t.Fatalf("calls=%d %+v %s", len(r.up.Calls()), out, rec.Body.String())
	}
	if n := len(r.up.Calls()); n != 2 {
		t.Fatalf("the first member's usage committed the stream: %d calls", n)
	}
	// The failed member's reported tokens are on the one row too.
	if row := r.last(); row.PromptTokens != 20 || row.CompletionTokens != 10 {
		t.Fatalf("the failed attempt's tokens are missing: %+v", row)
	}
	if strings.Contains(rec.Body.String(), "error") {
		t.Fatalf("an error frame leaked to the client: %s", rec.Body.String())
	}
}

// A role frame is not content either: the next member answers.
func TestAComboMovesOnWhenAMemberStreamsOnlyARole(t *testing.T) {
	role := `data: {"id":"chatcmpl-abc12345","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":{"role":"assistant"}}]}` + "\n\n"
	r := comboRig(t, []string{"forced/fm", "wire/short"},
		tests.Reply{ContentType: "text/event-stream", Chunks: []string{role}},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	out, rec := r.do("/v1/chat/completions", comboStreamAsk)
	if !out.Streamed || !strings.Contains(rec.Body.String(), `"content":"hel"`) {
		t.Fatalf("calls=%d %+v %s", len(r.up.Calls()), out, rec.Body.String())
	}
	if n := len(r.up.Calls()); n != 2 {
		t.Fatalf("the role frame committed the stream: %d calls", n)
	}
}

// Once text reaches the client the answer is committed, as the reference does.
func TestAComboDoesNotMoveOnOnceTextArrives(t *testing.T) {
	r := comboRig(t, []string{"forced/fm", "wire/short"},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()[:1], Pause: 2 * time.Second},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	out, rec := r.do("/v1/chat/completions", comboStreamAsk)
	if !out.Streamed || !strings.Contains(rec.Body.String(), `"content":"hel"`) {
		t.Fatalf("calls=%d %+v %s", len(r.up.Calls()), out, rec.Body.String())
	}
	if n := len(r.up.Calls()); n != 1 {
		t.Fatalf("a stream that carried text was retried: %d calls", n)
	}
}

// Reasoning alone is not content, and none of it reaches the client when the
// member fails.
func TestReasoningAloneDoesNotOpenTheClientStream(t *testing.T) {
	think := `data: {"id":"chatcmpl-abc12345","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":{"reasoning_content":"secret-thought"}}]}` + "\n\n"
	r := comboRig(t, []string{"forced/fm", "wire/short"},
		tests.Reply{ContentType: "text/event-stream", Chunks: []string{think}, Pause: 2 * time.Second},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	out, rec := r.do("/v1/chat/completions", comboStreamAsk)
	if !out.Streamed || !strings.Contains(rec.Body.String(), `"content":"hel"`) {
		t.Fatalf("calls=%d %+v %s", len(r.up.Calls()), out, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "secret-thought") {
		t.Fatalf("a failed member's reasoning reached the client: %s", rec.Body.String())
	}
}

// The hold ends at the deadline, so a member that thinks for long still shows
// its answer and keeps the stream.
func TestAPeekThatRunsOutOpensTheStream(t *testing.T) {
	think := `data: {"id":"chatcmpl-abc12345","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":{"reasoning_content":"long-thought"}}]}` + "\n\n"
	r := comboRig(t, []string{"forced/fm", "wire/short"},
		tests.Reply{ContentType: "text/event-stream", Chunks: []string{think}, ThenSilent: true},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.p.d.Peek = 40 * time.Millisecond
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	out, rec := r.do("/v1/chat/completions", comboStreamAsk)
	if !out.Streamed || !strings.Contains(rec.Body.String(), "long-thought") {
		t.Fatalf("%+v %s", out, rec.Body.String())
	}
	if n := len(r.up.Calls()); n != 1 {
		t.Fatalf("a stream the client could read was retried: %d calls", n)
	}
}

// With no member left to answer, nothing is held: a solo model's frames reach
// the client as they arrive.
func TestASoloModelHoldsNothing(t *testing.T) {
	think := `data: {"id":"chatcmpl-abc12345","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":{"reasoning_content":"solo-thought"}}]}` + "\n\n"
	r := newRig(t, tests.Reply{ContentType: "text/event-stream", Chunks: []string{think, "data: [DONE]\n\n"}})
	r.conn(nodeID, "k3")
	out, rec := r.do("/v1/chat/completions", chatStream)
	if out.Status != http.StatusOK || !strings.Contains(rec.Body.String(), "solo-thought") {
		t.Fatalf("%d %s", out.Status, rec.Body.String())
	}
}

// A member that found no account is not an answer: a later refusal is.
func TestAComboThatRanOutOfAccountsIsNotItsPreferredAnswer(t *testing.T) {
	r := comboRig(t, []string{"wire/short", "forced/fm"},
		tests.Reply{Status: 429, Body: `{"error":{"message":"slow down"}}`})
	r.conn("forced", "k1")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != http.StatusTooManyRequests {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := r.last(); row.Provider != "forced" || row.Model != "fm" {
		t.Fatalf("the refusal's row does not name it: %+v", row)
	}
}

// A page on a 200 is not the account's fault: the next account answers and
// nothing is locked.
func TestAPagePassesToTheNextAccountWithoutALock(t *testing.T) {
	page := "<html><head><title>Just a moment</title></head><body>wait</body></html>"
	r := newRig(t, tests.Reply{ContentType: "text/html", Body: page}, tests.Reply{ContentType: "application/json", Body: okJSON})
	a := r.conn(nodeID, "k1")
	b := r.conn(nodeID, "k2")
	out, _ := r.do("/v1/chat/completions", chatBody)
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if n := len(r.up.Calls()); n != 2 {
		t.Fatalf("the page ended the request after %d calls", n)
	}
	for _, id := range []string{a.ID, b.ID} {
		if r.lockedFor(id, "m") {
			t.Fatal("a page locked an account")
		}
	}
}

// A long cooldown on the last member ends the search without waiting it out.
func TestARetryDoesNotWaitOnTheLastMember(t *testing.T) {
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	c := &call{p: &Pipeline{d: Deps{Now: func() time.Time { return now }}}}
	start := time.Now()
	got, stop := c.settleRetry(context.Background(), &accountFail{status: http.StatusServiceUnavailable, resetAt: now.Add(4 * time.Second)}, Output{Status: http.StatusServiceUnavailable}, true)
	if !stop || got.Status != http.StatusServiceUnavailable || time.Since(start) > 100*time.Millisecond {
		t.Fatalf("%d stop=%v after %v", got.Status, stop, time.Since(start))
	}
}

// A member whose accounts are all locked is not an answer: its lock does not
// end the search, so the next member answers.
func TestAComboMovesOnWhenAMembersAccountsAreAlreadyLocked(t *testing.T) {
	r := comboRig(t, []string{"forced/fm", "wire/short"},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	a := r.conn("forced", "k1")
	r.conn("wire", "k3")
	if _, err := r.rep.Fail(context.Background(), account.FailInput{
		ConnID: a.ID, Provider: "forced", Model: "fm", Status: http.StatusTooManyRequests,
		Text: "slow down", ResetAt: time.Now().Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
}

// The adapter pool is for a turn no declared member can read. When one can, the
// declared order stands, even if the others cannot.
func TestAComboTakesTheAdapterOnlyWhenNoMemberCanReadTheTurn(t *testing.T) {
	r := comboRig(t, []string{"forced/deepseek-chat", "gem/g-vision"},
		tests.Reply{ContentType: "application/json", Body: geminiOK})
	r.conn("forced", "k1")
	r.conn("gem", "k2")
	r.conn("cdx", "k4")
	r.p.d.Settings = settingsRow{raw: `{"capacityAdapter":{"vision":{"enabled":true,"models":["cdx/cm-vision"]}}}`}
	out, _ := r.do("/v1/chat/completions", imageBody("chain", "data:image/png;base64,iVBORw0KGgo="))
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	calls := r.up.Calls()
	if len(calls) == 0 {
		t.Fatal("the request reached no upstream")
	}
	if !strings.Contains(calls[0].Path, "v1beta") {
		t.Fatalf("the adapter jumped ahead of a member that reads the image: %s", calls[0].Path)
	}
	if row := r.last(); row.Provider != "gem" || row.Model != "g-vision" {
		t.Fatalf("%+v", row)
	}
}

// A fusion panel is the declared members only: no adapter model joins it.
func TestAFusionPanelNeverTakesAdapterModels(t *testing.T) {
	r := fusionRig(t, `{"comboStrategies":{"chain":{"fallbackStrategy":"fusion"}},"capacityAdapter":{"vision":{"enabled":true,"models":["cdx/cm-vision"]}}}`,
		[]string{"forced/deepseek-chat", "wire/deepseek-chat"},
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	r.conn("cdx", "k4")
	out, _ := r.run("/v1/chat/completions", imageBody("chain", "data:image/png;base64,iVBORw0KGgo="))
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	for _, c := range r.up.Calls() {
		if strings.Contains(c.Path, "codex") {
			t.Fatalf("an adapter model joined the panel: %s", c.Path)
		}
	}
}

// A smart combo's session choice that fails is forgotten, so the next turn
// starts from the declared order rather than the failed member.
func TestASmartComboForgetsAChoiceThatFailed(t *testing.T) {
	const session = "claude:11111111-2222-3333-4444-555555555555"
	r := comboRig(t, []string{"forced/fm", "gem/g-vision"},
		tests.Reply{Status: 502, Body: `{"error":{"message":"upstream"}}`},
		tests.Reply{ContentType: "application/json", Body: geminiOK})
	r.conn("forced", "k1")
	r.conn("gem", "k2")
	r.p.d.Rotation = combo.NewRotation()
	r.p.d.Sticky = combo.NewSticky()
	r.p.d.Sessions = &conversation.Store{}
	r.p.d.Settings = tests.Settings{JSON: `{"comboStrategies":{"chain":{"fallbackStrategy":"smart","routerModel":"nonexistent/router-model"}}}`}
	r.p.d.Sticky.Put("chain", session, "forced/fm", time.Now())
	body := `{"model":"chain","messages":[{"role":"user","content":"hi"}],"metadata":{"user_id":"user_1_session_11111111-2222-3333-4444-555555555555"}}`
	out, _ := r.do("/v1/chat/completions", body)
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if got := r.p.d.Sticky.Get("chain", session, time.Now()); got != "" {
		t.Fatalf("the failed choice is still remembered: %q", got)
	}
}

// nestedRig serves combos by name, so a member can name another combo.
func nestedRig(t *testing.T, settings string, combos []repository.Combo, steps ...tests.Reply) *rig {
	t.Helper()
	r := newRig(t, steps...)
	names := make([]string, len(combos))
	for i, c := range combos {
		names[i] = c.Name
	}
	r.p.d.Resolver = &routing.Resolver{Registry: r.p.d.Registry, Snapshot: routing.NewSnapshot(source{combos: names, comboMembers: combos}, nil)}
	r.p.d.Rotation = combo.NewRotation()
	r.p.d.Sticky = combo.NewSticky()
	r.p.d.Settings = tests.Settings{JSON: settings}
	return r
}

// A combo named as a member runs with its own strategy, not the outer one.
func TestANestedComboRunsItsOwnStrategy(t *testing.T) {
	r := nestedRig(t, `{"comboStrategies":{"inner":{"fallbackStrategy":"fusion"}}}`,
		[]repository.Combo{
			{Name: "chain", Models: []string{"inner", "gem/g-vision"}},
			{Name: "inner", Models: []string{"forced/fm", "wire/short"}},
		},
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	r.conn("gem", "k2")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if n := len(r.up.Calls()); n != 3 {
		t.Fatalf("the inner fusion panel did not run: %d calls", n)
	}
	if row := r.last(); row.ComboName != "chain" {
		t.Fatalf("the row names the inner combo: %+v", row)
	}
}

// An inner combo that fails everywhere is one member's failure: the outer walk
// moves on.
func TestANestedComboThatFailsMovesTheOuterWalkOn(t *testing.T) {
	r := nestedRig(t, `{}`,
		[]repository.Combo{
			{Name: "chain", Models: []string{"inner", "wire/short"}},
			{Name: "inner", Models: []string{"forced/fm"}},
		},
		tests.Reply{Status: 500, Body: `{"error":{"message":"upstream"}}`},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := r.last(); row.Provider != "wire" || row.ComboName != "chain" {
		t.Fatalf("%+v", row)
	}
	if rows := len(r.rows.All()); rows != 1 {
		t.Fatalf("%d usage rows", rows)
	}
}

// The row names the combo the client asked for, whichever inner member answers.
func TestANestedComboKeepsTheOuterComboNameAndOneRow(t *testing.T) {
	r := nestedRig(t, `{}`,
		[]repository.Combo{
			{Name: "chain", Models: []string{"inner", "gem/g-vision"}},
			{Name: "inner", Models: []string{"forced/fm"}},
		},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	r.conn("gem", "k2")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	row := r.last()
	if row.ComboName != "chain" || row.Provider != "forced" || row.Model != "fm" {
		t.Fatalf("%+v", row)
	}
}

// The outer request keeps its failover window while an inner combo runs, so a
// failure inside it still reaches the outer's next member.
func TestANestedComboKeepsTheOuterFailoverWindow(t *testing.T) {
	think := `data: {"id":"chatcmpl-abc12345","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":{"reasoning_content":"inner-thought"}}]}` + "\n\n"
	r := nestedRig(t, `{}`,
		[]repository.Combo{
			{Name: "chain", Models: []string{"inner", "wire/short"}},
			{Name: "inner", Models: []string{"forced/fm"}},
		},
		tests.Reply{ContentType: "text/event-stream", Chunks: []string{think}, Pause: 2 * time.Second},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	out, rec := r.do("/v1/chat/completions", comboStreamAsk)
	if !out.Streamed || !strings.Contains(rec.Body.String(), `"content":"hel"`) {
		t.Fatalf("calls=%d %+v %s", len(r.up.Calls()), out, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "inner-thought") {
		t.Fatalf("the inner failure reached the client: %s", rec.Body.String())
	}
}

// A nested combo is ordered by what its own members can read.
func TestANestedComboIsOrderedByWhatItsMembersCanRead(t *testing.T) {
	r := nestedRig(t, `{}`,
		[]repository.Combo{
			{Name: "chain", Models: []string{"forced/deepseek-chat", "inner"}},
			{Name: "inner", Models: []string{"gem/g-vision"}},
		},
		tests.Reply{ContentType: "application/json", Body: geminiOK})
	r.conn("forced", "k1")
	r.conn("gem", "k2")
	out, _ := r.do("/v1/chat/completions", imageBody("chain", "data:image/png;base64,iVBORw0KGgo="))
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	calls := r.up.Calls()
	if len(calls) == 0 || !strings.Contains(calls[0].Path, "v1beta") {
		t.Fatalf("a text-only member led an image turn: %v", calls)
	}
}

// A combo that names itself is refused before any account is tried.
func TestANestedComboCycleIsRefused(t *testing.T) {
	r := nestedRig(t, `{}`,
		[]repository.Combo{
			{Name: "a", Models: []string{"b"}},
			{Name: "b", Models: []string{"a"}},
		})
	body := `{"model":"a","messages":[{"role":"user","content":"hi"}]}`
	out, _ := r.run("/v1/chat/completions", body)
	if out.Status != http.StatusBadRequest {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if len(r.up.Calls()) != 0 {
		t.Fatal("a cycle reached an upstream")
	}
}

// The judge reads the panel's answers in the order the operator declared them.
func TestThePanelIsNumberedInDeclaredOrder(t *testing.T) {
	got := panelInOrder([]panelResult{{idx: 2, text: "c"}, {idx: 0, text: "a"}, {idx: 1, text: "b"}})
	for i, want := range []string{"a", "b", "c"} {
		if got[i].text != want {
			t.Fatalf("panel %d is %q, want %q", i, got[i].text, want)
		}
	}
}

// The judge prompt names the panel's sources and asks for one answer.
func TestTheJudgePromptNamesThePanelSources(t *testing.T) {
	r := fusionRig(t, `{"comboStrategies":{"chain":{"fallbackStrategy":"fusion"}}}`,
		[]string{"forced/fm", "wire/short"},
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	if out, _ := r.do("/v1/chat/completions", fusionAsk); out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	judge := ""
	for _, c := range r.up.Calls() {
		if strings.Contains(string(c.Body), "=== PANEL RESPONSES ===") {
			judge = string(c.Body)
		}
	}
	for _, want := range []string{"You are the JUDGE", "[Source 1]", "[Source 2]", "=== END PANEL RESPONSES ==="} {
		if !strings.Contains(judge, want) {
			t.Fatalf("the judge prompt is missing %q: %s", want, judge)
		}
	}
}

// The default judge is the first declared member, whichever answered first.
func TestTheDefaultJudgeIsTheFirstDeclaredMember(t *testing.T) {
	answer := func(text string) string {
		return `{"id":"chatcmpl-abc12345","object":"chat.completion","created":1,"model":"gpt-x","choices":[{"index":0,"message":{"role":"assistant","content":"` + text + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`
	}
	forcedCall := func(c tests.Call) bool { return strings.Contains(string(c.Body), `"model":"fm"`) }
	wireCall := func(c tests.Call) bool { return strings.Contains(string(c.Body), `"model":"vendor/long-name"`) }
	r := fusionRig(t, `{"comboStrategies":{"chain":{"fallbackStrategy":"fusion"}}}`,
		[]string{"forced/fm", "wire/short"},
		// The first declared member answers last, so the judge is right only
		// when it follows the declared order.
		tests.Reply{Match: forcedCall, ContentType: "application/json", Chunks: []string{answer("one")}, Pause: 150 * time.Millisecond},
		tests.Reply{Match: wireCall, ContentType: "application/json", Body: answer("two")},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	if out, _ := r.do("/v1/chat/completions", fusionAsk); out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	judge := ""
	for _, c := range r.up.Calls() {
		if strings.Contains(string(c.Body), "=== PANEL RESPONSES ===") {
			judge = string(c.Body)
		}
	}
	if !strings.Contains(judge, `"model":"fm"`) {
		t.Fatalf("the judge is not the first declared member: %s", judge)
	}
	if !strings.Contains(judge, "[Source 1]"+`\`+"none") {
		t.Fatalf("the sources are not in declared order: %s", judge)
	}
}

// A panel member sees the tool turns as prose, so it cannot call a tool the
// request no longer defines.
func TestAPanelRequestFlattensToolHistory(t *testing.T) {
	const body = `{"model":"chain","messages":[{"role":"user","content":"hi"},` +
		`{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"lookup","arguments":"{}"}}]},` +
		`{"role":"tool","tool_call_id":"c1","content":"42"}],` +
		`"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]}`
	r := fusionRig(t, `{"comboStrategies":{"chain":{"fallbackStrategy":"fusion"}}}`,
		[]string{"forced/fm", "wire/short"},
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	if out, _ := r.do("/v1/chat/completions", body); out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	panels := 0
	for _, c := range r.up.Calls() {
		got := string(c.Body)
		if strings.Contains(got, "=== PANEL RESPONSES ===") {
			continue
		}
		panels++
		for _, want := range []string{"[Called tools: lookup]", "[Tool result: 42]"} {
			if !strings.Contains(got, want) {
				t.Fatalf("a panel body is missing %q: %s", want, got)
			}
		}
		if strings.Contains(got, `"tool_calls"`) || strings.Contains(got, `"tools"`) {
			t.Fatalf("a panel body still carries tools: %s", got)
		}
	}
	if panels != 2 {
		t.Fatalf("%d panel calls", panels)
	}
}

// longHistoryBody is a conversation far past a 200k window, with markers at the
// oldest turn and the current one.
func longHistoryBody(model string) string {
	var b strings.Builder
	b.WriteString(`{"model":"` + model + `","messages":[{"role":"system","content":"be brief"},`)
	b.WriteString(`{"role":"user","content":"oldest-marker ` + strings.Repeat("x", 3500) + `"},`)
	for range 200 {
		b.WriteString(`{"role":"assistant","content":"ok"},{"role":"user","content":"` + strings.Repeat("y", 3500) + `"},`)
	}
	b.WriteString(`{"role":"user","content":[{"type":"text","text":"current-marker"},{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}]}]}`)
	return b.String()
}

// An adapter model gets a history that fits its window; the current turn stays.
func TestAnAdapterModelGetsATrimmedHistory(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: geminiOK})
	r.conn("forced", "k1")
	r.conn("gem", "k2")
	r.p.d.Settings = settingsRow{raw: `{"capacityAdapter":{"vision":{"enabled":true,"models":["gem/g-vision"]}}}`}
	out, _ := r.do("/v1/chat/completions", longHistoryBody("forced/deepseek-chat"))
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	calls := r.up.Calls()
	if len(calls) == 0 || !strings.Contains(calls[0].Path, "v1beta") {
		t.Fatalf("the adapter did not answer: %v", calls)
	}
	body := string(calls[0].Body)
	if strings.Contains(body, "oldest-marker") {
		t.Fatal("the adapter kept a history past its window")
	}
	if !strings.Contains(body, "current-marker") {
		t.Fatal("the trim dropped the current turn")
	}
}

// A declared member's history is never trimmed, however long it is.
func TestADeclaredMemberKeepsItsHistory(t *testing.T) {
	r := comboRig(t, []string{"gem/g-vision"}, tests.Reply{ContentType: "application/json", Body: geminiOK})
	r.conn("gem", "k2")
	out, _ := r.do("/v1/chat/completions", longHistoryBody("chain"))
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	calls := r.up.Calls()
	if len(calls) == 0 || !strings.Contains(string(calls[0].Body), "oldest-marker") {
		t.Fatal("a declared member's history was trimmed")
	}
}

// A fusion panel may name a combo: it answers as one panel member, with the
// panel's prose-only request.
func TestAFusionPanelRunsANestedComboMember(t *testing.T) {
	r := nestedRig(t, `{"comboStrategies":{"chain":{"fallbackStrategy":"fusion"}}}`,
		[]repository.Combo{
			{Name: "chain", Models: []string{"forced/fm", "inner"}},
			{Name: "inner", Models: []string{"wire/short"}},
		},
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	out, _ := r.do("/v1/chat/completions", fusionAsk)
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	calls := r.up.Calls()
	if len(calls) != 3 {
		t.Fatalf("the nested member did not join the panel: %d upstream calls", len(calls))
	}
	for _, c := range calls[:2] {
		if gjson.GetBytes(c.Body, "tools").Exists() {
			t.Fatalf("a panel member kept the client's tools: %s", c.Body)
		}
	}
}

// A combo that is the judge still gets the judge's question.
func TestAFusionJudgeThatIsANestedComboGetsThePanelAnswers(t *testing.T) {
	r := nestedRig(t, `{"comboStrategies":{"chain":{"fallbackStrategy":"fusion"}}}`,
		[]repository.Combo{
			{Name: "chain", Models: []string{"inner", "forced/fm"}},
			{Name: "inner", Models: []string{"wire/short"}},
		},
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	out, _ := r.do("/v1/chat/completions", fusionAsk)
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	calls := r.up.Calls()
	if len(calls) != 3 || !strings.Contains(string(calls[2].Body), "=== PANEL RESPONSES ===") {
		t.Fatalf("the judge call lost its question: %d calls", len(calls))
	}
}

// failingExpand refuses one combo's expansion with an error of its own.
type failingExpand struct {
	*routing.Resolver
	name string
}

func (f failingExpand) ExpandNested(ctx context.Context, name string) ([]routing.Member, error) {
	if name == f.name {
		return nil, errors.New("snapshot unavailable")
	}
	return f.Resolver.ExpandNested(ctx, name)
}

// An inner combo the router cannot read is one member's failure, not an answer:
// the outer walk moves on.
func TestANestedComboThatCannotBeResolvedMovesTheOuterWalkOn(t *testing.T) {
	r := nestedRig(t, `{}`,
		[]repository.Combo{
			{Name: "chain", Models: []string{"inner", "wire/short"}},
			{Name: "inner", Models: []string{"forced/fm"}},
		},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.p.d.Resolver = failingExpand{Resolver: r.p.d.Resolver.(*routing.Resolver), name: "inner"}
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := r.last(); row.Provider != "wire" {
		t.Fatalf("%+v", row)
	}
}

// A stream that breaks after it reached the client says why, in the row and in
// the console, so a 502 the operator did not cause does not read as one.
func TestABrokenStreamIsLoggedWithItsCause(t *testing.T) {
	const content = "data: {\"choices\":[{\"delta\":{\"content\":\"Hi\"}}]}\n\n"
	for name, tc := range map[string]struct {
		reply tests.Reply
		class string
		want  string
		done  string
	}{
		"upstream error event": {
			tests.Reply{ContentType: "text/event-stream", Chunks: []string{content, "data: {\"error\":{\"message\":\"gateway timeout\"}}\n\n"}},
			"upstream_5xx", "gateway timeout", "· 502",
		},
		"connection dropped": {
			tests.Reply{ContentType: "text/event-stream", Chunks: []string{content}, Abort: true},
			"connection_lost", "closed early", "· 502 connection_lost",
		},
	} {
		r := comboRig(t, []string{"forced/fm"}, tc.reply)
		r.conn("forced", "k1")
		if out, _ := r.do("/v1/chat/completions", comboStreamAsk); out.Status != 200 {
			t.Fatalf("%s: %d", name, out.Status)
		}
		if row := r.last(); row.ErrorClass != tc.class {
			t.Fatalf("%s: class %q, want %q", name, row.ErrorClass, tc.class)
		}
		var found bool
		for _, line := range r.log.Lines() {
			if strings.Contains(line, "forced/fm broke") && strings.Contains(line, tc.class) && strings.Contains(line, tc.want) {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s: no break line: %q", name, r.log.Lines())
		}
		found = false
		for _, line := range r.log.Lines() {
			if strings.Contains(line, tc.done) {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s: the done line hides the class: %q", name, r.log.Lines())
		}
	}
}

// A request is served by one model, so a nested combo whose models each read a
// part of it ranks behind a model that reads all of it.
func TestANestedComboCannotAddUpWhatItsMembersRead(t *testing.T) {
	r := nestedRig(t, `{}`,
		[]repository.Combo{
			{Name: "chain", Models: []string{"inner", "gem/g-vision"}},
			{Name: "inner", Models: []string{"forced/fm", "wire/short"}},
		},
		tests.Reply{ContentType: "application/json", Body: geminiOK})
	yes, no := true, false
	r.p.d.Caps.Declare("forced", "fm", upstream.Declared{Vision: &yes, Audio: &no})
	r.p.d.Caps.Declare("wire", "short", upstream.Declared{Vision: &no, Audio: &yes})
	r.p.d.Caps.Declare("gem", "g-vision", upstream.Declared{Vision: &yes, Audio: &yes})
	r.conn("forced", "k1")
	r.conn("gem", "k2")
	r.conn("wire", "k3")
	out, _ := r.do("/v1/chat/completions", `{"model":"chain","messages":[{"role":"user","content":[`+
		`{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}},`+
		`{"type":"input_audio","input_audio":{"data":"UklGRg==","format":"wav"}}]}]}`)
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if calls := r.up.Calls(); len(calls) == 0 || !strings.Contains(calls[0].Path, "v1beta") {
		t.Fatalf("a model that reads only part of the turn led it: %v", calls)
	}
}

// A nested combo's member that cannot read the turn runs after the outer combo's
// capable members, and still runs when those fail.
func TestANestedComboMemberThatCannotReadTheTurnRunsLast(t *testing.T) {
	r := nestedRig(t, `{}`,
		[]repository.Combo{
			{Name: "chain", Models: []string{"inner", "gem/g-vision"}},
			{Name: "inner", Models: []string{"forced/fm", "wire/short"}},
		},
		tests.Reply{Status: 500, ContentType: "application/json", Body: `{"error":{"message":"x"}}`},
		tests.Reply{Status: 500, ContentType: "application/json", Body: `{"error":{"message":"x"}}`},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	yes, no := true, false
	r.p.d.Caps.Declare("forced", "fm", upstream.Declared{Vision: &yes})
	r.p.d.Caps.Declare("wire", "short", upstream.Declared{Vision: &no})
	r.p.d.Caps.Declare("gem", "g-vision", upstream.Declared{Vision: &yes})
	r.conn("forced", "k1")
	r.conn("gem", "k2")
	r.conn("wire", "k3")
	out, _ := r.do("/v1/chat/completions", `{"model":"chain","messages":[{"role":"user","content":[`+
		`{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}]}]}`)
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if n := len(r.up.Calls()); n != 3 {
		t.Fatalf("the deferred member did not run last: %d calls", n)
	}
}
