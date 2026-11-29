package settings

import (
	"maps"
	"strings"
	"testing"

	"rllmx/tests"
)

func traceValues(over map[string]any) tests.Config {
	m := map[string]any{
		"trace.enabled": true, "trace.endpoint": "https://collector.example.com:4318", "trace.headers": "",
		"trace.sample_ratio": 0.1, "trace.service_name": "rllmx", "trace.propagate_upstream": false,
	}
	maps.Copy(m, over)
	return tests.Config{Values: m}
}

func TestTracingOffReadsNothingElseAndNeverStopsAStart(t *testing.T) {
	for _, c := range []tests.Config{
		{Values: map[string]any{}},
		{Values: map[string]any{"trace.enabled": false, "trace.endpoint": "not a url", "trace.headers": "garbage", "trace.sample_ratio": "nope"}},
		{Values: map[string]any{"trace.enabled": ""}},
	} {
		tr, err := LoadTrace(c)
		if err != nil || tr.Enabled || len(tr.Warnings) != 0 {
			t.Fatalf("%v %+v", err, tr)
		}
	}
}

func TestATypoInTraceEnabledStopsTheStartInsteadOfMeaningOff(t *testing.T) {
	for _, v := range []string{"ture", "yes please", "2"} {
		if _, err := LoadTrace(tests.Config{Values: map[string]any{"trace.enabled": v}}); err == nil || !strings.Contains(err.Error(), "TRACE_ENABLED") || strings.Contains(err.Error(), v) {
			t.Errorf("%q: %v", v, err)
		}
	}
}

func TestTracingOnNeedsAnEndpointAndNamesWhatIsWrong(t *testing.T) {
	cases := map[string]string{
		"":                                        "is required",
		"collector.example.com":                   "http or https",
		"ftp://collector.example.com":             "http or https",
		"https://user:pw@collector.example.com":   "credentials",
		"https://collector.example.com?x=1":       "query",
		"https://collector.example.com/v1/traces": "base address",
		"http://collector.example.com:4318":       "clear-text",
		"http://10.0.0.5:4318":                    "clear-text",
		"https://":                                "http or https",
	}
	for endpoint, want := range cases {
		_, err := LoadTrace(traceValues(map[string]any{"trace.endpoint": endpoint}))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", endpoint, err, want)
			continue
		}
		if endpoint != "" && strings.Contains(err.Error(), endpoint) {
			t.Errorf("%q is repeated in %v", endpoint, err)
		}
	}
}

func TestACollectorOnThisMachineMayUsePlainHTTP(t *testing.T) {
	for _, e := range []string{"http://localhost:4318", "http://127.0.0.1:4318", "http://[::1]:4318"} {
		tr, err := LoadTrace(traceValues(map[string]any{"trace.endpoint": e}))
		if err != nil || tr.Endpoint != e {
			t.Errorf("%s: %v %+v", e, err, tr)
		}
	}
	tr, err := LoadTrace(traceValues(map[string]any{"trace.endpoint": "https://collector.example.com:4318/"}))
	if err != nil || tr.Endpoint != "https://collector.example.com:4318" {
		t.Fatalf("%v %+v", err, tr)
	}
}

func TestTraceHeadersAreParsedBoundedAndNeverRepeated(t *testing.T) {
	tr, err := LoadTrace(traceValues(map[string]any{"trace.headers": "Authorization=Bearer abc, X-Tenant = 42"}))
	if err != nil || tr.Headers["Authorization"] != "Bearer abc" || tr.Headers["X-Tenant"] != "42" {
		t.Fatalf("%v %+v", err, tr.Headers)
	}
	var many []string
	for i := 0; i < 20; i++ {
		many = append(many, "H"+strings.Repeat("a", i+1)+"=v")
	}
	for name, raw := range map[string]string{
		"no equals":  "SECRETTOKEN",
		"empty name": "=SECRETTOKEN",
		"a bad name": "Bad Name=SECRETTOKEN",
		"a newline":  "X-A=SECRET\r\nInjected: 1",
		"too many":   strings.Join(many, ","),
		"too long":   "X-A=" + strings.Repeat("s", 5000),
	} {
		_, err := LoadTrace(traceValues(map[string]any{"trace.headers": raw}))
		if err == nil || !strings.Contains(err.Error(), "TRACE_HEADERS") {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: the error repeats the value: %v", name, err)
		}
	}
}

func TestTheSampleRatioFallsBackAndSaysSoWithoutTheValue(t *testing.T) {
	for _, v := range []any{"abc", -0.1, 1.5, "2"} {
		tr, err := LoadTrace(traceValues(map[string]any{"trace.sample_ratio": v}))
		if err != nil || tr.SampleRatio != 0.1 || len(tr.Warnings) != 1 || !strings.Contains(tr.Warnings[0], "TRACE_SAMPLE_RATIO") {
			t.Errorf("%v: %v %+v", v, err, tr)
		}
	}
	for v, want := range map[any]float64{0: 0, 1: 1, "0.25": 0.25, 0.5: 0.5} {
		tr, err := LoadTrace(traceValues(map[string]any{"trace.sample_ratio": v}))
		if err != nil || tr.SampleRatio != want || len(tr.Warnings) != 0 {
			t.Errorf("%v: %v %+v", v, err, tr)
		}
	}
}

func TestTheServiceNameIsOnePrintableWord(t *testing.T) {
	for _, bad := range []string{"two words", "tab\there", strings.Repeat("a", 65), "bell\a"} {
		if _, err := LoadTrace(traceValues(map[string]any{"trace.service_name": bad})); err == nil || !strings.Contains(err.Error(), "TRACE_SERVICE_NAME") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	tr, err := LoadTrace(traceValues(map[string]any{"trace.service_name": "gateway-eu1"}))
	if err != nil || tr.ServiceName != "gateway-eu1" {
		t.Fatalf("%v %+v", err, tr)
	}
}

func TestPropagationIsOffUnlessAskedFor(t *testing.T) {
	tr, _ := LoadTrace(traceValues(nil))
	if tr.PropagateUpstream {
		t.Fatal("propagation is on by default")
	}
	tr, err := LoadTrace(traceValues(map[string]any{"trace.propagate_upstream": "true"}))
	if err != nil || !tr.PropagateUpstream {
		t.Fatalf("%v %+v", err, tr)
	}
}
