package quota_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/quota"
)

func readKey(t *testing.T, s *stub, provider, data string) (quota.Reading, error) {
	t.Helper()
	conn := connOf(provider, "apikey", data)
	return testReader(s, conn, "secret").Read(context.Background(), conn, true)
}

func TestAGatewayReaderTurnsARefusedKeyIntoTheRetryableError(t *testing.T) {
	for provider, host := range map[string]string{"synthetic": "api.synthetic.new/v2/quotas", "deeprelay": "api.deeprelay.ai/v1/billing/balance"} {
		hostPart, path, _ := strings.Cut(host, "/")
		s := newStub().code(hostPart, "/"+path, 401)
		if _, err := readKey(t, s, provider, ""); !errors.Is(err, quota.ErrAuth) {
			t.Errorf("%s: %v, want quota.ErrAuth", provider, err)
		}
	}
}

func TestDeepRelayRefusesToCallWithoutAKey(t *testing.T) {
	conn := connOf("deeprelay", "apikey", "")
	s := newStub()
	if _, err := testReader(s, conn, "").Read(context.Background(), conn, true); err == nil {
		t.Error("an empty credential was read")
	}
	if len(s.calls) != 0 {
		t.Errorf("a call went out with no key: %v", s.calls)
	}
}
