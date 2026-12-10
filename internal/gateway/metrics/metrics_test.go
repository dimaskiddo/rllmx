package metrics

import (
	"bytes"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/store/analytics"
)

func fixed() time.Time { return time.Unix(1700000000, 0) }

func record() analytics.Record {
	return analytics.Record{
		Provider: "openai", Model: "gpt-5", ConnectionID: "c1", APIKeyID: "k1", Endpoint: "/v1/chat/completions",
		Status: 200, PromptTokens: 100, CompletionTokens: 50, CostKnown: true, Cost: 0.0125,
		LatencyMs: 1500, TTFBMs: 300,
	}
}

func render(t *testing.T, r *Registry, info Info) string {
	t.Helper()
	var buf bytes.Buffer
	if err := r.Write(&buf, info); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestTheScrapeCarriesEveryFamilyAndEndsWithEOF(t *testing.T) {
	r := New(fixed)
	r.Observe(record())
	out := render(t, r, Info{Version: "1.2.3", Commit: "abc"})
	for _, want := range []string{
		"# TYPE rllmx_requests counter", `rllmx_requests_total{provider="openai",model="gpt-5",connection_id="c1",api_key_id="k1",endpoint="/v1/chat/completions",code="2xx",cached="false"} 1`,
		"# TYPE rllmx_tokens counter", `rllmx_tokens_total{provider="openai",model="gpt-5",connection_id="c1",api_key_id="k1",endpoint="/v1/chat/completions",kind="prompt"} 100`,
		"# TYPE rllmx_cost_usd counter", "rllmx_cost_usd_total{",
		"# TYPE rllmx_request_duration_seconds histogram",
		`rllmx_request_duration_seconds_bucket{provider="openai",model="gpt-5",le="2.5"} 1`,
		`rllmx_request_duration_seconds_bucket{provider="openai",model="gpt-5",le="+Inf"} 1`,
		`rllmx_request_duration_seconds_sum{provider="openai",model="gpt-5"} 1.5`,
		`rllmx_request_duration_seconds_count{provider="openai",model="gpt-5"} 1`,
		"# TYPE rllmx_build info", `rllmx_build_info{version="1.2.3",commit="abc"} 1`,
		"# TYPE process_start_time_seconds gauge",
		"# TYPE go_goroutines gauge",
		"# EOF\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the scrape lacks %q:\n%s", want, out)
		}
	}
	if !strings.HasSuffix(out, "# EOF\n") {
		t.Errorf("the scrape does not end with # EOF")
	}
	for _, name := range Families {
		if !strings.Contains(out, "# TYPE "+name+" ") && !strings.Contains(out, name+"_total") &&
			!strings.Contains(out, name+"_bucket") && !strings.Contains(out, name+" ") {
			t.Errorf("%s writes no line", name)
		}
	}
}

func TestALabelValueIsEscaped(t *testing.T) {
	r := New(fixed)
	rec := record()
	rec.Model = `we"ird\model` + "\n"
	r.Observe(rec)
	out := render(t, r, Info{})
	if !strings.Contains(out, `model="we\"ird\\model\n"`) {
		t.Fatalf("%s", out)
	}
}

func TestAnUnknownCostIsCountedApartFromASpentZero(t *testing.T) {
	r := New(fixed)
	unpriced := record()
	unpriced.CostKnown = false
	r.Observe(unpriced)
	out := render(t, r, Info{})
	if !strings.Contains(out, "rllmx_cost_unknown_requests_total{") || strings.Contains(out, "rllmx_cost_usd_total{") {
		t.Fatalf("%s", out)
	}
}

func TestASeriesPastTheCapFoldsIntoOtherAndKeepsItsProviderAndModel(t *testing.T) {
	r := New(fixed)
	rec := record()
	for i := 0; i <= maxTuples; i++ {
		rec.ConnectionID = "c" + strconv.Itoa(i)
		r.Observe(rec)
	}
	out := render(t, r, Info{})
	if !strings.Contains(out, `connection_id="other",api_key_id="other",endpoint="other"`) {
		t.Fatalf("no folded series:\n%s", tail(out))
	}
	if !strings.Contains(out, "rllmx_metrics_series_folded_total 1") {
		t.Fatalf("the fold was not counted:\n%s", tail(out))
	}
}

func TestInventedModelNamesCannotGrowTheSeriesWithoutEnd(t *testing.T) {
	r := New(fixed)
	rec := record()
	for i := 0; i < maxPairs+500; i++ {
		rec.Provider, rec.Model = "p"+strconv.Itoa(i), "m"+strconv.Itoa(i)
		r.Observe(rec)
	}
	out := render(t, r, Info{})
	if !strings.Contains(out, `provider="other",model="other"`) {
		t.Fatalf("no folded name:\n%s", tail(out))
	}
	r.mu.Lock()
	pairs, hists := len(r.pairs), len(r.latency)
	r.mu.Unlock()
	if pairs > maxPairs || hists > maxPairs+1 {
		t.Fatalf("%d pairs and %d histograms past the cap %d", pairs, hists, maxPairs)
	}
}

func TestTheSinkBoundsALabelBeforeItIsCounted(t *testing.T) {
	reg := New(fixed)
	s := Sink{Next: &countingSink{}, Reg: reg}
	rec := record()
	rec.Model = strings.Repeat("x", 1<<20)
	s.Enqueue(rec)
	if out := render(t, reg, Info{}); len(out) > 64<<10 {
		t.Fatalf("a megabyte model name reached the scrape: %d bytes", len(out))
	}
}

// tail shortens a huge scrape to its last few hundred bytes for a failure.
func tail(s string) string {
	if len(s) < 400 {
		return s
	}
	return "…" + s[len(s)-400:]
}

func TestTheInfoFamiliesNameKeysAndAccountsButNeverAKeyValue(t *testing.T) {
	r := New(fixed)
	out := render(t, r, Info{
		Keys:     []KeyInfo{{ID: "k1", Name: "laptop", User: "dimas"}},
		Accounts: []AccountInfo{{ID: "c1", Provider: "openai", Name: "ops@example.com"}},
		Inflight: []Active{{Provider: "openai", Model: "gpt-5", Connection: "c1", Count: 2}},
	})
	for _, want := range []string{
		`rllmx_api_key_info{api_key_id="k1",api_key_name="laptop",user="dimas"} 1`,
		`rllmx_account_info{connection_id="c1",provider="openai",account_name="ops@example.com"} 1`,
		`rllmx_inflight_requests{provider="openai",model="gpt-5",connection_id="c1"} 2`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the scrape lacks %q", want)
		}
	}
	if strings.Contains(out, "sk-") {
		t.Error("a key value reached the scrape")
	}
}

func TestEverySumAgreesWithTheRecordsItCounted(t *testing.T) {
	r := New(fixed)
	recs := []analytics.Record{record(), record(), record()}
	recs[2].Provider, recs[2].Model = "anthropic", "claude"
	r.Observe(recs[0])
	r.Observe(recs[1])
	r.Observe(recs[2])
	out := render(t, r, Info{})
	sum := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "rllmx_requests_total{") {
			sum += int(lastField(line))
		}
	}
	if sum != len(recs) {
		t.Fatalf("the series sum to %d, not %d", sum, len(recs))
	}
}

// lastField is the sample value at the end of a line.
func lastField(line string) int64 {
	fields := strings.Fields(line)
	n, _ := strconv.ParseInt(fields[len(fields)-1], 10, 64)
	return n
}

func TestObserveAndWriteRunTogetherWithoutARace(t *testing.T) {
	r := New(fixed)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				r.Observe(record())
			}
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			var buf bytes.Buffer
			_ = r.Write(&buf, Info{})
		}()
	}
	wg.Wait()
}

// countingSink stands in for the analytics writer.
type countingSink struct{ got int }

func (c *countingSink) Enqueue(analytics.Record) bool { c.got++; return true }

func TestTheSinkRecordsAndForwardsTheSameRecord(t *testing.T) {
	next := &countingSink{}
	reg := New(fixed)
	s := Sink{Next: next, Reg: reg}
	if !s.Enqueue(record()) || next.got != 1 {
		t.Fatalf("the record was not forwarded: %+v", next)
	}
	if !strings.Contains(render(t, reg, Info{}), "rllmx_requests_total{") {
		t.Fatal("the record was not counted")
	}
}

func TestTheCacheCountersWriteEveryCombinationAndBoundTheLabels(t *testing.T) {
	r := New(nil)
	r.Lookup("exact", "hit")
	r.Lookup("exact", "hit")
	r.Lookup("semantic", "miss")
	r.Lookup("nonsense", "hit")
	r.Lookup("exact", "invented")
	r.Similarity(0.93)
	r.Similarity(0.99)
	r.Similarity(1.5)
	r.Similarity(-1)
	var b strings.Builder
	if err := r.Write(&b, Info{}); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		`rllmx_cache_lookups_total{layer="exact",result="hit"} 2`,
		`rllmx_cache_lookups_total{layer="exact",result="miss"} 0`,
		`rllmx_cache_lookups_total{layer="exact",result="bypass"} 0`,
		`rllmx_cache_lookups_total{layer="semantic",result="miss"} 1`,
		`rllmx_cache_lookups_total{layer="semantic",result="hit"} 0`,
		`rllmx_cache_similarity_bucket{le="0.92"} 0`,
		`rllmx_cache_similarity_bucket{le="0.94"} 1`,
		`rllmx_cache_similarity_bucket{le="0.99"} 2`,
		`rllmx_cache_similarity_bucket{le="+Inf"} 2`,
		`rllmx_cache_similarity_count 2`,
		`# TYPE rllmx_cache_similarity histogram`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the scrape lacks %q", want)
		}
	}
	for _, bad := range []string{"nonsense", "invented"} {
		if strings.Contains(out, bad) {
			t.Errorf("a label outside the fixed set reached the scrape: %s", bad)
		}
	}
	if n := strings.Count(out, "rllmx_cache_lookups_total{"); n != 6 {
		t.Errorf("%d lookup series, want 6", n)
	}
	var nilReg *Registry
	nilReg.Lookup("exact", "hit")
	nilReg.Similarity(0.9)
}

func TestAdmissionFamiliesAreWrittenAtZeroAndCountOnlyKnownLabels(t *testing.T) {
	r := New(nil)
	var b strings.Builder
	if err := r.Write(&b, Info{Queued: 3}); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		`rllmx_admission_rejections_total{scope="ip",reason="rpm"} 0`,
		`rllmx_admission_rejections_total{scope="key",reason="queue_timeout"} 0`,
		`rllmx_admission_queue_wait_seconds_count 0`,
		"rllmx_admission_queued 3",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	r.Admission("key", "queue_full")
	r.Admission("key", "queue_full")
	r.Admission("ip", "not-a-reason")
	r.Admission("someone's key id", "rpm")
	r.AdmissionWait(0.2)
	r.AdmissionWait(40)
	b.Reset()
	_ = r.Write(&b, Info{})
	out = b.String()
	for _, want := range []string{
		`rllmx_admission_rejections_total{scope="key",reason="queue_full"} 2`,
		`rllmx_admission_queue_wait_seconds_bucket{le="0.25"} 1`,
		`rllmx_admission_queue_wait_seconds_bucket{le="+Inf"} 2`,
		`rllmx_admission_queue_wait_seconds_count 2`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "someone") || strings.Contains(out, "not-a-reason") {
		t.Fatal("an invented label reached the output")
	}
	var nilReg *Registry
	nilReg.Admission("key", "rpm")
	nilReg.AdmissionWait(1)
}

func TestAValueOnABoundFallsInThatBucketAndOnePastItInTheNext(t *testing.T) {
	bounds := []float64{0.25, 0.5, 1}
	for v, want := range map[float64]int{0: 0, 0.25: 0, 0.2501: 1, 0.5: 1, 1: 2, 1.0001: 3, 1e9: 3} {
		if got := slot(bounds, v); got != want {
			t.Errorf("slot(%v) = %d, want %d", v, got, want)
		}
	}
}
