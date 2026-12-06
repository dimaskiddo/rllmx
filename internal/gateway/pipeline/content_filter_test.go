package pipeline

import (
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/tests"
)

const (
	filteredEmptyJSON = `{"id":"chatcmpl-abc12345","object":"chat.completion","created":1,"model":"gpt-x","choices":[{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"content_filter"}],"usage":{"prompt_tokens":10,"completion_tokens":0,"total_tokens":10}}`
	filteredPartJSON  = `{"id":"chatcmpl-abc12345","object":"chat.completion","created":1,"model":"gpt-x","choices":[{"index":0,"message":{"role":"assistant","content":"part"},"finish_reason":"content_filter"}],"usage":{"prompt_tokens":10,"completion_tokens":1,"total_tokens":11}}`
)

func filteredChunks(withText bool) []string {
	c := func(delta, tail string) string {
		return `data: {"id":"chatcmpl-abc12345","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":` + delta + tail + `}]}` + "\n\n"
	}
	out := []string{c(`{"role":"assistant"}`, "")}
	if withText {
		out = append(out, c(`{"content":"part"}`, ""))
	}
	return append(out, c(`{}`, `,"finish_reason":"content_filter"`),
		`data: {"id":"chatcmpl-abc12345","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":0,"total_tokens":10}}`+"\n\n",
		"data: [DONE]\n\n")
}

// A filtered answer is a served 200: the client gets the upstream's own finish,
// the row says why the text is missing, and nothing marks the account bad.
func TestAnAnswerAnUpstreamFilteredIsDeliveredAndLoggedAsFiltered(t *testing.T) {
	for name, body := range map[string]string{"empty": filteredEmptyJSON, "partial": filteredPartJSON} {
		r := newRig(t, tests.Reply{ContentType: "application/json", Body: body})
		r.conn(nodeID, "k1")
		out, _ := r.do("/v1/chat/completions", chatBody)
		if out.Status != 200 || gjson.GetBytes(out.Body, "choices.0.finish_reason").String() != "content_filter" {
			t.Fatalf("%s: %d %s", name, out.Status, out.Body)
		}
		if row := r.last(); row.Status != 200 || row.ErrorClass != "content_filter" {
			t.Errorf("%s: row %+v", name, row)
		}
		if recs := r.hlt.all(); len(recs) != 0 && !recs[0].ok {
			t.Errorf("%s: a filtered answer counted against the provider: %+v", name, recs)
		}
	}
}

func TestAnAnswerThatEndedNormallyIsNotMarkedFiltered(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn(nodeID, "k1")
	r.do("/v1/chat/completions", chatBody)
	if row := r.last(); row.ErrorClass != "none" {
		t.Fatalf("%+v", row)
	}
}

func TestAStreamAnUpstreamFilteredEndsWithItsFinishAndTheRowSaysSo(t *testing.T) {
	for name, withText := range map[string]bool{"empty": false, "partial": true} {
		r := newRig(t, tests.Reply{ContentType: "text/event-stream", Chunks: filteredChunks(withText)})
		r.conn(nodeID, "k1")
		out, rec := r.do("/v1/chat/completions", chatStream)
		if !out.Streamed || !strings.Contains(rec.Body.String(), `"finish_reason":"content_filter"`) {
			t.Fatalf("%s: %+v %s", name, out, rec.Body.String())
		}
		if row := r.last(); row.Status != 200 || row.ErrorClass != "content_filter" {
			t.Errorf("%s: row %+v", name, row)
		}
	}
}

// Another member would meet the same filter, so the combo stops here.
func TestAComboDoesNotMoveOnFromAFilteredAnswer(t *testing.T) {
	r := comboRig(t, []string{"forced/fm", "wire/short"},
		tests.Reply{ContentType: "application/json", Body: filteredEmptyJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("forced", "k1")
	r.conn("wire", "k3")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != 200 || gjson.GetBytes(out.Body, "choices.0.finish_reason").String() != "content_filter" {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if calls := len(r.up.Calls()); calls != 1 {
		t.Fatalf("%d upstream calls, want the first member only", calls)
	}
	if row := r.last(); row.Provider != "forced" || row.ErrorClass != "content_filter" {
		t.Fatalf("%+v", row)
	}
}

func TestAFilteredAnswerIsNeverStoredInTheCache(t *testing.T) {
	r := newCacheRig(t, tests.Reply{ContentType: "application/json", Body: filteredPartJSON}, tests.Reply{ContentType: "application/json", Body: filteredPartJSON})
	for range 2 {
		out, _ := r.send(r.use(chatBody))
		if out.Header.Get(CacheHeader) == "hit" {
			t.Fatal("a filtered answer was replayed from the cache")
		}
	}
	if n := len(r.up.Calls()); n != 2 {
		t.Fatalf("the upstream was called %d times, want 2", n)
	}
}

// A provider that only streams is collected into one answer for a client that
// asked for none.
func TestACollectedStreamAnUpstreamFilteredIsDeliveredAndLoggedAsFiltered(t *testing.T) {
	r := comboRig(t, []string{"forced/fm"}, tests.Reply{ContentType: "text/event-stream", Chunks: filteredChunks(false)})
	r.conn("forced", "k1")
	out, _ := r.do("/v1/chat/completions", comboAsk)
	if out.Status != 200 || gjson.GetBytes(out.Body, "choices.0.finish_reason").String() != "content_filter" {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if row := r.last(); row.Status != 200 || row.ErrorClass != "content_filter" {
		t.Fatalf("%+v", row)
	}
}

// A stream with a finish and no text still opens for the client, so it learns
// why the answer is empty instead of getting a 502.
func TestAStreamThatFiltersBeforeAnyTextStillAnswersTheClient(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "text/event-stream", Chunks: []string{
		`data: {"id":"chatcmpl-abc12345","object":"chat.completion.chunk","created":1,"model":"gpt-x","choices":[{"index":0,"delta":{},"finish_reason":"content_filter"}]}` + "\n\n",
		"data: [DONE]\n\n",
	}})
	r.conn(nodeID, "k1")
	out, rec := r.do("/v1/chat/completions", chatStream)
	if out.Status == 502 || !strings.Contains(rec.Body.String()+string(out.Body), "content_filter") {
		t.Fatalf("%+v %s", out, rec.Body.String())
	}
	if row := r.last(); row.ErrorClass != "content_filter" {
		t.Fatalf("%+v", row)
	}
}
