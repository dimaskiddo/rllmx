package commandcode

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	quotatest "github.com/dimaskiddo/rllmx/tests/quota"
)

func TestACommandCodeOrgIdIsEscapedInTheBillingQuery(t *testing.T) {
	if got := commandCodeURL("/alpha/billing/credits", "org&admin=1#x y"); got != commandCodeBase+"/alpha/billing/credits?orgId=org%26admin%3D1%23x+y" {
		t.Fatalf("the org id reached the query as it came: %s", got)
	}
	if got := commandCodeURL("/alpha/billing/credits", ""); got != commandCodeBase+"/alpha/billing/credits" {
		t.Fatalf("no org: %s", got)
	}
}

const ccHost = "api.commandcode.ai"

func readCC(t *testing.T, s *quotatest.Stub) (quota.Reading, error) {
	t.Helper()
	conn := quotatest.Conn("commandcode", "apikey", "")
	r := quotatest.Reader(s, conn, "key")
	entry, _ := r.Entry("commandcode")
	return Read(context.Background(), r, entry, quota.Access{Conn: conn, Token: "key"})
}

// Both required calls hand a refusal back as the retryable error, and the
// subscription call, which only adds the plan name, never fails the reading.
func TestCommandCodeRefusalsAreRetryableAndTheSubscriptionIsOptional(t *testing.T) {
	whoami := `{"org":{"id":"o1"}}`
	if _, err := readCC(t, quotatest.NewStub().Code(ccHost, "/alpha/whoami", http.StatusUnauthorized)); !errors.Is(err, quota.ErrAuth) {
		t.Errorf("whoami refused: %v, want quota.ErrAuth", err)
	}
	refusedCredits := quotatest.NewStub().On(ccHost, "/alpha/whoami", whoami).Code(ccHost, "/alpha/billing/credits", http.StatusForbidden)
	if _, err := readCC(t, refusedCredits); !errors.Is(err, quota.ErrAuth) {
		t.Errorf("credits refused: %v, want quota.ErrAuth", err)
	}
	ok := quotatest.NewStub().On(ccHost, "/alpha/whoami", whoami).
		On(ccHost, "/alpha/billing/credits", `{"monthlyCredits":5}`).
		Code(ccHost, "/alpha/billing/subscriptions", http.StatusInternalServerError)
	if _, err := readCC(t, ok); err != nil {
		t.Errorf("a failed subscription lookup failed the reading: %v", err)
	}
}
