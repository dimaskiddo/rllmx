package pipeline

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/gateway/conversation"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// Refresher renews an OAuth account's access token: before a request when it is
// due, and after the provider refused it.
type Refresher interface {
	Ready(ctx context.Context, conn repository.Connection) (repository.Connection, error)
	Renew(ctx context.Context, conn repository.Connection) (repository.Connection, error)
}

// Minter makes the second credential a login's token is traded for, which is the
// one a request carries.
type Minter interface {
	Token(ctx context.Context, conn repository.Connection) (string, error)
	Renew(ctx context.Context, conn repository.Connection, rejected string) (string, error)
}

// mints reports whether this connection's requests carry a minted credential.
func (c *call) mints(conn repository.Connection) bool {
	return c.p.d.Minter != nil && c.signedIn(conn) && c.dest.entry.OAuth.Mint != ""
}

// keyFor is the credential a request on this connection carries: the stored one,
// or for a provider with a mint the minted one. A mint that fails is the
// account's failure and carries no provider text.
func (c *call) keyFor(ctx context.Context, conn repository.Connection) (string, *accountFail) {
	if !c.mints(conn) {
		return credential(conn), nil
	}
	key, err := c.p.d.Minter.Token(ctx, conn)
	if err != nil {
		return "", c.mintFailed(ctx, err)
	}
	return key, nil
}

func (c *call) mintFailed(ctx context.Context, err error) *accountFail {
	if ctx.Err() != nil {
		return &accountFail{status: http.StatusGatewayTimeout, class: "timeout", text: "The upstream did not answer in time"}
	}
	c.logRefresh(err)
	if oauth.ClassOf(err) == oauth.ClassTransport {
		// The token service is unreachable for every account at once, so the
		// failure is passed over without a cooldown, as media does.
		return &accountFail{status: http.StatusBadGateway, class: "network", text: "The upstream could not be reached", noReport: true, mint: true}
	}
	return &accountFail{status: http.StatusUnauthorized, class: "auth", text: "no credentials"}
}

// renew answers a refusal: a mint is replaced once, any other login is renewed.
// The connection and the credential for the second send come back.
func (c *call) renew(ctx context.Context, conn repository.Connection, rejected string) (repository.Connection, string, error) {
	if c.mints(conn) {
		key, err := c.p.d.Minter.Renew(ctx, conn, rejected)
		return conn, key, err
	}
	fresh, err := c.p.d.Refresher.Renew(ctx, conn)
	return fresh, credential(fresh), err
}

// signedIn reports whether a request on this connection carries a login's token
// rather than a key: an OAuth account of a provider that has a login.
func (c *call) signedIn(conn repository.Connection) bool {
	return conn.AuthType == "oauth" && c.dest.entry.OAuth != nil
}

// sent is one upstream request as it leaves for one account: the address, the
// body, the headers a login adds, and what the answer needs to undo the
// disguise.
type sent struct {
	url  string
	body []byte
	auth *upstream.Auth
	// session is the conversation id the upstream sees: a keyed hash bound to
	// the account, never a value a client chose.
	session string
	// names maps each renamed tool back to the client's name; cloaked says the
	// body was disguised, so a name may be restored by its suffix.
	names   map[string]string
	cloaked bool
}

// sessionExecutor reports an executor whose request carries the conversation
// id the pipeline binds to the account.
func sessionExecutor(name string) bool {
	switch name {
	case upstream.ExecutorCodex, upstream.ExecutorGrokCLI,
		upstream.ExecutorOpenCode, upstream.ExecutorOpenCodeGo, upstream.ExecutorOpenCodeZen:
		return true
	}
	return false
}

// prepare builds the request for a connection. An API key leaves exactly as the
// destination says. A login's token is sent as a bearer with the headers its
// provider's data names, and when the provider asks for it a request from
// another client is disguised as the tool's own.
func (c *call) prepare(ctx context.Context, conn repository.Connection) sent {
	out := sent{url: c.url(), body: c.body, auth: c.dest.auth}
	if sessionExecutor(c.dest.entry.Executor) {
		out.session = c.p.d.Sessions.Bound(c.session(conn), conn.ID)
	}
	if !c.signedIn(conn) {
		out.url = platformURL(out.url, c.dest.entry, c.dest.format, credential(conn))
		if c.nativeScope() {
			out.auth = withAnthropicHeaders(c.dest.auth, c.in.Header)
		}
		return out
	}
	o := c.dest.entry.OAuth
	headers := map[string]string{}
	if c.dest.auth != nil {
		maps.Copy(headers, c.dest.auth.Headers)
	}
	maps.Copy(headers, o.Headers)
	maps.Copy(headers, o.Identity)
	token := credential(conn)
	claude := o.Disguise && c.dest.format == upstream.FormatClaude
	oauthToken := strings.HasPrefix(token, claudeOAuthPrefix)
	official := c.official(out.url)
	native := claude && confirmedClaudeCode(c.in.Header, c.in.Body)
	if o.Beta != nil {
		headers["anthropic-beta"] = betaList(o.Beta, c.dest.model, c.body, betaInput{
			OAuth: oauthToken, FirstParty: official, Native: native, Client: clientFlags(c.in.Header),
		})
	}
	session := c.session(conn)
	if claude {
		headers["X-Stainless-Arch"], headers["X-Stainless-Os"] = upstream.StainlessArch(), upstream.StainlessOS()
		if native {
			for _, name := range claudeRequestHeaders {
				if v := c.in.Header.Get(name); v != "" && len(v) <= maxRequestID && !text.HasASCIIControl(v) {
					headers[name] = v
				}
			}
		}
	}
	if claude && oauthToken {
		d := &translate.Disguise{
			Conn: conn.ID, Session: session, Tools: c.client != ClientClaude, Official: official,
			Version: c.p.d.Agents.Version("claude"),
		}
		if official && c.p.d.Accounts != nil {
			d.Account = c.p.d.Accounts.ClaudeAccountUUID(ctx, conn.ID, conn.Email, token)
		}
		body, names := translate.Cloak(c.body, d)
		out.body, out.names, out.cloaked = body, names, len(names) > 0 || d.Tools
	}
	if o.Session != nil {
		if sid := sessionHeader(o.Session, session, conn.ID, c.p.d.Sessions, out.body); sid != "" {
			headers[o.Session.Name] = sid
		}
	}
	if v := accountHeader(conn, o.Account); v != "" {
		headers[o.Account.Name] = v
	}
	storedKey, _ := conn.Doc().GetString("apiKey")
	out.auth = c.loginAuth(headers, storedKey != "")
	if o.URLSuffix != "" && !strings.Contains(out.url, "?") {
		out.url += o.URLSuffix
	}
	return out
}

// platformURL sends a provider key that is not its CLI key to the platform
// address the data file names, where one is configured.
func platformURL(url string, e upstream.Entry, format, key string) string {
	t := e.Transport
	if t.PlatformKeyPrefix == "" || strings.HasPrefix(key, t.PlatformKeyPrefix) {
		return url
	}
	var base string
	switch format {
	case upstream.FormatClaude:
		base = t.PlatformAnthropicURL
	case upstream.FormatResponses:
		base = t.PlatformResponsesURL
	case upstream.FormatOpenAI:
		base = t.PlatformChatURL
	}
	if base == "" {
		return url
	}
	return base
}

// loginAuth presents a login's token. On a lane it is the lane's own scheme; on
// the provider's default address it is the scheme the provider's data states,
// and with none stated a bearer token, which is what the Claude and Codex logins
// send. A Claude-format login that holds its own API key sends that key raw in
// x-api-key, the provider's scheme for a key, and never the client's key.
func (c *call) loginAuth(headers map[string]string, key bool) *upstream.Auth {
	scheme := &upstream.Auth{Scheme: upstream.SchemeBearer, Header: "Authorization"}
	switch {
	case c.dest.lane != nil:
		if c.dest.lane.Auth != nil {
			scheme = c.dest.lane.Auth
		}
	case c.dest.entry.Auth != nil:
		scheme = c.dest.entry.Auth
	case key && c.dest.format == upstream.FormatClaude:
		scheme = defaultAuth(upstream.FormatClaude)
	}
	return &upstream.Auth{Scheme: scheme.Scheme, Header: scheme.Header, Headers: headers}
}

// claudeOAuthPrefix begins every access token of a Claude login.
const claudeOAuthPrefix = "sk-ant-oat"

// session is the conversation this request belongs to, resolved once the
// account is known because the last fallback is one id per account.
func (c *call) session(conn repository.Connection) string {
	return c.p.d.Sessions.Resolve(conversation.Input{Header: c.in.Header, Body: c.in.Body, ConnectionID: conn.ID})
}

// sessionHeader is the value of a login's session header. A keyed header sends a
// hash bound to the account, so a client cannot choose what an upstream sees; a
// plain one sends the id the user id carries, which is how Claude Code itself
// agrees with its body, and always as a uuid, because that is the only shape the
// real tool sends.
func sessionHeader(h *upstream.SessionHeader, session, connID string, store *conversation.Store, body []byte) string {
	if h.Keyed {
		return store.Bound(session, connID)
	}
	if id := translate.SessionOf(gjson.GetBytes(body, "metadata.user_id").String()); text.IsUUID(id) {
		return id
	}
	return translate.SessionUUID(strings.TrimPrefix(session, "claude:"))
}

// ready renews the token first when it is due. Only a dead account stops the
// request; any other failure goes on with the token it has, because a token
// that looks due may still be accepted.
func (c *call) ready(ctx context.Context, conn repository.Connection) (repository.Connection, error) {
	if c.p.d.Refresher == nil || !c.signedIn(conn) {
		return conn, nil
	}
	fresh, err := c.p.d.Refresher.Ready(ctx, conn)
	switch {
	case err == nil:
		return fresh, nil
	case errors.Is(err, oauth.ErrExpired):
		return conn, err
	}
	c.logRefresh(err)
	return conn, nil
}

// retryable reports whether a refusal on this connection may be answered by
// renewing its token and sending the request once more.
func (c *call) retryable(conn repository.Connection, status int) bool {
	if status != http.StatusUnauthorized && status != http.StatusForbidden {
		return false
	}
	return c.mints(conn) || (c.p.d.Refresher != nil && c.signedIn(conn))
}

func (c *call) logRefresh(err error) {
	if c.p.d.Log == nil {
		return
	}
	reason := "failed"
	if class := oauth.ClassOf(err); class != "" {
		reason = string(class)
	}
	c.p.d.Log.Warnf("pipeline: renewing a %s token failed: %s", c.dest.provider, reason)
}

// officialAnthropic reports an address on the provider's own API: https, its
// host and the default port. A gateway that only mimics the host is not.
func officialAnthropic(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return u.Scheme == "https" && u.Hostname() == "api.anthropic.com" && (u.Port() == "" || u.Port() == "443")
}
