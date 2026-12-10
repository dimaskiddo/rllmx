package pipeline

import (
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/gateway/health"
	"github.com/dimaskiddo/rllmx/tests"
)

func TestAServedAnswerRecordsASuccess(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn(nodeID, "k1")
	r.do("/v1/chat/completions", chatBody)
	recs := r.hlt.all()
	if len(recs) != 1 {
		t.Fatalf("%d outcomes recorded, want 1: %+v", len(recs), recs)
	}
	if !recs[0].ok || recs[0].provider != nodeID || recs[0].model != "gpt-x" {
		t.Fatalf("%+v", recs[0])
	}
}

func TestOnlyAFailureThatMovesTheRequestOnCountsAgainstTheProvider(t *testing.T) {
	r := newRig(t,
		tests.Reply{Status: 500, ContentType: "application/json", Body: `{"error":{"message":"down"}}`},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn(nodeID, "k1")
	r.conn(nodeID, "k2")
	if out, _ := r.do("/v1/chat/completions", chatBody); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	recs := r.hlt.all()
	if len(recs) != 2 || recs[0].ok || !recs[1].ok || recs[0].model != "gpt-x" {
		t.Fatalf("%+v", recs)
	}
}

func TestARequestScopedAnswerRecordsNothing(t *testing.T) {
	r := newRig(t, tests.Reply{Status: 400, ContentType: "application/json", Body: `{"error":{"message":"bad"}}`})
	r.conn(nodeID, "k1")
	out, _ := r.do("/v1/chat/completions", chatBody)
	if out.Status != 400 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if recs := r.hlt.all(); len(recs) != 0 {
		t.Fatalf("a client mistake counted against the provider: %+v", recs)
	}
}

func TestAnEmptyAnswerRecordsNothing(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: `{"choices":[]}`})
	r.conn(nodeID, "k1")
	r.do("/v1/chat/completions", chatBody)
	if recs := r.hlt.all(); len(recs) != 0 {
		t.Fatalf("an empty answer counted against the provider: %+v", recs)
	}
}

// A 403 that is one client's own refusal is request-scoped: the breaker never
// hears of it, however often it repeats.
func TestARequestScopedRefusalNeverTripsTheBreaker(t *testing.T) {
	r := newRig(t, tests.Reply{Status: 400, ContentType: "application/json", Body: `{"error":{"message":"context length exceeded"}}`})
	r.conn(nodeID, "k1")
	tr := health.NewTracker(nil)
	r.p.d.Health = tr
	for range 8 {
		if out, _ := r.do("/v1/chat/completions", chatBody); out.Status != 400 {
			t.Fatalf("%d %s", out.Status, out.Body)
		}
	}
	if tr.Open(nodeID, "gpt-x") || len(tr.Breakers()) != 0 {
		t.Fatalf("a 400 opened a breaker: %+v", tr.Breakers())
	}
}

// Five upstream failures on one model open that model's breaker, and the next
// combo walk tries the provider's other model first.
func TestAFailingModelSitsOutWhileTheProvidersOtherModelServes(t *testing.T) {
	r := comboRig(t, []string{"forced/fm", "forced/fm2"},
		tests.Reply{ContentType: "text/event-stream", Chunks: sseChunks()})
	r.conn("forced", "k1")
	tr := health.NewTracker(nil)
	r.p.d.Health = tr
	for range 5 {
		tr.Record("forced", "fm", false, 0)
	}
	if out, _ := r.do("/v1/chat/completions", comboAsk); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	calls := r.up.Calls()
	if len(calls) != 1 || gjson.GetBytes(calls[0].Body, "model").String() != "fm2" {
		t.Fatalf("the open model was tried first: %d calls, first %s", len(calls), calls[0].Body)
	}
	if tr.Open("forced", "fm2") {
		t.Fatal("the model that served is turned away")
	}
}
