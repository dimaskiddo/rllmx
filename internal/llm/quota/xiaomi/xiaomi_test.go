package xiaomi

import (
	"context"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	quotatest "github.com/dimaskiddo/rllmx/tests/quota"
)

func TestAMiMoAnswerWithNoPercentIsNotAnEmptyWindow(t *testing.T) {
	out := parseXiaomi([]byte(`{"code":0,"data":{}}`))
	if _, has := out.Quotas["Weekly"]; has || out.Message == "" {
		t.Fatalf("an answer with no figure was read as 0%% left: %+v", out)
	}
}

// fakeCookies answers one session and counts the fresh retries.
type fakeCookies struct{ session string }

func (f fakeCookies) Cookie(context.Context, string, string, string, string, bool) (string, error) {
	return f.session, nil
}

// A MiMo account presents a session cookie, not a key.
func TestXiaomiMimoReadsTheWeeklyWindowFromItsSession(t *testing.T) {
	s := quotatest.NewStub().On("mimo-server-sgp.xiaomimimo.com", "/api/user/usage",
		`{"code":0,"data":{"percent":60,"resetAt":"2026-11-20T00:00:00Z"}}`)
	conn := quotatest.Conn("xiaomi-mimo", "oauth", `{"providerSpecificData":{"mimoPassToken":"pass","region":"sgp"}}`)
	r := quotatest.Reader(s, conn, "")
	r.Cookies = fakeCookies{"sess=1"}
	entry, _ := r.Entry("xiaomi-mimo")
	out, err := Read(context.Background(), r, entry, quota.Access{Conn: conn})
	if err != nil {
		t.Fatal(err)
	}
	q, ok := out.Quotas["Weekly"]
	if !ok || q.RemainingPercentage != 60 || q.Recurring != true {
		t.Fatalf("%+v", out)
	}
}

// The cloud API names its caller in X-Mimo-Source; a damaged name is a header
// the service does not read.
func TestAMiMoKeyReadSendsTheSourceHeader(t *testing.T) {
	const key = "aistudio.xiaomimimo.com/open-apis/v1/user/usage"
	s := quotatest.NewStub().On("aistudio.xiaomimimo.com", "/open-apis/v1/user/usage", `{"code":0,"data":{}}`)
	conn := quotatest.Conn("xiaomi-mimo", "apikey", "")
	r := quotatest.Reader(s, conn, "sk-test")
	entry, _ := r.Entry("xiaomi-mimo")
	if _, err := Read(context.Background(), r, entry, quota.Access{Conn: conn, Token: "sk-test"}); err != nil {
		t.Fatal(err)
	}
	if got := s.Header(key, "X-Mimo-Source"); got != "mimocode-cli" {
		t.Fatalf("X-Mimo-Source = %q", got)
	}
}
