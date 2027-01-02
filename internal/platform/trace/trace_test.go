package trace

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

var allowed = []string{"rllmx.provider", "rllmx.model", "rllmx.attempt", "rllmx.stream"}

func newTest(t *testing.T, ratio float64) (*Tracer, *tracetest.InMemoryExporter) {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	tr, err := New(Options{SampleRatio: ratio, ServiceName: "rllmx", Allowed: allowed, Exporter: exp})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Shutdown(context.Background()) })
	return tr, exp
}

func flush(t *testing.T, tr *Tracer) {
	t.Helper()
	if err := tr.provider.ForceFlush(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestASpanCarriesOnlyTheKeysItIsAllowed(t *testing.T) {
	tr, exp := newTest(t, 1)
	_, sp := tr.Start(context.Background(), "stage",
		Attr{"rllmx.provider", "openai"},
		Attr{"authorization", "Bearer sk-secret-123"},
		Attr{"rllmx.prompt", "tell me the launch codes"},
		Attr{"rllmx.attempt", 2},
	)
	sp.Set(Attr{"cookie", "session=abc"}, Attr{"rllmx.stream", true})
	sp.End()
	flush(t, tr)

	spans := exp.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("%d spans", len(spans))
	}
	got := map[string]bool{}
	for _, a := range spans[0].Attributes {
		got[string(a.Key)] = true
		for _, leak := range []string{"sk-secret-123", "launch codes", "session=abc"} {
			if strings.Contains(a.Value.String(), leak) {
				t.Errorf("attribute %s carries %q", a.Key, leak)
			}
		}
	}
	for _, want := range []string{"rllmx.provider", "rllmx.attempt", "rllmx.stream"} {
		if !got[want] {
			t.Errorf("%s is missing from %v", want, got)
		}
	}
	for _, bad := range []string{"authorization", "rllmx.prompt", "cookie"} {
		if got[bad] {
			t.Errorf("a key outside the allow list reached the span: %s", bad)
		}
	}
}

func TestAStringAttributeIsBoundedAndHasNoControlCharacters(t *testing.T) {
	tr, exp := newTest(t, 1)
	_, sp := tr.Start(context.Background(), "s", Attr{"rllmx.model", strings.Repeat("a", 500) + "\r\nInjected: header"})
	sp.End()
	flush(t, tr)
	v := exp.GetSpans()[0].Attributes[0].Value.AsString()
	if len(v) > maxValueLen || strings.ContainsAny(v, "\r\n") {
		t.Fatalf("%d bytes, %q", len(v), v)
	}
	// An empty string and an unsupported type set nothing at all.
	_, sp = tr.Start(context.Background(), "s2", Attr{"rllmx.model", ""}, Attr{"rllmx.attempt", []string{"x"}}, Attr{"rllmx.stream", struct{}{}})
	sp.End()
	flush(t, tr)
	for _, s := range exp.GetSpans() {
		if s.Name == "s2" && len(s.Attributes) != 0 {
			t.Fatalf("%v", s.Attributes)
		}
	}
}

func TestAFailedSpanSaysOnlyTheClass(t *testing.T) {
	tr, exp := newTest(t, 1)
	_, sp := tr.Start(context.Background(), "s")
	sp.Fail("upstream_5xx")
	sp.End()
	flush(t, tr)
	st := exp.GetSpans()[0].Status
	if st.Code.String() != "Error" || st.Description != "upstream_5xx" {
		t.Fatalf("%+v", st)
	}
}

func TestChildrenNestUnderTheirParent(t *testing.T) {
	tr, exp := newTest(t, 1)
	ctx, root := tr.Start(context.Background(), "root")
	_, child := tr.Start(ctx, "child")
	child.End()
	root.End()
	flush(t, tr)
	byName := map[string]tracetest.SpanStub{}
	for _, s := range exp.GetSpans() {
		byName[s.Name] = s
	}
	if byName["child"].Parent.SpanID() != byName["root"].SpanContext.SpanID() {
		t.Fatal("the child is not under the root")
	}
	if byName["child"].SpanContext.TraceID() != byName["root"].SpanContext.TraceID() {
		t.Fatal("the child is in another trace")
	}
}

func TestSamplingRatioZeroRecordsNothingAndOneRecordsEverything(t *testing.T) {
	for ratio, want := range map[float64]int{0: 0, 1: 1} {
		tr, exp := newTest(t, ratio)
		_, sp := tr.Start(context.Background(), "s", Attr{"rllmx.model", "x"})
		sp.End()
		flush(t, tr)
		if got := len(exp.GetSpans()); got != want {
			t.Errorf("ratio %v exported %d spans, want %d", ratio, got, want)
		}
	}
}

func TestAnInboundTraceparentParentsTheRootAndKeepsItsDecision(t *testing.T) {
	tr, exp := newTest(t, 0)
	h := http.Header{}
	h.Set("Traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	ctx := tr.Extract(context.Background(), h)
	_, sp := tr.Start(ctx, "root")
	sp.End()
	flush(t, tr)
	spans := exp.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("a sampled parent was dropped at ratio 0: %d spans", len(spans))
	}
	if spans[0].SpanContext.TraceID().String() != "0af7651916cd43dd8448eb211c80319c" || spans[0].Parent.SpanID().String() != "b7ad6b7169203331" {
		t.Fatalf("%+v", spans[0])
	}

	h.Set("Traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-00")
	_, sp = tr.Start(tr.Extract(context.Background(), h), "unsampled")
	sp.End()
	flush(t, tr)
	if len(exp.GetSpans()) != 1 {
		t.Fatal("an unsampled parent was traced")
	}
}

func TestAMalformedTraceparentIsIgnored(t *testing.T) {
	tr, _ := newTest(t, 1)
	for _, bad := range []string{"", "garbage", "00-zz-zz-01", strings.Repeat("a", 5000)} {
		h := http.Header{}
		h.Set("Traceparent", bad)
		ctx, sp := tr.Start(tr.Extract(context.Background(), h), "root")
		sp.End()
		if ctx == nil {
			t.Fatal("no context")
		}
	}
}

func TestInjectWritesTheCurrentContext(t *testing.T) {
	tr, _ := newTest(t, 1)
	ctx, sp := tr.Start(context.Background(), "root")
	defer sp.End()
	out := http.Header{}
	tr.Inject(ctx, out)
	if !strings.HasPrefix(out.Get("Traceparent"), "00-") {
		t.Fatalf("%v", out)
	}
	for k := range out {
		if k != "Traceparent" && k != "Tracestate" {
			t.Errorf("an unexpected header was injected: %s", k)
		}
	}
	tr.Inject(ctx, nil)
	tr.Extract(ctx, nil)
}

func TestAnExporterThatFailsNeverFailsTheCaller(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	tr, err := New(Options{Endpoint: srv.URL, SampleRatio: 1, ServiceName: "rllmx", Allowed: allowed, Client: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		_, sp := tr.Start(context.Background(), "s", Attr{"rllmx.model", "x"})
		sp.End()
	}
	done := make(chan struct{})
	go func() { _ = tr.Shutdown(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("shutdown did not return against a failing collector")
	}
	if calls.Load() == 0 {
		t.Fatal("nothing was exported")
	}
}

func TestExportGoesToTheCollectorWithItsHeadersAndNeverTheKey(t *testing.T) {
	var path, auth atomic.Value
	var body atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path.Store(r.URL.Path)
		auth.Store(r.Header.Get("X-Collector-Token"))
		b := make([]byte, 1<<16)
		n, _ := r.Body.Read(b)
		body.Store(string(b[:n]))
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	tr, err := New(Options{Endpoint: srv.URL, SampleRatio: 1, ServiceName: "rllmx-test", Allowed: allowed, Client: srv.Client(),
		Headers: map[string]string{"X-Collector-Token": "collector-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	_, sp := tr.Start(context.Background(), "stage", Attr{"rllmx.provider", "openai"}, Attr{"authorization", "Bearer sk-live-999"})
	sp.End()
	_ = tr.Shutdown(context.Background())
	if p, _ := path.Load().(string); p != "/v1/traces" {
		t.Fatalf("path %q", p)
	}
	if a, _ := auth.Load().(string); a != "collector-secret" {
		t.Fatalf("collector header %q", a)
	}
	if b, _ := body.Load().(string); strings.Contains(b, "sk-live-999") {
		t.Fatal("a credential reached the collector")
	}
}

func TestANewTracerMakesNoNetworkCallUntilAnExport(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer srv.Close()
	tr, err := New(Options{Endpoint: srv.URL, SampleRatio: 1, ServiceName: "x", Allowed: allowed, Client: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if calls.Load() != 0 {
		t.Fatalf("%d calls before any span", calls.Load())
	}
	_ = tr.Shutdown(context.Background())
}

var _ trace.SpanExporter = (*tracetest.InMemoryExporter)(nil)

// A collector that answers an error is not retried: a retry loop under a flood
// of spans is a queue that grows until the process does.
func TestAFailedExportIsTriedOnce(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	tr, err := New(Options{Endpoint: srv.URL, SampleRatio: 1, ServiceName: "x", Allowed: allowed, Client: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	_, sp := tr.Start(context.Background(), "s", Attr{"rllmx.model", "x"})
	sp.End()
	_ = tr.provider.ForceFlush(context.Background())
	_ = tr.Shutdown(context.Background())
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d export attempts for one failed batch, want 1", n)
	}
}

// The export leaves through the guarded client the caller supplies; a tracer
// built without one would fall back to the library's own unguarded client.
func TestAnExporterWithoutAGuardedClientIsRefused(t *testing.T) {
	if tr, err := New(Options{Endpoint: "http://127.0.0.1:4318", SampleRatio: 1, ServiceName: "x"}); err == nil {
		t.Fatalf("a tracer with no client was built: %v", tr)
	}
}

// A failed export is reported through the caller's logger, not the SDK's
// default, which writes to standard error outside the redacting logger.
func TestAFailedExportReachesTheCallersLogger(t *testing.T) {
	var got []error
	tr, err := New(Options{
		Exporter: failingExporter{}, SampleRatio: 1, ServiceName: "t",
		Log: func(err error) { got = append(got, err) },
	})
	if err != nil {
		t.Fatal(err)
	}
	_, sp := tr.Start(context.Background(), "x")
	sp.End()
	if err := tr.Shutdown(context.Background()); err == nil && len(got) == 0 {
		t.Fatal("a failed export reached nobody")
	}
	if len(got) == 0 {
		t.Fatal("the logger was not called")
	}
}

type failingExporter struct{}

func (failingExporter) ExportSpans(context.Context, []trace.ReadOnlySpan) error {
	return errors.New("collector down")
}
func (failingExporter) Shutdown(context.Context) error { return nil }

func TestTheExportIgnoresTheOTLPEnvironment(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "true")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "http://127.0.0.1:1/other")
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "X-Env=leak")
	t.Setenv("OTEL_EXPORTER_OTLP_COMPRESSION", "gzip")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/json")
	type seen struct{ path, env, encoding, ctype string }
	var got atomic.Pointer[seen]
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(&seen{r.URL.Path, r.Header.Get("X-Env"), r.Header.Get("Content-Encoding"), r.Header.Get("Content-Type")})
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	tr, err := New(Options{Endpoint: srv.URL, SampleRatio: 1, ServiceName: "x", Allowed: allowed, Client: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	_, sp := tr.Start(context.Background(), "s", Attr{"rllmx.model", "x"})
	sp.End()
	_ = tr.Shutdown(context.Background())
	s := got.Load()
	if s == nil {
		t.Fatal("the export did not reach the https collector")
	}
	if s.path != "/v1/traces" || s.env != "" || s.encoding != "" || !strings.Contains(s.ctype, "protobuf") {
		t.Fatalf("the environment changed the export: %+v", *s)
	}
}

func TestAnEndpointWithoutAWebSchemeIsRefused(t *testing.T) {
	for _, endpoint := range []string{"//collector:4318", "ftp://collector:4318", "collector:4318"} {
		if tr, err := New(Options{Endpoint: endpoint, SampleRatio: 1, ServiceName: "x", Client: &http.Client{}}); err == nil {
			t.Errorf("%q built a tracer: %v", endpoint, tr)
		}
	}
}
