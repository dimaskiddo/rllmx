package minimaxcode

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	quotatest "github.com/dimaskiddo/rllmx/tests/quota"
)

func readMiniMaxCode(t *testing.T, s *quotatest.Stub, token string) (quota.Reading, error) {
	t.Helper()
	conn := quotatest.Conn("minimax-code", "oauth", "")
	r := quotatest.Reader(s, conn, token)
	r.MiniMaxSecret = "secret"
	entry, _ := r.Entry("minimax-code")
	return Read(context.Background(), r, entry, quota.Access{Token: token, Conn: conn})
}

// MiniMax Code signs its account calls and reads the plan windows with the
// group the membership names.
func TestMiniMaxCodeSignsItsCallsAndReadsThePlan(t *testing.T) {
	s := quotatest.NewStub().
		On("agent.minimaxi.com", "/v1/api/user/info", `{"data":{"userInfo":{"realUserID":"u1"}}}`).
		On("agent.minimaxi.com", "/matrix/api/v1/user/get_user_extra_info", `{"data":{"workspaces":[{"workspace_type":0,"workspace_id":"w1"}]}}`).
		On("agent.minimaxi.com", "/matrix/api/v1/commerce/get_membership_info", `{"data":{"has_token_plan":true,"op_group_id":"g1","token_plan_tier":"pro"}}`).
		On("www.minimaxi.com", "/v1/api/openplatform/coding_plan/remains", `{"model_remains":[{"model_name":"general","current_interval_remaining_percent":80,"current_interval_status":1,"current_interval_end_time":"2026-11-18T10:00:00Z"}]}`)
	out, err := readMiniMaxCode(t, s, "t")
	if err != nil {
		t.Fatal(err)
	}
	if out.Plan != "M Plan pro" || out.Quotas["M-series (5h)"].RemainingPercentage != 80 {
		t.Fatalf("%+v", out)
	}
	if got := s.Header("agent.minimaxi.com/matrix/api/v1/user/get_user_extra_info", "yy"); got == "" {
		t.Fatal("the account call was not signed")
	}
	if _, ok := out.Quotas["Credits"]; ok {
		t.Fatal("an account with no balance row found one")
	}
}

// An expired MiniMax session is a refused credential, which the caller renews;
// a server fault is neither a refusal nor a free plan.
func TestMiniMaxCodeTellsARefusedSessionFromAServerFault(t *testing.T) {
	refused := quotatest.NewStub().On("agent.minimaxi.com", "/v1/api/user/info", `{"statusInfo":{"code":1000048}}`)
	if _, err := readMiniMaxCode(t, refused, "t"); !errors.Is(err, quota.ErrAuth) {
		t.Fatalf("a refused session answered %v", err)
	}

	for _, path := range []string{"/v1/api/user/info", "/matrix/api/v1/user/get_user_extra_info", "/matrix/api/v1/commerce/get_membership_info"} {
		down := quotatest.NewStub().
			On("agent.minimaxi.com", "/v1/api/user/info", `{"data":{"userInfo":{"realUserID":"u1"}}}`).
			On("agent.minimaxi.com", "/matrix/api/v1/user/get_user_extra_info", `{"data":{}}`).
			On("agent.minimaxi.com", "/matrix/api/v1/commerce/get_membership_info", `{"data":{}}`).
			Code("agent.minimaxi.com", path, http.StatusBadGateway)
		out, err := readMiniMaxCode(t, down, "t")
		if err != nil || out.Plan != "" || out.Message == "" {
			t.Errorf("%s down: %+v %v, want a message and no plan", path, out, err)
		}
	}
}
