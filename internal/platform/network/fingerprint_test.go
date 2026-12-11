package network

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseProfileIsAClosedSet(t *testing.T) {
	for raw, want := range map[string]Profile{
		"": ProfileNone, "none": ProfileNone, "chrome_auto": ProfileChromeAuto, "edge_auto": ProfileEdgeAuto, "claude_code": ProfileClaudeCode,
	} {
		if got, ok := ParseProfile(raw); !ok || got != want {
			t.Errorf("ParseProfile(%q) = %q, %v; want %q", raw, got, ok, want)
		}
	}
	for _, raw := range []string{
		"chrome", "Chrome_Auto", " chrome_auto", "chrome_133", "firefox_auto", "../chrome_auto",
		"771,4865-4866-4867,0-23-65281,29-23-24,0", "t13d1516h2_8daaf6152771_02713d6af862",
	} {
		if got, ok := ParseProfile(raw); ok || got.Active() {
			t.Errorf("ParseProfile(%q) = %q, %v; a word outside the set was accepted", raw, got, ok)
		}
	}
	if ProfileNone.Active() || !ProfileChromeAuto.Active() || !ProfileEdgeAuto.Active() || !ProfileClaudeCode.Active() {
		t.Fatal("Active does not match the four profiles")
	}
}

// hello is the part of a captured ClientHello the tests read.
type hello struct {
	suites     []uint16
	extensions []uint16
	groups     []uint16
	alpn       []string
}

// captureHello starts a listener that reads the first TLS record a client sends
// and closes, runs dial against its address, and parses what it read.
func captureHello(t *testing.T, dial func(addr string)) hello {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	got := make(chan []byte, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			got <- nil
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		head := make([]byte, 5)
		if _, err := io.ReadFull(conn, head); err != nil {
			got <- nil
			return
		}
		body := make([]byte, binary.BigEndian.Uint16(head[3:5]))
		if _, err := io.ReadFull(conn, body); err != nil {
			got <- nil
			return
		}
		got <- append(head, body...)
	}()
	dial(ln.Addr().String())
	select {
	case rec := <-got:
		if rec == nil {
			t.Fatal("no ClientHello arrived")
		}
		return parseHello(t, rec)
	case <-time.After(10 * time.Second):
		t.Fatal("no ClientHello arrived in time")
	}
	return hello{}
}

func parseHello(t *testing.T, rec []byte) hello {
	t.Helper()
	fail := func(what string) { t.Fatalf("malformed ClientHello: %s", what) }
	if len(rec) < 9 || rec[0] != 0x16 || rec[5] != 0x01 {
		fail("not a handshake record holding a ClientHello")
	}
	p := rec[9:] // past the record header and the handshake header
	skip := func(n int) {
		if len(p) < n {
			fail("short")
		}
		p = p[n:]
	}
	skip(2 + 32)
	skip(1 + int(p[0])) // session id
	n := int(binary.BigEndian.Uint16(p))
	skip(2)
	var h hello
	for i := 0; i+1 < n && i+1 < len(p); i += 2 {
		h.suites = append(h.suites, binary.BigEndian.Uint16(p[i:]))
	}
	skip(n)
	skip(1 + int(p[0])) // compression
	total := int(binary.BigEndian.Uint16(p))
	skip(2)
	ext := p[:total]
	for len(ext) >= 4 {
		typ, size := binary.BigEndian.Uint16(ext), int(binary.BigEndian.Uint16(ext[2:]))
		body := ext[4 : 4+size]
		ext = ext[4+size:]
		h.extensions = append(h.extensions, typ)
		switch typ {
		case 10:
			for i := 2; i+1 < len(body); i += 2 {
				h.groups = append(h.groups, binary.BigEndian.Uint16(body[i:]))
			}
		case 16:
			for l := body[2:]; len(l) > 0; l = l[1+int(l[0]):] {
				h.alpn = append(h.alpn, string(l[1:1+int(l[0])]))
			}
		}
	}
	return h
}

// grease reports a value of the reserved GREASE form 0x?a?a.
func grease(v uint16) bool { return v&0x0f0f == 0x0a0a && v>>8 == v&0xff }

func (h hello) hasGrease() bool {
	return slices.ContainsFunc(h.suites, grease) && slices.ContainsFunc(h.extensions, grease) && slices.ContainsFunc(h.groups, grease)
}

func loopbackOptions(t *testing.T, names ...string) Options {
	t.Helper()
	allow, err := ParseAllow(strings.Join(append([]string{"127.0.0.1"}, names...), ","))
	if err != nil {
		t.Fatal(err)
	}
	return Options{Allow: allow, ConnectTimeout: 3 * time.Second, MaxRedirects: -1}
}

func TestAProfiledHelloIsNotTheStandardLibrarysAndCarriesTheBrowsersShape(t *testing.T) {
	for _, profile := range []Profile{ProfileChromeAuto, ProfileEdgeAuto} {
		browser := captureHello(t, func(addr string) {
			c := NewProfiled(loopbackOptions(t, "localhost"), profile)
			c.Timeout = 3 * time.Second
			_, _ = c.Get("https://localhost:" + addr[strings.LastIndex(addr, ":")+1:])
		})
		stdlib := captureHello(t, func(addr string) {
			c := NewClient(loopbackOptions(t, "localhost"))
			c.Timeout = 3 * time.Second
			_, _ = c.Get("https://localhost:" + addr[strings.LastIndex(addr, ":")+1:])
		})

		if !browser.hasGrease() {
			t.Errorf("%s: no GREASE value in the suites, the extensions and the groups: %+v", profile, browser)
		}
		if stdlib.hasGrease() {
			t.Fatalf("the standard library's hello carries GREASE, so this test cannot tell the two apart: %+v", stdlib)
		}
		if !slices.Equal(browser.alpn, []string{"h2", "http/1.1"}) {
			t.Errorf("%s: ALPN = %v, want [h2 http/1.1]", profile, browser.alpn)
		}
		if len(browser.suites) < 10 || len(browser.extensions) <= len(stdlib.extensions)-4 {
			t.Errorf("%s: a thin hello: %d suites, %d extensions", profile, len(browser.suites), len(browser.extensions))
		}
		if slices.Equal(sorted(browser.extensions), sorted(stdlib.extensions)) {
			t.Errorf("%s: the extension set is the standard library's", profile)
		}
		const x25519MLKEM768 = 0x11ec
		if !slices.Contains(browser.groups, x25519MLKEM768) {
			t.Errorf("%s: the hybrid post-quantum group is not offered: %x", profile, browser.groups)
		}
		if slices.Contains(stdlib.alpn, "h2") == false {
			t.Fatalf("the standard library's own hello no longer offers h2: %v", stdlib.alpn)
		}
	}
}

func sorted(in []uint16) []uint16 {
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}

func TestAProfiledClientKeepsTheGuardAtDialTime(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan struct{}, 1)
	go func() {
		if c, err := ln.Accept(); err == nil {
			accepted <- struct{}{}
			_ = c.Close()
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())

	client := NewProfiled(Options{ConnectTimeout: 2 * time.Second, MaxRedirects: -1}, ProfileChromeAuto)
	for _, target := range []string{
		"https://127.0.0.1:" + port, "https://10.0.0.5/", "https://192.168.1.1/", "https://172.16.0.9/",
		"https://169.254.169.254/latest/meta-data/", "https://[::1]:" + port, "https://[fe80::1]/",
	} {
		_, err := client.Get(target)
		if !errors.Is(err, ErrBlocked) {
			t.Errorf("%s: err = %v, want ErrBlocked", target, err)
		}
	}
	select {
	case <-accepted:
		t.Fatal("a socket reached the loopback listener through the guard")
	case <-time.After(200 * time.Millisecond):
	}
}

func tlsServer(t *testing.T, h2 bool, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.EnableHTTP2 = h2
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func trusting(t *testing.T, srv *httptest.Server) Options {
	t.Helper()
	o := loopbackOptions(t, "localhost")
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	o.TLS = &tls.Config{RootCAs: pool}
	return o
}

func TestAProfiledClientRefusesACertificateItDoesNotTrustOrForTheWrongName(t *testing.T) {
	srv := tlsServer(t, true, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())

	// The server's certificate is self-signed and no root names it.
	untrusting := NewProfiled(loopbackOptions(t), ProfileChromeAuto)
	_, err := untrusting.Get("https://127.0.0.1:" + port)
	var unknown x509.UnknownAuthorityError
	if !errors.As(err, &unknown) {
		t.Fatalf("a self-signed certificate was not refused as an unknown authority: %v", err)
	}

	// Trusted root, but reached under a name the certificate does not hold.
	wrongName := NewProfiled(trusting(t, srv), ProfileChromeAuto)
	_, err = wrongName.Get("https://localhost:" + port)
	var host x509.HostnameError
	if !errors.As(err, &host) {
		t.Fatalf("a certificate for another name was not refused: %v", err)
	}

	// The same root and a name the certificate holds is the control: it must work.
	good := NewProfiled(trusting(t, srv), ProfileChromeAuto)
	resp, err := good.Get("https://127.0.0.1:" + port)
	if err != nil {
		t.Fatalf("a trusted certificate for its own address was refused: %v", err)
	}
	_ = resp.Body.Close()
}

func TestAProfiledClientSpeaksTheProtocolTheServerChoseAndReplaysABody(t *testing.T) {
	echo := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_, _ = w.Write(body)
	})
	for _, tc := range []struct {
		name  string
		h2    bool
		major int
	}{{"h2", true, 2}, {"http/1.1", false, 1}} {
		srv := tlsServer(t, tc.h2, echo)
		_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
		client := NewProfiled(trusting(t, srv), ProfileChromeAuto)
		// Twice: the second call goes straight to the protocol the host answered.
		for i := 0; i < 2; i++ {
			resp, err := client.Post("https://127.0.0.1:"+port, "text/plain", bytes.NewReader([]byte("payload")))
			if err != nil {
				t.Fatalf("%s call %d: %v", tc.name, i, err)
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.ProtoMajor != tc.major || string(body) != "payload" {
				t.Fatalf("%s call %d: HTTP/%d, body %q; want HTTP/%d and the body echoed", tc.name, i, resp.ProtoMajor, body, tc.major)
			}
		}
	}
}

func TestAProfiledClientKeepsWhatEveryGuardedClientDoes(t *testing.T) {
	c := NewProfiled(Options{HTTP3: true}, ProfileChromeAuto)
	named, ok := c.Transport.(namedTransport)
	if !ok {
		t.Fatalf("transport is %T, want the user-agent wrapper", c.Transport)
	}
	if _, ok := named.next.(*profileTransport); !ok {
		t.Fatalf("HTTP3 was asked for and the profiled client wraps %T; QUIC would send another hello", named.next)
	}
	if _, ok := named.WithResponseHeaderTimeout(time.Second).(namedTransport); !ok {
		t.Fatal("a provider's own header bound is not applied to the profiled transport")
	}
	if NewProfiled(Options{}, ProfileNone).Transport.(namedTransport).next.(*http.Transport) == nil {
		t.Fatal("none must be the plain client")
	}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://example.invalid/", nil)
	if err := c.CheckRedirect(req, make([]*http.Request, defaultMaxRedirects+1)); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("the redirect cap was lost: %v", err)
	}
}

func TestAPlainHTTPCallThroughAProfiledClientIsBoundedByTheHeaderTimeout(t *testing.T) {
	slow := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-slow:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(slow); srv.Close() })
	o := loopbackOptions(t)
	o.ConnectTimeout = 100 * time.Millisecond
	client := NewProfiled(o, ProfileChromeAuto)
	start := time.Now()
	resp, err := client.Get(srv.URL)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("a server that never answered was waited for")
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("the plain-http branch waited %v for response headers, want about the 100ms bound", took)
	}
}
