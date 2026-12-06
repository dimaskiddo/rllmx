package cursor

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	quotatest "github.com/dimaskiddo/rllmx/tests/quota"
)

// The usage fallback is the second call: a refused token there is the retryable
// error, not a message that the account has no quota.
func TestCursorFallbackRefusalIsRetryable(t *testing.T) {
	s := quotatest.NewStub().
		Code("api2.cursor.sh", "/aiserver.v1.DashboardService/GetCurrentPeriodUsage", http.StatusOK).
		Code("api2.cursor.sh", "/auth/usage", http.StatusUnauthorized)
	conn := quotatest.Conn("cursor", "oauth", "")
	r := quotatest.Reader(s, conn, "tok")
	entry, _ := r.Entry("cursor")
	if _, err := Read(context.Background(), r, entry, quota.Access{Conn: conn, Token: "tok"}); !errors.Is(err, quota.ErrAuth) {
		t.Fatalf("err = %v, want quota.ErrAuth", err)
	}
}
