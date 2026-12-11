//lint:file-ignore SA1019 net/http cannot run HTTP/2 over a connection that is not a *tls.Conn, and a uTLS connection is not one

package network

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	utls "github.com/refraction-networking/utls"
	"golang.org/x/net/http2"
)

// wrongProtocol means the server picked the other protocol than the one the
// attempt was made for, so the request goes to the other transport. h2 is the
// protocol the server chose.
type wrongProtocol struct{ h2 bool }

func (e wrongProtocol) Error() string {
	if e.h2 {
		return "network: the server negotiated HTTP/2"
	}
	return "network: the server negotiated HTTP/1.1"
}

// profileTransport sends a request over a connection whose ClientHello is a
// browser's. Every socket is dialed by the guard; uTLS only wraps the connection
// the guard checked, and the certificate chain and the host name are verified
// against the system roots like any other call.
//
// net/http cannot run HTTP/2 over a connection that is not a *tls.Conn, so the
// two protocols have a transport each and the one the server negotiates serves
// the request. Their pools belong to this transport and never to the default
// client's.
type profileTransport struct {
	guard *Guard
	hello utls.ClientHelloID
	// tls carries the caller's root pool and server name when it pins them, the
	// way Options.TLS does for the default client.
	tls       *tls.Config
	handshake time.Duration
	keepAlive bool
	headers   time.Duration

	h1 *http.Transport
	h2 *http2.Transport

	mu   sync.Mutex
	only map[string]bool // hosts that answered HTTP/1.1 only
}

// maxOnlyHosts bounds the hosts remembered as HTTP/1.1 only, so a provider that
// names many artifact hosts cannot grow the map without limit.
const maxOnlyHosts = 256

func newProfileTransport(o Options, guard *Guard, hello utls.ClientHelloID, headers time.Duration) *profileTransport {
	p := &profileTransport{
		guard:     guard,
		hello:     hello,
		tls:       o.TLS,
		handshake: o.connectTimeout(),
		keepAlive: !o.DisableKeepAlives,
		headers:   headers,
		only:      map[string]bool{},
	}
	p.h1 = &http.Transport{
		Proxy:               nil,
		DialContext:         guard.DialContext,
		DialTLSContext:      p.dialHTTP1,
		TLSHandshakeTimeout: p.handshake,
		DisableKeepAlives:   o.DisableKeepAlives,
		MaxIdleConns:        idleConns,
		MaxIdleConnsPerHost: idleConnsPerHost,
		IdleConnTimeout:     90 * time.Second,
		// A plain-http request returns before the timer RoundTrip arms, so this
		// transport carries the bound itself for that branch.
		ResponseHeaderTimeout: headers,
	}
	p.h2 = &http2.Transport{
		DialTLSContext:  p.dialHTTP2,
		ReadIdleTimeout: pingIdle,
		PingTimeout:     pingTimeout,
		// The health ping keeps a pooled connection alive, so without a bound it
		// would never be let go.
		IdleConnTimeout: 90 * time.Second,
	}
	return p
}

// dial opens the guarded socket and runs the browser handshake on it, returning
// the connection with the protocol the server chose.
func (p *profileTransport) dial(ctx context.Context, addr string) (net.Conn, string, error) {
	// No session cache on purpose: the Chrome preset carries no pre-shared-key
	// extension, so a cached TLS 1.3 session could never be offered and every
	// call would pay for a cache that resumes nothing. The presets that do carry
	// one are older Chrome versions, which would change the fingerprint.
	conn, err := dialUTLS(ctx, p.guard, p.tls, p.hello, nil, p.handshake, addr)
	if err != nil {
		return nil, "", err
	}
	return conn, conn.ConnectionState().NegotiatedProtocol, nil
}

// dialUTLS opens a guarded socket and runs a uTLS handshake on it. A spec, when
// given, is applied on top of HelloCustom; it is built per connection because uTLS
// writes key shares into the extensions it is handed.
func dialUTLS(ctx context.Context, guard *Guard, pin *tls.Config, hello utls.ClientHelloID, spec func() *utls.ClientHelloSpec, timeout time.Duration, addr string) (*utls.UConn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	raw, err := guard.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	cfg := &utls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	if pin != nil {
		cfg.RootCAs = pin.RootCAs
		if pin.ServerName != "" {
			cfg.ServerName = pin.ServerName
		}
	}
	conn := utls.UClient(raw, cfg, hello)
	if spec != nil {
		if err := conn.ApplyPreset(spec()); err != nil {
			_ = raw.Close()
			return nil, err
		}
	}
	if err := conn.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		return nil, err
	}
	return conn, nil
}

func (p *profileTransport) dialHTTP2(ctx context.Context, _, addr string, _ *tls.Config) (net.Conn, error) {
	conn, proto, err := p.dial(ctx, addr)
	if err != nil {
		return nil, err
	}
	if proto != "h2" {
		_ = conn.Close()
		return nil, wrongProtocol{h2: false}
	}
	return conn, nil
}

func (p *profileTransport) dialHTTP1(ctx context.Context, _, addr string) (net.Conn, error) {
	conn, proto, err := p.dial(ctx, addr)
	if err != nil {
		return nil, err
	}
	if proto == "h2" {
		_ = conn.Close()
		return nil, wrongProtocol{h2: true}
	}
	return conn, nil
}

func (p *profileTransport) isOnly(host string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.only[host]
}

func (p *profileTransport) markOnly(host string, only bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !only {
		delete(p.only, host)
		return
	}
	if len(p.only) >= maxOnlyHosts {
		clear(p.only)
	}
	p.only[host] = true
}

// RoundTrip tries the protocol the host last answered, and once the other when
// the server chose it instead. The dial that found out wrote nothing, so the
// request is replayed from its own body. The wait for response headers is
// bounded here for both protocols, because the HTTP/2 transport has no field
// for it.
func (p *profileTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" {
		return p.h1.RoundTrip(req)
	}
	if !p.keepAlive {
		req = req.Clone(req.Context())
		req.Close = true
	}
	if p.headers <= 0 {
		return p.route(req)
	}
	ctx, cancel := context.WithCancel(req.Context())
	var expired atomic.Bool
	timer := time.AfterFunc(p.headers, func() {
		expired.Store(true)
		cancel()
	})
	resp, err := p.route(req.WithContext(ctx))
	timer.Stop()
	if err != nil {
		cancel()
		if expired.Load() && req.Context().Err() == nil {
			return nil, headerTimeout{}
		}
		return nil, err
	}
	resp.Body = releaseOnClose{ReadCloser: resp.Body, release: cancel}
	return resp, nil
}

func (p *profileTransport) route(req *http.Request) (*http.Response, error) {
	host := req.URL.Host
	resp, err := p.send(!p.isOnly(host), req)
	var wrong wrongProtocol
	if err == nil || !errors.As(err, &wrong) {
		return resp, err
	}
	p.markOnly(host, !wrong.h2)
	again, ok := replay(req)
	if !ok {
		return nil, err
	}
	return p.send(wrong.h2, again)
}

func (p *profileTransport) send(h2 bool, req *http.Request) (*http.Response, error) {
	if h2 {
		return p.h2.RoundTrip(req)
	}
	return p.h1.RoundTrip(req)
}

// replay makes the request sendable again after a dial that read none of it. A
// body that cannot be reopened cannot be replayed.
func replay(req *http.Request) (*http.Request, bool) {
	again := req.Clone(req.Context())
	if req.Body == nil || req.Body == http.NoBody {
		return again, true
	}
	if req.GetBody == nil {
		return nil, false
	}
	body, err := req.GetBody()
	if err != nil {
		return nil, false
	}
	again.Body = body
	return again, true
}

// CloseIdleConnections releases the pools of both protocols.
func (p *profileTransport) CloseIdleConnections() {
	p.h1.CloseIdleConnections()
	p.h2.CloseIdleConnections()
}

// WithResponseHeaderTimeout gives a provider's own header bound a pool of its
// own, as the default transport's clone does.
func (p *profileTransport) WithResponseHeaderTimeout(d time.Duration) http.RoundTripper {
	return newProfileTransport(Options{TLS: p.tls, ConnectTimeout: p.handshake, DisableKeepAlives: !p.keepAlive}, p.guard, p.hello, d)
}
