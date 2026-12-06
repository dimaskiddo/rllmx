package grokcli

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	quotatest "github.com/dimaskiddo/rllmx/tests/quota"
)

func read(t *testing.T, s *quotatest.Stub) (quota.Reading, error) {
	t.Helper()
	conn := quotatest.Conn("grok-cli", "oauth", "")
	r := quotatest.Reader(s, conn, "tok")
	entry, _ := r.Entry("grok-cli")
	return Read(context.Background(), r, entry, quota.Access{Conn: conn, Token: "tok"})
}

const host = "cli-chat-proxy.grok.com"

// A refused token is the retryable error, so the connection is renewed; any
// other bad status is a soft message and never a failure.
func TestGrokBillingRefusalsAreNotSwallowed(t *testing.T) {
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		s := quotatest.NewStub().Code(host, "/v1/billing", code)
		if _, err := read(t, s); !errors.Is(err, quota.ErrAuth) {
			t.Errorf("status %d: err = %v, want quota.ErrAuth", code, err)
		}
	}
	out, err := read(t, quotatest.NewStub().Code(host, "/v1/billing", http.StatusBadGateway))
	if err != nil || out.Message == "" {
		t.Fatalf("a 502 = %+v, %v, want a soft message", out, err)
	}
}

// The plan name is a bonus: a refused plan lookup must not turn good limits
// into an error, and must not let its body (which a refusal may fill) name the
// plan.
func TestGrokPlanFailureKeepsTheLimitsAndIgnoresTheBody(t *testing.T) {
	s := quotatest.NewStub().
		On(host, "/v1/billing", `{"val":{"monthly_limit":100,"monthly_used":40}}`).
		On(host, "/v1/user", `{"subscription":{"name":"FROM-A-REFUSAL"}}`).
		Code(host, "/v1/user", http.StatusUnauthorized)
	out, err := read(t, s)
	if err != nil {
		t.Fatalf("a failed plan lookup failed the reading: %v", err)
	}
	if len(out.Quotas) == 0 {
		t.Fatalf("the limits were lost: %+v", out)
	}
	if out.Plan == "FROM-A-REFUSAL" {
		t.Fatal("the body of a refused answer named the plan")
	}

	ok := quotatest.NewStub().
		On(host, "/v1/billing", `{"val":{"monthly_limit":100,"monthly_used":40}}`).
		On(host, "/v1/user", `{"subscription":{"name":"SuperGrok"}}`)
	out, err = read(t, ok)
	if err != nil || out.Plan != "SuperGrok" {
		t.Fatalf("a good plan lookup = %q, %v", out.Plan, err)
	}
}
