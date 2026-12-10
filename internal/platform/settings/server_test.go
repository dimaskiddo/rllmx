package settings

import (
	"maps"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func loadWith(t *testing.T, over map[string]any) (*Server, error) {
	t.Helper()
	m := serverValues()
	maps.Copy(m, over)
	return LoadServer(testEnv(m))
}

func TestLoadServerDefaults(t *testing.T) {
	s, err := loadWith(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.Host != "127.0.0.1" || s.Port != 20128 || s.URL != "" {
		t.Errorf("listener = %+v", s)
	}
	if s.ReadHeaderTimeout != 10*time.Second || s.IdleTimeout != 120*time.Second || s.ShutdownGrace != 30*time.Second {
		t.Errorf("durations = %+v", s)
	}
	if s.HeaderLimitKiB != 64 || s.MaxBodyMB != 128 || !s.TrustLoopback || len(s.TrustedProxies) != 0 {
		t.Errorf("limits = %+v", s)
	}
	if s.CertFile != "" || s.KeyFile != "" {
		t.Errorf("tls = %+v", s)
	}
	if !s.Compression || s.H2C {
		t.Errorf("compression %v, h2c %v: want on and off", s.Compression, s.H2C)
	}
	if !s.HealthBuildInfo {
		t.Error("health build info is off by default")
	}
}

func TestHTTPBooleansTakeOnlyABoolean(t *testing.T) {
	for _, tc := range []struct {
		key, env  string
		field     func(*Server) bool
		defaultOn bool
	}{
		{"http.compression", "HTTP_COMPRESSION", func(s *Server) bool { return s.Compression }, true},
		{"http.h2c", "HTTP_H2C", func(s *Server) bool { return s.H2C }, false},
		{"http.health_build_info", "HTTP_HEALTH_BUILD_INFO", func(s *Server) bool { return s.HealthBuildInfo }, true},
	} {
		for text, want := range map[string]bool{"true": true, "false": false, "1": true, "0": false, "TRUE": true} {
			s, err := loadWith(t, map[string]any{tc.key: text})
			if err != nil || tc.field(s) != want {
				t.Errorf("%s=%s: got %v, %v", tc.env, text, s, err)
			}
		}
		// A typo must not silently switch compression off (its default is on) or
		// h2c on: an unreadable word keeps the default and is reported, by name
		// and never by value.
		for _, bad := range []string{"maybe", "yes please", "enable", "nope"} {
			s, err := loadWith(t, map[string]any{tc.key: bad})
			if err != nil {
				t.Errorf("%s=%s: a tuning value stopped the start: %v", tc.env, bad, err)
				continue
			}
			if tc.field(s) != tc.defaultOn {
				t.Errorf("%s=%s: %v, want the default", tc.env, bad, tc.field(s))
			}
			if len(s.Warnings) != 1 || !strings.Contains(s.Warnings[0], tc.env) {
				t.Errorf("%s=%s: warnings = %v", tc.env, bad, s.Warnings)
			}
			if len(s.Warnings) == 1 && strings.Contains(s.Warnings[0], bad) {
				t.Errorf("%s=%s: the warning quotes the value: %v", tc.env, bad, s.Warnings)
			}
		}
	}
}

func TestServerDurationBounds(t *testing.T) {
	cases := []struct {
		key     string
		env     string
		ok, bad []string
	}{
		{"http.server.read_header_timeout", "HTTP_SERVER_READ_HEADER_TIMEOUT", []string{"1s", "10s", "5m"}, []string{"0s", "999ms", "6m", "soon"}},
		{"http.server.idle_timeout", "HTTP_SERVER_IDLE_TIMEOUT", []string{"1s", "120s", "1h"}, []string{"0s", "2h", "x"}},
		{"http.server.shutdown_grace", "HTTP_SERVER_SHUTDOWN_GRACE", []string{"1s", "45s", "10m"}, []string{"0s", "11m", "x"}},
	}
	for _, c := range cases {
		for _, v := range c.ok {
			if _, err := loadWith(t, map[string]any{c.key: v}); err != nil {
				t.Errorf("%s=%s rejected: %v", c.env, v, err)
			}
		}
		for _, v := range c.bad {
			s, err := loadWith(t, map[string]any{c.key: v})
			if err != nil {
				t.Errorf("%s=%s: a tuning value stopped the start: %v", c.env, v, err)
				continue
			}
			if len(s.Warnings) != 1 || !strings.Contains(s.Warnings[0], c.env) {
				t.Errorf("%s=%s: warnings = %v", c.env, v, s.Warnings)
			}
			if len(s.Warnings) == 1 && len(v) > 3 && strings.Contains(s.Warnings[0], v) {
				t.Errorf("%s=%s: the warning quotes the value: %v", c.env, v, s.Warnings)
			}
		}
	}
}

func TestServerPortAndBodyBounds(t *testing.T) {
	for _, v := range []string{"1", "20128", "65535"} {
		if _, err := loadWith(t, map[string]any{"http.port": v}); err != nil {
			t.Errorf("port %s rejected: %v", v, err)
		}
	}
	for _, v := range []string{"0", "65536", "-1", "http"} {
		if _, err := loadWith(t, map[string]any{"http.port": v}); err == nil || !strings.Contains(err.Error(), "APP_PORT") {
			t.Errorf("port %s: error = %v", v, err)
		}
	}
	for _, v := range []int{0, -5, 1<<20 + 1} {
		s, err := loadWith(t, map[string]any{"http.guard.max_body_mb": v})
		if err != nil {
			t.Errorf("max body %d stopped the start: %v", v, err)
			continue
		}
		if s.MaxBodyMB != 128 || len(s.Warnings) != 1 || !strings.Contains(s.Warnings[0], "SERVER_MAX_BODY_MB") {
			t.Errorf("max body %d: %d %v", v, s.MaxBodyMB, s.Warnings)
		}
	}
	if s, err := loadWith(t, map[string]any{"http.guard.max_body_mb": 7, "http.guard.trust_loopback": false}); err != nil || s.MaxBodyMB != 7 || s.TrustLoopback {
		t.Errorf("got %+v, %v", s, err)
	}
}

func TestTLSFilesComeInPairs(t *testing.T) {
	both := map[string]any{"http.tls.ssl.cert": "/etc/ssl/cert.pem", "http.tls.ssl.key": "/etc/ssl/key.pem"}
	if s, err := loadWith(t, both); err != nil || s.CertFile != "/etc/ssl/cert.pem" || s.KeyFile != "/etc/ssl/key.pem" {
		t.Fatalf("got %+v, %v", s, err)
	}
	for _, one := range []map[string]any{{"http.tls.ssl.cert": "/etc/ssl/cert.pem"}, {"http.tls.ssl.key": "/etc/ssl/key.pem"}} {
		if _, err := loadWith(t, one); err == nil || !strings.Contains(err.Error(), "SERVER_TLS_CERT_FILE") {
			t.Errorf("%v: error = %v", one, err)
		}
	}
}

func TestTrustedProxiesParse(t *testing.T) {
	s, err := loadWith(t, map[string]any{"http.guard.trusted_proxies": " 10.0.0.0/8 , 192.168.1.5 ,fd00::/8"})
	if err != nil {
		t.Fatal(err)
	}
	want := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("192.168.1.5/32"), netip.MustParsePrefix("fd00::/8")}
	if len(s.TrustedProxies) != 3 {
		t.Fatalf("got %v", s.TrustedProxies)
	}
	for i, w := range want {
		if s.TrustedProxies[i] != w {
			t.Errorf("entry %d = %v, want %v", i, s.TrustedProxies[i], w)
		}
	}
	for _, bad := range []string{"not-an-ip", "10.0.0.0/33", "1.2.3.4,host.example.com"} {
		_, err := loadWith(t, map[string]any{"http.guard.trusted_proxies": bad})
		if err == nil || !strings.Contains(err.Error(), "SERVER_TRUSTED_PROXIES") || strings.Contains(err.Error(), "not-an-ip") {
			t.Errorf("%q: error = %v", bad, err)
		}
	}
}

func TestPublicURLRules(t *testing.T) {
	good := map[string]string{
		"https://gw.example.com":      "https://gw.example.com",
		"https://gw.example.com/":     "https://gw.example.com",
		"https://gw.example.com:8443": "https://gw.example.com:8443",
		"http://localhost:20128":      "http://localhost:20128",
		"http://127.0.0.1:20128":      "http://127.0.0.1:20128",
		"http://[::1]:20128":          "http://[::1]:20128",
		"HTTPS://GW.Example.com":      "https://gw.example.com",
		"":                            "",
	}
	for in, want := range good {
		s, err := loadWith(t, map[string]any{"http.url": in})
		if err != nil {
			t.Errorf("%q rejected: %v", in, err)
			continue
		}
		if s.URL != want {
			t.Errorf("%q -> %q, want %q", in, s.URL, want)
		}
	}
	for _, bad := range []string{
		"http://gw.example.com", "ftp://x.example.com", "https://", "gw.example.com", "https://u:p@gw.example.com",
		"https://gw.example.com/path", "https://gw.example.com?x=1", "https://gw.example.com#f", "javascript:alert(1)",
	} {
		_, err := loadWith(t, map[string]any{"http.url": bad})
		if err == nil || !strings.Contains(err.Error(), "APP_URL") {
			t.Errorf("%q: error = %v", bad, err)
		}
	}
}

func TestServerErrorsNeverQuoteTheValue(t *testing.T) {
	const marker = "s3cr3t-marker"
	for key, env := range map[string]string{
		"http.url":                   "APP_URL",
		"http.guard.trusted_proxies": "SERVER_TRUSTED_PROXIES",
	} {
		_, err := loadWith(t, map[string]any{key: "https://u:" + marker + "@" + marker})
		if err == nil || strings.Contains(err.Error(), marker) || !strings.Contains(err.Error(), env) {
			t.Errorf("%s: error = %v", env, err)
		}
	}
}

func TestTheUserCapIsReadAndChecked(t *testing.T) {
	// The default the dashboard documents; settings cannot import the auth
	// package to share it, so the number is repeated here on purpose.
	if a, err := LoadAuth(testEnv(nil)); err != nil || a.MaxUsers != 200 {
		t.Fatalf("%d %v", a.MaxUsers, err)
	}
	if a, err := LoadAuth(testEnv(map[string]any{"auth.max_users": 50})); err != nil || a.MaxUsers != 50 {
		t.Fatalf("%d %v", a.MaxUsers, err)
	}
	for _, bad := range []int{0, -1, 100001} {
		a, err := LoadAuth(testEnv(map[string]any{"auth.max_users": bad}))
		if err != nil || a.MaxUsers != 200 || len(a.Warnings) != 1 || !strings.Contains(a.Warnings[0], "AUTH_MAX_USERS") {
			t.Errorf("auth.max_users=%d: %d %v %v", bad, a.MaxUsers, a.Warnings, err)
		}
	}
}

func TestTheSessionLifetimeIsReadAndBounded(t *testing.T) {
	if a, err := LoadAuth(testEnv(nil)); err != nil || a.SessionTTL != 24*time.Hour {
		t.Fatalf("%v %v", a.SessionTTL, err)
	}
	if a, err := LoadAuth(testEnv(map[string]any{"auth.session_ttl": "90m"})); err != nil || a.SessionTTL != 90*time.Minute {
		t.Fatalf("%v %v", a.SessionTTL, err)
	}
	for _, bad := range []string{"4m", "721h", "0s", "-1h", "soon"} {
		a, err := LoadAuth(testEnv(map[string]any{"auth.session_ttl": bad}))
		if err != nil || a.SessionTTL != 24*time.Hour || len(a.Warnings) != 1 || !strings.Contains(a.Warnings[0], "AUTH_SESSION_TTL") || strings.Contains(a.Warnings[0], "value "+bad) {
			t.Errorf("auth.session_ttl=%q: %v %v %v", bad, a.SessionTTL, a.Warnings, err)
		}
	}
}

func TestTheAddressCeilingsDefaultToABaselineAndCanBeTurnedOff(t *testing.T) {
	a, err := LoadAuth(FixedEnv(nil))
	if err != nil || a.IPRateRPM != 600 || a.IPConcurrency != 32 {
		t.Fatalf("%d %d %v", a.IPRateRPM, a.IPConcurrency, err)
	}
	a, err = LoadAuth(FixedEnv(map[string]string{"AUTH_IP_RATE_LIMIT_RPM": "0", "AUTH_IP_CONCURRENCY": "0"}))
	if err != nil || a.IPRateRPM != 0 || a.IPConcurrency != 0 {
		t.Fatalf("an explicit zero did not turn the ceiling off: %d %d %v", a.IPRateRPM, a.IPConcurrency, err)
	}
	a, err = LoadAuth(FixedEnv(map[string]string{"AUTH_IP_RATE_LIMIT_RPM": "1200", "AUTH_IP_CONCURRENCY": "100"}))
	if err != nil || a.IPRateRPM != 1200 || a.IPConcurrency != 100 {
		t.Fatalf("%d %d %v", a.IPRateRPM, a.IPConcurrency, err)
	}
	a, err = LoadAuth(FixedEnv(map[string]string{"AUTH_IP_RATE_LIMIT_RPM": "-5", "AUTH_IP_CONCURRENCY": "lots"}))
	if err != nil || a.IPRateRPM != 600 || a.IPConcurrency != 32 || len(a.Warnings) != 2 {
		t.Fatalf("a bad value did not fall back: %d %d %v %v", a.IPRateRPM, a.IPConcurrency, a.Warnings, err)
	}
}

func TestTheGuardrailAllowListsStartEmptyAndRefuseWhatTheyCannotRead(t *testing.T) {
	g, err := LoadGuardrail(FixedEnv(nil))
	if err != nil || len(g.Providers)+len(g.Models)+len(g.Hosts)+len(g.Nets) != 0 {
		t.Fatalf("defaults: %+v %v", g, err)
	}
	g, err = LoadGuardrail(FixedEnv(map[string]string{
		"GUARDRAIL_ALLOW_PROVIDERS": " Ollama-Local , ",
		"GUARDRAIL_ALLOW_MODELS":    "openai/gpt-4o,llama3",
		"GUARDRAIL_ALLOW_HOSTS":     "Localhost, 10.0.0.0/8, 192.168.1.20, ::1, ollama.internal",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Providers) != 1 || g.Providers[0] != "ollama-local" || len(g.Models) != 2 ||
		len(g.Hosts) != 2 || g.Hosts[0] != "localhost" || len(g.Nets) != 3 || g.Nets[0].String() != "10.0.0.0/8" {
		t.Errorf("%+v", g)
	}
	for _, env := range []map[string]string{
		{"GUARDRAIL_ALLOW_PROVIDERS": "bad name"},
		{"GUARDRAIL_ALLOW_MODELS": "x;y"},
		{"GUARDRAIL_ALLOW_HOSTS": "not a host"},
		{"GUARDRAIL_ALLOW_HOSTS": "10.0.0.0/99"},
		{"GUARDRAIL_ALLOW_HOSTS": "http://x"},
	} {
		if _, err := LoadGuardrail(FixedEnv(env)); err == nil {
			t.Errorf("%v accepted", env)
		}
	}
}
