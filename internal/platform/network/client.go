package network

import (
	"crypto/tls"
	"net/http"
	"time"
)

// Defaults for a client that names none.
const (
	defaultConnectTimeout = 60 * time.Second
	defaultMaxRedirects   = 5
	defaultBodyCap        = 1 << 20
)

// A pooled connection can be dead with nothing to write to notice it, so an
// idle one is pinged instead of being found out by a request that hangs.
const (
	pingIdle    = 30 * time.Second
	pingTimeout = 15 * time.Second
	// sessionCache is how many resumed handshakes one transport keeps. A dropped
	// connection then reconnects without paying a full handshake.
	sessionCache = 64
	// idleConns and idleConnsPerHost keep a burst of parallel agent calls warm
	// for the next one. An HTTP/2 host multiplexes on one connection, so the
	// per-host cap matters for upstreams that speak HTTP/1.1 only.
	idleConns        = 4096
	idleConnsPerHost = 1024
)

// Options configure one guarded client. Zero values take the defaults above,
// except MaxRedirects where zero means "the default of 5" and a negative value
// means "follow none".
type Options struct {
	ConnectTimeout time.Duration
	MaxRedirects   int
	BodyCap        int64
	Allow          *Allow
	// TLS overrides the TLS settings, for a caller that pins a certificate or a
	// server name (the local health probe does).
	TLS *tls.Config
	// DisableKeepAlives leaves no idle connection behind, for a one-shot check.
	DisableKeepAlives bool
	// CipherSuites pins the TLS 1.2 suites a call offers, for a gateway that
	// reads the offer itself. Empty takes the standard list; TLS 1.3 suites are
	// not configurable and are always offered.
	CipherSuites []uint16
	// Curves pins the key-exchange group a call offers. Empty takes the standard
	// list; one entry offers only that group, which changes the ClientHello
	// enough for a network that resets the default one.
	Curves []tls.CurveID
	// HTTP3 tries QUIC first and falls back to HTTP/2. A one-shot check leaves
	// it off through DisableKeepAlives.
	HTTP3 bool
}

func (o Options) connectTimeout() time.Duration {
	if o.ConnectTimeout > 0 {
		return o.ConnectTimeout
	}
	return defaultConnectTimeout
}

func (o Options) redirects() int {
	if o.MaxRedirects == 0 {
		return defaultMaxRedirects
	}
	return o.MaxRedirects
}

// BodyLimit is the byte cap a caller reads a response under. Negative means no
// cap, zero means one mebibyte.
func (o Options) BodyLimit() int64 {
	if o.BodyCap == 0 {
		return defaultBodyCap
	}
	return o.BodyCap
}

// NewTransport builds the one transport every outbound call shares. It reads no
// proxy variable, verifies TLS and routes every dial through the guard.
func NewTransport(o Options) *http.Transport {
	return newTransport(o, NewDialer(o.connectTimeout(), o.Allow))
}

// newTLSConfig builds the TLS settings a transport and its QUIC side share,
// except that the QUIC side gives itself a separate session cache.
func newTLSConfig(o Options) *tls.Config {
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if o.TLS != nil {
		tlsConfig = o.TLS.Clone()
		if tlsConfig.MinVersion < tls.VersionTLS12 {
			tlsConfig.MinVersion = tls.VersionTLS12
		}
	}
	if len(o.CipherSuites) > 0 {
		tlsConfig.CipherSuites = o.CipherSuites
	}
	if len(o.Curves) > 0 {
		tlsConfig.CurvePreferences = o.Curves
	}
	if tlsConfig.ClientSessionCache == nil {
		// Keyed by server name, so one provider's ticket never answers another's
		// handshake, and a caller's own cache (the local probe) is left alone.
		tlsConfig.ClientSessionCache = tls.NewLRUClientSessionCache(sessionCache)
	}
	return tlsConfig
}

func newTransport(o Options, guard *Guard) *http.Transport {
	return &http.Transport{
		Proxy:                 nil,
		DialContext:           guard.DialContext,
		TLSClientConfig:       newTLSConfig(o),
		TLSHandshakeTimeout:   o.connectTimeout(),
		ResponseHeaderTimeout: o.connectTimeout(),
		ForceAttemptHTTP2:     true,
		DisableKeepAlives:     o.DisableKeepAlives,
		MaxIdleConns:          idleConns,
		MaxIdleConnsPerHost:   idleConnsPerHost,
		// Long on purpose: a dropped idle socket costs one immediate replay
		// (executor.Default) and the re-dial resumes the TLS session, so the pool
		// is not shortened to avoid a handshake.
		IdleConnTimeout: 90 * time.Second,
		HTTP2: &http.HTTP2Config{
			SendPingTimeout: pingIdle,
			PingTimeout:     pingTimeout,
		},
	}
}

// NewClient builds a guarded client. A response body is left for the caller to
// cap with Limit, because only the caller knows whether the answer is small.
func NewClient(o Options) *http.Client {
	guard := NewDialer(o.connectTimeout(), o.Allow)
	h2 := newTransport(o, guard)
	var transport http.RoundTripper = h2
	if o.HTTP3 && !o.DisableKeepAlives {
		transport = &hybridTransport{
			h2:    h2,
			h3:    newHTTP3Transport(o, guard),
			cache: newHTTP3Cache(),
			// The same bound the HTTP/2 transport puts on response headers.
			headerBound: o.connectTimeout(),
		}
	}
	return guardedClient(namedTransport{next: transport, bounds: &boundCache{}}, o)
}

// guardedClient is the client every guarded call goes through: the transport it
// is given, and the redirect rule of the options.
func guardedClient(transport http.RoundTripper, o Options) *http.Client {
	max := o.redirects()
	return &http.Client{
		// Every call through this client that names no identity leaves as the
		// browser rather than as the Go client.
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// via holds the requests already made, so a limit of 3 refuses the
			// fourth redirect.
			if len(via) > max {
				return http.ErrUseLastResponse
			}
			// Never follow a downgrade: a redirect from TLS to plain HTTP would
			// hand the next hop everything it needs to read the request.
			if len(via) > 0 && req.URL.Scheme != "https" && via[len(via)-1].URL.Scheme == "https" {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
}

// NoRedirect returns a copy of c that answers a redirect instead of following
// it. The caller's client is never mutated: it is shared by every call.
func NoRedirect(c *http.Client) *http.Client {
	strict := *c
	strict.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &strict
}

// NewProfiled builds a guarded client whose ClientHello is the named browser's.
// It keeps the redirect rule and the browser user agent of NewClient, takes the
// guard's dial and the system roots, and never offers HTTP/3, because QUIC would
// send a different hello. A profile that is none gives the plain client.
func NewProfiled(o Options, p Profile) *http.Client {
	if !p.Active() {
		return NewClient(o)
	}
	guard := NewDialer(o.connectTimeout(), o.Allow)
	if p == ProfileClaudeCode {
		return guardedClient(namedTransport{next: newClaudeTransport(o, guard, o.connectTimeout()), bounds: &boundCache{}}, o)
	}
	transport := newProfileTransport(o, guard, p.helloID(), o.connectTimeout())
	return guardedClient(namedTransport{next: transport, bounds: &boundCache{}}, o)
}
