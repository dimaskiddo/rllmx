package pipeline

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/llm/stream"
	"github.com/dimaskiddo/rllmx/tests"
)

// settled runs one request with a Settle hook and returns what it was told.
func settled(t *testing.T, r *rig, path, body string) []int64 {
	t.Helper()
	var told []int64
	rec := httptest.NewRecorder()
	open := func(http.Header) (stream.Client, error) { return stream.NewSSE(rec, stream.Options{}) }
	in := Input{Path: path, Body: []byte(body), Caller: identity.Caller{ID: "key-1", Name: "ci"}, RequestID: "rid-1",
		Settle: func(n int64) { told = append(told, n) }}
	r.p.Handle(context.Background(), in, open)
	return told
}

func TestSettleHearsTheTokensTheAnswerUsedExactlyOnce(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	got := settled(t, r, "/v1/chat/completions", `{"model":"forced/fm","messages":[{"role":"user","content":"hi"}]}`)
	if len(got) != 1 || got[0] <= 0 {
		t.Fatalf("%v", got)
	}
}

func TestSettleHearsZeroWhenNoUpstreamWasUsed(t *testing.T) {
	r := newRig(t)
	got := settled(t, r, "/v1/chat/completions", `{"model":"nothing/here","messages":[{"role":"user","content":"hi"}]}`)
	if len(got) != 1 || got[0] != 0 {
		t.Fatalf("%v", got)
	}
}

func TestSettleCountsTheSpendOfAFailedMemberToo(t *testing.T) {
	r := comboRig(t, []string{"forced/fm", "wire/short"},
		tests.Reply{ContentType: "application/json", Body: `{"choices":[]}`},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	got := settled(t, r, "/v1/chat/completions", comboAsk)
	if len(got) != 1 || got[0] != r.last().PromptTokens+r.last().CompletionTokens {
		t.Fatalf("%v vs row %+v", got, r.last())
	}
}
