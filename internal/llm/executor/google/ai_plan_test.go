package google

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/tests"
)

const planGemini = `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":9}}`

const planStream = `data: {"event_type":"step.start","index":0,"step":{"type":"model_output","content":[{"type":"text","text":"hello"}]}}` + "\n\n" +
	`data: {"event_type":"step.stop","index":0}` + "\n\n" +
	`data: {"event_type":"interaction.completed","interaction":{"status":"completed","usage":{"total_tokens":3}}}` + "\n\n"

func planRun(t *testing.T, replies ...tests.Reply) (*AIPlan, *tests.Upstream, executor.Request, *[]time.Duration) {
	t.Helper()
	up := tests.NewUpstream(t, replies...)
	var waits []time.Duration
	a := &AIPlan{Default: &executor.Default{Client: http.DefaultClient, Sleep: tests.InstantSleep(&waits)}, Placeholders: testPlaceholders, HeadWait: 200 * time.Millisecond,
		Now: func() time.Time { return time.Unix(1_700_000_000, 0) }}
	req := executor.Request{
		URL: up.URL + "/v1beta/ignored:streamGenerateContent", Body: []byte(planGemini), Key: "PLAN-TOKEN", Model: "models/gemini-4-hydrogen", Stream: false,
		Auth:  &upstream.Auth{Scheme: upstream.SchemeBearer, Header: "Authorization"},
		Entry: upstream.Entry{Transport: upstream.Transport{BaseURL: up.URL + "/v1beta"}},
	}
	return a, up, req, &waits
}

func planDo(t *testing.T, a *AIPlan, req executor.Request) (executor.Response, string) {
	t.Helper()
	resp, err := a.Execute(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp, string(raw)
}

func sseReply(body string) tests.Reply {
	return tests.Reply{ContentType: "text/event-stream", Body: body}
}

func TestACallGoesToTheInteractionsRouteAsAStatelessStreamAndComesBackAsGemini(t *testing.T) {
	a, up, req, _ := planRun(t, sseReply(planStream))
	resp, raw := planDo(t, a, req)
	call := up.Calls()[0]
	if call.Path != "/v1beta/interactions:createPerUserQuota" || call.Query != "" || call.Header.Get("Authorization") != "Bearer PLAN-TOKEN" || call.Header.Get("Accept") != "text/event-stream" {
		t.Fatalf("%s?%s %v", call.Path, call.Query, call.Header)
	}
	body := gjson.ParseBytes(call.Body)
	if body.Get("model").String() != "gemini-4-hydrogen" || body.Get("store").Bool() || !body.Get("stream").Bool() || body.Get("input.0.content.0.text").String() != "hi" || body.Get("generation_config.max_output_tokens").Int() != 9 {
		t.Fatalf("%s", call.Body)
	}
	if resp.Status != 200 || !executor.IsEventStream(resp.Header) || !strings.Contains(raw, `"text":"hello"`) || !strings.Contains(raw, `"finishReason":"STOP"`) {
		t.Fatalf("%d %v %s", resp.Status, resp.Header, raw)
	}
}

// The plan is billed to the account that signed in, so no client header may add
// a key, a project or a proof, or replace the bearer.
func TestNoHeaderThatCouldChangeWhoIsBilledIsEverSent(t *testing.T) {
	a, up, req, _ := planRun(t, sseReply(planStream))
	req.Overrides = map[string]string{"x-goog-api-key": "KEY", "X-Goog-User-Project": "p", "DPoP": "proof", "authorization": "Bearer OTHER", "X-Custom": "kept"}
	req.Extra = http.Header{"X-Goog-Api-Key": {"KEY"}, "X-Other": {"kept"}}
	planDo(t, a, req)
	h := up.Calls()[0].Header
	for _, name := range []string{"X-Goog-Api-Key", "X-Goog-User-Project", "Dpop"} {
		if h.Get(name) != "" {
			t.Errorf("%s was sent: %q", name, h.Get(name))
		}
	}
	if h.Get("Authorization") != "Bearer PLAN-TOKEN" || h.Get("X-Custom") != "kept" || h.Get("X-Other") != "kept" {
		t.Fatalf("%v", h)
	}
	// The caller's own maps were not written to.
	if req.Overrides["DPoP"] == "" || req.Extra.Get("X-Goog-Api-Key") == "" {
		t.Fatal("the caller's headers were edited")
	}
}

func TestACallWithNoKeyIsRefusedBeforeAnythingIsSent(t *testing.T) {
	a, up, req, _ := planRun(t, sseReply(planStream))
	req.Key = ""
	if _, err := a.Execute(context.Background(), req); err != executor.ErrNoCredential || len(up.Calls()) != 0 {
		t.Fatalf("%v %d", err, len(up.Calls()))
	}
}

func TestAnErrorEventBeforeAnyOutputIsAnHTTPErrorOfItsOwnStatus(t *testing.T) {
	a, _, req, _ := planRun(t, sseReply(`data: {"event_type":"error","error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"slow"}}`+"\n\n"))
	resp, raw := planDo(t, a, req)
	if resp.Status != 429 || !strings.Contains(gjson.Get(raw, "error.message").String(), "slow") || executor.IsEventStream(resp.Header) {
		t.Fatalf("%d %v %s", resp.Status, resp.Header, raw)
	}
}

// An error event inside a 200 is read the way the same refusal over HTTP is, so
// a plan that lacks the model is a 400 and a monthly allowance says when it ends.
func TestAnErrorEventBeforeAnyOutputIsClassifiedLikeTheSameRefusalOverHTTP(t *testing.T) {
	event := func(status, message, details string) tests.Reply {
		return sseReply(`data: {"event_type":"error","error":{"code":429,"status":"` + status + `","message":"` + message + `","details":[` + details + `]}}` + "\n\n")
	}
	a, _, req, _ := planRun(t, event("RESOURCE_EXHAUSTED", "You have reached your monthly allowance", `{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"86400s"}`))
	resp, raw := planDo(t, a, req)
	if resp.Status != 429 || gjson.Get(raw, "error.resets_in_seconds").Int() != 86400 {
		t.Fatalf("allowance: %d %s", resp.Status, raw)
	}
	a, _, req, _ = planRun(t, event("RESOURCE_EXHAUSTED", "Quota exceeded", `{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"GenerateRequestsPerMinute","quotaValue":"0"}]}`))
	resp, raw = planDo(t, a, req)
	if resp.Status != 400 || gjson.Get(raw, "error.code").Int() != 400 {
		t.Fatalf("a plan that lacks the model: %d %s", resp.Status, raw)
	}
}

// The head is read as bytes arrive, so an event cut across reads is still seen,
// and a last event with no newline after it is not lost.
func TestAnErrorEventCutAcrossReadsOrLeftWithoutANewlineIsStillSeen(t *testing.T) {
	line := `data: {"event_type":"error","error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"slow"}}`
	for name, chunks := range map[string][]string{
		"cut in two":      {line[:30], line[30:] + "\n\n"},
		"after a comment": {": ping\n\n", line + "\n\n"},
		"no newline":      {line},
	} {
		a, _, req, _ := planRun(t, tests.Reply{ContentType: "text/event-stream", Chunks: chunks})
		resp, raw := planDo(t, a, req)
		if resp.Status != 429 || !strings.Contains(raw, "slow") {
			t.Errorf("%s: %d %s", name, resp.Status, raw)
		}
	}
}

func TestAStreamThatIsStillThinkingIsHandedOverAfterTheHeadWait(t *testing.T) {
	a, _, req, _ := planRun(t, tests.Reply{ContentType: "text/event-stream", Chunks: []string{`data: {"event_type":"interaction.created"}` + "\n\n"}, ThenSilent: true})
	a.HeadWait = 50 * time.Millisecond
	resp, err := a.Execute(context.Background(), req)
	if err != nil || resp.Status != 200 || !executor.IsEventStream(resp.Header) {
		t.Fatalf("%v %+v", err, resp)
	}
	_ = resp.Body.Close()
}

func TestThePlanUserStillBeingEnabledIsWaitedForThenGivenUpOn(t *testing.T) {
	prov := tests.Reply{Status: 403, ContentType: "application/json", Body: `{"error":{"code":403,"message":"Propagation of the new permission may take a few minutes."}}`}
	a, up, req, waits := planRun(t, prov, prov, sseReply(planStream))
	resp, _ := planDo(t, a, req)
	if resp.Status != 200 || len(up.Calls()) != 3 || len(*waits) != 2 || (*waits)[0] != 2*time.Second || (*waits)[1] != 4*time.Second {
		t.Fatalf("%d after %d calls, waits %v", resp.Status, len(up.Calls()), *waits)
	}
	a, up, req, waits = planRun(t, prov)
	resp, raw := planDo(t, a, req)
	if resp.Status != 503 || len(up.Calls()) != 5 || len(*waits) != 4 || !strings.Contains(gjson.Get(raw, "error.message").String(), "still enabling") {
		t.Fatalf("%d after %d calls, waits %v: %s", resp.Status, len(up.Calls()), *waits, raw)
	}
}

func TestAnotherRefusalIsNotRetriedAndIsExplained(t *testing.T) {
	a, up, req, _ := planRun(t, tests.Reply{Status: 403, ContentType: "application/json", Body: `{"error":{"code":403,"message":"Permission denied"}}`})
	resp, raw := planDo(t, a, req)
	if resp.Status != 403 || len(up.Calls()) != 1 || !strings.Contains(gjson.Get(raw, "error.message").String(), "eligible") {
		t.Fatalf("%d after %d calls: %s", resp.Status, len(up.Calls()), raw)
	}
}

func TestTheAllowanceAndTheMissingModelAreToldApart(t *testing.T) {
	a, _, req, _ := planRun(t, tests.Reply{Status: 429, ContentType: "application/json", Header: map[string]string{"Retry-After": "7200"},
		Body: `{"error":{"code":429,"message":"You have reached your monthly allowance"}}`})
	resp, raw := planDo(t, a, req)
	if resp.Status != 429 || gjson.Get(raw, "error.resets_in_seconds").Int() != 7200 {
		t.Fatalf("%d %s", resp.Status, raw)
	}
	a, _, req, _ = planRun(t, tests.Reply{Status: 429, ContentType: "application/json", Body: `{"error":{"code":429,"message":"Please upgrade your tier"}}`})
	if resp, raw = planDo(t, a, req); resp.Status != 400 {
		t.Fatalf("%d %s", resp.Status, raw)
	}
}

func TestAServerFaultIsRetriedByTheCommonTableBeforeItIsReported(t *testing.T) {
	a, up, req, waits := planRun(t, tests.Reply{Status: 503, Body: `{"error":{"message":"down"}}`}, sseReply(planStream))
	req.Entry.Transport.Retry = map[int]upstream.Retry{503: {Attempts: 2, DelayMs: 2000}}
	resp, _ := planDo(t, a, req)
	if resp.Status != 200 || len(up.Calls()) != 2 || len(*waits) != 1 || (*waits)[0] != 2*time.Second {
		t.Fatalf("%d after %d calls, waits %v", resp.Status, len(up.Calls()), *waits)
	}
}
