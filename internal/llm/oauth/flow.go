// Package oauth connects provider accounts by login: it builds the authorize
// address, keeps the login in flight, exchanges the code for tokens and stores
// the account. It has no HTTP handler types; the routes live in
// internal/server/handler.
package oauth

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/access/oidc"
	"github.com/dimaskiddo/rllmx/internal/access/sso"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/network"
)

// Errors a caller maps to an answer. None carries provider text.
var (
	ErrUnsupported = errors.New("oauth: the provider has no login")
	ErrDisabled    = errors.New("oauth: the login is not configured")
	ErrSession     = errors.New("oauth: the login was not found, has expired or was already used")
	ErrStorage     = errors.New("oauth: storage is not available")
	ErrVariant     = errors.New("oauth: this login needs one of the choices its provider offers")
)

// Flow is one provider's login: its registry block and the client id that
// configuration gave it.
type Flow struct {
	Provider string
	ClientID string
	// ClientSecret is the secret of the client: from configuration for a provider
	// whose client has one (Google). Empty means the exchange and renewal send none.
	ClientSecret string
	// UserAgent is the value a call carries when nothing else named it, as the
	// provider's data file declares it; UserAgentNone means no such header.
	UserAgent string
	upstream.OAuth
}

// rebaseAll moves every endpoint address onto another server.
func rebaseAll(eps map[string]string, base string) map[string]string {
	out := make(map[string]string, len(eps))
	for k, v := range eps {
		out[k] = rebase(v, base)
	}
	return out
}

// rebase puts the path and query of a data address on another server.
func rebase(addr, base string) string {
	if addr == "" {
		return ""
	}
	u, err := url.Parse(addr)
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(base, "/") + u.EscapedPath()
}

// FlowFor finds the login of a provider by its name or alias and joins it with
// its client id and, when configuration holds one, its client secret. ErrUnsupported means no such provider.
func FlowFor(reg *upstream.Registry, clientID, clientSecret func(string) string, provider string) (Flow, error) {
	id, ok := reg.Resolve(provider)
	if !ok {
		return Flow{}, ErrUnsupported
	}
	e, _ := reg.ByID(id)
	f, err := NewFlow(e, clientID(id))
	if err == nil && clientSecret != nil {
		f.ClientSecret = clientSecret(id)
	}
	return f, err
}

// NewFlow joins a registry entry with its client id. An entry without a login
// block is unsupported; an empty client id means the deployer switched it off.
func NewFlow(e upstream.Entry, clientID string) (Flow, error) {
	if e.OAuth == nil {
		return Flow{}, ErrUnsupported
	}
	if clientID == "" && !e.OAuth.NoClient && e.OAuth.Flow != upstream.FlowImport {
		return Flow{}, ErrDisabled
	}
	return Flow{Provider: e.ID, ClientID: clientID, UserAgent: e.UserAgent, OAuth: *e.OAuth}, nil
}

// userAgent is the header value a token call carries: the flow's own, an empty
// value when the provider's CLI sends none, or the browser identity. A set with
// a user agent already in it keeps that one.
func (f Flow) userAgent(h map[string]string) map[string]string {
	out := maps.Clone(h)
	if out == nil {
		out = map[string]string{}
	}
	upstream.ApplyUserAgent(out, f.UserAgent, network.EdgeUserAgent())
	return out
}

// UserAgentHeaders is the header set a token call of this flow carries when it
// has no headers of its own, for a code dialect that posts by itself.
func (f Flow) UserAgentHeaders() map[string]string { return f.userAgent(nil) }

// RedirectURL is the address the provider sends the browser back to. The
// server decides it: a fixed port for a client registered that way, the public
// address of this gateway for one registered with it, else the router's own
// port. Nothing from the request builds it but the port and the public base,
// which the caller took from configuration or a local host.
func (f Flow) RedirectURL(routerPort int, publicBase string) string {
	switch f.Redirect {
	case upstream.RedirectFixed:
		host := f.RedirectHost
		if host == "" {
			host = "localhost"
		}
		return fmt.Sprintf("http://%s:%d%s", host, f.FixedPort, f.CallbackPath)
	case upstream.RedirectPublic:
		return sso.CleanURL(publicBase, upstream.LocalCallbackPath)
	}
	return fmt.Sprintf("http://localhost:%d%s", routerPort, upstream.LocalCallbackPath)
}

// NeedsPublicBase reports a login whose redirect is the gateway's public address.
func (f Flow) NeedsPublicBase() bool { return f.Redirect == upstream.RedirectPublic }

// ListenerPort is the port a listener must serve for this login, or 0.
func (f Flow) ListenerPort() int {
	if f.Redirect == upstream.RedirectFixed {
		return f.FixedPort
	}
	return 0
}

// URLWith builds the authorize address. A code-pkce login sends the standard
// parameters, the provider's extra ones in file order, then the state; a code
// login sends only the provider's own parameters. Spaces are written %20.
func (f Flow) URLWith(redirect, state, challenge, nonce, verifier string) string {
	var pairs [][2]string
	if f.Flow != upstream.FlowCode {
		pairs = [][2]string{
			{"response_type", "code"}, {"client_id", f.ClientID}, {"redirect_uri", redirect},
			{"scope", f.Scope},
		}
		if !f.NoPKCE {
			pairs = append(pairs, [2]string{"code_challenge", challenge}, [2]string{"code_challenge_method", oidc.Method})
		}
	}
	fill := strings.NewReplacer(upstream.RedirectToken, redirect, upstream.StateToken, state, upstream.NonceToken, nonce, upstream.ChallengeNonceToken, ChallengeNonce(challenge))
	for _, p := range f.Params {
		pairs = append(pairs, [2]string{p.Name, fill.Replace(p.Value)})
	}
	if f.Flow != upstream.FlowCode {
		pairs = append(pairs, [2]string{"state", state})
	}
	var b strings.Builder
	b.WriteString(f.AuthorizeURL)
	for i, p := range pairs {
		if i == 0 {
			b.WriteByte('?')
		} else {
			b.WriteByte('&')
		}
		b.WriteString(p[0])
		b.WriteByte('=')
		b.WriteString(strings.ReplaceAll(url.QueryEscape(p[1]), "+", "%20"))
	}
	return b.String()
}

// ChallengeNonce is the OIDC nonce a login ties to its PKCE challenge: the
// exchange makes it again from the verifier, so the session keeps nothing more.
func ChallengeNonce(challenge string) string {
	sum := sha256.Sum256([]byte("nonce:" + challenge))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// URL is the address the browser is sent to, for a login that keeps nothing of
// its own.
func (f Flow) URL(redirect, state, challenge, nonce string) string {
	return f.URLWith(redirect, state, challenge, nonce, "")
}
