package openrouter

import (
	"context"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	quotatest "github.com/dimaskiddo/rllmx/tests/quota"
)

const (
	host    = "openrouter.ai"
	keyPath = "/api/v1/key"
	credits = "/api/v1/credits"
)

func read(t *testing.T, s *quotatest.Stub) quota.Reading {
	t.Helper()
	conn := quotatest.Conn("openrouter", "apikey", "")
	r := quotatest.Reader(s, conn, "secret")
	entry, ok := r.Entry("openrouter")
	if !ok {
		t.Fatal("no openrouter entry")
	}
	out, err := Read(context.Background(), r, entry, quota.Access{Token: "secret", Conn: conn})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAPaidKeyWithABudgetReadsTheBudgetAndTheFreeCounter(t *testing.T) {
	s := quotatest.NewStub().On(host, keyPath, `{"data":{"is_free_tier":false,`+
		`"effective_budget":{"limit_usd":50,"spend_usd":10,"resets_at":"2026-12-01T00:00:00Z"},`+
		`"free_model_daily_requests":{"limit":50,"used":5}}}`)
	out := read(t, s)
	if b := out.Quotas["Budget"]; b.Total != 50 || b.Used != 10 || b.RemainingPercentage != 80 || b.ResetAt == nil {
		t.Errorf("budget %+v", b)
	}
	if f := out.Quotas["Free requests"]; f.Total != 50 || f.Used != 5 || f.ResetAt == nil {
		t.Errorf("free requests %+v", f)
	}
	if s.Counted(host+credits) != 0 {
		t.Error("the credits call is for a key with no budget of its own")
	}
}

func TestAPaidKeyWithNoBudgetAddsItsCredits(t *testing.T) {
	s := quotatest.NewStub().
		On(host, keyPath, `{"data":{"is_free_tier":false}}`).
		On(host, credits, `{"data":{"total_credits":100,"total_usage":40}}`)
	c := read(t, s).Quotas["Credits"]
	if c.Total != 100 || c.Used != 40 || c.RemainingPercentage != 60 || !c.Credit || c.Currency != "USD" || c.DisplayName != "Credits" {
		t.Errorf("credits %+v", c)
	}
}

func TestAFailedCreditsCallNeverFailsTheRead(t *testing.T) {
	s := quotatest.NewStub().
		On(host, keyPath, `{"data":{"is_free_tier":false}}`).
		Code(host, credits, 500)
	out := read(t, s)
	if out.Message != "" {
		t.Errorf("message %q", out.Message)
	}
	if c, ok := out.Quotas["Credits"]; !ok || c.Total != 0 {
		t.Errorf("credits %+v %v", c, ok)
	}
}

func TestAFreeKeyHasNoBudgetAndNoCredits(t *testing.T) {
	s := quotatest.NewStub().On(host, keyPath, `{"data":{"is_free_tier":true,`+
		`"effective_budget":{"limit_usd":50,"spend_usd":10},`+
		`"free_model_daily_requests":{"limit":50,"used":50}}}`)
	out := read(t, s)
	if _, ok := out.Quotas["Budget"]; ok {
		t.Error("a free key's budget was shown")
	}
	if _, ok := out.Quotas["Credits"]; ok {
		t.Error("a free key was given a credits row")
	}
	if f := out.Quotas["Free requests"]; f.RemainingPercentage != 0 || f.Total != 50 {
		t.Errorf("free requests %+v", f)
	}
}

func TestANullLimitIsNotAZeroLimit(t *testing.T) {
	s := quotatest.NewStub().On(host, keyPath, `{"data":{"is_free_tier":false,`+
		`"effective_budget":{"limit_usd":null,"spend_usd":3},`+
		`"free_model_daily_requests":{"limit":null,"used":3}}}`)
	out := read(t, s)
	if _, ok := out.Quotas["Budget"]; ok {
		t.Error("a budget with no limit became a row")
	}
	if _, ok := out.Quotas["Free requests"]; ok {
		t.Error("a counter with no limit became a row")
	}
}

func TestTheKeyAnswerIsReadByWhatItIs(t *testing.T) {
	for name, tc := range map[string]struct {
		s    *quotatest.Stub
		want string
	}{
		"a refused key":     {quotatest.NewStub().Code(host, keyPath, 401), "authentication failed"},
		"a forbidden key":   {quotatest.NewStub().Code(host, keyPath, 403), "authentication failed"},
		"an outage":         {quotatest.NewStub().Code(host, keyPath, 500), "answered 500"},
		"not an object":     {quotatest.NewStub().On(host, keyPath, `[1]`), "not JSON"},
		"no data member":    {quotatest.NewStub().On(host, keyPath, `{"error":"x"}`), "not JSON"},
		"a data non-object": {quotatest.NewStub().On(host, keyPath, `{"data":"x"}`), "not JSON"},
	} {
		t.Run(name, func(t *testing.T) {
			out := read(t, tc.s)
			if !strings.Contains(out.Message, tc.want) || len(out.Quotas) != 0 {
				t.Fatalf("%+v", out)
			}
		})
	}
}
