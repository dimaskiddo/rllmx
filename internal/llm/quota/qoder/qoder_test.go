package qoder

import (
	"context"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	quotatest "github.com/dimaskiddo/rllmx/tests/quota"
)

// A personal token is exchanged for a job token once, then read as a bearer.
func TestQoderExchangesAPersonalTokenOnce(t *testing.T) {
	s := quotatest.NewStub().
		On("openapi.qoder.sh", "/api/v1/jobToken/exchange", `{"token":"jt-1","expires_in":3600}`).
		On("openapi.qoder.sh", "/api/v2/quota/usage", `{"userQuota":{"total":100,"used":10,"unit":"credits"},"expiresAt":253402214400000}`)
	conn := quotatest.Conn("qoder", "apikey", "")
	r := quotatest.Reader(s, conn, "pt-abc")
	entry, _ := r.Entry("qoder")
	for range 2 {
		out, err := Read(context.Background(), r, entry, quota.Access{Token: "pt-abc", Conn: conn})
		if err != nil {
			t.Fatal(err)
		}
		q, ok := out.Quotas["user"]
		if !ok || q.Used != 10 || q.Total != 100 || q.ResetAt != nil {
			t.Fatalf("%+v", out)
		}
	}
	exchanges := 0
	for _, call := range s.Calls() {
		if strings.HasSuffix(call, "/api/v1/jobToken/exchange") {
			exchanges++
		}
	}
	if exchanges != 1 {
		t.Fatalf("the token was exchanged %d times", exchanges)
	}
}
