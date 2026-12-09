package handler

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/access/captcha"
	"github.com/dimaskiddo/rllmx/internal/platform/failure"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/server"
)

// comparisonSlots bounds how many password comparisons run at once. bcrypt at
// cost 10 spends real CPU, so a burst of guesses must not take the whole
// process; a comparison waits this long for a slot, then the attempt is refused.
const (
	comparisonWait = 2 * time.Second
	statusLocked   = http.StatusServiceUnavailable
)

// The password bounds match what bcrypt will hash, so a value over them could
// never have been stored.
var (
	loginRules = map[string]any{
		"username": "bail|required|string|max_bytes:64|printable",
		"password": "bail|required|string|max_bytes:72",
		"captcha":  "bail|sometimes|string|max_bytes:4096|printable",
	}
	changePasswordRules = map[string]any{
		"currentPassword": "bail|sometimes|string|max_bytes:72",
		"newPassword":     "bail|required|string|max_bytes:72",
	}
	logoutRules = map[string]any{
		"everywhere": "bail|sometimes|boolean",
	}
)

// Auth answers the dashboard login routes.
type Auth struct {
	Auth  *auth.Authenticator
	Trust server.Trust
	// Captcha verifies the challenge a remote sign-in passes. nil asks none.
	Captcha *captcha.Verifier
	// CaptchaKey is the public site key the sign-in page renders the widget with.
	CaptchaKey string
	// Log records a provider the challenge check could not reach. nil is silent.
	Log redactor.Log
	// Now is the clock the limiter reads; tests replace it.
	Now func() time.Time
	// Slots bounds the concurrent comparisons. nil means the default of one per
	// CPU, built on first use.
	slots chan struct{}
	// decoy is a hash of a password nobody holds, checked in place of a stored
	// hash when the name is not a user, so the answer takes as long as a wrong
	// password does.
	decoy string
}

// NewAuth builds the handler the auth routes serve. trust supplies the
// client address, the local test and the cookie's Secure flag. It fails when the
// decoy hash cannot be made: without it a sign-in for a name that is not a user
// would skip the hash and answer faster than a wrong password does.
func NewAuth(a *auth.Authenticator, trust server.Trust) (*Auth, error) {
	secret, err := auth.NewUserPassword()
	if err != nil {
		return nil, fmt.Errorf("handler: make the decoy password: %w", err)
	}
	decoy, err := a.Pass.Hash(secret)
	if err != nil {
		return nil, fmt.Errorf("handler: hash the decoy password: %w", err)
	}
	return &Auth{Auth: a, Trust: trust, Now: time.Now, slots: make(chan struct{}, max(runtime.NumCPU(), 1)), decoy: decoy}, nil
}

// Login answers POST /api/auth/login. The configured admin name signs in with
// the operator's password; any other name is a standard user, checked against
// that user's own password. Every attempt is counted before the password is
// compared, so parallel guesses cannot all see the old count.
func (h *Auth) Login(c *gin.Context) {
	r := c.Request
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Captcha  string `json:"captcha"`
	}
	if err := bindJSON(c, &body); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &body, loginRules, nil) {
		return
	}

	if !h.Auth.Mode(r.Context()).Password {
		flat(c, http.StatusForbidden, "Password login is disabled. Use single sign-on.")
		return
	}

	key := auth.Key(h.Trust.ClientAddr(r))
	if wait := h.Auth.Limiter.Locked(key, h.Now()); wait > 0 {
		tooMany(c, wait)
		return
	}
	if !h.challenge(c, r, body.Captcha, key) {
		return
	}

	name := strings.TrimSpace(body.Username)
	if strings.EqualFold(name, h.Auth.Admin()) {
		h.loginAdmin(c, r, name, body.Password, key)
		return
	}
	h.loginUser(c, r, name, body.Password, key)
}

// attempt counts one password try before it is compared: against the caller's
// address, and for a remote caller against the account name too, so guesses
// spread over many addresses meet a lock as well. A caller on this machine is
// never held by the account count, which keeps the owner a way in. It answers
// 429 and reports false when either is locked.
func (h *Auth) attempt(c *gin.Context, r *http.Request, ipKey, name string) bool {
	now := h.Now()
	wait := h.Auth.Limiter.Attempt(ipKey, now)
	if wait == 0 && h.Auth.Accounts != nil && !server.IsLocalRequest(r, h.Auth.TrustLoopback) {
		wait = h.Auth.Accounts.Attempt(auth.AccountKey(name), now)
	}
	if wait > 0 {
		tooMany(c, wait)
		return false
	}
	return true
}

// refused answers a wrong password: 429 when this try started a lock, 401
// otherwise. The try was already counted by attempt.
func (h *Auth) refused(c *gin.Context, r *http.Request, ipKey, name string) {
	now := h.Now()
	wait := h.Auth.Limiter.Locked(ipKey, now)
	if h.Auth.Accounts != nil && !server.IsLocalRequest(r, h.Auth.TrustLoopback) {
		wait = max(wait, h.Auth.Accounts.Locked(auth.AccountKey(name), now))
	}
	if wait > 0 {
		tooMany(c, wait)
		return
	}
	c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid password"})
}

// cleared wipes the failure history a correct password earns.
func (h *Auth) cleared(ipKey, name string) {
	h.Auth.Limiter.Succeed(ipKey)
	if h.Auth.Accounts != nil {
		h.Auth.Accounts.Succeed(auth.AccountKey(name))
	}
}

// challenge checks the sign-in page's answer before any password is compared.
// A local caller skips it, so the machine keeps a way in when the provider is
// unreachable; every other caller fails closed. A refused answer counts against
// the limiter like a wrong password; an unreachable provider does not, since the
// caller did nothing wrong.
func (h *Auth) challenge(c *gin.Context, r *http.Request, token, key string) bool {
	if h.Captcha == nil || server.IsLocalRequest(r, h.Auth.TrustLoopback) {
		return true
	}
	switch err := h.Captcha.Verify(r.Context(), token, clientIP(h.Trust.ClientAddr(r))); {
	case err == nil:
		return true
	case errors.Is(err, captcha.ErrUnavailable):
		if h.Log != nil {
			h.Log.Warnf("captcha: %v", err)
		}
		flat(c, http.StatusServiceUnavailable, "The CAPTCHA check could not be completed; try again")
		return false
	default:
		h.Auth.Limiter.Fail(key, h.Now())
		if wait := h.Auth.Limiter.Locked(key, h.Now()); wait > 0 {
			tooMany(c, wait)
			return false
		}
		c.JSON(http.StatusForbidden, gin.H{
			"error": "Complete the CAPTCHA check", "captcha": true,
		})
		return false
	}
}

// clientIP drops the port from the address the verifier is told the answer came
// from.
func clientIP(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

// loginAdmin checks the operator's password and issues the admin session.
func (h *Auth) loginAdmin(c *gin.Context, r *http.Request, name, password, key string) {
	local := server.IsLocalRequest(r, h.Auth.TrustLoopback)
	st := h.Auth.Store.Get(r.Context())
	if !local && st.Password == "" && h.Auth.Pass.WellKnown(st.Password) {
		// A fresh install's default is public, so no session is issued: a remote
		// caller changes the password from the machine itself first.
		c.JSON(http.StatusForbidden, gin.H{
			"success": false, "mustChangePassword": true,
			"error": "Change the default password from this machine before signing in remotely.",
		})
		return
	}

	if !h.attempt(c, r, key, name) {
		return
	}
	ok, busy := h.compare(r, password)
	if busy {
		flat(c, statusLocked, "The server is busy; try again")
		return
	}
	if !ok {
		h.refused(c, r, key, name)
		return
	}

	h.cleared(key, name)
	cookie, issued := h.Auth.Issue(r.Context(), auth.MethodPassword, "", "", h.Trust.SecureRequest(r))
	if !issued {
		flat(c, http.StatusInternalServerError, "Could not start a session")
		return
	}
	setCookie(c, cookie)
	c.JSON(http.StatusOK, gin.H{"success": true, "mustChangePassword": false})
}

// loginUser checks a standard user's password. An unknown name is counted like
// a wrong password, so names cannot be probed faster than secrets.
func (h *Auth) loginUser(c *gin.Context, r *http.Request, name, password, limitKey string) {
	if !h.attempt(c, r, limitKey, name) {
		return
	}
	invalid := func() { h.refused(c, r, limitKey, name) }
	if h.Auth.Users == nil {
		invalid()
		return
	}
	u, ok := h.Auth.Users.ByUsername(r.Context(), name)
	stored := u.Hash
	if !ok {
		// Spend the same check an existing name costs, so the time to answer does
		// not say which names exist.
		stored = h.decoy
	}
	pass, busy := h.compareStored(stored, password)
	if busy {
		flat(c, statusLocked, "The server is busy; try again")
		return
	}
	if !pass || !ok {
		invalid()
		return
	}
	h.cleared(limitKey, name)
	cookie, issued := h.Auth.IssueUser(r.Context(), u, auth.MethodPassword, h.Trust.SecureRequest(r))
	if !issued {
		flat(c, http.StatusInternalServerError, "Could not start a session")
		return
	}
	setCookie(c, cookie)
	c.JSON(http.StatusOK, gin.H{"success": true, "mustChangePassword": false})
}

// Logout answers POST /api/auth/logout. `{"everywhere":true}` with a session
// ends every session by bumping the epoch.
func (h *Auth) Logout(c *gin.Context) {
	r := c.Request
	var body struct {
		Everywhere bool `json:"everywhere"`
	}
	// A bare logout sends no body; a body that is not JSON may be a mistyped
	// `everywhere`, which must not pass for a plain logout.
	if err := bindJSON(c, &body); err != nil && !errors.Is(err, io.EOF) {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &body, logoutRules, nil) {
		return
	}

	// The epoch is shared by every session, so only the admin may move it: a
	// standard user doing so would sign the admin out at will.
	if who, ok := h.Auth.SessionInfo(r); body.Everywhere && ok && who.Admin() {
		if _, err := h.Auth.Store.BumpEpoch(r.Context()); err != nil {
			flat(c, http.StatusInternalServerError, "Could not end the sessions")
			return
		}
	}
	setCookie(c, auth.ClearedCookie())
	c.JSON(http.StatusOK, gin.H{"success": true})
}

// Status answers GET /api/auth/status. The password facts go only to a local or
// signed-in caller.
func (h *Auth) Status(c *gin.Context) {
	r := c.Request
	mode := h.Auth.Mode(r.Context())
	st := h.Auth.Store.Get(r.Context())
	who, session := h.Auth.SessionInfo(r)
	// The sign-in page renders its buttons from this answer, so which single
	// sign-on type is offered and how it is labelled cannot wait for a session.
	out := gin.H{
		"authenticated":  session,
		"role":           who.Role,
		"user":           who.Name,
		"authMode":       st.AuthMode,
		"ssoType":        st.SSOType,
		"sso":            mode.SSO(),
		"password":       mode.Password,
		"oidc":           mode.OIDC,
		"saml":           mode.SAML,
		"oidcLoginLabel": st.OIDCLoginLabel,
		"samlLoginLabel": st.SAMLLoginLabel,
	}
	// The password session carries no name of its own; show the one it signed in with.
	if session && who.Admin() && who.Name == "" {
		out["user"] = h.Auth.Admin()
	}
	if who.Role == auth.RoleUser {
		if u, ok := h.Auth.Users.Get(r.Context(), who.UserID); ok && u.Provisioned {
			out["needsPassword"] = true
		}
	}
	if (session && who.Admin()) || (!session && server.IsLocalRequest(r, h.Auth.TrustLoopback)) {
		out["hasPassword"] = st.Password != ""
		out["defaultPassword"] = h.Auth.Pass.WellKnown(st.Password)
	}
	if h.Captcha != nil && !server.IsLocalRequest(r, h.Auth.TrustLoopback) {
		out["captcha"] = gin.H{
			"provider": h.Captcha.Provider,
			"siteKey":  h.CaptchaKey,
			"script":   captcha.Script(h.Captcha.Provider),
		}
	}
	c.JSON(http.StatusOK, out)
}

// RequireLogin answers GET /api/settings/require-login: the flag alone.
func (h *Auth) RequireLogin(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"requireLogin": h.Auth.RequireLogin(c.Request.Context()),
	})
}

// ChangePassword answers POST /api/auth/change-password. It judges the new
// password, verifies the current one under the limiter, stores the hash, ends
// every other session and re-issues this one.
func (h *Auth) ChangePassword(c *gin.Context) {
	r := c.Request
	var body struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if err := bindJSON(c, &body); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &body, changePasswordRules, nil) {
		return
	}
	if err := auth.Judge(body.NewPassword); err != nil {
		passwordRefused(c, err)
		return
	}

	key := auth.Key(h.Trust.ClientAddr(r))
	if wait := h.Auth.Limiter.Locked(key, h.Now()); wait > 0 {
		tooMany(c, wait)
		return
	}
	rc := r.Context()
	who, signed := h.Auth.SessionInfo(r)
	user := signed && who.Role == auth.RoleUser
	stored := h.Auth.Store.Get(rc).Password
	provisioned := false
	if user {
		u, ok := h.Auth.Users.Get(rc, who.UserID)
		if !ok {
			flat(c, http.StatusUnauthorized, "The account no longer exists")
			return
		}
		stored, provisioned = u.Hash, u.Provisioned
	}
	// A row single sign-on provisioned holds a password nobody knows; the
	// session already proved who the caller is, so this first set needs no
	// current password. Every later change goes through the usual check.
	if !provisioned {
		if wait := h.Auth.Limiter.Attempt(key, h.Now()); wait > 0 {
			tooMany(c, wait)
			return
		}
		ok, busy := h.compareStored(stored, body.CurrentPassword)
		if busy {
			flat(c, statusLocked, "The server is busy; try again")
			return
		}
		if !ok {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid password"})
			return
		}
	}
	h.Auth.Limiter.Succeed(key)

	hash, err := h.Auth.Pass.Hash(body.NewPassword)
	if err != nil {
		flat(c, http.StatusInternalServerError, "Could not store the password")
		return
	}
	if user {
		u, _ := h.Auth.Users.Get(rc, who.UserID)
		u.Hash, u.Provisioned = hash, false
		if err := h.Auth.Users.Put(rc, u); err != nil {
			flat(c, http.StatusInternalServerError, "Could not store the password")
			return
		}
		cookie, issued := h.Auth.IssueUser(rc, u, who.Method, h.Trust.SecureRequest(r))
		if !issued {
			flat(c, http.StatusInternalServerError, "Could not start a session")
			return
		}
		setCookie(c, cookie)
		c.JSON(http.StatusOK, gin.H{"success": true})
		return
	}

	db := h.Auth.Store.DB()
	if db == nil {
		flat(c, http.StatusInternalServerError, "The store is not open")
		return
	}
	if err := db.Settings().SetPasswordHash(rc, hash); err != nil {
		flat(c, http.StatusInternalServerError, "Could not store the password")
		return
	}
	if _, err := h.Auth.Store.BumpEpoch(rc); err != nil {
		flat(c, http.StatusInternalServerError, "Could not end the other sessions")
		return
	}

	cookie, issued := h.Auth.Issue(rc, auth.MethodPassword, "", "", h.Trust.SecureRequest(r))
	if !issued {
		flat(c, http.StatusInternalServerError, "Could not start a session")
		return
	}
	setCookie(c, cookie)
	c.JSON(http.StatusOK, gin.H{"success": true})
}

// compare runs one password check inside a slot against the admin password.
func (h *Auth) compare(r *http.Request, password string) (ok, busy bool) {
	st := h.Auth.Store.Get(r.Context())
	return h.compareStored(st.Password, password)
}

// compareStored runs one password check inside a slot against a stored hash.
// busy reports that every slot stayed taken for comparisonWait, which is a 503
// rather than a queued guess.
func (h *Auth) compareStored(stored, password string) (ok, busy bool) {
	timer := time.NewTimer(comparisonWait)
	defer timer.Stop()
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	case <-timer.C:
		return false, true
	}
	return h.Auth.Pass.Check(stored, password), false
}

func tooMany(c *gin.Context, wait time.Duration) {
	secs := failure.RetryAfterSeconds(wait)
	c.Header("Retry-After", strconv.FormatInt(secs, 10))
	c.JSON(http.StatusTooManyRequests, gin.H{
		"error": "Too many failed attempts", "retryAfter": secs,
	})
}

// passwordRefused names the rule a new password broke, in words for the person
// typing it and without the package prefix of the sentinel.
func passwordRefused(c *gin.Context, err error) {
	switch {
	case errors.Is(err, auth.ErrPasswordShort):
		flat(c, http.StatusBadRequest, "The new password must be at least 8 bytes")
	case errors.Is(err, auth.ErrPasswordLong):
		flat(c, http.StatusBadRequest, "The new password must be at most 72 bytes")
	case errors.Is(err, auth.ErrPasswordDefault):
		flat(c, http.StatusBadRequest, "The new password must not be a well-known default")
	default:
		flat(c, http.StatusBadRequest, "The new password is not acceptable")
	}
}

// flat answers a dashboard route error in the flat shape.
func flat(c *gin.Context, status int, msg string) {
	c.JSON(status, gin.H{"error": msg})
}
