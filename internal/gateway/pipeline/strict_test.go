package pipeline

import (
	"net/http"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/llm/routing"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// secretAsk is text the client sent that no refusal may repeat.
const secretAsk = "SECRETASKMARK"

const (
	strictOnRow  = `{"strictTranslationEnabled":true}`
	strictOffRow = `{"strictTranslationEnabled":false}`
	// A hosted tool rides the OpenAI wire to an OpenAI upstream and is lost on a
	// Gemini one; top_k is lost on the OpenAI writer and is only a hint.
	hostedBody = `{"model":"free/fm","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search_preview"}]}`
	topKBody   = `{"model":"free/fm","max_tokens":9,"messages":[{"role":"user","content":"hi"}],"top_k":5}`
	geminiBody = `{"model":"gem/g-vision","messages":[{"role":"user","content":"` + secretAsk + `"}],"tools":[{"type":"web_search_preview"}]}`
)

var chatPath = "/v1/chat/completions"

func strictRig(t *testing.T, row string) *rig {
	t.Helper()
	r := switchRig(t, row)
	r.conn("gem", "kg")
	return r
}

func TestWithoutStrictModeALostToolIsDroppedAndTheRouteLineSaysSo(t *testing.T) {
	r := strictRig(t, strictOffRow)
	out := r.runWith(identity.Caller{ID: "k"}, chatPath, geminiBody, nil)
	if out.Status == http.StatusBadRequest && strings.Contains(string(out.Body), "cannot carry") {
		t.Fatalf("a request was refused with strict mode off: %s", out.Body)
	}
	if !strings.Contains(strings.Join(r.log.Lines(), "\n"), "DROPPED hosted tools") {
		t.Fatalf("the route line never said what was dropped:\n%s", strings.Join(r.log.Lines(), "\n"))
	}
}

func TestStrictModeRefusesAnAnswerChangingLossAndNeverCallsTheUpstream(t *testing.T) {
	r := strictRig(t, strictOnRow)
	out := r.runWith(identity.Caller{ID: "k"}, chatPath, geminiBody, nil)
	if out.Status != http.StatusBadRequest {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	body := string(out.Body)
	for _, want := range []string{"gem/g-vision", "hosted tools", "cannot carry"} {
		if !strings.Contains(body, want) {
			t.Errorf("the refusal does not say %q: %s", want, body)
		}
	}
	if strings.Contains(body, "web_search_preview") || strings.Contains(body, secretAsk) {
		t.Errorf("the refusal repeats the content: %s", body)
	}
	if n := len(r.up.Calls()); n != 0 {
		t.Fatalf("%d upstream calls for a refused request", n)
	}
}

func TestAHeaderTurnsStrictOnForOneRequestAndNeverOff(t *testing.T) {
	h := func(v string) http.Header { return http.Header{"X-Rllm-Strict": {v}} }

	off := strictRig(t, strictOffRow)
	if out := off.runWith(identity.Caller{ID: "k"}, chatPath, geminiBody, h("on")); out.Status != http.StatusBadRequest {
		t.Errorf("the header did not tighten: %d", out.Status)
	}
	on := strictRig(t, strictOnRow)
	if out := on.runWith(identity.Caller{ID: "k"}, chatPath, geminiBody, h("off")); out.Status != http.StatusBadRequest {
		t.Errorf("a client loosened the operator's setting: %d", out.Status)
	}
}

func TestAHintLossIsReportedAndNeverRefused(t *testing.T) {
	r := strictRig(t, strictOnRow)
	out := r.runWith(identity.Caller{ID: "k"}, "/v1/messages", topKBody, nil)
	if out.Status != http.StatusOK {
		t.Fatalf("a dropped sampling hint refused the request: %d %s", out.Status, out.Body)
	}
	if !strings.Contains(strings.Join(r.log.Lines(), "\n"), "DROPPED top_k") {
		t.Fatalf("the hint was not reported:\n%s", strings.Join(r.log.Lines(), "\n"))
	}
}

func TestStrictModeLeavesAPlainRequestAlone(t *testing.T) {
	r := strictRig(t, strictOnRow)
	plain := `{"model":"free/fm","messages":[{"role":"user","content":"hi"}]}`
	if out := r.runWith(identity.Caller{ID: "k"}, chatPath, plain, nil); out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if strings.Contains(strings.Join(r.log.Lines(), "\n"), "DROPPED") {
		t.Error("a plain request reported a loss")
	}
}

func TestAToolStaysOnItsOwnWireInStrictMode(t *testing.T) {
	r := strictRig(t, strictOnRow)
	if out := r.runWith(identity.Caller{ID: "k"}, chatPath, hostedBody, nil); out.Status != http.StatusOK {
		t.Fatalf("an OpenAI hosted tool sent to an OpenAI upstream was refused: %d %s", out.Status, out.Body)
	}
}

func strictComboRig(t *testing.T, row string, members ...string) *rig {
	t.Helper()
	r := strictRig(t, row)
	r.p.d.Resolver = &routing.Resolver{Registry: r.p.d.Registry, Snapshot: routing.NewSnapshot(source{
		combos:       []string{"mix"},
		comboMembers: []repository.Combo{{Name: "mix", Models: members}},
	}, nil)}
	return r
}

func TestAComboMemberThatCannotCarryTheRequestIsSkippedInStrictMode(t *testing.T) {
	r := strictComboRig(t, strictOnRow, "gem/g-vision", "free/fm")
	body := strings.Replace(hostedBody, "free/fm", "mix", 1)
	out := r.runWith(identity.Caller{ID: "k"}, chatPath, body, nil)
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if got := providerOfLast(r); got != "free" {
		t.Fatalf("the combo was served by %q, want the member that can carry the request", got)
	}
}

func TestAComboWhoseEveryMemberRefusesAnswersWithTheRefusal(t *testing.T) {
	r := strictComboRig(t, strictOnRow, "gem/g-vision")
	body := strings.Replace(hostedBody, "free/fm", "mix", 1)
	out := r.runWith(identity.Caller{ID: "k"}, chatPath, body, nil)
	if out.Status != http.StatusBadRequest || !strings.Contains(string(out.Body), "cannot carry") {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if n := len(r.up.Calls()); n != 0 {
		t.Fatalf("%d upstream calls", n)
	}
}

func TestTheRouterOwnCallsAreNeverStrict(t *testing.T) {
	r := strictRig(t, strictOnRow)
	out := r.handle(Input{Path: chatPath, Body: []byte(geminiBody), Caller: identity.Caller{ID: "k"}, RequestID: "rid", Internal: true})
	if out.Status == http.StatusBadRequest && strings.Contains(string(out.Body), "cannot carry") {
		t.Fatalf("an internal call was refused as strict: %s", out.Body)
	}
}
