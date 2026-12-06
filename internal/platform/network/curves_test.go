package network

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"testing"
)

// handshake builds the client the program builds and reports what the server
// negotiated.
func handshake(t *testing.T, srv *httptest.Server, curves []tls.CurveID) tls.ConnectionState {
	t.Helper()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	c := NewClient(Options{Allow: mustAllow(t, "127.0.0.1"), TLS: &tls.Config{RootCAs: pool}, Curves: curves})
	res, err := c.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return *res.TLS
}

func TestAHybridOfferNegotiatesMLKEMWhenTheServerSupportsIt(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	for name, tc := range map[string]struct {
		curves []tls.CurveID
		want   tls.CurveID
	}{
		"the standard list": {nil, tls.X25519MLKEM768},
		"the hybrid group":  {[]tls.CurveID{tls.X25519MLKEM768, tls.X25519}, tls.X25519MLKEM768},
		"x25519 alone":      {[]tls.CurveID{tls.X25519}, tls.X25519},
	} {
		got := handshake(t, srv, tc.curves)
		if got.Version != tls.VersionTLS13 || got.CurveID != tc.want {
			t.Errorf("%s: version %x curve %v, want TLS 1.3 and %v", name, got.Version, got.CurveID, tc.want)
		}
	}
}

func TestATLS12OnlyServerIsStillReached(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12}
	srv.StartTLS()
	defer srv.Close()
	got := handshake(t, srv, []tls.CurveID{tls.X25519MLKEM768, tls.X25519})
	if got.Version != tls.VersionTLS12 || got.CurveID != tls.X25519 {
		t.Fatalf("version %x curve %v, want the TLS 1.2 fallback", got.Version, got.CurveID)
	}
}
