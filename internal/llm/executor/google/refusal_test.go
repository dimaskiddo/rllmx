package google

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/tests"
)

var t0 = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func TestAFingerprintIgnoresTheIdsAThrowawayRetryChangesAndNothingElse(t *testing.T) {
	a := []byte(`{"project":"p1","requestId":"r1","model":"m","request":{"sessionId":"s1","contents":[{"role":"user","parts":[{"text":"hi"}]}],"systemInstruction":{"parts":[{"text":"sys"}]},"generationConfig":{"temperature":1}}}`)
	b := []byte(`{"project":"p2","requestId":"r2","model":"m","request":{"sessionId":"s2","contents":[{"role":"user","parts":[{"text":"hi"}]}],"systemInstruction":{"parts":[{"text":"sys"}]},"generationConfig":{"temperature":1}}}`)
	if Fingerprint("acct", a) != Fingerprint("acct", b) {
		t.Fatal("a retry of one body mapped to another key")
	}
	for name, other := range map[string][]byte{
		"model":   []byte(strings.Replace(string(a), `"model":"m"`, `"model":"n"`, 1)),
		"content": []byte(strings.Replace(string(a), `"hi"`, `"ho"`, 1)),
		"system":  []byte(strings.Replace(string(a), `"sys"`, `"sis"`, 1)),
		"config":  []byte(strings.Replace(string(a), `"temperature":1`, `"temperature":2`, 1)),
	} {
		if Fingerprint("acct", a) == Fingerprint("acct", other) {
			t.Errorf("a different %s shares the key", name)
		}
	}
	if Fingerprint("acct", a) == Fingerprint("other", a) {
		t.Error("two accounts share a key")
	}
	if Fingerprint("a", []byte(`{"model":"bc"}`)) == Fingerprint("ab", []byte(`{"model":"c"}`)) {
		t.Error("the parts are not delimited")
	}
}

func TestABlockFollowsTheHintOtherwiseStartsAtTwoMinutesAndDoublesWithinTheHour(t *testing.T) {
	r := NewRefusals()
	r.Remember("k", 0, t0)
	if left, strikes, ok := r.Active("k", t0); !ok || left != 2*time.Minute || strikes != 1 {
		t.Fatalf("first: %v %d %v", left, strikes, ok)
	}
	later := t0.Add(2*time.Minute + time.Second)
	if _, _, ok := r.Active("k", later); ok {
		t.Fatal("a block outlived its time")
	}
	r.Remember("k", 0, later)
	if left, strikes, _ := r.Active("k", later); left != 4*time.Minute || strikes != 2 {
		t.Fatalf("second: %v %d", left, strikes)
	}
	r.Remember("hinted", 45*time.Second, t0)
	if left, _, _ := r.Active("hinted", t0); left != 45*time.Second {
		t.Fatalf("the provider's hint was ignored: %v", left)
	}
	r.Remember("long", 3*time.Hour, t0)
	if left, _, _ := r.Active("long", t0); left != 30*time.Minute {
		t.Fatalf("a hint was not capped: %v", left)
	}
	for i := range 20 {
		r.Remember("climb", 0, t0.Add(time.Duration(i)*40*time.Minute))
	}
	if left, _, _ := r.Active("climb", t0.Add(19*40*time.Minute)); left != 30*time.Minute {
		t.Fatalf("doubling is not capped at thirty minutes: %v", left)
	}
	r.Remember("old", 0, t0)
	r.Remember("old", 0, t0.Add(5*time.Hour))
	if _, strikes, _ := r.Active("old", t0.Add(5*time.Hour)); strikes != 1 {
		t.Fatalf("a repeat after the window counted as a run: %d", strikes)
	}
}

func TestTheMemoryIsBoundedAndDropsTheOldestAndIsNilSafe(t *testing.T) {
	r := NewRefusals()
	for i := range refusalEntries + 50 {
		r.Remember(fmt.Sprintf("k%d", i), 0, t0)
	}
	if len(r.seen) > refusalEntries {
		t.Fatalf("%d entries kept", len(r.seen))
	}
	if _, _, ok := r.Active("k0", t0); ok {
		t.Error("the oldest entry survived the bound")
	}
	if _, _, ok := r.Active(fmt.Sprintf("k%d", refusalEntries+49), t0); !ok {
		t.Error("the newest entry was dropped")
	}
	var none *Refusals
	none.Remember("x", 0, t0)
	if _, _, ok := none.Active("x", t0); ok {
		t.Error("a nil memory blocked a request")
	}
	if _, _, ok := r.Active("", t0); ok {
		t.Error("an empty key blocked a request")
	}
}

func agRun(t *testing.T, replies ...tests.Reply) (*CloudCode, *tests.Upstream, executor.Request) {
	t.Helper()
	c, up, req := rejectionRun(t, withSystem, "claude-opus-5-5", replies...)
	c.Refused = NewRefusals()
	return c, up, req
}

func TestAnIdenticalResendAfterARefusalIsAnsweredWithoutReachingTheProvider(t *testing.T) {
	c, up, req := agRun(t, tests.Reply{Status: 429, Body: bareExhausted})
	if resp, _ := ccDo(t, c, req); resp.Status != 400 {
		t.Fatalf("first: %d", resp.Status)
	}
	calls := len(up.Calls())
	resp, body := ccDo(t, c, req)
	if len(up.Calls()) != calls {
		t.Fatalf("the re-send reached the provider: %d calls after %d", len(up.Calls()), calls)
	}
	if resp.Status != 400 || !strings.Contains(body, refusalMarker) || !strings.Contains(body, "not your quota") || strings.Contains(strings.ToLower(body), "rate limit") {
		t.Fatalf("a local replay must read as the request-scoped refusal: %d %s", resp.Status, body)
	}
	if e := executor.ParseError(resp.Status, []byte(body)); !strings.Contains(e.Message, "not your quota") {
		t.Fatalf("the pipeline would not read it: %+v", e)
	}
	other := req
	other.Body = []byte(strings.Replace(withSystem, `"hi"`, `"different"`, 1))
	if _, err := c.Execute(t.Context(), other); err != nil || len(up.Calls()) == calls {
		t.Fatalf("a different body was blocked: %d calls, %v", len(up.Calls()), err)
	}
}

func TestAReplayIsNeverMistakenForTheProvidersOwnAnswer(t *testing.T) {
	body, retry := replayBody(90*time.Second, 2)
	if !strings.Contains(string(body), refusalMarker) || strings.Contains(refusedPrompt, refusalMarker) {
		t.Fatal("a replay must carry the marker and the provider's own answer must not")
	}
	if retry != "90" || gjson.GetBytes(body, "error.status").String() != "INVALID_ARGUMENT" || gjson.GetBytes(body, "error.code").Int() != 400 {
		t.Fatalf("%s %s", retry, body)
	}
	if _, retry := replayBody(1, 1); retry != "1" {
		t.Fatalf("a sub-second block rounds up: %s", retry)
	}
}

func TestOnlyTheBudgetOf429sIsSpentAcrossTheInPlaceRetriesAndTheMovedSystemRetry(t *testing.T) {
	hint := map[string]string{"Retry-After": "1"}
	real := `{"error":{"status":"RESOURCE_EXHAUSTED","message":"quota","details":[{"@type":"x"}]}}`
	for budget, want := range map[int]int{0: 2, 1: 1, 3: 3, 99: settings.Antigravity429Max} {
		replies := make([]tests.Reply, 20)
		for i := range replies {
			replies[i] = tests.Reply{Status: 429, Body: real, Header: hint}
		}
		c, up, req := agRun(t, replies...)
		c.Budget429 = budget
		ccDo(t, c, req)
		if want > retryTries+1 {
			want = retryTries + 1
		}
		if got := len(up.Calls()); got != want {
			t.Errorf("budget %d: %d calls, want %d", budget, got, want)
		}
	}
}

func TestARefusedPromptAndItsMovedRetryShareOneBudget(t *testing.T) {
	c, up, req := agRun(t, tests.Reply{Status: 429, Body: bareExhausted}, tests.Reply{Status: 429, Body: bareExhausted})
	if resp, _ := ccDo(t, c, req); resp.Status != 400 || len(up.Calls()) != 2 {
		t.Fatalf("%d after %d calls", resp.Status, len(up.Calls()))
	}
	moved := req
	moved.Body, _ = moveSystem(req.Body)
	calls := len(up.Calls())
	ccDo(t, c, moved)
	if len(up.Calls()) != calls {
		t.Fatal("the moved shape of a refused body was sent again")
	}
}

func TestAStreamThatNeverSpeaksIsA504AndOneThatClosesFirstIsA502(t *testing.T) {
	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		status  int
	}{
		"silent": {func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}, 504},
		"closed": {func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
		}, 502},
		"blank then quiet": {func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			_, _ = w.Write([]byte("\n\n"))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}, 504},
		"blank then closed": {func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			_, _ = w.Write([]byte("\n"))
		}, 502},
	} {
		srv := httptest.NewServer(tc.handler)
		c := &CloudCode{Default: &executor.Default{Client: srv.Client()}, Antigravity: true, FirstEvent: 80 * time.Millisecond}
		req := executor.Request{
			URL: srv.URL + "/v1internal", Body: []byte(envelope), Key: "TOK", Model: "claude-opus-5-5", Stream: true,
			Account: tests.Account(map[string]string{"projectId": "my-proj-123"}),
			Auth:    &upstream.Auth{Scheme: upstream.SchemeBearer, Header: "Authorization"},
		}
		resp, err := c.Execute(t.Context(), req)
		srv.CloseClientConnections()
		srv.Close()
		if err != nil || resp.Status != tc.status {
			t.Errorf("%s: %d %v", name, resp.Status, err)
		}
	}
}

func TestAStreamThatSpeaksIsPassedOnWholeAndAGeminiCLIStreamIsNeverWaitedOn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"a\":1}\n\ndata: {\"b\":2}\n\n")
	}))
	defer srv.Close()
	for _, ag := range []bool{true, false} {
		c := &CloudCode{Default: &executor.Default{Client: srv.Client()}, Antigravity: ag, FirstEvent: time.Second}
		req := executor.Request{
			URL: srv.URL + "/v1internal", Body: []byte(envelope), Key: "TOK", Model: "claude-opus-5-5", Stream: true,
			Account: tests.Account(map[string]string{"projectId": "my-proj-123"}),
			Auth:    &upstream.Auth{Scheme: upstream.SchemeBearer, Header: "Authorization"},
		}
		resp, err := c.Execute(t.Context(), req)
		if err != nil || resp.Status != 200 {
			t.Fatalf("%v %d", err, resp.Status)
		}
		got, _ := io.ReadAll(resp.Body)
		if string(got) != "data: {\"a\":1}\n\ndata: {\"b\":2}\n\n" {
			t.Errorf("antigravity=%v: the stream lost bytes: %q", ag, got)
		}
	}
}
