package deeprelay

import (
	"context"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	quotatest "github.com/dimaskiddo/rllmx/tests/quota"
)

func readDeepRelay(t *testing.T, s *quotatest.Stub, data string) (quota.Reading, error) {
	t.Helper()
	conn := quotatest.Conn("deeprelay", "apikey", data)
	r := quotatest.Reader(s, conn, "secret")
	entry, _ := r.Entry("deeprelay")
	return Read(context.Background(), r, entry, quota.Access{Token: "secret", Conn: conn})
}

func TestDeepRelayReadsTheWalletTheBurnRateAndTheSpend(t *testing.T) {
	s := quotatest.NewStub().
		On("api.deeprelay.ai", "/v1/billing/balance", `{"balance_cents":445,"balance_dollars":4.45,"burn_cents_per_hour":150}`).
		On("api.deeprelay.ai", "/v1/usage", `{"data":[{"cost_cents":120,"bucket_start":"2026-11-10T00:00:00Z"},{"cost_cents":80,"bucket_start":"2026-11-09T00:00:00Z"}]}`)
	out, err := readDeepRelay(t, s, "")
	if err != nil {
		t.Fatal(err)
	}
	bal := out.Quotas["Balance ($)"]
	if !bal.Credit || bal.Total != 4.45 || bal.Currency != "USD" || bal.Unlimited {
		t.Errorf("balance %+v", bal)
	}
	if burn := out.Quotas["Burn rate ($/h)"]; burn.Used != 1.5 || !burn.Unlimited {
		t.Errorf("burn %+v", burn)
	}
	if spend := out.Quotas["Spend (30d)"]; spend.Used != 2 || !spend.Unlimited {
		t.Errorf("spend %+v", spend)
	}
	if got := s.Header("api.deeprelay.ai/v1/billing/balance", "Authorization"); got != "Bearer secret" {
		t.Errorf("authorization %q", got)
	}
}

func TestDeepRelayFallsBackToCentsAndOmitsWhatIsEmpty(t *testing.T) {
	s := quotatest.NewStub().
		On("api.deeprelay.ai", "/v1/billing/balance", `{"balance_cents":250,"burn_cents_per_hour":0}`).
		On("api.deeprelay.ai", "/v1/usage", `{"data":[]}`)
	out, err := readDeepRelay(t, s, "")
	if err != nil {
		t.Fatal(err)
	}
	if out.Quotas["Balance ($)"].Total != 2.5 {
		t.Errorf("cents not read: %+v", out.Quotas)
	}
	if _, ok := out.Quotas["Burn rate ($/h)"]; ok {
		t.Error("a zero burn rate is a row of nothing")
	}
	if _, ok := out.Quotas["Spend (30d)"]; ok {
		t.Error("an empty history is a row of nothing")
	}
}

func TestDeepRelaySpendNeverFailsTheBalanceRow(t *testing.T) {
	s := quotatest.NewStub().
		On("api.deeprelay.ai", "/v1/billing/balance", `{"balance_dollars":1}`).
		Code("api.deeprelay.ai", "/v1/usage", 500)
	out, err := readDeepRelay(t, s, "")
	if err != nil || out.Quotas["Balance ($)"].Total != 1 || out.Message != "" {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestDeepRelayShowsAnEmptyWalletAsSpentAndIgnoresAFailedHistory(t *testing.T) {
	s := quotatest.NewStub().
		On("api.deeprelay.ai", "/v1/billing/balance", `{"balance_cents":0}`).
		Code("api.deeprelay.ai", "/v1/usage", 500).
		On("api.deeprelay.ai", "/v1/usage", `{"data":[{"cost_cents":900}]}`)
	out, err := readDeepRelay(t, s, "")
	if err != nil {
		t.Fatal(err)
	}
	if w := out.Quotas["Balance ($)"]; w.Total != 0 || w.RemainingPercentage != 0 {
		t.Errorf("an empty wallet reads as money left: %+v", w)
	}
	if _, ok := out.Quotas["Spend (30d)"]; ok {
		t.Errorf("the body of a failed history call was read: %+v", out.Quotas)
	}
}

func TestDeepRelayNamesAKeyWithoutTheBillingScope(t *testing.T) {
	s := quotatest.NewStub().
		Code("api.deeprelay.ai", "/v1/billing/balance", 403).
		On("api.deeprelay.ai", "/v1/billing/balance", `{"error":{"code":"insufficient_scope"}}`)
	out, err := readDeepRelay(t, s, "")
	if err != nil {
		t.Fatalf("a scope refusal is a message, not a renewable failure: %v", err)
	}
	if !strings.Contains(out.Message, "billing:read") {
		t.Errorf("the message does not name the missing scope: %q", out.Message)
	}
}
