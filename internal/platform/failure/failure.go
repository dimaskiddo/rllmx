// Package failure writes the error bodies clients expect: the OpenAI,
// Anthropic, Responses, Gemini and Ollama shapes on the client API and a flat
// body on the dashboard API. The same table feeds the frames sent after a
// stream began.
package failure

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

// Format is the error shape a route answers in.
type Format int

const (
	// Flat is {"error":"message"}, used by the dashboard API and static routes.
	Flat Format = iota
	// OpenAI is the OpenAI error object.
	OpenAI
	// Anthropic is the Anthropic error envelope.
	Anthropic
	// Gemini is the Google error object.
	Gemini
	// Responses carries the OpenAI body; only the stream frame differs.
	Responses
	// Ollama is {"error":"message"} with the real status.
	Ollama
)

const maxMessageBytes = 2000

// ForPath picks the error format a request path expects.
func ForPath(path string) Format {
	switch {
	case path == "/v1/responses" || strings.HasPrefix(path, "/v1/responses/"):
		return Responses
	case strings.HasPrefix(path, "/v1/api/"):
		return Ollama
	case path == "/v1/messages" || strings.HasPrefix(path, "/v1/messages/"):
		return Anthropic
	case path == "/v1beta" || strings.HasPrefix(path, "/v1beta/"):
		return Gemini
	case path == "/v1" || strings.HasPrefix(path, "/v1/"):
		return OpenAI
	}
	return Flat
}

// ForClient picks the format from a client format name; an unknown name gets
// the OpenAI shape.
func ForClient(clientFormat string) Format {
	switch clientFormat {
	case "claude":
		return Anthropic
	case "gemini":
		return Gemini
	case "openai-responses":
		return Responses
	case "ollama":
		return Ollama
	}
	return OpenAI
}

type entry struct {
	openAIType, openAICode, anthropicType, geminiStatus, message string
}

var table = map[int]entry{
	400: {"invalid_request_error", "bad_request", "invalid_request_error", "INVALID_ARGUMENT", "Bad request"},
	401: {"authentication_error", "invalid_api_key", "authentication_error", "UNAUTHENTICATED", "Invalid API key provided"},
	402: {"billing_error", "payment_required", "billing_error", "FAILED_PRECONDITION", "Payment required"},
	403: {"permission_error", "insufficient_quota", "permission_error", "PERMISSION_DENIED", "You exceeded your current quota"},
	404: {"invalid_request_error", "model_not_found", "not_found_error", "NOT_FOUND", "Model not found"},
	405: {"invalid_request_error", "method_not_allowed", "invalid_request_error", "INVALID_ARGUMENT", "Method not allowed"},
	406: {"invalid_request_error", "model_not_supported", "invalid_request_error", "INVALID_ARGUMENT", "Model not supported"},
	408: {"invalid_request_error", "request_timeout", "invalid_request_error", "DEADLINE_EXCEEDED", "Request timed out while reading the body"},
	413: {"invalid_request_error", "request_too_large", "request_too_large", "INVALID_ARGUMENT", "Request body too large"},
	429: {"rate_limit_error", "rate_limit_exceeded", "rate_limit_error", "RESOURCE_EXHAUSTED", "Rate limit exceeded"},
	500: {"server_error", "internal_server_error", "api_error", "INTERNAL", "Internal server error"},
	502: {"server_error", "bad_gateway", "api_error", "UNAVAILABLE", "Bad gateway - upstream provider error"},
	503: {"server_error", "service_unavailable", "overloaded_error", "UNAVAILABLE", "Service temporarily unavailable"},
	504: {"server_error", "gateway_timeout", "api_error", "DEADLINE_EXCEEDED", "Gateway timeout"},
	529: {"server_error", "service_unavailable", "overloaded_error", "UNAVAILABLE", "Service overloaded"},
}

func lookup(status int) entry {
	if e, ok := table[status]; ok {
		return e
	}
	if status >= 500 {
		return entry{"server_error", "internal_server_error", "api_error", "INTERNAL", ""}
	}
	return entry{"invalid_request_error", "", "invalid_request_error", "INVALID_ARGUMENT", ""}
}

var flatDefaults = map[int]string{
	400: "Bad request", 401: "Unauthorized", 403: "Forbidden", 404: "Not found", 405: "Method not allowed",
	408: "Request timed out", 413: "Request body too large", 429: "Too many requests", 500: "Internal server error",
	502: "Bad gateway", 503: "Service unavailable", 504: "Gateway timeout",
}

func bounded(msg string) string {
	return strings.ToValidUTF8(text.CutBytes(msg, maxMessageBytes), "")
}

func message(f Format, status int, msg string, e entry) string {
	if msg = bounded(msg); msg != "" {
		return msg
	}
	if f == Flat {
		if m, ok := flatDefaults[status]; ok {
			return m
		}
		return "An error occurred"
	}
	if e.message != "" {
		return e.message
	}
	return "An error occurred"
}

// marshal escapes HTML so a message that echoes input cannot become markup.
func marshal(v any) []byte {
	var buf bytes.Buffer
	_ = codec.NewEncoder(&buf).Encode(v)
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

type openAIBody struct {
	Error struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    string `json:"code"`
	} `json:"error"`
}

type anthropicBody struct {
	Type  string `json:"type"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

type geminiBody struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
	} `json:"error"`
}

// Body renders an error in the given format.
func Body(f Format, status int, msg string) []byte {
	return render(f, status, msg, lookup(status))
}

// quotaEntry is the 429 a spent key budget answers with: the code says the
// key's own quota, not the provider's rate limit. Anthropic has no such type, so
// it keeps its rate-limit one; Gemini says the resource is exhausted.
var quotaEntry = entry{"insufficient_quota", "insufficient_quota", "rate_limit_error", "RESOURCE_EXHAUSTED", "Your request budget is spent"}

// Quota renders a 429 for a key whose budget is spent.
func Quota(f Format, msg string) []byte {
	return render(f, http.StatusTooManyRequests, msg, quotaEntry)
}

// QuotaHeaders are the headers a spent budget carries: what is left in the
// window that refused, and seconds until it resets. A negative amount omits that
// header, and a zero reset omits Retry-After: an all-time budget never resets.
func QuotaHeaders(requests, tokens, cost float64, reset time.Duration) http.Header {
	h := http.Header{}
	for name, amount := range map[string]float64{
		"X-Rllm-Quota-Remaining-Requests": requests,
		"X-Rllm-Quota-Remaining-Tokens":   tokens,
		"X-Rllm-Quota-Remaining-Cost":     cost,
	} {
		if amount >= 0 {
			h.Set(name, strconv.FormatFloat(amount, 'f', -1, 64))
		}
	}
	if reset > 0 {
		h.Set("Retry-After", strconv.FormatInt(RetryAfterSeconds(reset), 10))
	}
	return h
}

// RetryAfterSeconds is a wait as the whole seconds a Retry-After header carries:
// rounded up, and at least 1, so a client never comes back early or at once.
func RetryAfterSeconds(wait time.Duration) int64 {
	return max(int64((wait+time.Second-1)/time.Second), 1)
}

// RateLimitHeaders are the unified rate-limit headers a Claude client reads to
// decide whether to keep going: the status, and the moment the window resets as
// Unix seconds. A zero reset, an all-time budget, names none.
func RateLimitHeaders(spent bool, resetsAt time.Time) http.Header {
	h := http.Header{}
	status := "allowed"
	if spent {
		status = "rejected"
	}
	h.Set("Anthropic-Ratelimit-Unified-Status", status)
	if !resetsAt.IsZero() {
		h.Set("Anthropic-Ratelimit-Unified-Reset", strconv.FormatInt(resetsAt.Unix(), 10))
	}
	return h
}

// render turns one entry into the format's envelope.
func render(f Format, status int, msg string, e entry) []byte {
	m := message(f, status, msg, e)
	switch f {
	case OpenAI, Responses:
		var b openAIBody
		b.Error.Message, b.Error.Type, b.Error.Code = m, e.openAIType, e.openAICode
		return marshal(b)
	case Anthropic:
		var b anthropicBody
		b.Type = "error"
		b.Error.Type, b.Error.Message = e.anthropicType, m
		return marshal(b)
	case Gemini:
		var b geminiBody
		b.Error.Code, b.Error.Message, b.Error.Status = status, m, e.geminiStatus
		return marshal(b)
	}
	return marshal(map[string]string{"error": m})
}

// ReadStatus maps a failed request body read to its status: 413 over the
// limit, 408 on a read timeout, 499 for a client that closed before its body
// ended, else 400.
func ReadStatus(err error) int {
	var tooBig *http.MaxBytesError
	var netErr net.Error
	switch {
	case errors.As(err, &tooBig):
		return http.StatusRequestEntityTooLarge
	case errors.As(err, &netErr) && netErr.Timeout():
		return http.StatusRequestTimeout
	case errors.Is(err, io.ErrUnexpectedEOF):
		return StatusClientClosed
	}
	return http.StatusBadRequest
}

// Headers are the response headers every error body carries.
func Headers() http.Header {
	h := http.Header{}
	jsonHeaders(h)
	return h
}

func jsonHeaders(h http.Header) {
	h.Set("Content-Type", "application/json")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
}

// NotAllowed names the model a key may not call. The name is the client's own
// string, so repeating it reveals nothing internal.
func NotAllowed(model string) string {
	return "This API key is not allowed to use model \"" + model + "\""
}

// Write sends an error response in the given format.
func Write(w http.ResponseWriter, f Format, status int, msg string) {
	WriteWith(w, f, status, msg, nil)
}

// WriteWith is Write with extra response headers.
func WriteWith(w http.ResponseWriter, f Format, status int, msg string, extra http.Header) {
	writeJSON(w, status, Body(f, status, msg), extra)
}

func writeJSON(w http.ResponseWriter, status int, body []byte, extra http.Header) {
	h := w.Header()
	for k, v := range extra {
		h[http.CanonicalHeaderKey(k)] = v
	}
	jsonHeaders(h)
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// Unavailable is the body and extra headers of the 503 sent when every account
// is locked. Retry-After is whole seconds, at least 1, and the same moment is
// added to the body as retryAfter, so a combo that reads the body finds it too.
// extra carries the upstream's own hints, such as rate-limit counters; the
// router's Retry-After replaces any it holds.
func Unavailable(f Format, msg string, retryAt, now time.Time, extra http.Header) ([]byte, http.Header) {
	body := Body(f, http.StatusServiceUnavailable, msg)
	if out, ok := withRetryAfter(body, retryAt.UTC().Format(time.RFC3339)); ok {
		body = out
	}
	h := extra.Clone()
	if h == nil {
		h = http.Header{}
	}
	h.Set("Retry-After", strconv.FormatInt(RetryAfterSeconds(retryAt.Sub(now)), 10))
	return body, h
}

func withRetryAfter(body []byte, at string) ([]byte, bool) {
	var m map[string]codec.RawMessage
	if codec.Unmarshal(body, &m) != nil {
		return nil, false
	}
	raw, _ := codec.Marshal(at)
	m["retryAfter"] = raw
	return marshal(m), true
}

// WriteFor picks the format from the request path and sends no body for HEAD.
func WriteFor(w http.ResponseWriter, r *http.Request, status int, msg string) {
	if r.Method == http.MethodHead {
		jsonHeaders(w.Header())
		w.WriteHeader(status)
		return
	}
	Write(w, ForPath(r.URL.Path), status, msg)
}

// Frame is the error to send on a stream whose 200 was already written. It is
// empty for Flat. Payloads are single-line JSON, so a message cannot add frames.
func Frame(f Format, status int, msg string) []byte {
	payload := Body(f, status, msg)
	switch f {
	case OpenAI:
		return []byte("data: " + string(payload) + "\n\ndata: [DONE]\n\n")
	case Anthropic:
		return []byte("event: error\ndata: " + string(payload) + "\n\n")
	case Gemini:
		return []byte("data: " + string(payload) + "\r\n\r\n")
	case Responses:
		return []byte("event: response.failed\ndata: " + string(payload) + "\n\n")
	case Ollama:
		return append(append([]byte(nil), payload...), '\n')
	}
	return nil
}

// ClassOf is the short code a usage row carries for a status. Both gateways use
// it, so one failure never reads differently in the stored rows by the route it
// took.
func ClassOf(status int) string {
	switch {
	case status < 400:
		return "none"
	case status == http.StatusUnauthorized:
		return "auth"
	case status == http.StatusForbidden:
		return "access_denied"
	case status == http.StatusPaymentRequired:
		return "quota"
	case status == http.StatusTooManyRequests:
		return "rate_limit"
	case status == http.StatusNotFound:
		return "not_found"
	case status == http.StatusGatewayTimeout:
		return "timeout"
	case status >= 500:
		return "upstream_5xx"
	}
	return "invalid_request"
}

// statusOfType names the status behind the error type an upstream puts in a
// stream event. Only the 4xx are listed: a stream that fails with a server
// type keeps the 502 every broken stream gets.
var statusOfType = map[string]int{
	"invalid_request_error": http.StatusBadRequest, "INVALID_ARGUMENT": http.StatusBadRequest,
	"FAILED_PRECONDITION":  http.StatusBadRequest,
	"authentication_error": http.StatusUnauthorized, "UNAUTHENTICATED": http.StatusUnauthorized,
	"billing_error":    http.StatusPaymentRequired,
	"permission_error": http.StatusForbidden, "PERMISSION_DENIED": http.StatusForbidden,
	"not_found_error": http.StatusNotFound, "NOT_FOUND": http.StatusNotFound,
	"request_too_large": http.StatusRequestEntityTooLarge,
	"rate_limit_error":  http.StatusTooManyRequests, "RESOURCE_EXHAUSTED": http.StatusTooManyRequests,
}

// StatusOfType is the 4xx an upstream's stream error type stands for, or 0 when
// the type names no client-side status.
func StatusOfType(t string) int { return statusOfType[t] }

// StatusClientClosed is the status stored for a client that left. It is not an
// HTTP status; nothing is written to a connection that is gone.
const StatusClientClosed = 499

// Stopped says how a request whose context ended is filed: a passed deadline is
// the call's own time running out, a timeout; anything else is the client
// leaving. Both gateways use it, so a cancel reads the same on either route.
func Stopped(err error) (status int, class string) {
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout, "timeout"
	}
	return StatusClientClosed, "client_closed"
}

// ClientStatus is the status a client sees for an upstream status. A refused
// credential is the router's problem, not the client's: a 401 or 403 would make
// the client discard a good key.
func ClientStatus(status int) int {
	if status < 400 || status == http.StatusUnauthorized || status == http.StatusForbidden {
		return http.StatusBadGateway
	}
	return status
}
