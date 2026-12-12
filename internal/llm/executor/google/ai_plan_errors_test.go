package google

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

func classified(status int, header http.Header, raw string) (int, gjson.Result) {
	code, body := classify(status, header, []byte(raw), time.Unix(1_700_000_000, 0))
	return code, gjson.ParseBytes(body)
}

func quotaError(message, details string) string {
	return `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"` + message + `","details":[` + details + `]}}`
}

func TestAPlanThatLacksTheModelIs400ForTheRequestAndNeverALock(t *testing.T) {
	for name, raw := range map[string]string{
		"a quota of zero in the details": quotaError("Quota exceeded", `{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"GenerateRequestsPerMinute","quotaValue":"0"}]}`),
		"a zero in the sanitized text":   quotaError("Rate limit exceeded for model x (limit: 0 requests per month)", ``),
		"an upgrade and nothing else":    quotaError("Please upgrade your tier to use this model.", ``),
	} {
		status, body := classified(429, nil, raw)
		if status != 400 || body.Get("error.code").Int() != 400 || body.Get("error.message").String() == "" || body.Get("error.resets_in_seconds").Exists() {
			t.Errorf("%s: %d %s", name, status, body.Raw)
		}
	}
}

func TestTheMonthlyAllowanceIsA429ThatNamesWhenItEndsOnceItIsFarOff(t *testing.T) {
	retry := func(s string) string {
		return `{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"` + s + `"}`
	}
	status, body := classified(429, nil, quotaError("You have reached your monthly allowance", retry("86400s")))
	if status != 429 || body.Get("error.resets_in_seconds").Int() != 86400 {
		t.Fatalf("%d %s", status, body.Raw)
	}
	status, body = classified(429, nil, quotaError("You've reached today's limit", ``))
	if status != 429 || body.Get("error.resets_in_seconds").Exists() {
		t.Fatalf("no wait was given, so none is promised: %d %s", status, body.Raw)
	}
	status, body = classified(429, nil, quotaError("quota", `{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"PerMonthPerUser","quotaValue":"100"}]}`+","+retry("301s")))
	if status != 429 || body.Get("error.resets_in_seconds").Int() != 301 {
		t.Fatalf("%d %s", status, body.Raw)
	}
}

func TestAShortWaitIsABurstAndKeepsGooglesWords(t *testing.T) {
	status, body := classified(429, nil, quotaError("Too many requests, retry in 20s", `{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"20s"}`))
	if status != 429 || body.Get("error.resets_in_seconds").Exists() || !strings.Contains(body.Get("error.message").String(), "retry in 20s") {
		t.Fatalf("%d %s", status, body.Raw)
	}
	// The wait can come from the header instead of the body.
	status, body = classified(429, http.Header{"Retry-After": {"900"}}, quotaError("busy", ``))
	if status != 429 || body.Get("error.resets_in_seconds").Int() != 900 {
		t.Fatalf("%d %s", status, body.Raw)
	}
}

func TestEach403SaysWhatIsWrongWithTheAccount(t *testing.T) {
	scope := `{"error":{"code":403,"message":"Request had insufficient authentication scopes.","details":[{"reason":"ACCESS_TOKEN_SCOPE_INSUFFICIENT"}]}}`
	provisioning := `{"error":{"code":403,"message":"The caller does not have permission. Propagation of the new permission may take a few minutes."}}`
	other := `{"error":{"code":403,"message":"Permission denied"}}`
	disabled := `{"error":{"code":403,"message":"Gemini API has not been used in project 1 or it is disabled.","status":"PERMISSION_DENIED","details":[{"reason":"SERVICE_DISABLED"}]}}`
	if s, b := classified(403, nil, scope); s != 403 || !strings.Contains(b.Get("error.message").String(), "Reconnect") {
		t.Errorf("scope: %d %s", s, b.Raw)
	}
	if s, b := classified(403, nil, provisioning); s != 503 || !strings.Contains(b.Get("error.message").String(), "still") {
		t.Errorf("provisioning: %d %s", s, b.Raw)
	}
	if s, b := classified(403, nil, other); s != 403 || !strings.Contains(b.Get("error.message").String(), "eligible") {
		t.Errorf("ineligible: %d %s", s, b.Raw)
	}
	if s, b := classified(403, nil, disabled); s != 403 || !strings.Contains(b.Get("error.message").String(), "disabled") {
		t.Errorf("a configuration problem was blamed on the plan: %d %s", s, b.Raw)
	}
}

func TestA400AboutThePlanOrThePlaceIsRewrittenAndOthersAreLeftAlone(t *testing.T) {
	if s, b := classified(400, nil, `{"error":{"message":"This feature is not supported for per-user quota"}}`); s != 400 || !strings.Contains(b.Get("error.message").String(), "isn't available") {
		t.Errorf("%d %s", s, b.Raw)
	}
	if s, b := classified(400, nil, `{"error":{"message":"User location is not supported for the API use."}}`); s != 400 || !strings.Contains(b.Get("error.message").String(), "region") {
		t.Errorf("%d %s", s, b.Raw)
	}
	if s, b := classified(400, nil, `{"error":{"message":"bad field x"}}`); s != 400 || b.Get("error.message").String() != "bad field x" {
		t.Errorf("%d %s", s, b.Raw)
	}
}

func TestAnErrorThatArrivesAsAnArrayOrAsTextIsStillRead(t *testing.T) {
	if s, b := classified(401, nil, `[{"error":{"code":401,"message":"Request had invalid authentication credentials."}}]`); s != 401 || b.Get("error.message").String() != "Request had invalid authentication credentials." {
		t.Errorf("%d %s", s, b.Raw)
	}
	if s, b := classified(500, nil, `upstream exploded`); s != 500 || b.Get("error.message").String() != "upstream exploded" {
		t.Errorf("%d %s", s, b.Raw)
	}
	if s, b := classified(502, nil, ``); s != 502 || b.Get("error.message").String() != "HTTP 502" {
		t.Errorf("%d %s", s, b.Raw)
	}
}

func TestAnErrorEventMapsToTheStatusItNamesElseA502(t *testing.T) {
	for in, want := range map[string]int{
		`{"code":429}`:                   429,
		`{"code":"RESOURCE_EXHAUSTED"}`:  429,
		`{"status":"PERMISSION_DENIED"}`: 403,
		`{"status":"INVALID_ARGUMENT"}`:  400,
		`{"status":"DEADLINE_EXCEEDED"}`: 504,
		`{"code":200}`:                   502,
		`{"code":"mystery"}`:             502,
		`{}`:                             502,
	} {
		if got := errorStatus(gjson.Parse(in)); got != want {
			t.Errorf("%s: %d, want %d", in, got, want)
		}
	}
}

func TestThePermissionDelaysAreOnlyForTheProvisioningRefusal(t *testing.T) {
	prov := []byte(`{"error":{"message":"Propagation of the new permission may take a few minutes."}}`)
	for attempt, want := range []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 15 * time.Second} {
		if d, ok := permissionDelay(403, prov, attempt); !ok || d != want {
			t.Errorf("attempt %d: %v %v", attempt, d, ok)
		}
	}
	if _, ok := permissionDelay(403, prov, 4); ok {
		t.Error("a fifth try was allowed")
	}
	if _, ok := permissionDelay(403, []byte(`{"error":{"message":"denied"}}`), 0); ok {
		t.Error("another 403 was retried")
	}
	if _, ok := permissionDelay(429, prov, 0); ok {
		t.Error("another status was retried")
	}
}

// A delay too long to be a reset is no reset: it is left out, never turned into
// a duration that overflowed.
func TestADelayBeyondAYearPromisesNoReset(t *testing.T) {
	retry := `{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"99999999999s"}`
	status, body := classified(429, nil, quotaError("You have reached your monthly allowance", retry))
	if status != 429 || body.Get("error.resets_in_seconds").Exists() {
		t.Fatalf("%d %s", status, body.Raw)
	}
	retry = `{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"2592000s"}`
	status, body = classified(429, nil, quotaError("You have reached your monthly allowance", retry))
	if status != 429 || body.Get("error.resets_in_seconds").Int() != 2592000 {
		t.Fatalf("a month away is still named: %d %s", status, body.Raw)
	}
}
