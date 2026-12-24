package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/gateway/switcher"
	"github.com/dimaskiddo/rllmx/internal/llm/routing"
	"github.com/dimaskiddo/rllmx/internal/llm/stream"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
)

// A watched model "free/fm" moves to "wire/short" once a task has sent 100.
const taskRule = `{"toolLoopMode":"off","autoSwitchEnabled":true,"autoSwitchRules":[{"model":"free/fm","target":"wire/short","limit":100}]}`

func switchRig(t *testing.T, row string) *rig {
	t.Helper()
	steps := make([]tests.Reply, 8)
	for i := range steps {
		steps[i] = tests.Reply{ContentType: "application/json", Body: okJSON}
	}
	r := newRig(t, steps...)
	r.conn("wire", "k1")
	r.p.d.Settings = tests.Settings{JSON: row}
	return r
}

func (r *rig) runWith(caller identity.Caller, path, body string, h http.Header) Output {
	r.t.Helper()
	return r.handle(Input{Path: path, Body: []byte(body), Caller: caller, RequestID: "rid-1", Header: h})
}

func (r *rig) handle(in Input) Output {
	r.t.Helper()
	rec := httptest.NewRecorder()
	open := func(http.Header) (stream.Client, error) { return stream.NewSSE(rec, stream.Options{}) }
	return r.p.Handle(context.Background(), in, open)
}

// taskBody is an OpenAI chat request partway through a task: each earlier
// prompt with 40 finished tool steps, then the current prompt with the given
// number of steps.
func taskBody(model string, prompts, steps int) string {
	var msgs []map[string]any
	for p := 0; p < prompts; p++ {
		msgs = append(msgs, map[string]any{"role": "user", "content": fmt.Sprintf("prompt number %d", p)})
		n := 40
		if p == prompts-1 {
			n = steps
		}
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("call_%d_%d", p, i)
			msgs = append(msgs,
				map[string]any{"role": "assistant", "content": nil, "tool_calls": []map[string]any{{"id": id, "type": "function", "function": map[string]any{"name": "Read", "arguments": "{}"}}}},
				map[string]any{"role": "tool", "tool_call_id": id, "content": "ok"})
		}
	}
	b, _ := json.Marshal(map[string]any{"model": model, "messages": msgs})
	return string(b)
}

// providerOfLast is the provider the newest usage row names.
func providerOfLast(r *rig) string {
	rows := r.rows.All()
	return rows[len(rows)-1].Provider
}

func TestATaskSwitchesAtItsLimitAndTheNextPromptStartsOnTheWatchedModelAgain(t *testing.T) {
	r := switchRig(t, taskRule)
	caller := identity.Caller{ID: "key-a"}
	for _, tc := range []struct {
		name           string
		prompts, steps int
		want           string
	}{
		{"the first request of a task", 1, 0, "free"},
		{"after 98 steps", 1, 98, "free"},
		{"after 99 steps, the 100th request, is the last on the watched model", 1, 99, "free"},
		{"after 100 steps the next request moves", 1, 100, "wire"},
		{"and the task stays moved", 1, 149, "wire"},
		{"the next prompt starts over", 2, 0, "free"},
		{"and its own limit moves it again", 2, 100, "wire"},
	} {
		r.runWith(caller, "/v1/chat/completions", taskBody("free/fm", tc.prompts, tc.steps), nil)
		if got := providerOfLast(r); got != tc.want {
			t.Errorf("%s: went to %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestATaskCountIsPerTaskNotPerKey(t *testing.T) {
	r := switchRig(t, taskRule)
	for i := 0; i < 50; i++ {
		r.runWith(identity.Caller{ID: "key-a"}, "/v1/chat/completions", taskBody("free/fm", 1, 3), nil)
	}
	for i, row := range r.rows.All() {
		if row.Provider != "free" {
			t.Fatalf("task %d went to %q: a count carried across tasks", i+1, row.Provider)
		}
	}
}

func TestATaskThatOpensWithAPlanReminderIsCountedLikeAnyOther(t *testing.T) {
	r := switchRig(t, taskRule)
	body := strings.Replace(taskBody("free/fm", 1, 100), "prompt number 0", "<system-reminder>Plan mode is active.</system-reminder> prompt number 0", 1)
	r.runWith(identity.Caller{ID: "key-a"}, "/v1/chat/completions", body, nil)
	if got := providerOfLast(r); got != "wire" {
		t.Fatalf("went to %q: nothing special-cases a plan any more", got)
	}
}

// A Claude Code request: the tool results ride in a user turn of tool_result
// blocks, beside the reminders the client adds. Both are one task.
func TestAClaudeFormatTaskCountsItsToolTurnsAndIgnoresItsReminders(t *testing.T) {
	r := switchRig(t, `{"toolLoopMode":"off","autoSwitchEnabled":true,"autoSwitchRules":[{"model":"free/fm","target":"wire/short","limit":3}]}`)
	build := func(steps int) string {
		msgs := []map[string]any{{"role": "user", "content": "refactor the parser"}}
		for i := 0; i < steps; i++ {
			id := fmt.Sprintf("toolu_%d", i)
			msgs = append(msgs,
				map[string]any{"role": "assistant", "content": []map[string]any{{"type": "tool_use", "id": id, "name": "Read", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []map[string]any{
					{"type": "tool_result", "tool_use_id": id, "content": "ok"},
					{"type": "text", "text": "<system-reminder>\nThe task tools haven't been used recently.\n</system-reminder>"},
				}})
		}
		b, _ := json.Marshal(map[string]any{"model": "free/fm", "max_tokens": 50, "messages": msgs})
		return string(b)
	}
	for steps, want := range map[int]string{0: "free", 2: "free", 3: "wire", 6: "wire"} {
		r.runWith(identity.Caller{ID: "key-a"}, "/v1/messages", build(steps), nil)
		if got := providerOfLast(r); got != want {
			t.Errorf("%d steps in: went to %q, want %q", steps, got, want)
		}
	}
}

func TestTheSwitcherLeavesTheModelAloneWhenSomethingSaysNo(t *testing.T) {
	bypass := http.Header{}
	bypass.Set(switcher.BypassHeader, "off")
	for name, tc := range map[string]struct {
		row    string
		header http.Header
		model  string
	}{
		"switched off":      {strings.Replace(taskRule, `"autoSwitchEnabled":true`, `"autoSwitchEnabled":false`, 1), nil, "free/fm"},
		"bypass header":     {taskRule, bypass, "free/fm"},
		"another model":     {taskRule, nil, "wire/short"},
		"model equals goal": {`{"toolLoopMode":"off","autoSwitchEnabled":true,"autoSwitchRules":[{"model":"free/fm","target":"free/fm","limit":1}]}`, nil, "free/fm"},
	} {
		r := switchRig(t, tc.row)
		r.runWith(identity.Caller{ID: "key-a"}, "/v1/chat/completions", taskBody(tc.model, 1, 150), tc.header)
		if want := strings.SplitN(tc.model, "/", 2)[0]; providerOfLast(r) != want {
			t.Errorf("%s: went to %q", name, providerOfLast(r))
		}
	}
}

func TestAnInternalCallIsNeverSwitched(t *testing.T) {
	r := switchRig(t, taskRule)
	r.handle(Input{Path: "/v1/chat/completions", Body: []byte(taskBody("free/fm", 1, 150)), Caller: identity.Caller{ID: "key-a"}, RequestID: "rid", Internal: true})
	if got := providerOfLast(r); got != "free" {
		t.Fatalf("an internal call went to %q", got)
	}
}

func TestARestrictedKeyIsNotMovedWhereItMayNotCall(t *testing.T) {
	r := switchRig(t, taskRule)
	key := identity.Caller{ID: "key-r", Restricted: true, Allow: []string{"free/fm"}}
	if out := r.runWith(key, "/v1/chat/completions", taskBody("free/fm", 1, 150), nil); out.Status != 200 {
		t.Fatalf("refused: %d %s", out.Status, out.Body)
	}
	if got := providerOfLast(r); got != "free" {
		t.Fatalf("a restricted key was moved to %q", got)
	}
}

func TestTheSecondModelMayBeACombo(t *testing.T) {
	r := switchRig(t, `{"toolLoopMode":"off","autoSwitchEnabled":true,"autoSwitchRules":[{"model":"free/fm","target":"chain","limit":2}]}`)
	r.p.d.Resolver = &routing.Resolver{Registry: r.p.d.Registry, Snapshot: routing.NewSnapshot(source{
		combos:       []string{"chain"},
		comboMembers: []repository.Combo{{Name: "chain", Models: []string{"wire/short"}}},
	}, nil)}
	r.runWith(identity.Caller{ID: "key-a"}, "/v1/chat/completions", taskBody("free/fm", 1, 2), nil)
	if row := r.rows.All()[0]; row.Provider != "wire" || row.ComboName != "chain" {
		t.Fatalf("%+v", row)
	}
}

func TestAnOperatorRerouteBeatsTheSwitcher(t *testing.T) {
	r := switchRig(t, taskRule)
	req := func() *translate.Request {
		msgs := []translate.Message{{Role: translate.RoleUser, Content: translate.TextPart("go")}}
		for i := 0; i < 120; i++ {
			msgs = append(msgs, translate.Message{Role: translate.RoleAssistant, ToolCalls: []translate.ToolCall{{ID: "c", Name: "Read"}}}, translate.Message{Role: translate.RoleTool, ToolCallID: "c", Content: translate.TextPart("ok")})
		}
		return &translate.Request{Model: "free/fm", Messages: msgs}
	}
	c := &call{p: r.p, in: Input{Caller: identity.Caller{ID: "key-a"}}, req: req()}
	c.rules.Reroute = "wire/short"
	c.autoSwitch(context.Background())
	if c.switchedTo != "" || c.req.Model != "free/fm" {
		t.Fatalf("the switcher acted on a request an operator rule reroutes: %q %q", c.switchedTo, c.req.Model)
	}
	c.rules.Reroute = ""
	c.autoSwitch(context.Background())
	if c.switchedTo != "wire/short" {
		t.Fatalf("the same call, with no reroute, was not switched: %q", c.switchedTo)
	}
}

// comboRigFor serves two combos over the rig's providers: "watched" holds the
// free model and "second" holds the wire model.
func comboRigFor(t *testing.T, row string) *rig {
	t.Helper()
	r := switchRig(t, row)
	r.conn("free", "k2")
	r.p.d.Resolver = &routing.Resolver{Registry: r.p.d.Registry, Snapshot: routing.NewSnapshot(source{
		combos: []string{"watched", "second"},
		comboMembers: []repository.Combo{
			{Name: "watched", Models: []string{"free/fm"}},
			{Name: "second", Models: []string{"wire/short"}},
		},
	}, nil)}
	return r
}

func comboRow(model, target string) string {
	return `{"toolLoopMode":"off","autoSwitchEnabled":true,"autoSwitchRules":[{"model":"` + model + `","target":"` + target + `","limit":100}]}`
}

func TestAComboCanBeWatchedAndTheTaskMovesAtItsLimit(t *testing.T) {
	r := comboRigFor(t, comboRow("watched", "wire/short"))
	for steps, want := range map[int]string{0: "free", 99: "free", 100: "wire", 150: "wire"} {
		r.runWith(identity.Caller{ID: "key-a"}, "/v1/chat/completions", taskBody("watched", 1, steps), nil)
		row := r.rows.All()[len(r.rows.All())-1]
		if row.Provider != want {
			t.Errorf("%d steps in: went to %q, want %q", steps, row.Provider, want)
		}
		if want == "free" && row.ComboName != "watched" {
			t.Errorf("%d steps in: served as combo %q, want the watched combo", steps, row.ComboName)
		}
	}
}

func TestAWatchedComboMayMoveToAnotherCombo(t *testing.T) {
	r := comboRigFor(t, comboRow("watched", "second"))
	r.runWith(identity.Caller{ID: "key-a"}, "/v1/chat/completions", taskBody("watched", 1, 100), nil)
	if row := r.rows.All()[0]; row.Provider != "wire" || row.ComboName != "second" {
		t.Fatalf("%+v", row)
	}
}

// A rule matches the name the client asked for, so a combo and its members are
// watched separately.
func TestAComboRuleAndAMemberRuleDoNotCatchEachOther(t *testing.T) {
	r := comboRigFor(t, comboRow("watched", "wire/short"))
	r.runWith(identity.Caller{ID: "key-a"}, "/v1/chat/completions", taskBody("free/fm", 1, 150), nil)
	if got := providerOfLast(r); got != "free" {
		t.Errorf("a rule on the combo moved a request for its member: %q", got)
	}
	r = comboRigFor(t, comboRow("free/fm", "wire/short"))
	r.runWith(identity.Caller{ID: "key-a"}, "/v1/chat/completions", taskBody("watched", 1, 150), nil)
	if got := providerOfLast(r); got != "free" {
		t.Errorf("a rule on a member moved a request for the combo: %q", got)
	}
}

func TestAKeyThatMayNotCallTheWatchedModelIsRefusedNotServedByTheSecond(t *testing.T) {
	r := switchRig(t, taskRule)
	key := identity.Caller{ID: "key-r", Restricted: true, Allow: []string{"wire/short"}}
	out := r.runWith(key, "/v1/chat/completions", taskBody("free/fm", 1, 150), nil)
	if out.Status != http.StatusForbidden {
		t.Fatalf("%d %s: the key was served by the second model instead of refused", out.Status, out.Body)
	}
	if n := len(r.up.Calls()); n != 0 {
		t.Fatalf("%d upstream calls for a refused request", n)
	}
}

func TestARestrictedKeyAllowedTheComboAndTheTargetIsMoved(t *testing.T) {
	r := comboRigFor(t, comboRow("watched", "wire/short"))
	key := identity.Caller{ID: "key-r", Restricted: true, Allow: []string{"watched", "wire/short"}}
	if out := r.runWith(key, "/v1/chat/completions", taskBody("watched", 1, 100), nil); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if got := providerOfLast(r); got != "wire" {
		t.Fatalf("went to %q", got)
	}
}

// A rule written with the name the client sends fires for it, even when that
// name is an alias that resolves to a different provider and model.
func TestARuleOnAnAliasFiresForARequestThatAsksForIt(t *testing.T) {
	r := switchRig(t, `{"toolLoopMode":"off","autoSwitchEnabled":true,"autoSwitchRules":[{"model":"m","target":"wire/short","limit":100}]}`)
	r.conn(nodeID, "k3")
	r.runWith(identity.Caller{ID: "key-a"}, "/v1/chat/completions", taskBody("m", 1, 100), nil)
	if got := providerOfLast(r); got != "wire" {
		t.Fatalf("a request for the alias went to %q", got)
	}
	r.runWith(identity.Caller{ID: "key-a"}, "/v1/chat/completions", taskBody("m", 1, 5), nil)
	if got := providerOfLast(r); got == "wire" {
		t.Fatalf("a short task for the alias was moved")
	}
}
