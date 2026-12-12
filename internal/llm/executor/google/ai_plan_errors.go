package google

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

const planName = "Google AI Ultra plan"

// resetCountdownMin is the shortest wait that is a reset worth locking an account
// for; a shorter one is a burst, and the account's own backoff covers it.
const resetCountdownMin = 300 * time.Second

// maxRetryDelay bounds a wait Google names for a limit: the longest allowance
// window is a month, and anything past a year is not a reset worth promising.
const maxRetryDelay = 366 * 24 * time.Hour

// permissionDelays are the waits before each retry of the 403 Google answers
// while it enables a new plan user, which takes about a minute.
var permissionDelays = []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 15 * time.Second}

// The words Google's partner errors use. Each describes an answer seen on the
// wire; none is a pattern of this router's own.
var (
	allowanceText      = regexp.MustCompile(`(?i)\breached (?:your monthly|today's)\b[^\n]*?\b(?:allowance|limit)\b`)
	sanitizedQuota     = regexp.MustCompile(`(?i)\brate limit exceeded(?: for model \S+)? \((?:limit: (\d+) )?(?:tokens|requests|usage|allowance) per (?:month|day)\)`)
	allowanceQuotaID   = regexp.MustCompile(`Month|Per30Days|Week|PerDay`)
	upgradeTier        = regexp.MustCompile(`(?i)\bupgrade your tier\b`)
	retryIn            = regexp.MustCompile(`(?i)\bretry in\b`)
	scopeInsufficient  = regexp.MustCompile(`(?i)\binsufficient authentication scopes\b|ACCESS_TOKEN_SCOPE_INSUFFICIENT`)
	configProblem      = regexp.MustCompile(`(?i)SERVICE_DISABLED|oauth client is not authorized`)
	permissionPropagat = regexp.MustCompile(`(?i)\bpropagation of the new permission may take a few minutes\b`)
	unsupportedPlace   = regexp.MustCompile(`(?i)\blocation is not supported\b|\bnot available in your current location\b`)
	unsupportedPlan    = regexp.MustCompile(`(?i)not supported for per-user quota|(?:isn't|aren't) supported for this request`)
)

// rpcHTTP maps the google.rpc status names an error event may carry instead of an
// HTTP code.
var rpcHTTP = map[string]int{
	"INVALID_ARGUMENT": 400, "FAILED_PRECONDITION": 400, "UNAUTHENTICATED": 401, "PERMISSION_DENIED": 403,
	"NOT_FOUND": 404, "RESOURCE_EXHAUSTED": 429, "INTERNAL": 500, "UNAVAILABLE": 503, "DEADLINE_EXCEEDED": 504,
}

// errorStatus is the HTTP status an error object stands for: its code when that
// is an error status, else the status name it carries, else 502.
func errorStatus(e gjson.Result) int {
	if c := e.Get("code"); c.Type == gjson.Number && c.Int() >= 400 && c.Int() <= 599 {
		return int(c.Int())
	}
	for _, name := range []string{e.Get("code").String(), e.Get("status").String()} {
		if s, ok := rpcHTTP[name]; ok {
			return s
		}
	}
	return http.StatusBadGateway
}

// rpcName is the status name for an HTTP status.
func rpcName(status int) string {
	switch status {
	case 400:
		return "INVALID_ARGUMENT"
	case 401:
		return "UNAUTHENTICATED"
	case 403:
		return "PERMISSION_DENIED"
	case 404:
		return "NOT_FOUND"
	case 429:
		return "RESOURCE_EXHAUSTED"
	case 500:
		return "INTERNAL"
	case 504:
		return "DEADLINE_EXCEEDED"
	}
	return "UNAVAILABLE"
}

// permissionDelay is how long to wait before the next try of a 403 that says the
// plan user is still being enabled, and whether there is a next try at all.
func permissionDelay(status int, raw []byte, attempt int) (time.Duration, bool) {
	if status != http.StatusForbidden || attempt >= len(permissionDelays) {
		return 0, false
	}
	if !permissionPropagat.Match(raw) {
		return 0, false
	}
	return permissionDelays[attempt], true
}

// classify rewrites a failed answer into the status and the error object this
// router passes on. Google says what is wrong with the plan in several ways, and
// each is turned into the one thing the account's owner can act on.
func classify(status int, h http.Header, raw []byte, now time.Time) (int, []byte) {
	parsed := gjson.ParseBytes(raw)
	if parsed.IsArray() {
		parsed = parsed.Get("0")
	}
	e := parsed.Get("error")
	message := e.Get("message").String()
	if message == "" && e.Type == gjson.String {
		message = e.String()
	}
	if message == "" {
		message = strings.TrimSpace(string(raw))
	}
	if message == "" {
		message = "HTTP " + strconv.Itoa(status)
	}
	message = text.StripMarkup(message, 300)
	wire := string(raw)

	switch {
	case status == http.StatusTooManyRequests:
		return quotaFailure(e, message, h, now)
	case status == http.StatusForbidden && scopeInsufficient.MatchString(wire):
		return reply(status, "The "+planName+" access was not granted for this Google account. Reconnect and approve access.", 0)
	case status == http.StatusForbidden && permissionPropagat.MatchString(message):
		return reply(http.StatusServiceUnavailable, "Google is still enabling the "+planName+" for this account. Try again in a minute.", 0)
	case status == http.StatusForbidden && !configProblem.MatchString(wire):
		return reply(status, "This Google account doesn't have an eligible "+planName+" (https://ai.dev/ultra).", 0)
	case status == http.StatusBadRequest && unsupportedPlan.MatchString(message):
		return reply(status, unavailableMessage, 0)
	case status == http.StatusBadRequest && unsupportedPlace.MatchString(message):
		return reply(status, "Gemini API access isn't available in your region ("+message+")", 0)
	}
	return reply(status, message, 0)
}

const unavailableMessage = "This model or feature isn't available on the " + planName + ". Switch to another Gemini model."

// quotaFailure reads a 429. A plan that lacks the model answers as a 400 of the
// request, which locks nothing; the monthly allowance is shared by every plan
// model and ends at a time; anything else is Google pacing the account.
func quotaFailure(e gjson.Result, message string, h http.Header, now time.Time) (int, []byte) {
	wait, hasWait := retryDelay(e, h, now)
	switch classifyQuota(e, message, wait, hasWait) {
	case "unavailable":
		return reply(http.StatusBadRequest, unavailableMessage, 0)
	case "allowance":
		var reset time.Duration
		if hasWait && wait >= resetCountdownMin {
			reset = wait
		}
		return reply(http.StatusTooManyRequests, "You've reached your monthly "+planName+" allowance in third-party apps. Every plan model shares it.", reset)
	}
	return reply(http.StatusTooManyRequests, "Google is limiting requests right now: "+message, 0)
}

// reply is the error object, with the seconds until the limit ends when known.
func reply(status int, message string, reset time.Duration) (int, []byte) {
	e := map[string]any{"code": status, "status": rpcName(status), "message": message}
	if reset > 0 {
		e["resets_in_seconds"] = int64(reset / time.Second)
	}
	raw, _ := codec.Marshal(map[string]any{"error": e})
	return status, raw
}

// retryDelay is the wait Google asks for: the retry info of the error, else the
// Retry-After header.
func retryDelay(e gjson.Result, h http.Header, now time.Time) (time.Duration, bool) {
	for _, d := range e.Get("details").Array() {
		if strings.HasSuffix(d.Get("@type").String(), "google.rpc.RetryInfo") {
			if wait, ok := delayWithin(d.Get("retryDelay").String(), maxRetryDelay); ok {
				return wait, true
			}
		}
	}
	if at := executor.RetryAt(h, now); !at.IsZero() {
		return at.Sub(now), true
	}
	return 0, false
}

// quotaViolation is the quota the error names: the one with an allowance id when
// there is one, else the first.
func quotaViolation(e gjson.Result) (allowance bool, zero bool) {
	for _, d := range e.Get("details").Array() {
		if !strings.HasSuffix(d.Get("@type").String(), "google.rpc.QuotaFailure") {
			continue
		}
		vs := d.Get("violations").Array()
		if len(vs) == 0 {
			return false, false
		}
		v := vs[0]
		for _, c := range vs {
			if allowanceQuotaID.MatchString(c.Get("quotaId").String()) {
				v = c
				break
			}
		}
		val := strings.TrimSpace(v.Get("quotaValue").String())
		return allowanceQuotaID.MatchString(v.Get("quotaId").String()), val != "" && isZero(val)
	}
	return false, false
}

func isZero(s string) bool {
	n, err := strconv.ParseFloat(s, 64)
	return err == nil && n == 0
}

// classifyQuota sorts a 429 into "unavailable" (the plan lacks the model or the
// feature), "allowance" (the monthly allowance, account-wide) or "burst".
func classifyQuota(e gjson.Result, message string, wait time.Duration, hasWait bool) string {
	allowance := allowanceText.MatchString(message)
	sanitized := sanitizedQuota.FindStringSubmatch(message)
	quotaAllowance, quotaZero := quotaViolation(e)
	upgradeOnly := upgradeTier.MatchString(message) && !retryIn.MatchString(message) && !hasWait
	if (sanitized != nil && sanitized[1] == "0") || (!allowance && (quotaZero || upgradeOnly)) {
		return "unavailable"
	}
	if allowance || sanitized != nil || quotaAllowance || (hasWait && wait >= resetCountdownMin) {
		return "allowance"
	}
	return "burst"
}
