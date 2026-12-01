package network

import (
	nethttp "net/http"
	"strings"
	"time"
)

// clientIdentity names the headers a request carries when it claims to be a
// particular client rather than a plain read. A request with one already has an
// identity, so a browser value is never added beside it.
var clientIdentity = [...]string{"Originator", "X-App", "X-Client", "X-Grok-Client-Identifier"}

// ClientIdentity reports whether a header name is one a client uses to name
// itself.
func ClientIdentity(name string) bool {
	name = nethttp.CanonicalHeaderKey(name)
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
func HasClientIdentity(h nethttp.Header) bool {
	for name := range h {
		if ClientIdentity(name) {
			return true
		}
	}
	return false
}

// namesUserAgent reports whether the header key is present at all, which an
// empty value does and a missing one does not.
func namesUserAgent(h nethttp.Header) bool {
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
	next nethttp.RoundTripper
}

func (t namedTransport) RoundTrip(req *nethttp.Request) (*nethttp.Response, error) {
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
func (t namedTransport) Unwrap() nethttp.RoundTripper { return t.next }

// WithResponseHeaderTimeout keeps a provider's own header bound working:
// executor.Default asks the client's transport for one and never mutates the
// shared transport.
func (t namedTransport) WithResponseHeaderTimeout(d time.Duration) nethttp.RoundTripper {
	switch inner := t.next.(type) {
	case *nethttp.Transport:
		copied := inner.Clone()
		copied.ResponseHeaderTimeout = d
		return namedTransport{next: copied}
	case interface {
		WithResponseHeaderTimeout(time.Duration) nethttp.RoundTripper
	}:
		return namedTransport{next: inner.WithResponseHeaderTimeout(d)}
	}
	return t
}

// CloseIdleConnections lets a caller release the pooled connections of the
// transport underneath.
func (t namedTransport) CloseIdleConnections() {
	if c, ok := t.next.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}
