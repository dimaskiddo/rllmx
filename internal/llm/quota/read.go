package quota

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/llm/zed"
	"github.com/dimaskiddo/rllmx/internal/platform/cache"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/file"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

const (
	// callTimeout bounds one upstream call of a reading.
	callTimeout = 8 * time.Second
	// readTimeout bounds a whole reading, a renewal and the one retry included.
	readTimeout = 25 * time.Second
	// readTTL outlives the dashboard's minute-long poll, so a tick is served
	// from cache and the provider is asked far less often.
	readTTL = 5 * time.Minute
)

// Access is what one reading presents: the account's key or token, and the
// connection it was read from, which a fetcher may need a field of.
type Access struct {
	Token string
	Conn  repository.Connection
}

// Reader answers what is left of a connection's quota. It calls the provider,
// never the account selector's gate, and answers the dashboard's own shape.
type Reader struct {
	Reg    *upstream.Registry
	Client *http.Client
	Cache  *cache.Cache
	// Access resolves the credential a reading presents. It renews a token that
	// is due, so a reader never sends an expired one on purpose.
	Access func(context.Context, repository.Connection) (Access, error)
	// Renew replaces a credential the provider refused. Nil disables the retry.
	Renew func(context.Context, repository.Connection) (repository.Connection, error)
	// Zed answers the hosted service's account record, which needs its own
	// address and token cache.
	Zed *zed.Client
	// Cookies exchanges a pasted session for the cookie a web-session provider
	// needs; nil leaves such a reading unavailable.
	Cookies executor.CookieSource
	// MiniMaxSecret is the key MiniMax Code signs its account calls with.
	MiniMaxSecret string
	// Agents is the live agent CLI fingerprint store the OAuth calls carry.
	Agents *upstream.Agents
	// Table is the provider dispatch built by the wiring.
	Table map[string]Source
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	qoderMu   sync.Mutex
	qoderJobs map[string]qoderJob
}

// Read answers one connection's quota. force skips the cached reading, for a
// dashboard that asks again right after a reset.
func (r *Reader) Read(ctx context.Context, conn repository.Connection, force bool) (Reading, error) {
	f, ok := r.Table[conn.Provider]
	if !ok {
		return Reading{}, ErrUnsupported
	}
	if !f.Auth.Eligible(conn.AuthType) {
		return Reading{}, ErrNotEligible
	}
	if r.Cache == nil {
		return r.read(ctx, conn, f)
	}
	if !force {
		if raw, hit := r.Cache.Get(cache.Quota, conn.ID); hit {
			var out Reading
			if codec.Unmarshal(raw, &out) == nil {
				return out, nil
			}
		}
	}
	out, err := r.read(ctx, conn, f)
	// A reading that reports a failure is asked again next time: the provider
	// may be back, and a stale message would hide it for the whole ttl.
	if err == nil && out.Message == "" {
		if raw, mErr := codec.Marshal(out); mErr == nil {
			r.Cache.Set(cache.Quota, conn.ID, raw, readTTL)
		}
	}
	return out, err
}

// forget drops a connection's cached reading and its refill list, after a spend
// that changed what the provider would answer.
func (r *Reader) forget(id string) {
	if r.Cache == nil {
		return
	}
	r.Cache.Delete(cache.Quota, id)
	r.Cache.Delete(cache.Quota, CodexCreditsKey(id))
}

// read runs one fetcher, renewing the credential once when the provider refused
// it. The refusal is the fetcher's own typed answer, never a guess from a
// message.
func (r *Reader) read(ctx context.Context, conn repository.Connection, f Source) (Reading, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	entry, _ := r.Entry(conn.Provider)
	access, err := r.Credential(ctx, conn)
	if err != nil {
		// A session-only connection presents a cookie, not a token; its reader
		// says so, and no other reader may take it.
		if !f.Session || !errors.Is(err, ErrNotEligible) {
			return Reading{}, err
		}
		access = Access{Conn: conn}
	}
	out, err := f.Run(ctx, r, entry, access)
	if !errors.Is(err, ErrAuth) || r.Renew == nil {
		return out, err
	}
	fresh, rerr := r.Renew(ctx, conn)
	if rerr != nil {
		return Reading{}, fmt.Errorf("%w: %v", ErrExpired, rerr)
	}
	if access, err = r.Credential(ctx, fresh); err != nil {
		return Reading{}, err
	}
	return f.Run(ctx, r, entry, access)
}

// Credential resolves what a reading of conn presents. A reader built with no
// resolver serves nothing, and says so as ErrNotEligible.
func (r *Reader) Credential(ctx context.Context, conn repository.Connection) (Access, error) {
	if r.Access == nil {
		return Access{}, ErrNotEligible
	}
	a, err := r.Access(ctx, conn)
	if err != nil {
		return Access{}, err
	}
	if a.Token == "" {
		return Access{}, ErrNotEligible
	}
	return a, nil
}

// entry reads the provider's registry row, which holds the identity headers and
// the addresses a fetcher shares with the chat path.
func (r *Reader) Entry(provider string) (upstream.Entry, bool) {
	if r.Reg == nil {
		return upstream.Entry{}, false
	}
	if id, ok := r.Reg.Resolve(provider); ok {
		return r.Reg.ByID(id)
	}
	return upstream.Entry{}, false
}

// Clock is the reader's time, the one a test sets through Now.
func (r *Reader) Clock() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Request is one upstream call of a reading.
type Request struct {
	Method  string
	URL     string
	Headers map[string]string
	Body    []byte
}

// do sends one call and returns its status and its body, both bounded. The
// caller decides what a status means.
func (r *Reader) Do(ctx context.Context, q Request) (int, []byte, error) {
	code, _, raw, err := r.DoFull(ctx, q)
	return code, raw, err
}

// doFull also returns the answer's headers, for a provider that reports its
// limits there.
func (r *Reader) DoFull(ctx context.Context, q Request) (int, http.Header, []byte, error) {
	if r.Client == nil {
		return 0, nil, nil, errors.New("no outbound client")
	}
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var body io.Reader
	if q.Body != nil {
		body = bytes.NewReader(q.Body)
	}
	method := q.Method
	if method == "" {
		method = http.MethodGet
	}
	req, err := http.NewRequestWithContext(callCtx, method, q.URL, body)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if q.Body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// An agent version in these headers follows the live value, not the one a
	// data file pinned.
	r.Agents.Rewrite(q.Headers)
	for k, v := range q.Headers {
		req.Header.Set(k, v)
	}
	resp, err := r.Client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	raw, err := file.ReadCapped(resp.Body, MaxAnswer)
	if err != nil {
		return resp.StatusCode, resp.Header, nil, err
	}
	return resp.StatusCode, resp.Header, raw, nil
}

// Answered turns a refusal into the retryable error and any other bad status
// into a soft message. Neither carries the provider's body: it may echo the
// credential or a page of markup.
func Answered(provider string, code int) (Reading, error) {
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		return Reading{}, ErrAuth
	}
	return Reading{Message: fmt.Sprintf("%s answered %d", provider, code)}, nil
}

// Failed is a soft message for a call that never got an answer. A credential
// the provider refused stays a refusal, so the caller renews it.
func Failed(provider string, err error) (Reading, error) {
	if errors.Is(err, ErrAuth) {
		return Reading{}, ErrAuth
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return Reading{Message: fmt.Sprintf("%s did not answer in time", provider)}, nil
	}
	return Reading{Message: fmt.Sprintf("%s could not be reached", provider)}, nil
}

// getOK makes one call and returns its body when the provider answered 200. Any
// other outcome sets stop, and the reading and error that follow are what the
// caller hands back: a soft message, or ErrAuth for a refused credential.
func (r *Reader) GetOK(ctx context.Context, provider string, q Request) (body []byte, stop bool, out Reading, err error) {
	code, raw, err := r.Do(ctx, q)
	if err != nil {
		out, err = Failed(provider, err)
		return nil, true, out, err
	}
	if code != http.StatusOK {
		out, err = Answered(provider, code)
		return nil, true, out, err
	}
	return raw, false, Reading{}, nil
}

// TryOK makes one call whose answer is a bonus, such as the plan's name beside
// limits already read. It returns the body only when the provider answered 200;
// any other outcome is dropped, because a failure here says nothing about the
// limits and is not worth reporting.
func (r *Reader) TryOK(ctx context.Context, q Request) ([]byte, bool) {
	code, raw, err := r.Do(ctx, q)
	if err != nil || code != http.StatusOK {
		return nil, false
	}
	return raw, true
}

// Identity merges the static headers a provider's data file gives a request: the
// transport's, then the login's, with the transport winning on a shared name.
func Identity(e upstream.Entry) map[string]string {
	h := map[string]string{}
	if e.OAuth != nil {
		for k, v := range e.OAuth.Headers {
			putHeader(h, k, v)
		}
		for k, v := range e.OAuth.Identity {
			if _, ok := h[k]; !ok {
				putHeader(h, k, v)
			}
		}
	}
	for k, v := range e.Transport.Headers {
		// A template names a data-file key for an executor to read, so it is
		// not a header the provider knows.
		if upstream.InternalHeader(k) {
			continue
		}
		putHeader(h, k, v)
	}
	upstream.ApplyUserAgent(h, e.UserAgent, "")
	return h
}

// putHeader writes a header under one spelling, so two data-file keys that name
// the same header cannot both sit in the map and let iteration order pick.
func putHeader(h map[string]string, name, value string) {
	if strings.EqualFold(name, "User-Agent") {
		name = "User-Agent"
	}
	h[name] = value
}

// BearerHeader is the Authorization value a bearer call carries.
func BearerHeader(token string) string { return "Bearer " + token }

// Bearer adds the token to a call's headers the way a login's request carries it.
func Bearer(h map[string]string, token string) map[string]string {
	if h == nil {
		h = map[string]string{}
	}
	h["Authorization"] = BearerHeader(token)
	return h
}

// Keyed adds the token the way the provider checks a pasted key, from its data
// file: the scheme, the header and the static headers all come from there.
func Keyed(e upstream.Entry, h map[string]string, token string) map[string]string {
	out := h
	if e.Auth != nil {
		for k, v := range e.Auth.RequestHeaders(token) {
			out[k] = v
		}
		return out
	}
	return Bearer(out, token)
}

// KeyedFor is Keyed over the provider's own headers and the account's token.
func KeyedFor(e upstream.Entry, a Access) map[string]string {
	return Keyed(e, Identity(e), a.Token)
}

// BearerFor is Bearer over the provider's own headers and the account's token.
func BearerFor(e upstream.Entry, a Access) map[string]string {
	return Bearer(Identity(e), a.Token)
}

// Atof reads a number given as text, as a rate-limit header is.
func Atof(s string) (float64, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// Stored reads one field a connection carries, provider specific data first, as
// a login's account header does.
func Stored(conn repository.Connection, name string) string {
	d := conn.Doc()
	if psd, _ := d.GetRaw("providerSpecificData"); psd != "" {
		if v := gjson.Get(psd, name).String(); v != "" {
			return v
		}
	}
	v, _ := d.GetString(name)
	return v
}
