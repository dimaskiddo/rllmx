package zed

import (
	"context"
	"net/http"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/llm/stream"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/llm/zed"
	"github.com/dimaskiddo/rllmx/internal/store/document"
)

// The hosted service's wire values, which the request's provider field carries.
// They are not display names: an unrecognized value fails the request before the
// model is looked at.
const (
	zedProviderAnthropic = "anthropic"
	zedProviderOpenAI    = "open_ai"
	zedProviderGoogle    = "google"
	zedProviderXAI       = "x_ai"
	zedVersion           = "0.200.0"
)

// TokenExchanger turns an account's own token into the hosted one.
type TokenExchanger interface {
	Token(ctx context.Context, a zed.Account, force bool) (string, error)
}

// Executor sends to the hosted service, which wraps whichever provider's body the
// model belongs to. The account's token is exchanged for a hosted one first.
type Executor struct {
	Default *executor.Default
	Tokens  TokenExchanger
}

// Execute sends one call. req.Key holds the account's own access token, and the
// account's data names who it belongs to and which organization it bills.
func (z *Executor) Execute(ctx context.Context, req executor.Request) (executor.Response, error) {
	if z.Tokens == nil {
		return executor.Response{}, executor.ErrBadAccount
	}
	acct := zed.Account{
		Access: req.Key, UserID: executor.Field(req, "userId"), SystemID: executor.Field(req, "systemId"),
		OrganizationID: executor.Field(req, "organizationId"),
	}
	if acct.Access == "" {
		return executor.Response{}, executor.ErrNoCredential
	}
	provider := zedProvider(req.Entry.Transport.Format)
	inner := zedInner(req, provider)
	if len(inner) == 0 {
		return executor.Response{}, executor.ErrBadAccount
	}
	payload, err := zedPayload(req, provider, inner)
	if err != nil {
		return executor.Response{}, executor.ErrBadAccount
	}
	req.Body = payload
	req.Auth = &upstream.Auth{Headers: map[string]string{
		"Accept":                                "application/x-ndjson, text/event-stream, */*",
		"User-Agent":                            "Zed/" + zedVersion + " (linux; x86_64)",
		"x-zed-version":                         zedVersion,
		"x-zed-client-supports-status-messages": "true",
		"x-zed-client-supports-stream-ended-request-completion-status": "true",
	}}
	token, err := z.Tokens.Token(ctx, acct, false)
	if err != nil {
		return executor.Response{}, executor.ErrBadAccount
	}
	req.Auth.Headers["Authorization"] = "Bearer " + token
	req.Stream = true
	resp, err := z.Default.Execute(ctx, req)
	if err != nil {
		return resp, err
	}
	if resp.Status == http.StatusUnauthorized {
		// A hosted token can end before its hour is up. One fresh token is tried
		// before the account is called unfit: the login's own token is not the one
		// that was refused.
		raw := executor.FailedBody(resp)
		fresh, terr := z.Tokens.Token(ctx, acct, true)
		if terr != nil {
			return executor.ReplyWith(resp, resp.Status, raw, ""), nil
		}
		req.Auth.Headers["Authorization"] = "Bearer " + fresh
		if resp, err = z.Default.Execute(ctx, req); err != nil {
			return resp, err
		}
	}
	if resp.Status < 200 || resp.Status > 299 {
		return resp, nil
	}
	// Only a stream arrives wrapped one chunk per line; a plain JSON answer keeps
	// the buffered path and a page is left for the pipeline to name.
	if kind := stream.KindOf(resp.Header.Get("Content-Type")); kind != stream.KindSSE && kind != stream.KindNDJSON {
		return resp, nil
	}
	// The service wraps each provider chunk in an envelope line; the codec
	// reads the inner chunk.
	resp.Body = newEnvelope(resp.Body)
	resp.Header = executor.StreamHeader(resp.Header)
	resp.Header.Del("Content-Length")
	resp.Header.Del("Content-Encoding")
	return resp, nil
}

// zedProvider maps the entry's format to the wire value the service expects.
func zedProvider(format string) string {
	switch format {
	case upstream.FormatClaude:
		return zedProviderAnthropic
	case upstream.FormatGemini:
		return zedProviderGoogle
	case upstream.FormatResponses:
		return zedProviderOpenAI
	}
	return zedProviderXAI
}

// zedInner fits the translated body to the provider's own shape. The envelope
// carries the provider's request as an object, and an OpenAI-shaped one is Chat
// Completions.
func zedInner(req executor.Request, provider string) []byte {
	body := req.Body
	switch provider {
	case zedProviderGoogle:
		// The hosted backend speaks its own safety vocabulary, so the client's
		// settings are dropped and the service applies its defaults.
		return executor.Remove(body, "safetySettings")
	case zedProviderXAI:
		out, err := sjson.SetBytes(body, "model", req.Model)
		if err != nil {
			return body
		}
		out, err = sjson.SetBytes(out, "stream", req.Stream)
		if err != nil {
			return body
		}
		return out
	}
	return body
}

// zedPayload wraps the provider's body in the envelope the service reads.
func zedPayload(req executor.Request, provider string, inner []byte) ([]byte, error) {
	body := []byte(`{"provider":` + document.Encode(provider) + `,"model":` + document.Encode(req.Model) + `}`)
	var err error
	if body, err = sjson.SetBytes(body, "thread_id", req.Session); err != nil {
		return nil, err
	}
	if pid := gjson.GetBytes(req.Body, "prompt_id").String(); pid != "" {
		if body, err = sjson.SetBytes(body, "prompt_id", pid); err != nil {
			return nil, err
		}
	}
	if body, err = sjson.SetRawBytes(body, "provider_request", inner); err != nil {
		return nil, err
	}
	return body, nil
}
