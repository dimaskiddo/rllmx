package googleaiplan

import (
	"context"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	quotatest "github.com/dimaskiddo/rllmx/tests/quota"
)

const host = "generativelanguage.googleapis.com"

func path(model string) string { return "/v1alpha/models/" + model + quotaMethod }

var planModels = []string{"gemini-4-hydrogen", "gemini-4-neon", "gemini-4-carbon", "gemini-3.5-flash-lite", "gemini-flash-lite-latest"}

func read(t *testing.T, s *quotatest.Stub) (quota.Reading, error) {
	t.Helper()
	conn := quotatest.Conn("google-ai-plan", "oauth", "")
	r := quotatest.Reader(s, conn, "secret")
	entry, ok := r.Entry("google-ai-plan")
	if !ok {
		t.Fatal("no google-ai-plan entry")
	}
	return Read(context.Background(), r, entry, quota.Access{Token: "secret", Conn: conn})
}

func TestTheFirstModelThatAnswersDescribesTheWholeAccount(t *testing.T) {
	s := quotatest.NewStub().On(host, path("gemini-4-hydrogen"), `{"quotaItems":[`+
		`{"type":"tokens","remainingPercentage":75,"resetTime":"2026-11-20T00:00:00Z"},`+
		`{"type":"requests","remainingPercentage":40}]}`)
	out, err := read(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Plan != planName || out.Message != "" {
		t.Fatalf("%+v", out)
	}
	tok := out.Quotas["gemini-4-hydrogen"]
	if tok.Used != 25 || tok.RemainingPercentage != 75 || tok.ResetAt == nil || tok.DisplayName != "gemini-4-hydrogen" {
		t.Errorf("tokens %+v", tok)
	}
	if req := out.Quotas["gemini-4-hydrogen:requests"]; req.Used != 60 || req.RemainingPercentage != 40 {
		t.Errorf("requests %+v", req)
	}
	if len(s.Calls()) != 1 {
		t.Errorf("asked %v", s.Calls())
	}
	if got := s.Header(host+path("gemini-4-hydrogen"), "Authorization"); got != "Bearer secret" {
		t.Errorf("authorization %q", got)
	}
}

func TestAMissingPercentageMeansTheAllowanceIsSpent(t *testing.T) {
	s := quotatest.NewStub().On(host, path("gemini-4-hydrogen"), `{"quotaItems":[{"type":"tokens"}]}`)
	out, err := read(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if q := out.Quotas["gemini-4-hydrogen"]; q.Used != 100 || q.RemainingPercentage != 0 {
		t.Errorf("%+v", q)
	}
}

func TestTwoUntypedItemsKeepTheirOwnRows(t *testing.T) {
	s := quotatest.NewStub().On(host, path("gemini-4-hydrogen"), `{"quotaItems":[{"remainingPercentage":50},{"remainingPercentage":20}]}`)
	out, err := read(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if out.Quotas["gemini-4-hydrogen"].Used != 50 || out.Quotas["gemini-4-hydrogen#1"].Used != 80 {
		t.Errorf("%+v", out.Quotas)
	}
}

func TestAModelWithNothingToReadIsSkipped(t *testing.T) {
	s := quotatest.NewStub().
		Code(host, path("gemini-4-hydrogen"), 404).
		On(host, path("gemini-4-neon"), `{}`).
		On(host, path("gemini-4-carbon"), `{"quotaItems":[{"type":"tokens","remainingPercentage":90}]}`)
	out, err := read(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := out.Quotas["gemini-4-carbon"]; !ok || len(out.Quotas) != 1 {
		t.Errorf("%+v", out.Quotas)
	}
	if len(s.Calls()) != 3 {
		t.Errorf("asked %v", s.Calls())
	}
}

func TestARefusedTokenStopsTheSearchAtOnce(t *testing.T) {
	s := quotatest.NewStub().Code(host, path("gemini-4-hydrogen"), 401)
	out, err := read(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Message, "authentication failed") || len(s.Calls()) != 1 {
		t.Errorf("%q after %v", out.Message, s.Calls())
	}
}

func TestWhenNoModelAnswersTheFirstStatusIsTold(t *testing.T) {
	for name, tc := range map[string]struct {
		code int
		want string
	}{
		"no plan":   {403, "eligible"},
		"an outage": {500, "answered 500"},
		"no data":   {200, "no quota data"},
	} {
		t.Run(name, func(t *testing.T) {
			s := quotatest.NewStub()
			for _, m := range planModels {
				s.Code(host, path(m), tc.code)
			}
			out, err := read(t, s)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.Message, tc.want) || len(out.Quotas) != 0 {
				t.Fatalf("%+v", out)
			}
			if len(s.Calls()) != len(planModels) {
				t.Errorf("asked %v", s.Calls())
			}
		})
	}
}
