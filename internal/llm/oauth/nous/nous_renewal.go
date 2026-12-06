package nous

import (
	"context"

	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/store/document"
)

// nousRenewal mints a new agent key, which is the key chat requests carry. The
// key's own expiry caps the account's, so the key is renewed before it dies.
func Renewal(ctx context.Context, c *oauth.TokenClient, f oauth.Flow, t oauth.Tokens, h map[string]string) (oauth.RefreshUpdate, error) {
	key, until, _, err := mintAgentKey(ctx, c, f, t.Access, h)
	if err != nil {
		return oauth.RefreshUpdate{}, err
	}
	return oauth.RefreshUpdate{Fields: map[string]string{"apiKey": document.Encode(key)}, ExpiresAt: until}, nil
}
