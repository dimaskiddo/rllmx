package network

import (
	"net/http"
	"strings"
	"sync"
	"time"
)

// clientIdentity names the headers a request carries when it claims to be a
// particular client rather than a plain read. A request with one already has an
// identity, so a browser value is never added beside it.
var clientIdentity = [...]string{"Originator", "X-App", "X-Client", "X-Grok-Client-Identifier"}

// ClientIdentity reports whether a header name is one a client uses to name
// itself.
func ClientIdentity(name string) bool {
	name = http.CanonicalHeaderKey(name)
	for _, known := range clientIdentity {
		if name == known {
			return true
		}
	}
	return false
}

// HeaderName reports a valid header name: one to 128 letters, digits and dashes.
// A name from a data file, a rule or an operator is checked with this before it
// is written to a request.
func HeaderName(n string) bool {
	if n == "" || len(n) > 128 {
		return false
	}
	for _, r := range n {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

// HasClientIdentity reports whether h carries any of them.
func HasClientIdentity(h http.Header) bool {
	for name := range h {
		if ClientIdentity(name) {
			return true
		}
	}
	return false
}

// namesUserAgent reports whether the header key is present at all, which an
// empty value does and a missing one does not.
func namesUserAgent(h http.Header) bool {
	for name := range h {
		if strings.EqualFold(name, "User-Agent") {
			return true
		}
	}
	return false
}

// namedTransport is what a request leaves with when nothing named it: the
// browser identity, never the Go client. A provider fingerprint, a client
// identity, an operator override or a caller's own value is left alone.
type namedTransport struct {
	next http.RoundTripper
	// bounds caches one transport per header bound. A clone starts with an
	// empty pool, so building one per call would pay a handshake every time and
	// leave its idle sockets behind; each bound is cloned once instead.
	bounds *boundCache
}

func (t namedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// A key present with an empty value is a caller asking for no user agent:
	// Go leaves it out of the request, and this transport must not fill it in.
	if namesUserAgent(req.Header) || HasClientIdentity(req.Header) {
		return t.next.RoundTrip(req)
	}
	// A RoundTripper must not modify the request it was handed.
	clone := req.Clone(req.Context())
	clone.Header.Set("User-Agent", EdgeUserAgent())
	return t.next.RoundTrip(clone)
}

// Unwrap returns the transport this one wraps, for a caller that needs the
// transport's own knobs or its dynamic type.
func (t namedTransport) Unwrap() http.RoundTripper { return t.next }

// WithResponseHeaderTimeout keeps a provider's own header bound working:
// executor.Default asks the client's transport for one and never mutates the
// shared transport.
func (t namedTransport) WithResponseHeaderTimeout(d time.Duration) http.RoundTripper {
	if t.bounds == nil {
		return namedTransport{next: boundCopy(t.next, d)}
	}
	return namedTransport{next: t.bounds.forBound(t.next, d), bounds: t.bounds}
}

// boundCache holds the transport for each header bound a provider names, so a
// clone is made once rather than on every call.
type boundCache struct {
	mu sync.Mutex
	m  map[time.Duration]http.RoundTripper
}

func (c *boundCache) forBound(base http.RoundTripper, d time.Duration) http.RoundTripper {
	c.mu.Lock()
	defer c.mu.Unlock()
	if made, ok := c.m[d]; ok {
		return made
	}
	if c.m == nil {
		c.m = map[time.Duration]http.RoundTripper{}
	}
	c.m[d] = boundCopy(base, d)
	return c.m[d]
}

// boundCopy returns base carrying the header bound the provider named.
func boundCopy(base http.RoundTripper, d time.Duration) http.RoundTripper {
	switch inner := base.(type) {
	case *http.Transport:
		copied := inner.Clone()
		copied.ResponseHeaderTimeout = d
		return copied
	case interface {
		WithResponseHeaderTimeout(time.Duration) http.RoundTripper
	}:
		return inner.WithResponseHeaderTimeout(d)
	}
	return base
}

// CloseIdleConnections lets a caller release the pooled connections of the
// transport underneath.
func (t namedTransport) CloseIdleConnections() {
	if c, ok := t.next.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}
