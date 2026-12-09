package settings

import (
	"crypto/tls"
	"regexp"
	"strings"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/network"
	"github.com/dimaskiddo/rllmx/internal/platform/ratelimit"
)

const (
	minConnectTimeout = time.Second
	maxConnectTimeout = 10 * time.Minute

	maxRateRPM   = 100000
	maxRateBurst = 10000
)

// Upstream is the validated view of the outbound network settings. The allow
// list comes from the environment on purpose: a dashboard session must not be
// able to widen where this program may connect.
type Upstream struct {
	Notices

	ConnectTimeout time.Duration
	// Allow is nil when nothing private is reachable.
	Allow *network.Allow
	// Curves is the key-exchange set an outbound call offers; empty is the
	// standard list, and pq puts the hybrid group first.
	Curves []tls.CurveID
	// PinnedCurves is what the lane with a fixed fingerprint offers: the
	// operator's set, except that pq keeps plain x25519 there, whose hello that
	// lane was tuned for.
	PinnedCurves []tls.CurveID
	// HTTP3 tries QUIC first and falls back to HTTP/2.
	HTTP3 bool
	// ClaudeCLIVersion pins the claude-cli/x.y.z fingerprint. Empty reads the
	// latest published version from npm and keeps the built-in floor.
	ClaudeCLIVersion string
	// RateLimit paces outbound calls per connection; a zero RPM is off.
	RateLimit ratelimit.Config
	// KiroCreateResponse is when Kiro's second transport is used.
	KiroCreateResponse KiroCreateResponse
	// TLSFingerprint says whether a provider that declares a browser profile
	// presents it. Off sends every lane with the standard library's handshake.
	TLSFingerprint TLSFingerprint
	// AntigravityMax429 is how many upstream 429s one request to Antigravity may
	// spend in all its attempts, the first call included.
	AntigravityMax429 int
	// MinimaxSignSecret signs MiniMax Code's account calls. It is configuration,
	// never a literal; empty leaves that reading unavailable.
	MinimaxSignSecret string
}

// KiroCreateResponse says when a Kiro request goes to the Responses transport
// instead of the one the IDE uses.
type KiroCreateResponse string

const (
	// KiroAuto falls back to it after a rate-limit answer the other transport
	// gives accounts that are enrolled in it.
	KiroAuto KiroCreateResponse = "auto"
	// KiroAlways uses it for every request.
	KiroAlways KiroCreateResponse = "always"
	// KiroOff never uses it.
	KiroOff KiroCreateResponse = "off"
)

// TLSFingerprint says whether a lane's declared browser ClientHello is used.
type TLSFingerprint string

const (
	// FingerprintAuto presents the profile a provider's data declares.
	FingerprintAuto TLSFingerprint = "auto"
	// FingerprintOff presents none: every lane uses the standard handshake.
	FingerprintOff TLSFingerprint = "off"
)

// LoadUpstream reads the UPSTREAM_* settings. The allow list and only it names
// where the program may connect, so a bad entry stops the start; the rest tune
// the outbound call and fall back to their defaults with a notice.
func LoadUpstream(env Env) (*Upstream, error) {
	u := &Upstream{}
	u.ConnectTimeout = duration(env, "UPSTREAM_CONNECT_TIMEOUT", minConnectTimeout, maxConnectTimeout, 60*time.Second, &u.Notices)
	allow, err := network.ParseAllow(env.String("UPSTREAM_ALLOW_PRIVATE", ""))
	if err != nil {
		return nil, err
	}
	u.Allow = allow
	u.Curves, u.PinnedCurves = curveSet(env.String("UPSTREAM_TLS_CURVE", ""), &u.Notices)
	u.HTTP3 = switchOf(env, "UPSTREAM_HTTP3", true, &u.Notices)
	u.ClaudeCLIVersion = cliVersion(env.String("UPSTREAM_CLAUDE_CLI_VERSION", ""), &u.Notices)
	rate := ratelimit.Config{
		RPM:   number(env, "UPSTREAM_RATE_LIMIT_RPM", 0, maxRateRPM, 60, &u.Notices),
		Burst: number(env, "UPSTREAM_RATE_LIMIT_BURST", 1, maxRateBurst, 10, &u.Notices),
	}
	rate.MaxWait = duration(env, "UPSTREAM_RATE_LIMIT_MAX_WAIT", 0, 10*time.Minute, 30*time.Second, &u.Notices)
	u.RateLimit = rate
	u.MinimaxSignSecret = text(env, "UPSTREAM_MINIMAX_SIGN_SECRET")
	u.KiroCreateResponse = kiroMode(env.String("UPSTREAM_KIRO_CREATE_RESPONSE", ""), &u.Notices)
	u.TLSFingerprint = fingerprintMode(env.String("UPSTREAM_TLS_FINGERPRINT", ""), &u.Notices)
	u.AntigravityMax429 = number(env, "UPSTREAM_ANTIGRAVITY_MAX_429", 1, Antigravity429Max, Antigravity429Default, &u.Notices)
	return u, nil
}

// pinnedVersion is what a pinned CLI version looks like: three dot-separated
// numbers of at most six digits.
var pinnedVersion = regexp.MustCompile(`^\d{1,6}\.\d{1,6}\.\d{1,6}$`)

// cliVersion reads the pinned Claude Code version: empty, or three dot-separated
// numbers. The floor is applied where the version is used.
func cliVersion(raw string, n *Notices) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !pinnedVersion.MatchString(raw) {
		n.warn("UPSTREAM_CLAUDE_CLI_VERSION", "must be x.y.z", "the published version")
		return ""
	}
	return raw
}

// curveSet reads the curve setting. The default (x25519) offers the three
// classical groups, x25519 first, so its ClientHello still differs from the
// standard offer a resetting network refuses while a server without x25519 can
// still answer; pq puts the hybrid group first; default offers the standard
// list. An unreadable value keeps the default. The second result is what the
// fixed-fingerprint lane offers, which is x25519 alone because that lane's
// ClientHello was tuned for it.
func curveSet(raw string, n *Notices) (curves, pinned []tls.CurveID) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "x25519":
		return []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384}, []tls.CurveID{tls.X25519}
	case "pq":
		return []tls.CurveID{tls.X25519MLKEM768, tls.X25519}, []tls.CurveID{tls.X25519}
	case "default":
		return nil, nil
	}
	n.warn("UPSTREAM_TLS_CURVE", "must be x25519, pq or default", "x25519")
	return []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384}, []tls.CurveID{tls.X25519}
}

// kiroMode reads the transport setting. A refusal names the variable and never
// the value.
func kiroMode(raw string, n *Notices) KiroCreateResponse {
	switch m := KiroCreateResponse(strings.ToLower(strings.TrimSpace(raw))); m {
	case "":
		return KiroAuto
	case KiroAuto, KiroAlways, KiroOff:
		return m
	}
	n.warn("UPSTREAM_KIRO_CREATE_RESPONSE", "must be auto, always or off", string(KiroAuto))
	return KiroAuto
}

// fingerprintMode reads the fingerprint switch. A refusal names the variable and
// never the value.
func fingerprintMode(raw string, n *Notices) TLSFingerprint {
	switch m := TLSFingerprint(strings.ToLower(strings.TrimSpace(raw))); m {
	case "":
		return FingerprintAuto
	case FingerprintAuto, FingerprintOff:
		return m
	}
	n.warn("UPSTREAM_TLS_FINGERPRINT", "must be auto or off", string(FingerprintAuto))
	return FingerprintAuto
}

// The bounds of UPSTREAM_ANTIGRAVITY_MAX_429: how many upstream 429 answers one
// request may spend across all its attempts, the first call included.
const (
	Antigravity429Default = 2
	Antigravity429Max     = 12
)
