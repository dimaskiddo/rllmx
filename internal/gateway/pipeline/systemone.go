package pipeline

import (
	"context"
	"net/http"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/gateway/account"
	"github.com/dimaskiddo/rllmx/internal/gateway/combo"
	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/llm/executor/opencode"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/file"
)

// systemOneBodyMax bounds the choice answer.
const systemOneBodyMax = 64 << 10

// chooseSystemOne asks the provider's own choice endpoint, when its data names
// one. asked is false when the provider has none, and the caller falls back to
// the chat question; every failure of a call that was made is no choice.
func (r smartRouter) chooseSystemOne(ctx context.Context, dest destination, state string, models []string) (combo.Choice, bool) {
	so := dest.entry.SystemOne
	if so == nil || so.BaseURL == "" {
		return combo.Choice{}, false
	}
	if r.call.p.d.Executor == nil {
		return combo.Choice{}, true
	}
	extra := make(http.Header, len(so.Headers)+2)
	for k, v := range so.Headers {
		extra.Set(k, v)
	}
	var key string
	if dest.entry.NoAuth {
		// A free lane has no stored account; its stub credential is the word
		// the lane itself sends.
		extra.Set("Authorization", "Bearer public")
	} else {
		if r.call.p.d.Selector == nil {
			return combo.Choice{}, true
		}
		sel, err := r.call.p.d.Selector.Peek(ctx, account.Request{
			Provider: dest.provider, Model: dest.model, RequestedModel: r.call.requested,
			Hold: r.call.hold(dest.provider, dest.model),
		})
		if err != nil {
			return combo.Choice{}, true
		}
		var fail *accountFail
		if key, fail = r.call.keyFor(ctx, sel.Conn); fail != nil {
			return combo.Choice{}, true
		}
	}
	switch dest.entry.Executor {
	case upstream.ExecutorOpenCode, upstream.ExecutorOpenCodeGo, upstream.ExecutorOpenCodeZen:
		extra.Set("x-opencode-session", opencode.SessionID("systemone\x00"+r.call.in.RequestID))
	}
	// The call is the plain POST the data names: a provider's own executor
	// would rewrite it as a chat request to its chat lane.
	entry := dest.entry
	entry.Executor = ""
	rctx, cancel := context.WithTimeout(ctx, smartRouterTimeout)
	defer cancel()
	resp, err := r.call.p.d.Executor.Execute(rctx, executor.Request{
		URL: so.BaseURL, Method: http.MethodPost, Body: systemOneBody(dest.model, state, models),
		Entry: entry, Key: key, Model: dest.model, Extra: extra, NoRedirect: true,
	})
	if err != nil {
		return combo.Choice{}, true
	}
	defer resp.Body.Close()
	if resp.Status < 200 || resp.Status > 299 {
		return combo.Choice{}, true
	}
	choice, err := parseSystemOne(file.ReadUpTo(resp.Body, systemOneBodyMax))
	if err != nil {
		return combo.Choice{}, true
	}
	return choice, true
}

// systemOneQuestion is the System One body: the turn and the question, with a
// null criterion per member so the endpoint judges them by what it knows.
type systemOneQuestion struct {
	Model     string `json:"model"`
	State     string `json:"state"`
	Questions struct {
		Route struct {
			Type         string              `json:"type"`
			Instructions string              `json:"instructions"`
			Criteria     map[string]*float64 `json:"criteria"`
		} `json:"route"`
	} `json:"questions"`
}

// systemOneBody is the choice question: which member fits, scored per member.
func systemOneBody(model, state string, models []string) []byte {
	q := systemOneQuestion{Model: model, State: state}
	q.Questions.Route.Type = "choice"
	q.Questions.Route.Instructions = "Which of these configured models is the most appropriate for this request?"
	q.Questions.Route.Criteria = make(map[string]*float64, len(models))
	for _, m := range models {
		q.Questions.Route.Criteria[m] = nil
	}
	body, _ := codec.Marshal(q)
	return body
}

// parseSystemOne reads the route answer, with or without the wrapper a proxy
// puts around it.
func parseSystemOne(raw []byte) (combo.Choice, error) {
	route := gjson.GetBytes(raw, "answers.route")
	if !route.Exists() {
		route = gjson.GetBytes(raw, "result.answers.route")
	}
	name := route.Get("choice").String()
	if name == "" {
		return combo.Choice{}, combo.ErrNoChoice
	}
	out := combo.Choice{Model: name}
	if c := route.Get("confidence"); c.Type == gjson.Number {
		v := c.Float()
		out.Confidence = &v
	}
	if probs := route.Get("probabilities"); probs.IsObject() {
		out.Probabilities = make(map[string]float64, len(probs.Map()))
		probs.ForEach(func(k, v gjson.Result) bool {
			if v.Type == gjson.Number {
				out.Probabilities[k.String()] = v.Float()
			}
			return true
		})
	}
	return out, nil
}
