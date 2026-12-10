package settings

import (
	"strings"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/network"
)

func heartbeatEnv(vars map[string]string) Env { return FixedEnv(vars) }

func TestAnEmptyHeartbeatURLReadsNothingElse(t *testing.T) {
	h, err := LoadHeartbeat(heartbeatEnv(map[string]string{"UPTIME_HEARTBEAT_INTERVAL": "soon", "UPTIME_HEARTBEAT_TIMEOUT": "never"}), nil)
	if h != nil || err != nil {
		t.Fatalf("%+v %v", h, err)
	}
}

func TestHeartbeatURLsThatAreAccepted(t *testing.T) {
	allow, err := network.ParseAllow("kuma.lan,10.1.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		"https://hc-ping.com/abc-123",
		"https://kuma.example.com/api/push/TOKEN?status=up&msg=OK&ping=",
		"http://127.0.0.1:3001/api/push/TOKEN",
		"http://localhost/api/push/TOKEN",
		"http://[::1]:3001/api/push/TOKEN",
		"http://kuma.lan:3001/api/push/TOKEN",
		"http://10.1.2.3/api/push/TOKEN",
	} {
		h, err := LoadHeartbeat(heartbeatEnv(map[string]string{"UPTIME_HEARTBEAT_URL": raw}), allow)
		if err != nil || h == nil || h.URL != raw {
			t.Errorf("%s: %+v %v", raw, h, err)
		}
	}
}

func TestHeartbeatURLsThatStopTheStartNameTheVariableAndNeverTheToken(t *testing.T) {
	for name, raw := range map[string]string{
		"http on a public host":   "http://hc-ping.com/SECRETTOKEN",
		"http on a private host":  "http://192.168.1.9/SECRETTOKEN",
		"http on the metadata ip": "http://169.254.169.254/SECRETTOKEN",
		"userinfo":                "https://user:SECRETTOKEN@hc-ping.com/x",
		"fragment":                "https://hc-ping.com/x#SECRETTOKEN",
		"other scheme":            "ftp://hc-ping.com/SECRETTOKEN",
		"no host":                 "https:///SECRETTOKEN",
		"no scheme":               "hc-ping.com/SECRETTOKEN",
		"unparsable":              "https://hc-ping.com/%zzSECRETTOKEN",
		"too long":                "https://hc-ping.com/" + strings.Repeat("SECRETTOKEN", 200),
	} {
		_, err := LoadHeartbeat(heartbeatEnv(map[string]string{"UPTIME_HEARTBEAT_URL": raw}), nil)
		if err == nil {
			t.Errorf("%s: the start went on", name)
			continue
		}
		if !strings.Contains(err.Error(), "UPTIME_HEARTBEAT_URL") || strings.Contains(err.Error(), "SECRETTOKEN") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestHeartbeatTuningFallsBackWithANotice(t *testing.T) {
	for name, vars := range map[string]map[string]string{
		"interval too short":  {"UPTIME_HEARTBEAT_INTERVAL": "5s"},
		"interval too long":   {"UPTIME_HEARTBEAT_INTERVAL": "25h"},
		"interval unreadable": {"UPTIME_HEARTBEAT_INTERVAL": "soon"},
		"timeout too short":   {"UPTIME_HEARTBEAT_TIMEOUT": "500ms"},
		"timeout too long":    {"UPTIME_HEARTBEAT_TIMEOUT": "2m"},
	} {
		vars["UPTIME_HEARTBEAT_URL"] = "https://hc-ping.com/abc"
		h, err := LoadHeartbeat(heartbeatEnv(vars), nil)
		if err != nil || h == nil {
			t.Fatalf("%s: %+v %v", name, h, err)
		}
		if h.Interval != time.Minute && h.Timeout != 10*time.Second || len(h.Warnings) != 1 {
			t.Errorf("%s: interval %s timeout %s warnings %v", name, h.Interval, h.Timeout, h.Warnings)
		}
		if strings.Contains(strings.Join(h.Warnings, ""), "abc") {
			t.Errorf("%s: a notice named the URL: %v", name, h.Warnings)
		}
	}
}

func TestHeartbeatTuningInRangeIsKept(t *testing.T) {
	h, err := LoadHeartbeat(heartbeatEnv(map[string]string{
		"UPTIME_HEARTBEAT_URL": "https://hc-ping.com/abc", "UPTIME_HEARTBEAT_INTERVAL": "10s", "UPTIME_HEARTBEAT_TIMEOUT": "60s",
	}), nil)
	if err != nil || h.Interval != 10*time.Second || h.Timeout != 60*time.Second || len(h.Warnings) != 0 {
		t.Fatalf("%+v %v", h, err)
	}
	h, _ = LoadHeartbeat(heartbeatEnv(map[string]string{"UPTIME_HEARTBEAT_URL": "https://hc-ping.com/abc"}), nil)
	if h.Interval != time.Minute || h.Timeout != 10*time.Second {
		t.Fatalf("defaults: %s %s", h.Interval, h.Timeout)
	}
}

func TestTheHeartbeatNoticesReachTheStartUpList(t *testing.T) {
	cfg := &Config{
		App: App{}, Auth: Auth{}, Server: &Server{}, Cache: &Cache{}, DB: &Store{}, Trace: &Trace{}, Upstream: &Upstream{},
		Stream: &Stream{}, OAuth: &OAuth{}, Media: &Media{}, Saver: &Saver{}, Guard: &Guardrail{}, Captcha: &Captcha{},
		Metrics: &Metrics{}, Schedule: &Schedule{},
	}
	h, _ := LoadHeartbeat(heartbeatEnv(map[string]string{"UPTIME_HEARTBEAT_URL": "https://hc-ping.com/abc", "UPTIME_HEARTBEAT_INTERVAL": "1s"}), nil)
	cfg.Heartbeat = h
	if got := cfg.Warnings(); len(got) != 1 || !strings.Contains(got[0], "UPTIME_HEARTBEAT_INTERVAL") {
		t.Fatalf("%v", got)
	}
}
