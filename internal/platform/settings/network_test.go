package settings

import (
	"crypto/tls"
	"strings"
	"testing"
)

func upstreamValues(curve string) Env {
	return testEnv(map[string]any{
		"upstream.connect_timeout": "60s", "upstream.allow_private": "", "upstream.tls_curve": curve,
		"upstream.claude_cli_version": "",
	})
}

func kiroValues(mode any) Env {
	return testEnv(map[string]any{
		"upstream.connect_timeout": "60s", "upstream.allow_private": "", "upstream.tls_curve": "",
		"upstream.kiro_create_response": mode,
	})
}

func TestTheTLSCurveIsX25519ThenTheClassicalGroupsUnlessTheStandardListIsAskedFor(t *testing.T) {
	u, err := LoadUpstream(upstreamValues("x25519"))
	if err != nil {
		t.Fatal(err)
	}
	if len(u.Curves) != 3 || u.Curves[0] != tls.X25519 || u.Curves[1] != tls.CurveP256 || u.Curves[2] != tls.CurveP384 {
		t.Fatalf("x25519 gave %v", u.Curves)
	}
	if len(u.PinnedCurves) != 1 || u.PinnedCurves[0] != tls.X25519 {
		t.Fatalf("the pinned lane gave %v, want x25519 alone", u.PinnedCurves)
	}
	u, err = LoadUpstream(upstreamValues("default"))
	if err != nil {
		t.Fatal(err)
	}
	if len(u.Curves) != 0 {
		t.Fatalf("default gave %v, want the standard list", u.Curves)
	}
	u, err = LoadUpstream(upstreamValues("secp256r1"))
	if err != nil || len(u.Curves) != 3 || u.Curves[0] != tls.X25519 || len(u.Warnings) != 1 || !strings.Contains(u.Warnings[0], "pq") {
		t.Fatalf("a curve this router does not offer: %v %v %v", u.Curves, u.Warnings, err)
	}
}

func TestTheHybridCurveIsOptedIntoAndThePinnedLaneKeepsX25519(t *testing.T) {
	u, err := LoadUpstream(upstreamValues("pq"))
	if err != nil {
		t.Fatal(err)
	}
	if len(u.Curves) != 2 || u.Curves[0] != tls.X25519MLKEM768 || u.Curves[1] != tls.X25519 {
		t.Fatalf("pq gave %v", u.Curves)
	}
	if len(u.PinnedCurves) != 1 || u.PinnedCurves[0] != tls.X25519 {
		t.Fatalf("the pinned lane gave %v, want x25519 alone", u.PinnedCurves)
	}
	u, err = LoadUpstream(upstreamValues(""))
	if err != nil {
		t.Fatal(err)
	}
	if len(u.Curves) != 3 || u.Curves[0] != tls.X25519 || len(u.PinnedCurves) != 1 || u.PinnedCurves[0] != tls.X25519 {
		t.Fatalf("the default gave %v %v, want three classical groups and x25519 on the pinned lane", u.Curves, u.PinnedCurves)
	}
}

func TestTheClaudeCLIVersionPin(t *testing.T) {
	values := func(v string) Env {
		return testEnv(map[string]any{
			"upstream.connect_timeout": "60s", "upstream.allow_private": "", "upstream.tls_curve": "",
			"upstream.claude_cli_version": v,
		})
	}
	if u, err := LoadUpstream(values("2.1.400")); err != nil || u.ClaudeCLIVersion != "2.1.400" {
		t.Fatalf("%+v %v", u, err)
	}
	for _, bad := range []string{"2.1", "2.1.4.0", "2.1.x", "v2.1.4", "2..4", "2.1.1234567"} {
		u, err := LoadUpstream(values(bad))
		if err != nil || u.ClaudeCLIVersion != "" || len(u.Warnings) != 1 || !strings.Contains(u.Warnings[0], "UPSTREAM_CLAUDE_CLI_VERSION") {
			t.Errorf("%q: %q %v %v", bad, u.ClaudeCLIVersion, u.Warnings, err)
		}
	}
}

func TestTheKiroCreateResponseModeIsAutoUnlessSaidOtherwise(t *testing.T) {
	for raw, want := range map[string]KiroCreateResponse{
		"": KiroAuto, "auto": KiroAuto, "AUTO": KiroAuto, " always ": KiroAlways, "off": KiroOff, "Off": KiroOff,
	} {
		u, err := LoadUpstream(kiroValues(raw))
		if err != nil || u.KiroCreateResponse != want {
			t.Errorf("%q: %v %v, want %v", raw, u, err, want)
		}
	}
	for _, bad := range []string{"on", "true", "1", "sometimes", "auto,off"} {
		u, err := LoadUpstream(kiroValues(bad))
		if err != nil {
			t.Errorf("%q: a transport tuning value stopped the start: %v", bad, err)
			continue
		}
		if u.KiroCreateResponse != KiroAuto || len(u.Warnings) != 1 || !strings.Contains(u.Warnings[0], "UPSTREAM_KIRO_CREATE_RESPONSE") || strings.Contains(u.Warnings[0], bad) {
			t.Errorf("%q: %v %v, want the default and a warning naming the variable only", bad, u.KiroCreateResponse, u.Warnings)
		}
	}
}

func TestHTTP3DefaultsOnAndCanBeForcedOff(t *testing.T) {
	u, err := LoadUpstream(upstreamValues("x25519"))
	if err != nil || !u.HTTP3 {
		t.Fatalf("default: http3 %v, err %v", u.HTTP3, err)
	}
	http3 := func(v any) Env {
		return testEnv(map[string]any{
			"upstream.connect_timeout": "60s", "upstream.allow_private": "", "upstream.tls_curve": "x25519",
			"upstream.http3": v,
		})
	}
	u, err = LoadUpstream(http3(false))
	if err != nil || u.HTTP3 {
		t.Fatalf("off: http3 %v, err %v", u.HTTP3, err)
	}
	u, err = LoadUpstream(http3("maybe"))
	if err != nil || !u.HTTP3 || len(u.Warnings) != 1 || !strings.Contains(u.Warnings[0], "UPSTREAM_HTTP3") {
		t.Fatalf("typo: http3 %v, warnings %v, err %v", u.HTTP3, u.Warnings, err)
	}
}

func TestTheAntigravity429BudgetIsReadAndBounded(t *testing.T) {
	u, err := LoadUpstream(FixedEnv(map[string]string{}))
	if err != nil || u.AntigravityMax429 != 2 {
		t.Fatalf("default: %d %v", u.AntigravityMax429, err)
	}
	for in, want := range map[string]int{"1": 1, "12": 12, "5": 5} {
		if u, err := LoadUpstream(FixedEnv(map[string]string{"UPSTREAM_ANTIGRAVITY_MAX_429": in})); err != nil || u.AntigravityMax429 != want {
			t.Errorf("%s: %d %v", in, u.AntigravityMax429, err)
		}
	}
	for _, bad := range []string{"0", "13", "-1", "many"} {
		u, err := LoadUpstream(FixedEnv(map[string]string{"UPSTREAM_ANTIGRAVITY_MAX_429": bad}))
		if err != nil || u.AntigravityMax429 != 2 || len(u.Warnings) != 1 || !strings.Contains(u.Warnings[0], "UPSTREAM_ANTIGRAVITY_MAX_429") {
			t.Errorf("%q: %d %v %v", bad, u.AntigravityMax429, u.Warnings, err)
		}
	}
}

func TestTheTLSFingerprintIsAutoUnlessSwitchedOff(t *testing.T) {
	values := func(mode any) Env {
		return testEnv(map[string]any{
			"upstream.connect_timeout": "60s", "upstream.allow_private": "", "upstream.tls_curve": "",
			"upstream.tls_fingerprint": mode,
		})
	}
	for raw, want := range map[string]TLSFingerprint{
		"": FingerprintAuto, "auto": FingerprintAuto, "AUTO": FingerprintAuto, " off ": FingerprintOff, "Off": FingerprintOff,
	} {
		u, err := LoadUpstream(values(raw))
		if err != nil || u.TLSFingerprint != want || len(u.Warnings) != 0 {
			t.Errorf("%q: %v %v, want %v and no warning", raw, u, err, want)
		}
	}
	for _, bad := range []string{"on", "true", "chrome_auto", "771,4865-4866,0-23,29,0", "auto,off"} {
		u, err := LoadUpstream(values(bad))
		if err != nil {
			t.Errorf("%q: a transport tuning value stopped the start: %v", bad, err)
			continue
		}
		if u.TLSFingerprint != FingerprintAuto || len(u.Warnings) != 1 || !strings.Contains(u.Warnings[0], "UPSTREAM_TLS_FINGERPRINT") || strings.Contains(u.Warnings[0], bad) {
			t.Errorf("%q: %v %v, want auto and a warning naming the variable only", bad, u.TLSFingerprint, u.Warnings)
		}
	}
}
