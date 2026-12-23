package oauth

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/file"
	"github.com/dimaskiddo/rllmx/internal/platform/network"
)

// Class says why a token call failed. It is all a caller ever learns: the
// provider's own text is never kept, logged or returned.
type Class string

const (
	ClassInvalidGrant Class = "invalid_grant"
	ClassTransport    Class = "transport"
	ClassRejected     Class = "rejected"
	ClassMalformed    Class = "malformed"
	// ClassExpired and ClassDenied end a device login: the code ran out, or the
	// user refused it.
	ClassExpired Class = "expired_token"
	ClassDenied  Class = "access_denied"
)

// Error is a failed token call.
type Error struct{ Class Class }

func (e *Error) Error() string { return "oauth: the token call failed: " + string(e.Class) }

// serverError is a token call a provider answered with a 5xx. Its class is the
// same as any other refusal, but it says nothing about the token itself, which
// is what a caller deciding to give up on an account needs to tell apart.
type serverError struct{ cause *Error }

func (e *serverError) Error() string { return e.cause.Error() }
func (e *serverError) Unwrap() error { return e.cause }

// ProviderDown reports a token call the provider's own failure ended.
func ProviderDown(err error) bool {
	var s *serverError
	return errors.As(err, &s)
}

// ClassOf returns the class of a token error, or "" for any other error.
func ClassOf(err error) Class {
	var e *Error
	if errors.As(err, &e) {
		return e.Class
	}
	return ""
}

const (
	tokenTimeout   = 15 * time.Second
	connectTimeout = 10 * time.Second
	maxTokenBody   = 1 << 20
)

// Tokens is what a token endpoint hands back.
type Tokens struct {
	Access    string
	Refresh   string
	ID        string
	Scope     string
	ExpiresIn int64
	// Email is what a poll that carries the account's address hands over; the
	// RFC 8628 answer has none.
	Email string
	// PSD is provider data a poll hands over, as a JSON object of short text.
	PSD string
	// UserID and SystemID are what a native-app login's answer carried.
	UserID, SystemID string
}

// TokenClient calls token endpoints. It follows no redirect, because a moved
// endpoint would carry the code or refresh token elsewhere, and it reads at
// most one mebibyte.
type TokenClient struct {
	HTTP *http.Client
	// Sleep pauses between the tries of a hook; nil waits on a real timer.
	Sleep func(ctx context.Context, d time.Duration) error
	// Now reads the clock for an expiry given as a date; nil is the real one.
	Now func() time.Time
	// Dialects are the provider-specific steps; the zero value takes the ones in
	// DefaultDialects. Wiring passes its own so nothing is hidden in a global.
	Dialects Dialects
}

// dials returns the dialect table in force: an empty one follows the standard
// calls only.
func (c *TokenClient) dials() Dialects { return c.Dialects }

func (c *TokenClient) Clock() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Wait pauses for d, or until ctx ends.
func (c *TokenClient) Wait(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// NewTokenClient builds the client on the guarded dialer. allow is the
// operator's list of private addresses.
func NewTokenClient(allow *network.Allow) *TokenClient {
	return &TokenClient{HTTP: network.NewClient(network.Options{ConnectTimeout: connectTimeout, MaxRedirects: -1, Allow: allow})}
}

// Exchange trades an authorization code for tokens. A code dialect does it its
// own way; the rest send the standard call, with the client's secret when the
// application has one.
func (c *TokenClient) Exchange(ctx context.Context, f Flow, code, redirect, verifier, state string) (Tokens, error) {
	return c.ExchangeFrom(ctx, f, CodeExchange{Code: code, Verifier: verifier, Redirect: redirect}, state)
}

// ExchangeFrom is Exchange for a login that also read what the callback carried.
func (c *TokenClient) ExchangeFrom(ctx context.Context, f Flow, in CodeExchange, state string) (Tokens, error) {
	if d, ok := c.dials().Code[f.Dialect]; ok {
		return d.Exchange(ctx, c, f, in)
	}
	code, redirect, verifier := in.Code, in.Redirect, in.Verifier
	fields := map[string]string{
		"grant_type": "authorization_code", "client_id": f.ClientID, "code": code,
		"redirect_uri": redirect,
	}
	if verifier != "" {
		fields["code_verifier"] = verifier
	}
	if f.EchoState {
		fields["state"] = state
	}
	if f.ClientSecret != "" {
		fields["client_secret"] = f.ClientSecret
	}
	return c.call(ctx, f.TokenURL, f.Exchange, fields, f.userAgent(nil))
}

func (c *TokenClient) call(ctx context.Context, tokenURL, encoding string, fields, headers map[string]string) (Tokens, error) {
	status, raw, err := c.Post(ctx, tokenURL, encoding, fields, headers)
	if err != nil {
		return Tokens{}, err
	}
	if status < 200 || status > 299 {
		if status >= 500 {
			return Tokens{}, &serverError{&Error{Classify(raw)}}
		}
		return Tokens{}, &Error{Classify(raw)}
	}
	return ParseTokens(raw)
}

// Post sends one form or JSON body and returns the status and the bounded
// answer. Every failure is already a class.
func (c *TokenClient) Post(ctx context.Context, target, encoding string, fields, headers map[string]string) (int, []byte, error) {
	var body []byte
	var contentType string
	if encoding == upstream.EncodingJSON {
		body, _ = codec.Marshal(fields)
		contentType = "application/json"
	} else {
		body, contentType = formBody(fields), "application/x-www-form-urlencoded"
	}
	return c.do(ctx, http.MethodPost, target, contentType, body, headers)
}

// Head sends one bounded GET and returns its status and its headers, for a call
// whose answer is a redirect and a cookie rather than a body.
func (c *TokenClient) Head(ctx context.Context, target string, headers map[string]string) (int, http.Header, error) {
	ctx, cancel := context.WithTimeout(ctx, tokenTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, nil, &Error{ClassTransport}
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, nil, &Error{ClassTransport}
	}
	defer resp.Body.Close()
	// The body of a hop is drained, not read: its length is not wanted and a
	// connection left half-read would not be reused.
	_, _ = io.CopyN(io.Discard, resp.Body, maxTokenBody)
	return resp.StatusCode, resp.Header, nil
}

// Get makes one bounded GET with the given headers and returns the status and
// the answer. A failure is already a class.
func (c *TokenClient) Get(ctx context.Context, target string, headers map[string]string) (int, []byte, error) {
	return c.do(ctx, http.MethodGet, target, "", nil, headers)
}

// do sends one request. A header the caller names is set after the defaults, so
// it can replace Accept but never the content type of a body it did not build.
// Send answers one request as it is, for a protocol whose body is JSON rather
// than a form.
func (c *TokenClient) Send(ctx context.Context, method, target string, body []byte, headers map[string]string) (int, []byte, error) {
	return c.do(ctx, method, target, "application/json", body, headers)
}

func (c *TokenClient) do(ctx context.Context, method, target, contentType string, body []byte, headers map[string]string) (int, []byte, error) {
	status, _, raw, err := c.doFull(ctx, method, target, contentType, body, headers)
	return status, raw, err
}

// PostFormWithHeaders is Post for a form that also needs the answer's headers,
// as a token endpoint that hands back a nonce or its own clock does.
func (c *TokenClient) PostFormWithHeaders(ctx context.Context, target string, fields, headers map[string]string) (int, http.Header, []byte, error) {
	return c.doFull(ctx, http.MethodPost, target, "application/x-www-form-urlencoded", formBody(fields), headers)
}

func formBody(fields map[string]string) []byte {
	form := url.Values{}
	for k, v := range fields {
		form.Set(k, v)
	}
	return []byte(form.Encode())
}

func (c *TokenClient) doFull(ctx context.Context, method, target, contentType string, body []byte, headers map[string]string) (int, http.Header, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, tokenTimeout)
	defer cancel()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return 0, nil, nil, &Error{ClassTransport}
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, nil, nil, &Error{ClassTransport}
	}
	defer resp.Body.Close()
	raw, err := file.ReadCapped(resp.Body, maxTokenBody)
	if errors.Is(err, file.ErrTooLarge) {
		return 0, nil, nil, &Error{ClassMalformed}
	}
	if err != nil {
		return 0, nil, nil, &Error{ClassTransport}
	}
	return resp.StatusCode, resp.Header, raw, nil
}

// PostJSON sends a JSON body that holds more than strings, for a hook's call.
func (c *TokenClient) PostJSON(ctx context.Context, target, body string, headers map[string]string) (int, []byte, error) {
	return c.do(ctx, http.MethodPost, target, "application/json", []byte(body), headers)
}

// RefusalClass is the class of a token answer that was not a success: a server
// fault is a transport problem to retry, any other refusal is read by its code.
func RefusalClass(status int, raw []byte) Class {
	if status >= 500 {
		return ClassTransport
	}
	return Classify(raw)
}

// Classify reduces an error body to a class by the codes both providers use.
func Classify(body []byte) Class {
	lower := strings.ToLower(string(body))
	for _, code := range []string{"invalid_grant", "invalid_refresh_token", "token_expired", "invalid_client", "refresh_token_reused", "refresh_token_expired", "refresh_token_invalidated"} {
		if strings.Contains(lower, code) {
			return ClassInvalidGrant
		}
	}
	return ClassRejected
}

func ParseTokens(raw []byte) (Tokens, error) {
	if !gjson.ValidBytes(raw) || !gjson.ParseBytes(raw).IsObject() {
		return Tokens{}, &Error{ClassMalformed}
	}
	t := Tokens{
		Access:    gjson.GetBytes(raw, "access_token").String(),
		Refresh:   gjson.GetBytes(raw, "refresh_token").String(),
		ID:        gjson.GetBytes(raw, "id_token").String(),
		Scope:     gjson.GetBytes(raw, "scope").String(),
		ExpiresIn: max(gjson.GetBytes(raw, "expires_in").Int(), 0),
	}
	if t.Access == "" {
		return Tokens{}, &Error{ClassMalformed}
	}
	return t, nil
}

// Refresh trades a refresh token for new tokens. A provider that does not
// rotate its refresh token leaves the field out, and then the old one stays.
// headers are the login's call headers for this account; when the data names a
// token header, the refresh token goes there too.
func (c *TokenClient) Refresh(ctx context.Context, f Flow, refreshToken string, headers map[string]string) (Tokens, error) {
	if f.Refresh.TokenHeader != "" {
		headers = WithEntry(headers, f.Refresh.TokenHeader, refreshToken)
	}
	var t Tokens
	var err error
	dials := c.dials()
	switch d, dev := dials.Device[f.Dialect]; {
	case dials.Code[f.Dialect].Refresh != nil:
		t, err = dials.Code[f.Dialect].Refresh(ctx, c, f, refreshToken, headers)
	case dev && d.Refresh != nil:
		t, err = d.Refresh(ctx, c, f, refreshToken, headers)
	default:
		fields := map[string]string{"grant_type": "refresh_token", "refresh_token": refreshToken, "client_id": f.ClientID}
		if f.ClientSecret != "" {
			fields["client_secret"] = f.ClientSecret
		}
		maps.Copy(fields, f.Refresh.Fields)
		t, err = c.call(ctx, c.refreshURL(f), f.Refresh.Encoding, fields, headers)
	}
	if err != nil {
		return Tokens{}, err
	}
	if t.Refresh == "" {
		t.Refresh = refreshToken
	}
	return t, nil
}

// refreshURL is where a renewal goes: its own address when the data names one,
// else the token address.
func (c *TokenClient) refreshURL(f Flow) string {
	if f.Refresh.URL != "" {
		return f.Refresh.URL
	}
	return f.TokenURL
}
