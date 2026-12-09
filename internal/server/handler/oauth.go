package handler

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/access/sso"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// bindName keeps this binding apart from the sign-in cookies' own.
const bindName = "oauth_bind"

// OAuth answers the account login routes. It never returns a token,
// a secret or a verifier.
type OAuth struct {
	Service *oauth.Service
	Auth    *auth.Authenticator
	Server  *settings.Server
	// DB reads the row a reconnect names; nil refuses every reconnect.
	DB func() *repository.Store
}

func (h *OAuth) bind(r *http.Request) string {
	cookie := auth.RequestCookie(r, auth.CookieName)
	secret := h.Auth.Secret()
	if cookie == "" || len(secret) == 0 {
		return ""
	}
	return sso.BindFor(secret, bindName, cookie)
}

// routerPort is the port the callback address names: the request's own when it
// comes from this machine (which already means a loopback Host), else the
// configured one.
func (h *OAuth) routerPort(r *http.Request, local bool) int {
	if local {
		if u, err := url.Parse("http://" + r.Host); err == nil {
			if p, err := strconv.Atoi(u.Port()); err == nil && p > 0 && p < 65536 {
				return p
			}
		}
	}
	return h.Server.Port
}

// Authorize answers GET /api/oauth/{provider}/authorize for a provider that
// uses the application of the deployment.
func (h *OAuth) Authorize(c *gin.Context) {
	h.start(c, nil)
}

type authorizeBody struct {
	BaseURL      string `json:"baseUrl"`
	ClientID     string `json:"clientId"`
	ClientSecret string `json:"clientSecret"`
}

// AuthorizeApp answers POST /api/oauth/{provider}/authorize for a provider
// whose OAuth application comes with the request. The secret travels in the
// body, never the address, and nothing returns it.
func (h *OAuth) AuthorizeApp(c *gin.Context) {
	var b authorizeBody
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	app := oauth.App{BaseURL: strings.TrimSpace(b.BaseURL), ClientID: strings.TrimSpace(b.ClientID), ClientSecret: strings.TrimSpace(b.ClientSecret)}
	if !app.Valid() {
		flat(c, http.StatusBadRequest, "The server address must be a bare https address and the application id a short word")
		return
	}
	h.start(c, &app)
}

type patBody struct {
	Token   string `json:"token"`
	BaseURL string `json:"baseUrl"`
}

// ConnectToken answers POST /api/oauth/{provider}/pat: a personal access token
// pasted in place of a login. It answers the new account's id and nothing else.
func (h *OAuth) ConnectToken(c *gin.Context) {
	r := c.Request
	if h.bind(r) == "" {
		flat(c, http.StatusUnauthorized, "Sign in to the dashboard first")
		return
	}
	var b patBody
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	id, err := h.Service.ConnectToken(r.Context(), c.Param("provider"), strings.TrimSpace(b.BaseURL), strings.TrimSpace(b.Token))
	switch {
	case err == nil:
		c.JSON(http.StatusOK, gin.H{"success": true, "connectionId": id})
		return
	case errors.Is(err, oauth.ErrUnsupported):
		flat(c, http.StatusNotFound, "This provider takes no token")
		return
	case errors.Is(err, oauth.ErrDisabled):
		flat(c, http.StatusBadRequest, "This login is switched off")
		return
	case errors.Is(err, oauth.ErrToken):
		flat(c, http.StatusBadRequest, "The server did not accept that token")
		return
	case errors.Is(err, oauth.ErrStorage):
		flat(c, http.StatusServiceUnavailable, "Storage is not available")
		return
	}
	flat(c, http.StatusInternalServerError, "The token could not be saved")
}

// bulkItemBody is one account of a pasted list. Both spellings are read,
// because both appear in the references' own exports.
type bulkItemBody struct {
	AccessToken    string `json:"accessToken"`
	AccessTokenAlt string `json:"access_token"`
	RefreshToken   string `json:"refreshToken"`
	RefreshAlt     string `json:"refresh_token"`
	IDToken        string `json:"idToken"`
	IDTokenAlt     string `json:"id_token"`
	Email          string `json:"email"`
	ExpiresIn      int64  `json:"expiresIn"`
	ExpiresAt      string `json:"expiresAt"`
}

// bulkAccounts is the {accounts: [...]} shape a list may arrive in.
type bulkAccounts struct {
	Accounts []bulkItemBody `json:"accounts"`
}

// BulkImport answers POST /api/oauth/{provider}/bulk-import: a pasted list of
// token accounts, one result per account. No route returns a token.
func (h *OAuth) BulkImport(c *gin.Context) {
	r := c.Request
	if h.bind(r) == "" {
		flat(c, http.StatusUnauthorized, "Sign in to the dashboard first")
		return
	}
	var raw codec.RawMessage
	if err := bindJSON(c, &raw); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	items, msg := parseBulk(raw)
	if msg != "" {
		flat(c, http.StatusBadRequest, msg)
		return
	}
	outcomes, err := h.Service.BulkImport(r.Context(), c.Param("provider"), items)
	switch {
	case err == nil:
		results := make([]gin.H, 0, len(outcomes))
		for i, o := range outcomes {
			entry := gin.H{"index": i + 1}
			if o.ID != "" {
				entry["connectionId"] = o.ID
			} else {
				entry["error"] = o.Failure
			}
			results = append(results, entry)
		}
		c.JSON(http.StatusOK, gin.H{"results": results})
		return
	case errors.Is(err, oauth.ErrBulk), errors.Is(err, oauth.ErrUnsupported):
		flat(c, http.StatusNotFound, "This provider takes no bulk token import")
		return
	case errors.Is(err, oauth.ErrDisabled):
		flat(c, http.StatusBadRequest, "This login is switched off")
		return
	case errors.Is(err, oauth.ErrStorage):
		flat(c, http.StatusServiceUnavailable, "Storage is not available")
		return
	}
	flat(c, http.StatusInternalServerError, "The accounts could not be saved")
}

// parseBulk reads the three accepted shapes into items.
func parseBulk(raw codec.RawMessage) ([]oauth.BulkItem, string) {
	var bodies []bulkItemBody
	switch {
	case len(strings.TrimSpace(string(raw))) == 0:
		return nil, "The list is empty"
	case strings.HasPrefix(strings.TrimSpace(string(raw)), "["):
		if codec.Unmarshal(raw, &bodies) != nil {
			return nil, "Invalid account list"
		}
	case strings.HasPrefix(strings.TrimSpace(string(raw)), "{"):
		var envelope bulkAccounts
		if codec.Unmarshal(raw, &envelope) == nil && envelope.Accounts != nil {
			bodies = envelope.Accounts
		} else {
			var one bulkItemBody
			if codec.Unmarshal(raw, &one) != nil {
				return nil, "Invalid account"
			}
			bodies = []bulkItemBody{one}
		}
	default:
		return nil, "Invalid request body"
	}
	if len(bodies) == 0 {
		return nil, "The list is empty"
	}
	if len(bodies) > oauth.BulkLimit {
		return nil, "Too many accounts"
	}
	out := make([]oauth.BulkItem, 0, len(bodies))
	for _, b := range bodies {
		item := oauth.BulkItem{
			Access: firstOf(b.AccessToken, b.AccessTokenAlt), Refresh: firstOf(b.RefreshToken, b.RefreshAlt),
			ID: firstOf(b.IDToken, b.IDTokenAlt), Email: b.Email, ExpiresIn: b.ExpiresIn,
		}
		if b.ExpiresAt != "" {
			at, err := time.Parse(time.RFC3339, b.ExpiresAt)
			if err != nil {
				return nil, "Invalid expiry"
			}
			item.ExpiresAt = at
		}
		out = append(out, item)
	}
	return out, ""
}

// firstOf is the first non-empty of two strings.
func firstOf(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

// ImportRequest is what POST /api/oauth/{provider}/import takes: the token the
// provider's own client holds and the values its data names beside it.
type ImportRequest map[string]string

// Import answers POST /api/oauth/{provider}/import: a token copied from the
// provider's own client, for a login that happens outside this router.
func (h *OAuth) Import(c *gin.Context) {
	r := c.Request
	if h.bind(r) == "" {
		flat(c, http.StatusUnauthorized, "Sign in to the dashboard first")
		return
	}
	var b ImportRequest
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	id, err := h.Service.ImportToken(r.Context(), c.Param("provider"), b)
	switch {
	case err == nil:
		c.JSON(http.StatusOK, gin.H{"success": true, "connectionId": id})
		return
	case errors.Is(err, oauth.ErrUnsupported):
		flat(c, http.StatusNotFound, "This provider takes no pasted token")
		return
	case errors.Is(err, oauth.ErrToken):
		flat(c, http.StatusBadRequest, "That token is not one this provider issues")
		return
	case errors.Is(err, oauth.ErrImportField):
		flat(c, http.StatusBadRequest, "A value this provider needs beside the token is missing")
		return
	case errors.Is(err, oauth.ErrStorage):
		flat(c, http.StatusServiceUnavailable, "Storage is not available")
		return
	}
	flat(c, http.StatusInternalServerError, "The token could not be saved")
}

func (h *OAuth) start(c *gin.Context, app *oauth.App) {
	r := c.Request
	bind := h.bind(r)
	if bind == "" {
		flat(c, http.StatusUnauthorized, "Sign in to the dashboard first")
		return
	}
	local := server.IsLocalRequest(r, h.Auth.TrustLoopback)
	base, _ := sso.PublicBase(h.Server, r, local)
	reconnect, ok := h.reconnectTarget(c, c.Param("provider"))
	if !ok {
		return
	}
	started, err := h.Service.Start(oauth.StartRequest{
		Provider: c.Param("provider"), Bind: bind, Local: local,
		RouterPort: h.routerPort(r, local), PublicBase: base, App: app,
		Variant: strings.TrimSpace(c.Query("variant")), Reconnect: reconnect,
	})
	switch {
	case errors.Is(err, oauth.ErrUnsupported):
		flat(c, http.StatusNotFound, "This provider has no login")
		return
	case errors.Is(err, oauth.ErrVariant):
		flat(c, http.StatusBadRequest, "Choose which account provider to sign in with")
		return
	case errors.Is(err, oauth.ErrDisabled):
		flat(c, http.StatusBadRequest, "This login is switched off: its client id is not configured")
		return
	case errors.Is(err, oauth.ErrApp):
		flat(c, http.StatusBadRequest, "This provider's login does not take that request: it needs its own application, or none")
		return
	case errors.Is(err, oauth.ErrPublicBase):
		flat(c, http.StatusBadRequest, "Set APP_URL to the address of this gateway to use this login")
		return
	case errors.Is(err, oauth.ErrNoReconnect):
		flat(c, http.StatusBadRequest, "This provider's login cannot refresh an account in place")
		return
	case err != nil:
		flat(c, http.StatusServiceUnavailable, "The login could not be started")
		return
	}
	c.JSON(http.StatusOK, started)
}

// reconnectTarget reads the connection a reconnect names and checks it is an
// OAuth login of this provider, so a login can never overwrite another
// provider's account or put a token on a key-based row.
// It answers the 404 itself and reports false when it did.
func (h *OAuth) reconnectTarget(c *gin.Context, provider string) (string, bool) {
	id := strings.TrimSpace(c.Query("reconnectConnectionId"))
	if id == "" {
		return "", true
	}
	var st *repository.Store
	if h.DB != nil {
		st = h.DB()
	}
	if st == nil {
		flat(c, http.StatusServiceUnavailable, "Storage is not available")
		return "", false
	}
	conn, found, err := st.Connections().Get(c.Request.Context(), id)
	if err != nil {
		flat(c, http.StatusServiceUnavailable, "Storage is not available")
		return "", false
	}
	// The route may name the provider by an alias, the row by its id.
	if pid, ok := h.Service.Registry.Resolve(provider); ok {
		provider = pid
	}
	if !found || conn.Provider != provider || conn.AuthType != "oauth" {
		flat(c, http.StatusNotFound, "Connection not found")
		return "", false
	}
	return id, true
}

// DeviceCode answers GET /api/oauth/{provider}/device-code: it starts a device
// login and returns what the user needs to approve it. The device code stays on
// the server.
func (h *OAuth) DeviceCode(c *gin.Context) {
	r := c.Request
	bind := h.bind(r)
	if bind == "" {
		flat(c, http.StatusUnauthorized, "Sign in to the dashboard first")
		return
	}
	reconnect, ok := h.reconnectTarget(c, c.Param("provider"))
	if !ok {
		return
	}
	started, err := h.Service.StartDevice(r.Context(), c.Param("provider"), bind, reconnect)
	switch {
	case errors.Is(err, oauth.ErrUnsupported):
		flat(c, http.StatusNotFound, "This provider has no device login")
		return
	case errors.Is(err, oauth.ErrDisabled):
		flat(c, http.StatusBadRequest, "This login is switched off: its client id is not configured")
		return
	case errors.Is(err, oauth.ErrNoReconnect):
		flat(c, http.StatusBadRequest, "This provider's login cannot refresh an account in place")
		return
	case oauth.ClassOf(err) == oauth.ClassTransport:
		flat(c, http.StatusBadGateway, "The provider could not be reached")
		return
	case oauth.ClassOf(err) == oauth.ClassRejected:
		flat(c, http.StatusBadGateway, "The provider refused the login")
		return
	case err != nil:
		flat(c, http.StatusServiceUnavailable, "The login could not be started")
		return
	}
	c.JSON(http.StatusOK, started)
}

type pollBody struct {
	State string `json:"state"`
}

// oauthStateRules bound the handle a browser carries between the login's steps.
var oauthStateRules = map[string]any{
	"state": "bail|required|string|max_bytes:512|printable",
}

// Poll answers POST /api/oauth/poll: one look at a device login. The router asks
// the provider no more often than the provider allows, whatever the browser does.
func (h *OAuth) Poll(c *gin.Context) {
	var b pollBody
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &b, oauthStateRules, nil) {
		return
	}
	r := c.Request
	c.JSON(http.StatusOK, h.Service.PollDevice(r.Context(), b.State, h.bind(r)))
}

type exchangeBody struct {
	State string `json:"state"`
	Input string `json:"input"`
}

// Exchange answers POST /api/oauth/exchange: the user pasted what the browser
// showed after the provider's consent page.
func (h *OAuth) Exchange(c *gin.Context) {
	var b exchangeBody
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &b, oauthStateRules, nil) {
		return
	}
	in, err := oauth.ParseInput(b.Input)
	if err != nil {
		flat(c, http.StatusBadRequest, "The pasted text holds no authorization code")
		return
	}
	h.complete(c, b.State, in)
}

type callbackBody struct {
	State string `json:"state"`
	Code  string `json:"code"`
	Error string `json:"error"`
}

// Callback answers POST /api/oauth/callback: the callback page forwards what
// the provider sent.
func (h *OAuth) Callback(c *gin.Context) {
	var b callbackBody
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &b, oauthStateRules, nil) {
		return
	}
	if b.Error != "" {
		h.complete(c, b.State, oauth.Input{Failed: true})
		return
	}
	in, err := oauth.ParseInput(b.Code)
	if err != nil {
		flat(c, http.StatusBadRequest, "The callback holds no authorization code")
		return
	}
	h.complete(c, b.State, in)
}

func (h *OAuth) complete(c *gin.Context, state string, in oauth.Input) {
	r := c.Request
	id, err := h.Service.Complete(r.Context(), state, in, h.bind(r))
	var fail *oauth.Failure
	switch {
	case err == nil:
		c.JSON(http.StatusOK, gin.H{"success": true, "connectionId": id})
		return
	case errors.Is(err, oauth.ErrSession):
		flat(c, http.StatusBadRequest, "The login was not found, has expired or was already used")
		return
	case errors.As(err, &fail) && fail.Code == oauth.CodeStorage:
		flat(c, http.StatusServiceUnavailable, "Storage is not available")
		return
	case errors.As(err, &fail):
		c.JSON(http.StatusBadRequest, gin.H{"error": "The login failed", "code": fail.Code})
		return
	}
	flat(c, http.StatusInternalServerError, "The login failed")
}

// Status answers GET /api/oauth/status?state=: the outcome of a login, read
// once, for the browser that started it.
func (h *OAuth) Status(c *gin.Context) {
	r := c.Request
	c.JSON(http.StatusOK, h.Service.Sessions.Status(r.URL.Query().Get("state"), h.bind(r)))
}
