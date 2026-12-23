package settings

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"
	"unicode"
)

const (
	maxClientIDLen = 256
	maxRefreshGap  = time.Minute
)

// oauthClients maps a provider id to the config key holding its client id.
var oauthClients = map[string]string{
	"claude": "OAUTH_CLIENT_ID_CLAUDE",
	"codex":  "OAUTH_CLIENT_ID_CODEX",
	// The ChatGPT plan login registers its own client; this is the placeholder it starts from.
	"chatgpt": "OAUTH_CLIENT_ID_CHATGPT",
	"github":  "OAUTH_CLIENT_ID_GITHUB",
	"kimi":    "OAUTH_CLIENT_ID_KIMI",
	"muse":    "OAUTH_CLIENT_ID_MUSE",
	"nous":    "OAUTH_CLIENT_ID_NOUS",
	// OpenCode Go and Zen share the console's sign-in.
	"opencode-go": "OAUTH_CLIENT_ID_OPENCODE",
	"xai":         "OAUTH_CLIENT_ID_XAI",
	// Both MiniMax Code sites log in with this one id.
	"minimax-code": "OAUTH_CLIENT_ID_MINIMAX_CODE",
	// Gemini CLI is the Google client; Antigravity has its own.
	"gemini-cli":  "OAUTH_CLIENT_ID_GOOGLE",
	"antigravity": "OAUTH_CLIENT_ID_ANTIGRAVITY",
	// Google AI Ultra signs in through the OpenCode client.
	"google-ai-plan": "OAUTH_CLIENT_ID_GOOGLE_AI_PLAN",
}

// oauthSecrets maps a provider id to the config key holding its client secret.
// Only a client that has one is listed.
var oauthSecrets = map[string]string{
	"gemini-cli":     "OAUTH_CLIENT_SECRET_GOOGLE",
	"antigravity":    "OAUTH_CLIENT_SECRET_ANTIGRAVITY",
	"google-ai-plan": "OAUTH_CLIENT_SECRET_GOOGLE_AI_PLAN",
}

// sharedClients lists the providers that log in with another provider's client
// id: Grok CLI is the xAI client, the global MiniMax Code site the China one.
var sharedClients = map[string]string{"grok-cli": "xai", "minimax-code-global": "minimax-code", "opencode-zen": "opencode-go"}

// OAuth is the validated view of the OAUTH_* settings.
type OAuth struct {
	Notices

	// CallbackHost is the address the fixed-port login listener binds to.
	CallbackHost string
	// BackgroundRefresh turns the periodic refresh pass on.
	BackgroundRefresh bool
	// RefreshDelay is the pause between two accounts in that pass.
	RefreshDelay time.Duration
	// RefreshGoogleDelay is the longer pause after an account of a provider that
	// is slow to renew (Google).
	RefreshGoogleDelay time.Duration
	clients            map[string]string
	secrets            map[string]string
}

// LoadOAuth reads and checks the OAUTH_* settings. An empty client id is valid:
// it switches that provider's login off.
func LoadOAuth(env Env) (*OAuth, error) {
	o := &OAuth{clients: map[string]string{}, secrets: map[string]string{}}
	host := text(env, "OAUTH_CALLBACK_HOST")
	if host == "" {
		host = "127.0.0.1"
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || addr.Zone() != "" {
		return nil, errors.New("settings: OAUTH_CALLBACK_HOST: must be an IP address")
	}
	o.CallbackHost = addr.String()
	o.BackgroundRefresh = switchOf(env, "OAUTH_BACKGROUND_REFRESH", true, &o.Notices)
	o.RefreshDelay = duration(env, "OAUTH_REFRESH_DELAY", 0, maxRefreshGap, 1500*time.Millisecond, &o.Notices)
	o.RefreshGoogleDelay = duration(env, "OAUTH_REFRESH_GOOGLE_DELAY", 0, maxRefreshGap, 12*time.Second, &o.Notices)
	for id, name := range oauthSecrets {
		v := text(env, name)
		if len(v) > maxClientIDLen || strings.ContainsFunc(v, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return nil, fmt.Errorf("settings: %s: must be at most %d characters without spaces", name, maxClientIDLen)
		}
		if v != "" {
			o.secrets[id] = v
		}
	}
	for id, name := range oauthClients {
		v := text(env, name)
		if len(v) > maxClientIDLen || strings.ContainsFunc(v, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return nil, fmt.Errorf("settings: %s: must be at most %d characters without spaces", name, maxClientIDLen)
		}
		if v != "" {
			o.clients[id] = v
		}
	}
	return o, nil
}

// ClientID returns the provider's OAuth client id, or "" when its login is off.
func (o *OAuth) ClientID(provider string) string {
	if o == nil {
		return ""
	}
	if owner, shared := sharedClients[provider]; shared {
		provider = owner
	}
	return o.clients[provider]
}

// ClientSecret returns the provider's OAuth client secret, or "" when its client
// has none. The value is never logged or returned by a route.
func (o *OAuth) ClientSecret(provider string) string {
	if o == nil {
		return ""
	}
	if owner, shared := sharedClients[provider]; shared {
		provider = owner
	}
	return o.secrets[provider]
}
