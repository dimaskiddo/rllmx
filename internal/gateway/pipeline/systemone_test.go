package pipeline

import (
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/gateway/combo"
	"github.com/dimaskiddo/rllmx/tests"
)

// The choice request names the router model, the turn and every candidate.
func TestASystemOneRequestCarriesTheStateAndCriteria(t *testing.T) {
	body := systemOneBody("jev", "what is this", []string{"forced/fm", "wire/short"})
	if gjson.GetBytes(body, "model").String() != "jev" ||
		gjson.GetBytes(body, "state").String() != "what is this" ||
		gjson.GetBytes(body, "questions.route.type").String() != "choice" {
		t.Fatalf("%s", body)
	}
	for _, m := range []string{"forced/fm", "wire/short"} {
		if !gjson.GetBytes(body, "questions.route.criteria").Get(m).Exists() {
			t.Fatalf("the criteria do not name %s: %s", m, body)
		}
	}
}

// The answer is read with or without the wrapper a proxy adds.
func TestASystemOneAnswerIsParsed(t *testing.T) {
	for name, raw := range map[string]string{
		"bare":     `{"answers":{"route":{"choice":"forced/fm","confidence":0.9,"probabilities":{"forced/fm":0.9,"wire/short":0.1}}}}`,
		"wrapped":  `{"result":{"answers":{"route":{"choice":"forced/fm","confidence":0.9}}}}`,
		"no score": `{"answers":{"route":{"choice":"forced/fm"}}}`,
	} {
		choice, err := parseSystemOne([]byte(raw))
		if err != nil || choice.Model != "forced/fm" {
			t.Fatalf("%s: %v %v", name, choice, err)
		}
		if strings.Contains(name, "wrapped") && choice.Probabilities != nil {
			t.Fatalf("%s: %v", name, choice.Probabilities)
		}
	}
	if _, err := parseSystemOne([]byte(`{"answers":{}}`)); err == nil {
		t.Fatal("an empty answer was accepted")
	}
}

// The smart router asks the provider's own choice endpoint when its data names
// one, and the member it names leads.
func TestASmartComboAsksTheProviderChoiceEndpoint(t *testing.T) {
	r := comboRig(t, []string{"wire/short", "forced/fm"},
		tests.Reply{ContentType: "application/json", Body: `{"answers":{"route":{"choice":"forced/fm","confidence":0.9,"probabilities":{"forced/fm":0.9,"wire/short":0.1}}}}`},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("wire", "k3")
	r.conn("forced", "k1")
	r.conn("oc", "k9")
	r.p.d.Rotation = combo.NewRotation()
	r.p.d.Sticky = combo.NewSticky()
	r.p.d.Settings = tests.Settings{JSON: `{"comboStrategies":{"chain":{"fallbackStrategy":"smart","routerModel":"oc/jev"}}}`}
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	calls := r.up.Calls()
	if len(calls) != 2 {
		t.Fatalf("%d upstream calls", len(calls))
	}
	if calls[0].Path != "/zen/v1/systemone" || calls[0].Header.Get("x-opencode-client") != "desktop" {
		t.Fatalf("the choice call went to %s with %v", calls[0].Path, calls[0].Header)
	}
	if !strings.Contains(string(calls[0].Body), `"state":"hi"`) {
		t.Fatalf("the choice call carries no turn: %s", calls[0].Body)
	}
	if row := r.last(); row.Provider != "forced" || row.Model != "fm" {
		t.Fatalf("the chosen member did not lead: %+v", row)
	}
}

// The free OpenCode lane has no stored account and its executor rewrites a chat
// request: the choice call must still reach the provider's own endpoint, as the
// plain POST its data names.
func TestASmartComboAsksTheFreeLanesChoiceEndpoint(t *testing.T) {
	r := comboRig(t, []string{"wire/short", "forced/fm"},
		tests.Reply{ContentType: "application/json", Body: `{"answers":{"route":{"choice":"forced/fm","confidence":0.9}}}`},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("wire", "k3")
	r.conn("forced", "k1")
	r.p.d.Rotation = combo.NewRotation()
	r.p.d.Sticky = combo.NewSticky()
	r.p.d.Settings = tests.Settings{JSON: `{"comboStrategies":{"chain":{"fallbackStrategy":"smart","routerModel":"ocn/jev"}}}`}
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != http.StatusOK {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	calls := r.up.Calls()
	if len(calls) != 2 {
		t.Fatalf("%d upstream calls", len(calls))
	}
	choice := calls[0]
	if choice.Path != "/zen/v1/systemone" || choice.Header.Get("Authorization") != "Bearer public" ||
		!strings.HasPrefix(choice.Header.Get("x-opencode-session"), "ses_") {
		t.Fatalf("the choice call went to %s with %v", choice.Path, choice.Header)
	}
	if gjson.GetBytes(choice.Body, "questions.route.type").String() != "choice" || gjson.GetBytes(choice.Body, "stream").Exists() {
		t.Fatalf("the choice body was rewritten as a chat request: %s", choice.Body)
	}
	if row := r.last(); row.Provider != "forced" || row.Model != "fm" {
		t.Fatalf("the chosen member did not lead: %+v", row)
	}
}
