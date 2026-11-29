package providers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"rllmx/app/platform/network"
	"rllmx/app/platform/settings"
	"rllmx/tests"
)

func traceSettings(t *testing.T, endpoint string, over map[string]any) *settings.Trace {
	t.Helper()
	values := map[string]any{
		"trace.enabled": true, "trace.endpoint": endpoint, "trace.sample_ratio": 1.0, "trace.service_name": "rllmx",
	}
	for k, v := range over {
		values[k] = v
	}
	tr, err := settings.LoadTrace(tests.Config{Values: values})
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func TestTracingOffBuildsNoTracer(t *testing.T) {
	for _, tr := range []*settings.Trace{nil, {}, {Enabled: false}} {
		got, err := newTracer(tr, &settings.Upstream{})
		if err != nil || got != nil {
			t.Fatalf("%v %v", got, err)
		}
	}
	if tracerFor(&HTTP{}) != nil {
		t.Fatal("a nil tracer became a non-nil pipeline tracer")
	}
}

// A collector on this machine is a loopback address, which the guard refuses
// unless the operator listed it, like every other private target.
func TestTheCollectorObeysTheOutboundGuard(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer srv.Close()
	flush := func(allow string) int {
		hits = 0
		a, err := network.ParseAllow(allow)
		if err != nil {
			t.Fatal(err)
		}
		tr, err := newTracer(traceSettings(t, srv.URL, nil), &settings.Upstream{ConnectTimeout: 2 * time.Second, Allow: a})
		if err != nil {
			t.Fatal(err)
		}
		_, sp := tr.Start(context.Background(), "s")
		sp.End()
		_ = tr.Shutdown(context.Background())
		return hits
	}
	if got := flush(""); got != 0 {
		t.Fatalf("a loopback collector was reached with no allow-list entry (%d calls)", got)
	}
	if got := flush("127.0.0.1"); got == 0 {
		t.Fatal("a listed collector was not reached")
	}
}

func TestEveryAttributeKeyThePipelineNamesIsAllowedAndNothingElseIs(t *testing.T) {
	a := &settings.Upstream{}
	a.Allow, _ = network.ParseAllow("127.0.0.1")
	tr, err := newTracer(traceSettings(t, "http://127.0.0.1:1", nil), a)
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Shutdown(context.Background())
	for _, k := range []string{"rllmx.provider", "rllmx.model", "rllmx.status_class"} {
		if !tr.Allow(k) {
			t.Errorf("%s is not allowed", k)
		}
	}
	for _, k := range []string{"authorization", "rllmx.prompt", "http.url", "rllmx.key", "x-api-key", strings.Repeat("k", 10)} {
		if tr.Allow(k) {
			t.Errorf("%s is allowed", k)
		}
	}
}

func TestTheTraceRunnerRunsOnlyWhenTracingIsOnAndFlushesOnShutdown(t *testing.T) {
	if newTraceRunner(nil, nil).ShouldRun() {
		t.Fatal("the runner runs with no tracer")
	}
	a := &settings.Upstream{}
	a.Allow, _ = network.ParseAllow("127.0.0.1")
	tr, err := newTracer(traceSettings(t, "http://127.0.0.1:1", nil), a)
	if err != nil {
		t.Fatal(err)
	}
	r := newTraceRunner(nil, tr)
	if !r.ShouldRun() || r.Run() != nil {
		t.Fatal("the runner does not run with a tracer")
	}
	done := make(chan error, 1)
	go func() { done <- r.Shutdown() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("shutdown did not return against a collector that is not there")
	}
}
