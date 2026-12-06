package handler

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/access/saml"
	"github.com/dimaskiddo/rllmx/internal/access/sso"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// SAMLBindCookie ties a callback to the browser that started the sign-in. It is
// a second cookie, not a second meaning for the OIDC one, so two flows open in
// one browser cannot cross.
const SAMLBindCookie = "saml_bind"

// SAML answers the three SAML routes.
type SAML struct {
	Auth    *auth.Authenticator
	Trust   server.Trust
	Server  *settings.Server
	Log     redactor.Log
	DB      func() *repository.Store
	Pending *sso.Pending
	// Replay remembers assertion ids already used.
	Replay *saml.Replay
}

// Start answers GET /api/auth/saml/start: it mints a request id, keeps it and
// sends the browser to the identity provider.
func (h *SAML) Start(c *gin.Context) {
	r := c.Request
	base, ok := sso.PublicBase(h.Server, r, ssoLocal(h.Auth, r))
	if !ok {
		h.fail(c, "", sso.CodeNotConfigured)
		return
	}
	set := h.settings(r.Context())
	if !set.Configured() || !h.Auth.Mode(r.Context()).SAML {
		h.fail(c, base, sso.CodeDisabled)
		return
	}

	key := ssoKey(h.Trust.ClientAddr(r))
	if wait := h.Auth.Limiter.Locked(key, h.Auth.Now()); wait > 0 {
		h.fail(c, base, sso.CodeBusy)
		return
	}
	secret := h.Auth.Secret()
	if len(secret) == 0 {
		h.fail(c, base, sso.CodeIDPError)
		return
	}

	entityID := set.EntityIDFor(base)
	acsURL := sso.CleanURL(base, server.SAMLACS)
	if _, err := saml.Metadata(entityID, acsURL); err != nil {
		h.fail(c, base, sso.CodeNotConfigured)
		return
	}

	id, err := saml.NewRequestID()
	if err != nil {
		h.fail(c, base, sso.CodeIDPError)
		return
	}
	target, err := saml.AuthnRequest(set.EntryPoint, entityID, acsURL, id, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		h.fail(c, base, sso.CodeNotConfigured)
		return
	}
	// The flow state records what was in force when it started, so a settings
	// change mid-flow cannot redirect it to another provider.
	if err := h.Pending.PutKeyed(id, sso.State{Issuer: set.IDPEntityID, ClientID: entityID, Verifier: id, Owner: key}); err != nil {
		h.fail(c, base, sso.CodeBusy)
		return
	}

	setCookie(c, http.Cookie{
		Name: SAMLBindCookie, Value: sso.BindFor(secret, SAMLBindCookie, id),
		Path: "/api/auth/saml", MaxAge: sso.BindTTL, HttpOnly: true,
		SameSite: samlSameSite(h.Auth.ForceTLS || h.Trust.SecureRequest(r)),
		Secure:   h.Auth.ForceTLS || h.Trust.SecureRequest(r),
	})
	ssoRedirect(c, target)
}

// ACS answers POST /api/auth/saml/acs: the identity provider's cross-site POST.
func (h *SAML) ACS(c *gin.Context) {
	r := c.Request
	base, ok := sso.PublicBase(h.Server, r, ssoLocal(h.Auth, r))
	if !ok {
		h.fail(c, "", sso.CodeNotConfigured)
		return
	}
	key := ssoKey(h.Trust.ClientAddr(r))

	// Body only: a query parameter is never read, and a body over the cap is
	// refused before the parser sees it.
	r.Body = http.MaxBytesReader(c.Writer, r.Body, saml.ACSBodyLimit)
	if err := r.ParseForm(); err != nil {
		ssoCountFailure(h.Auth, key)
		h.fail(c, base, sso.CodeInvalid)
		return
	}
	if r.Form.Get("SAMLart") != "" {
		ssoCountFailure(h.Auth, key)
		h.fail(c, base, sso.CodeInvalid)
		return
	}
	encoded := r.PostForm.Get("SAMLResponse")
	relay := r.PostForm.Get("RelayState")
	if encoded == "" || relay == "" {
		ssoCountFailure(h.Auth, key)
		h.fail(c, base, sso.CodeInvalid)
		return
	}
	if !sso.BindMatchesFor(h.Auth.Secret(), SAMLBindCookie, relay, auth.RequestCookie(r, SAMLBindCookie)) {
		ssoCountFailure(h.Auth, key)
		h.fail(c, base, sso.CodeInvalid)
		return
	}

	state, ok := h.Pending.Take(relay)
	if !ok {
		ssoCountFailure(h.Auth, key)
		h.fail(c, base, sso.CodeExpired)
		return
	}

	set := h.settings(r.Context())
	entityID := set.EntityIDFor(base)
	if !set.Configured() || !h.Auth.Mode(r.Context()).SAML || set.IDPEntityID != state.Issuer || entityID != state.ClientID {
		ssoCountFailure(h.Auth, key)
		h.fail(c, base, sso.CodeNotConfigured)
		return
	}
	cert, err := saml.ParseCertificate(set.Cert)
	if err != nil {
		ssoCountFailure(h.Auth, key)
		h.fail(c, base, sso.CodeNotConfigured)
		return
	}

	assertion, err := saml.Verify(encoded, saml.Expect{
		Issuer:      set.IDPEntityID,
		Audience:    entityID,
		Destination: sso.CleanURL(base, server.SAMLACS),
		RequestID:   state.Verifier,
		Cert:        cert,
		Replay:      h.Replay,
		Now:         h.Auth.Now(),
	})
	if err != nil {
		ssoCountFailure(h.Auth, key)
		sso.Debugf(h.Log, "saml response refused: %v", err)
		h.fail(c, base, sso.CodeInvalid)
		return
	}
	sso.Debugf(h.Log, "saml sign-in for issuer %s assertion %s", sso.ShortHash(set.IDPEntityID), sso.ShortHash(assertion.ID))

	email, exactOnly, unproven, ok := saml.Email(assertion, set)
	if !ok {
		ssoCountFailure(h.Auth, key)
		h.fail(c, base, sso.CodeNoEmail)
		return
	}

	cookie, issued := h.Auth.IssueSSO(r.Context(), auth.MethodSAML, email, saml.Name(assertion, set), exactOnly, unproven, h.Trust.SecureRequest(r))
	if !issued {
		ssoCountFailure(h.Auth, key)
		h.fail(c, base, sso.CodeNoAccount)
		return
	}
	h.Auth.Limiter.Succeed(key)
	setCookie(c, cookie)
	setCookie(c, http.Cookie{Name: SAMLBindCookie, Value: "", Path: "/api/auth/saml", MaxAge: -1, HttpOnly: true})
	ssoRedirect(c, sso.CleanURL(base, "/"))
}

// Metadata answers GET /api/auth/saml/metadata, the document an identity
// provider is configured from. It is served only while SAML is in force.
func (h *SAML) Metadata(c *gin.Context) {
	r := c.Request
	base, ok := sso.PublicBase(h.Server, r, ssoLocal(h.Auth, r))
	if !ok {
		h.fail(c, "", sso.CodeNotConfigured)
		return
	}
	set := h.settings(r.Context())
	if !set.Configured() || !h.Auth.Mode(r.Context()).SAML {
		flat(c, http.StatusNotFound, "Not found")
		return
	}
	entityID := set.EntityIDFor(base)
	raw, err := saml.Metadata(entityID, sso.CleanURL(base, server.SAMLACS))
	if err != nil {
		h.fail(c, base, sso.CodeNotConfigured)
		return
	}
	c.Header("Content-Type", "application/xml")
	c.Header("Cache-Control", "no-store")
	c.String(http.StatusOK, string(raw))
}

// settings reads the SAML configuration from the settings row.
func (h *SAML) settings(ctx context.Context) saml.Settings {
	db := storeOf(h.DB)
	if db == nil {
		return saml.Settings{}
	}
	d, err := db.Settings().Effective(ctx)
	if err != nil {
		return saml.Settings{}
	}
	return saml.FromDoc(d)
}

// fail redirects to the login page with a fixed code and clears the bind cookie.
func (h *SAML) fail(c *gin.Context, base, code string) {
	setCookie(c, http.Cookie{Name: SAMLBindCookie, Value: "", Path: "/api/auth/saml", MaxAge: -1, HttpOnly: true})
	if base == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": code})
		return
	}
	ssoRedirect(c, sso.LoginURL(base, code))
}

// samlSameSite is the one place the ACS's cross-site cookie differs: the POST
// arrives from the identity provider's origin, so the cookie must be `None`, and
// a browser rejects `None` without `Secure`. Plain HTTP therefore gets `Lax`,
// which still works for a same-site deployment.
func samlSameSite(secure bool) http.SameSite {
	if secure {
		return http.SameSiteNoneMode
	}
	return http.SameSiteLaxMode
}
