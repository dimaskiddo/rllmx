package handler

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/go-jose/go-jose/v4"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/access/oidc"
	"github.com/dimaskiddo/rllmx/internal/access/sso"
	"github.com/dimaskiddo/rllmx/internal/platform/cache"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// OIDC answers the two single sign-on routes. Every failure is a
// redirect to the login page with a fixed code, because the caller is a browser
// mid-flow, never a script reading JSON.
type OIDC struct {
	Auth   *auth.Authenticator
	Trust  server.Trust
	Server *settings.Server
	Client *sso.Client
	Cache  *cache.Cache
	Log    redactor.Log
	// DB reads the settings row, which carries the provider configuration.
	DB func() *repository.Store
	// Pending is the single-use store a sign-in lives in. One per process, so a
	// flow must finish on the instance that started it.
	Pending *sso.Pending
}

// Start answers GET /api/auth/oidc/start: it builds the authorization request
// and sends the browser to the provider.
func (h *OIDC) Start(c *gin.Context) {
	r := c.Request
	base, ok := sso.PublicBase(h.Server, r, ssoLocal(h.Auth, r))
	if !ok {
		h.fail(c, "", sso.CodeNotConfigured)
		return
	}

	set := h.settings(r.Context())
	if !set.Configured() || !h.Auth.Mode(r.Context()).OIDC {
		h.fail(c, base, sso.CodeDisabled)
		return
	}

	key := ssoKey(h.Trust.ClientAddr(r))
	if wait := h.Auth.Limiter.Locked(key, h.Auth.Now()); wait > 0 {
		h.fail(c, base, sso.CodeBusy)
		return
	}
	if len(h.Auth.Secret()) == 0 {
		h.fail(c, base, sso.CodeIDPError)
		return
	}

	doc, err := oidc.Discover(r.Context(), h.Client, h.Cache, set.Issuer)
	if err != nil {
		sso.Debugf(h.Log, "oidc discovery failed: %v", err)
		h.fail(c, base, sso.CodeIDPError)
		return
	}

	verifier, err := oidc.Verifier()
	if err != nil {
		h.fail(c, base, sso.CodeIDPError)
		return
	}
	nonce, err := sso.Nonce()
	if err != nil {
		h.fail(c, base, sso.CodeIDPError)
		return
	}

	state, err := h.Pending.Put(sso.State{
		Nonce: nonce, Verifier: verifier, Issuer: doc.Issuer, ClientID: set.ClientID, Owner: key,
	})
	if err != nil {
		h.fail(c, base, sso.CodeBusy)
		return
	}

	setCookie(c, http.Cookie{
		Name: sso.BindCookie, Value: sso.Bind(h.Auth.Secret(), state),
		Path: "/api/auth/oidc", MaxAge: sso.BindTTL, HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: h.Auth.ForceTLS || h.Trust.SecureRequest(r),
	})

	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", set.ClientID)
	q.Set("redirect_uri", sso.CleanURL(base, "/api/auth/oidc/callback"))
	q.Set("scope", oidc.SortedScopes(set.Scopes))
	q.Set("state", state)
	q.Set("nonce", nonce)
	q.Set("code_challenge", oidc.Challenge(verifier))
	q.Set("code_challenge_method", oidc.Method)

	target := doc.AuthorizationEndpoint
	if strings.Contains(target, "?") {
		target += "&" + q.Encode()
	} else {
		target += "?" + q.Encode()
	}
	ssoRedirect(c, target)
}

// Callback answers GET /api/auth/oidc/callback: it takes the sign-in, verifies
// the token and issues the session.
func (h *OIDC) Callback(c *gin.Context) {
	r := c.Request
	base, ok := sso.PublicBase(h.Server, r, ssoLocal(h.Auth, r))
	if !ok {
		h.fail(c, "", sso.CodeNotConfigured)
		return
	}
	key := ssoKey(h.Trust.ClientAddr(r))

	// A provider that reports its own failure is passed through as one code.
	if r.URL.Query().Get("error") != "" {
		sso.Debugf(h.Log, "oidc provider reported an error: %s", r.URL.Query().Get("error"))
		h.fail(c, base, sso.CodeIDPError)
		return
	}
	code, state := r.URL.Query().Get("code"), r.URL.Query().Get("state")
	if code == "" || state == "" {
		ssoCountFailure(h.Auth, key)
		h.fail(c, base, sso.CodeInvalid)
		return
	}
	if !sso.BindMatches(h.Auth.Secret(), state, auth.RequestCookie(r, sso.BindCookie)) {
		ssoCountFailure(h.Auth, key)
		h.fail(c, base, sso.CodeInvalid)
		return
	}

	pending, ok := h.Pending.Take(state)
	if !ok {
		ssoCountFailure(h.Auth, key)
		h.fail(c, base, sso.CodeExpired)
		return
	}

	set := h.settings(r.Context())
	// Discovery stores the canonical issuer, so the settings row is canonicalised
	// here too. A row written elsewhere (an imported database, an older build) may
	// keep a trailing slash or a capitalised host, and that is the same provider,
	// not a settings change mid-flow.
	issuer, issuerErr := oidc.ParseIssuer(set.Issuer)
	mode := h.Auth.Mode(r.Context())
	if issuerErr != nil || !set.Configured() || !mode.OIDC || issuer != pending.Issuer || set.ClientID != pending.ClientID {
		sso.Debugf(h.Log, "oidc callback settings no longer match the flow: issuer=%t configured=%t usable=%t issuerMatch=%t clientMatch=%t",
			issuerErr == nil, set.Configured(), mode.OIDC, issuer == pending.Issuer, set.ClientID == pending.ClientID)
		ssoCountFailure(h.Auth, key)
		h.fail(c, base, sso.CodeNotConfigured)
		return
	}

	claims, failure := h.exchange(r.Context(), set, pending, base, code)
	if failure != "" {
		ssoCountFailure(h.Auth, key)
		h.fail(c, base, failure)
		return
	}

	email, exactOnly, ok := oidc.Email(claims)
	if !ok {
		ssoCountFailure(h.Auth, key)
		h.fail(c, base, sso.CodeNoEmail)
		return
	}

	cookie, issued := h.Auth.IssueSSO(r.Context(), auth.MethodOIDC, email, oidc.FullName(claims), exactOnly, oidc.MailUnproven(claims), h.Trust.SecureRequest(r))
	if !issued {
		ssoCountFailure(h.Auth, key)
		h.fail(c, base, sso.CodeNoAccount)
		return
	}
	h.Auth.Limiter.Succeed(key)
	setCookie(c, cookie)
	setCookie(c, http.Cookie{Name: sso.BindCookie, Value: "", Path: "/api/auth/oidc", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	ssoRedirect(c, sso.CleanURL(base, "/"))
}

// exchange trades the authorization code for an ID token and verifies it. A
// failure comes back as the code the sign-in page shows, already logged.
func (h *OIDC) exchange(ctx context.Context, set oidc.Settings, pending sso.State, base, code string) (oidc.Claims, string) {
	doc, err := oidc.Discover(ctx, h.Client, h.Cache, set.Issuer)
	if err != nil {
		sso.Debugf(h.Log, "oidc discovery failed on the callback: %v", err)
		return oidc.Claims{}, sso.CodeIDPError
	}

	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", sso.CleanURL(base, "/api/auth/oidc/callback"))
	form.Set("client_id", set.ClientID)
	form.Set("client_secret", set.ClientSecret)
	form.Set("code_verifier", pending.Verifier)

	var tokens struct {
		IDToken     string `json:"id_token"`
		AccessToken string `json:"access_token"`
	}
	if err := h.Client.PostForm(ctx, doc.TokenEndpoint, form, &tokens); err != nil {
		sso.Debugf(h.Log, "oidc token exchange failed: %v", err)
		return oidc.Claims{}, sso.CodeIDPError
	}

	keys, err := h.jwks(ctx, doc)
	if err != nil {
		return oidc.Claims{}, sso.CodeIDPError
	}
	claims, err := oidc.VerifyIDToken(tokens.IDToken, keys, doc.Issuer, oidc.Expect{
		ClientID: set.ClientID, Nonce: pending.Nonce, AccessToken: tokens.AccessToken, Now: h.Auth.Now(),
	})
	if err != nil {
		sso.Debugf(h.Log, "oidc id token refused: %v", err)
		if err == oidc.ErrUnverified {
			return oidc.Claims{}, sso.CodeUnverified
		}
		return oidc.Claims{}, sso.CodeInvalid
	}
	return claims, ""
}

// settings reads the provider configuration from the settings row.
func (h *OIDC) settings(ctx context.Context) oidc.Settings {
	db := storeOf(h.DB)
	if db == nil {
		return oidc.Settings{}
	}
	d, err := db.Settings().Effective(ctx)
	if err != nil {
		return oidc.Settings{}
	}
	return oidc.FromDoc(d)
}

// jwks fetches the provider's published keys.
func (h *OIDC) jwks(ctx context.Context, doc oidc.Document) (*jose.JSONWebKeySet, error) {
	return oidc.Keys(ctx, h.Client, h.Cache, doc.JWKSURI)
}

// fail redirects to the login page with a fixed code and clears the bind cookie.
func (h *OIDC) fail(c *gin.Context, base, code string) {
	setCookie(c, http.Cookie{Name: sso.BindCookie, Value: "", Path: "/api/auth/oidc", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	if base == "" {
		// Without a base there is nowhere to send the browser but the same host,
		// so answer the code directly rather than build a URL from its Host.
		c.JSON(http.StatusBadRequest, gin.H{"error": code})
		return
	}
	ssoRedirect(c, sso.LoginURL(base, code))
}

// ssoKey prefixes a limiter key, so a provider failure never shares a count with
// a password attempt.
func ssoKey(addr string) string { return "sso:" + auth.Key(addr) }
