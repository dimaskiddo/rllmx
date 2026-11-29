package settings

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/goravel/framework/contracts/config"

	"rllmx/app/platform/network"
)

const (
	maxTraceHeaders    = 16
	maxTraceHeaderSize = 4096
	maxServiceName     = 64
)

// Trace is the validated view of the TRACE_* settings. A zero value traces
// nothing.
type Trace struct {
	Notices

	Enabled bool
	// Endpoint is the collector's base address, with a scheme and no path.
	Endpoint string
	// Headers are the extra headers each export carries. They are secrets.
	Headers map[string]string
	// SampleRatio is the share of requests traced, 0 to 1.
	SampleRatio float64
	// ServiceName names this program in a trace.
	ServiceName string
	// PropagateUpstream sends the trace context to the upstream.
	PropagateUpstream bool
}

// LoadTrace reads and checks the TRACE_* settings. While TRACE_ENABLED is off
// nothing else is read, so a half-written setting never stops a start that
// traces nothing. When it is on, an endpoint that is missing, unreadable or in
// clear text off this machine stops the start: a trace holds route names and
// timings, and it must not cross a network unencrypted.
func LoadTrace(cfg config.Config) (*Trace, error) {
	t := &Trace{ServiceName: "rllmx", SampleRatio: 0.1}
	on, err := traceBool(cfg, "trace.enabled", "TRACE_ENABLED")
	if err != nil || !on {
		return t, err
	}
	t.Enabled = true
	t.PropagateUpstream, err = traceBool(cfg, "trace.propagate_upstream", "TRACE_PROPAGATE_UPSTREAM")
	if err != nil {
		return nil, err
	}
	if t.Endpoint, err = traceEndpoint(strings.TrimSpace(cfg.GetString("trace.endpoint"))); err != nil {
		return nil, err
	}
	if t.Headers, err = traceHeaders(cfg.GetString("trace.headers")); err != nil {
		return nil, err
	}
	if name := strings.TrimSpace(cfg.GetString("trace.service_name")); name != "" {
		if len(name) > maxServiceName || strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) || unicode.IsSpace(r) }) {
			return nil, errors.New("settings: TRACE_SERVICE_NAME: must be one printable word of at most 64 characters")
		}
		t.ServiceName = name
	}
	if raw := strings.TrimSpace(fmt.Sprint(cfg.Get("trace.sample_ratio"))); raw != "" && raw != "<nil>" {
		r, perr := strconv.ParseFloat(raw, 64)
		if perr != nil || r < 0 || r > 1 {
			t.warn("TRACE_SAMPLE_RATIO", "must be a number from 0 to 1", "0.1")
		} else {
			t.SampleRatio = r
		}
	}
	return t, nil
}

func traceBool(cfg config.Config, key, env string) (bool, error) {
	v := cfg.Get(key)
	if b, ok := v.(bool); ok {
		return b, nil
	}
	raw := ""
	if v != nil {
		raw = strings.TrimSpace(fmt.Sprint(v))
	}
	if raw == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(raw)
	if err != nil {
		return false, errors.New("settings: " + env + ": must be true or false")
	}
	return b, nil
}

// traceEndpoint checks the collector address. It never echoes the value.
func traceEndpoint(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("settings: TRACE_ENDPOINT: is required when TRACE_ENABLED is true")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("settings: TRACE_ENDPOINT: must be an http or https address with a host and no credentials, query or fragment")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !network.IsLoopbackHost(u.Hostname()) {
			return "", errors.New("settings: TRACE_ENDPOINT: a clear-text http address is accepted only for this machine; use https")
		}
	default:
		return "", errors.New("settings: TRACE_ENDPOINT: must be an http or https address with a host and no credentials, query or fragment")
	}
	if p := strings.Trim(u.Path, "/"); p != "" {
		return "", errors.New("settings: TRACE_ENDPOINT: give the collector's base address; the /v1/traces path is added")
	}
	return u.Scheme + "://" + u.Host, nil
}

// traceHeaders reads "name=value,name=value". A name is a header name; a value
// is printable text. Nothing here repeats a value in an error.
func traceHeaders(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if len(raw) > maxTraceHeaderSize {
		return nil, errors.New("settings: TRACE_HEADERS: too long")
	}
	out := map[string]string{}
	for _, pair := range strings.Split(raw, ",") {
		name, value, ok := strings.Cut(pair, "=")
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		if !ok || name == "" || !validHeaderName(name) || strings.ContainsFunc(value, func(r rune) bool { return !unicode.IsPrint(r) }) {
			return nil, errors.New("settings: TRACE_HEADERS: must be name=value pairs separated by commas")
		}
		if len(out) >= maxTraceHeaders {
			return nil, errors.New("settings: TRACE_HEADERS: too many headers")
		}
		out[name] = value
	}
	return out, nil
}

func validHeaderName(n string) bool {
	if len(n) > 128 {
		return false
	}
	for _, r := range n {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}
