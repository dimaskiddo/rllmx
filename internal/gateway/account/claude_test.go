package account

import (
	"net/http"
	"testing"
	"time"
)

var claudeNow = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func hdr(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i < len(kv); i += 2 {
		h.Set(kv[i], kv[i+1])
	}
	return h
}

func TestClaudeVerdict(t *testing.T) {
	week := claudeNow.Add(3 * 24 * time.Hour)
	cases := []struct {
		name   string
		status int
		h      http.Header
		scope  string
		reset  time.Time
	}{
		{"not a 429", 500, hdr("anthropic-ratelimit-unified-status", "rejected"), "", time.Time{}},
		{"a plain 429 is this request's", 429, hdr(), ScopeRequest, time.Time{}},
		{"allowed windows are this request's", 429, hdr("anthropic-ratelimit-unified-5h-status", "allowed", "anthropic-ratelimit-unified-7d-status", "allowed"), ScopeRequest, time.Time{}},
		{"a rejected 5h window locks", 429, hdr("anthropic-ratelimit-unified-5h-status", "rejected", "anthropic-ratelimit-unified-5h-reset", "3600"), ScopeQuota, claudeNow.Add(time.Hour)},
		{"a rejected 7d window uses its unix reset", 429, hdr("anthropic-ratelimit-unified-7d-status", "rejected", "anthropic-ratelimit-unified-7d-reset", itoa(week.Unix())), ScopeQuota, week},
		{"the latest reset wins", 429, hdr("anthropic-ratelimit-unified-5h-status", "rejected", "anthropic-ratelimit-unified-5h-reset", "600", "Retry-After", "7200", "anthropic-ratelimit-unified-reset", "60"), ScopeQuota, claudeNow.Add(2 * time.Hour)},
		{"only a rejected window's reset counts", 429, hdr("anthropic-ratelimit-unified-5h-status", "rejected", "anthropic-ratelimit-unified-5h-reset", "600", "anthropic-ratelimit-unified-7d-status", "allowed", "anthropic-ratelimit-unified-7d-reset", "999999"), ScopeQuota, claudeNow.Add(10 * time.Minute)},
		{"an overall rejection with no windows locks", 429, hdr("anthropic-ratelimit-unified-status", "rejected"), ScopeQuota, time.Time{}},
		{"an overage-only rejection does not lock", 429, hdr("anthropic-ratelimit-unified-status", "rejected", "anthropic-ratelimit-unified-overage-status", "rejected", "anthropic-ratelimit-unified-5h-status", "allowed", "anthropic-ratelimit-unified-7d-status", "allowed_warning"), ScopeRequest, time.Time{}},
		{"a spent 7d window locks even beside an allowed 5h", 429, hdr("anthropic-ratelimit-unified-status", "rejected", "anthropic-ratelimit-unified-overage-status", "rejected", "anthropic-ratelimit-unified-5h-status", "allowed", "anthropic-ratelimit-unified-7d-status", "rejected"), ScopeQuota, time.Time{}},
		{"an unreported 7d window beside overage locks", 429, hdr("anthropic-ratelimit-unified-status", "rejected", "anthropic-ratelimit-unified-overage-status", "rejected", "anthropic-ratelimit-unified-5h-status", "allowed"), ScopeQuota, time.Time{}},
		{"an overage claim does not lock", 429, hdr("anthropic-ratelimit-unified-status", "rejected", "anthropic-ratelimit-unified-representative-claim", "five_hour_overage", "anthropic-ratelimit-unified-5h-status", "allowed", "anthropic-ratelimit-unified-7d-status", "allowed"), ScopeRequest, time.Time{}},
		{"a disabled overage reason does not lock", 429, hdr("anthropic-ratelimit-unified-status", "rejected", "anthropic-ratelimit-unified-overage-disabled-reason", "org_level_disabled", "anthropic-ratelimit-unified-5h-status", "allowed", "anthropic-ratelimit-unified-7d-status", "allowed"), ScopeRequest, time.Time{}},
		{"overage with an unknown shared window still locks", 429, hdr("anthropic-ratelimit-unified-status", "rejected", "anthropic-ratelimit-unified-overage-status", "rejected"), ScopeQuota, time.Time{}},
		{"the reset is capped at a week and an hour", 429, hdr("anthropic-ratelimit-unified-7d-status", "rejected", "anthropic-ratelimit-unified-7d-reset", itoa(claudeNow.Add(30*24*time.Hour).Unix())), ScopeQuota, claudeNow.Add(MaxQuotaWindow)},
		{"a past reset names nothing", 429, hdr("anthropic-ratelimit-unified-5h-status", "rejected", "anthropic-ratelimit-unified-5h-reset", itoa(claudeNow.Add(-time.Hour).Unix())), ScopeQuota, time.Time{}},
	}
	for _, tc := range cases {
		scope, reset := ClaudeVerdict(tc.status, tc.h, claudeNow)
		if scope != tc.scope || !reset.Equal(tc.reset) {
			t.Errorf("%s: %q %v, want %q %v", tc.name, scope, reset, tc.scope, tc.reset)
		}
	}
}

func itoa(n int64) string { return fmtInt(n) }

func fmtInt(n int64) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func TestAClaudeQuotaLockFollowsTheWindowNotTheThirtyMinuteCap(t *testing.T) {
	reset := claudeNow.Add(5 * 24 * time.Hour)
	d := Classify(Input{Status: 429, Provider: "claude", Scope: ScopeQuota, ResetAt: reset, Now: claudeNow})
	if !d.Fallback || d.Cooldown != 5*24*time.Hour || d.NextLevel != 0 {
		t.Fatalf("%+v", d)
	}
	if !d.AccountWide {
		t.Fatalf("a spent shared window locks every model of the account: %+v", d)
	}
	other := Classify(Input{Status: 429, Provider: "other", ResetAt: reset, Now: claudeNow})
	if other.Cooldown != maxReported {
		t.Fatalf("another provider keeps the cap: %+v", other)
	}
	noReset := Classify(Input{Status: 429, Provider: "claude", Scope: ScopeQuota, Level: 2, Now: claudeNow})
	if !noReset.Fallback || noReset.Cooldown != transient || noReset.NextLevel != 2 {
		t.Fatalf("a quota failure with no reset falls back to the transient lock: %+v", noReset)
	}
}

func TestARequestScopedClaudeRefusalLocksNothing(t *testing.T) {
	for _, status := range []int{429, 502} {
		d := Classify(Input{Status: status, Provider: "claude", Scope: ScopeRequest, Text: "rate limit exceeded", Now: claudeNow})
		if d.Fallback || !d.RequestScoped {
			t.Errorf("status %d: %+v", status, d)
		}
	}
}
