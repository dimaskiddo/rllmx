package account

import (
	"net/http"
	"strings"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/executor"
)

// Scope says how far a failure reaches.
const (
	// ScopeRequest marks a refusal of this request alone: nothing is locked.
	ScopeRequest = "request"
	// ScopeQuota marks a refusal because a shared quota window is spent. The
	// account is locked until the window's reset, which may be days away, so the
	// usual cap on a reported reset does not apply; MaxQuotaWindow bounds it.
	ScopeQuota = "quota"
)

// MaxQuotaWindow is the longest a quota lock may last: the weekly window plus an
// hour of slack for a reset that is stamped just after the boundary.
const MaxQuotaWindow = 7*24*time.Hour + time.Hour

// ClaudeVerdict judges a failed call to the Claude login. Only a 429 that the
// unified rate limit rejected is a quota failure, and its reset is the latest
// time the response names. Any other 429 is a refusal of this one request (a
// model limit, an overage or credit entitlement), so the account stays usable.
// A status other than 429 is left to the common rules.
func ClaudeVerdict(status int, h http.Header, now time.Time) (scope string, resetAt time.Time) {
	if status != http.StatusTooManyRequests {
		return "", time.Time{}
	}
	if !unifiedRejection(h) {
		return ScopeRequest, time.Time{}
	}
	return ScopeQuota, claudeReset(h, now)
}

func lowerHeader(h http.Header, name string) string {
	return strings.ToLower(strings.TrimSpace(h.Get(name)))
}

// unifiedRejection reports a rejection of the shared subscription windows. An
// overage-only rejection with both shared windows still allowed does not count:
// the account is healthy for ordinary traffic.
func unifiedRejection(h http.Header) bool {
	status := lowerHeader(h, "anthropic-ratelimit-unified-status")
	five := lowerHeader(h, "anthropic-ratelimit-unified-5h-status")
	seven := lowerHeader(h, "anthropic-ratelimit-unified-7d-status")
	if five == "rejected" || seven == "rejected" {
		return true
	}
	if status != "rejected" {
		return false
	}
	overage := lowerHeader(h, "anthropic-ratelimit-unified-7d_oi-status") == "rejected" ||
		lowerHeader(h, "anthropic-ratelimit-unified-overage-status") == "rejected" ||
		strings.TrimSpace(h.Get("anthropic-ratelimit-unified-overage-disabled-reason")) != "" ||
		strings.Contains(lowerHeader(h, "anthropic-ratelimit-unified-representative-claim"), "overage")
	shared := func(s string) bool { return s == "allowed" || s == "allowed_warning" }
	return !(overage && shared(five) && shared(seven))
}

// claudeReset is the latest reset the response names for a window that is
// rejected, capped at MaxQuotaWindow. The zero time says none was named.
func claudeReset(h http.Header, now time.Time) time.Time {
	var latest time.Time
	add := func(raw string) {
		if t := executor.ResetTime(raw, now); t.After(now) && t.After(latest) {
			latest = t
		}
	}
	add(h.Get("Retry-After"))
	for _, w := range []string{"5h", "7d", "7d_oi"} {
		if lowerHeader(h, "anthropic-ratelimit-unified-"+w+"-status") == "rejected" {
			add(h.Get("anthropic-ratelimit-unified-" + w + "-reset"))
		}
	}
	add(h.Get("anthropic-ratelimit-unified-reset"))
	if latest.IsZero() {
		return latest
	}
	return minTime(latest, now.Add(MaxQuotaWindow))
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
