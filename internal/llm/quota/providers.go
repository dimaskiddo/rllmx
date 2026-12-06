package quota

import (
	"context"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// AuthMask says which auth types a provider's reader serves. A login is served
// by every reader; a pasted key only by the providers whose plan it reports.
type AuthMask uint8

const (
	// AuthOAuth serves a login: an OAuth token or an access token.
	AuthOAuth AuthMask = 1 << iota
	// AuthKey serves a key the operator pasted.
	AuthKey
)

// Eligible reports whether a connection of this auth type may be read.
func (m AuthMask) Eligible(authType string) bool {
	switch strings.ToLower(authType) {
	case "oauth", "access_token":
		return m&AuthOAuth != 0
	case "apikey", "api_key":
		return m&AuthKey != 0
	}
	return false
}

// Source reads one provider's quota. Session marks a reader a connection with
// only a session can answer.
type Source struct {
	Auth    AuthMask
	Session bool
	Run     func(ctx context.Context, r *Reader, e upstream.Entry, a Access) (Reading, error)
}
