package synthetic

import (
	"context"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	quotatest "github.com/dimaskiddo/rllmx/tests/quota"
)

func readSynthetic(t *testing.T, s *quotatest.Stub, data string) (quota.Reading, error) {
	t.Helper()
	conn := quotatest.Conn("synthetic", "apikey", data)
	r := quotatest.Reader(s, conn, "secret")
	entry, _ := r.Entry("synthetic")
	return Read(context.Background(), r, entry, quota.Access{Token: "secret", Conn: conn})
}

func TestSyntheticReadsItsRequestBucketsAndTheWeeklyPool(t *testing.T) {
	s := quotatest.NewStub().On("api.synthetic.new", "/v2/quotas", `{
		"subscription":{"limit":500,"requests":125,"renewsAt":"2026-11-20T00:00:00Z"},
		"search":{"hourly":{"limit":250,"requests":250,"renewsAt":"2026-11-18T10:00:00Z"}},
		"planWeeklyLimit":{"nextRegenAt":"2026-11-19T00:00:00Z","percentRemaining":84.5,"nextRegenPercent":2}}`)
	out, err := readSynthetic(t, s, "")
	if err != nil {
		t.Fatal(err)
	}
	if out.Plan != "Synthetic" {
		t.Errorf("plan %q", out.Plan)
	}
	sub := out.Quotas["Subscription"]
	if sub.Used != 125 || sub.Total != 500 || sub.RemainingPercentage != 75 || sub.ResetAt == nil {
		t.Errorf("subscription %+v", sub)
	}
	if h := out.Quotas["Search (Hourly)"]; h.Used != 250 || h.Total != 250 || h.RemainingPercentage != 0 {
		t.Errorf("search %+v", h)
	}
	if w := out.Quotas["Weekly"]; w.Total != 100 || w.Used != 15.5 || w.RemainingPercentage != 84.5 || w.ResetAt == nil {
		t.Errorf("weekly %+v", w)
	}
	if got := s.Header("api.synthetic.new/v2/quotas", "Authorization"); got != "Bearer secret" {
		t.Errorf("authorization %q", got)
	}
}

func TestSyntheticSkipsABucketItDoesNotHave(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		rows []string
	}{
		"no limit":          {`{"subscription":{"limit":0,"requests":0}}`, nil},
		"empty pool":        {`{"subscription":{"limit":10,"requests":1},"planWeeklyLimit":{}}`, []string{"Subscription"}},
		"null remaining":    {`{"planWeeklyLimit":{"percentRemaining":null}}`, nil},
		"requests over cap": {`{"subscription":{"limit":10,"requests":99}}`, []string{"Subscription"}},
	} {
		out, err := readSynthetic(t, quotatest.NewStub().On("api.synthetic.new", "/v2/quotas", tc.body), "")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(out.Quotas) != len(tc.rows) {
			t.Errorf("%s: rows %v, want %v", name, out.Quotas, tc.rows)
		}
		for _, row := range tc.rows {
			if _, ok := out.Quotas[row]; !ok {
				t.Errorf("%s: no %q row", name, row)
			}
		}
		if len(tc.rows) == 0 && out.Message == "" {
			t.Errorf("%s: no rows and no message", name)
		}
	}
	out, _ := readSynthetic(t, quotatest.NewStub().On("api.synthetic.new", "/v2/quotas", `{"subscription":{"limit":10,"requests":99}}`), "")
	if q := out.Quotas["Subscription"]; q.Used != 10 || q.RemainingPercentage != 0 {
		t.Errorf("a count above its cap was not held to it: %+v", q)
	}
}
