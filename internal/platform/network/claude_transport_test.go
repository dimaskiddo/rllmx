package network

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// wireServer is a TLS server that answers HTTP/1.1 by hand and keeps the request
// head exactly as the client wrote it, so a test reads the order and the casing
// of every header line, which net/http would normalise before a handler saw them.
type wireServer struct {
	addr  string
	roots *x509.CertPool
	heads chan []string
	// reply writes the response for one request; nil answers 200 with "ok".
	reply func(c net.Conn, head []string, body []byte)
	conns atomic.Int32
	ln    net.Listener
}

func newWireServer(t *testing.T, reply func(c net.Conn, head []string, body []byte)) *wireServer {
	t.Helper()
	probe := httptest.NewUnstartedServer(http.NotFoundHandler())
	probe.StartTLS()
	cert := probe.TLS.Certificates[0]
	roots := x509.NewCertPool()
	roots.AddCert(probe.Certificate())
	probe.Close()

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{"http/1.1"}})
	if err != nil {
		t.Fatal(err)
	}
	s := &wireServer{addr: ln.Addr().String(), roots: roots, heads: make(chan []string, 16), reply: reply, ln: ln}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.conns.Add(1)
			go s.serve(c)
		}
	}()
	return s
}

func (s *wireServer) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	for {
		var head []string
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				break
			}
			head = append(head, line)
		}
		var body []byte
		for _, l := range head {
			if k, v, ok := strings.Cut(l, ":"); ok && strings.EqualFold(k, "Content-Length") {
				n := 0
				for _, d := range strings.TrimSpace(v) {
					n = n*10 + int(d-'0')
				}
				body = make([]byte, n)
				if _, err := io.ReadFull(r, body); err != nil {
					return
				}
			}
		}
		s.heads <- head
		if s.reply != nil {
			s.reply(c, head, body)
		} else {
			writeReply(c, 200, "ok", nil)
		}
		for _, l := range head {
			if strings.EqualFold(l, "connection: close") {
				return
			}
		}
	}
}

func writeReply(c net.Conn, status int, body string, extra []string) {
	var b bytes.Buffer
	b.WriteString("HTTP/1.1 " + strconv.Itoa(status) + " " + http.StatusText(status) + "\r\n")
	b.WriteString("Content-Length: " + strconv.Itoa(len(body)) + "\r\n")
	for _, h := range extra {
		b.WriteString(h + "\r\n")
	}
	b.WriteString("\r\n" + body)
	_, _ = c.Write(b.Bytes())
}

func (s *wireServer) head(t *testing.T) []string {
	t.Helper()
	select {
	case h := <-s.heads:
		return h
	case <-time.After(5 * time.Second):
		t.Fatal("no request arrived")
	}
	return nil
}

// client is a Claude Code lane client that trusts this server and treats its
// address as the official host.
func (s *wireServer) client(t *testing.T) *http.Client {
	t.Helper()
	o := loopbackOptions(t)
	o.TLS = &tls.Config{RootCAs: s.roots}
	return officialLane(NewProfiled(o, ProfileClaudeCode))
}

// officialLane makes a client treat every host as Anthropic's own, so a test can
// reach the lane on a loopback server.
func officialLane(c *http.Client) *http.Client {
	c.Transport.(namedTransport).next.(*claudeTransport).official = func(string) bool { return true }
	return c
}

func (s *wireServer) url(path string) string { return "https://" + s.addr + path }

func names(head []string) []string {
	var out []string
	for _, l := range head[1:] {
		k, _, _ := strings.Cut(l, ":")
		out = append(out, k)
	}
	return out
}

func TestTheClaudeCodeLaneWritesHeadersInClaudeCodesOrderAndCasing(t *testing.T) {
	s := newWireServer(t, nil)
	req, _ := http.NewRequest(http.MethodPost, s.url("/v1/messages?beta=true"), strings.NewReader(`{"a":1}`))
	for k, v := range map[string]string{
		"x-app": "cli", "anthropic-version": "2023-06-01", "Authorization": "Bearer t", "Content-Type": "application/json",
		"User-Agent": "claude-cli/9.9.9", "X-Stainless-Lang": "js", "X-Stainless-Arch": "arm64", "anthropic-beta": "a,b",
		"x-client-request-id": "rid", "Accept": "application/json", "X-Stainless-OS": "MacOS", "Zeta-Custom": "z", "Alpha-Custom": "a",
	} {
		req.Header[k] = []string{v} // written exactly as given: no canonicalisation
	}
	resp, err := s.client(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	head := s.head(t)
	if head[0] != "POST /v1/messages?beta=true HTTP/1.1" {
		t.Fatalf("request line %q", head[0])
	}
	want := []string{"Accept", "Authorization", "Content-Type", "User-Agent", "X-Stainless-Arch", "X-Stainless-Lang", "X-Stainless-OS",
		"anthropic-beta", "anthropic-version", "x-app", "x-client-request-id", "Connection", "Host", "Accept-Encoding", "Content-Length", "Alpha-Custom", "Zeta-Custom"}
	if got := names(head); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("header order:\n got  %v\n want %v", got, want)
	}
	for _, l := range head {
		if strings.HasPrefix(l, "Host:") && l != "Host: "+s.addr {
			t.Errorf("host line %q", l)
		}
		if strings.HasPrefix(l, "Content-Length:") && l != "Content-Length: 7" {
			t.Errorf("length line %q", l)
		}
		if strings.HasPrefix(l, "Connection:") && l != "Connection: keep-alive" {
			t.Errorf("connection line %q", l)
		}
		if strings.HasPrefix(l, "Accept-Encoding:") && l != "Accept-Encoding: gzip, deflate, br, zstd" {
			t.Errorf("encoding line %q", l)
		}
	}
}

func TestAHeaderTheCallerNamesIsNotDuplicatedOrReplacedByTheLanesDefault(t *testing.T) {
	s := newWireServer(t, nil)
	req, _ := http.NewRequest(http.MethodPost, s.url("/"), strings.NewReader("x"))
	req.Header["Accept-Encoding"] = []string{"identity"}
	req.Header["Connection"] = []string{"close"}
	resp, err := s.client(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	head := s.head(t)
	counts := map[string]int{}
	for _, n := range names(head) {
		counts[strings.ToLower(n)]++
	}
	for k, n := range counts {
		if n != 1 {
			t.Errorf("%s appears %d times: %v", k, n, head)
		}
	}
	for _, l := range head {
		if strings.HasPrefix(l, "Accept-Encoding:") && l != "Accept-Encoding: identity" {
			t.Errorf("the caller's encoding was replaced: %q", l)
		}
	}
}

func TestAHeaderValueCannotInjectALine(t *testing.T) {
	s := newWireServer(t, nil)
	req, _ := http.NewRequest(http.MethodPost, s.url("/"), strings.NewReader("x"))
	req.Header["X-Evil"] = []string{"a\r\nInjected: yes"}
	if resp, err := s.client(t).Do(req); err == nil {
		_ = resp.Body.Close()
		for _, l := range s.head(t) {
			if strings.HasPrefix(strings.ToLower(l), "injected") {
				t.Fatalf("a header value injected a line: %v", l)
			}
		}
		return
	}
	// Refusing the request is also a safe answer.
	req2, _ := http.NewRequest(http.MethodPost, s.url("/"), strings.NewReader("x"))
	req2.Header["X-Bad\r\nName"] = []string{"v"}
	if resp, err := s.client(t).Do(req2); err == nil {
		_ = resp.Body.Close()
		for _, l := range s.head(t) {
			if strings.HasPrefix(strings.ToLower(l), "name") {
				t.Fatalf("a header name injected a line: %v", l)
			}
		}
	}
}

func TestTheLaneKeepsAConnectionAliveAndReusesIt(t *testing.T) {
	s := newWireServer(t, nil)
	c := s.client(t)
	for i := 0; i < 3; i++ {
		resp, err := c.Post(s.url("/"), "text/plain", strings.NewReader("x"))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		s.head(t)
	}
	if n := s.conns.Load(); n != 1 {
		t.Fatalf("%d connections for three requests, want one kept alive", n)
	}
}

func TestAConnectionThatSaidCloseIsNotReused(t *testing.T) {
	s := newWireServer(t, func(c net.Conn, _ []string, _ []byte) {
		writeReply(c, 200, "ok", []string{"Connection: close"})
		_ = c.Close()
	})
	c := s.client(t)
	for i := 0; i < 2; i++ {
		resp, err := c.Post(s.url("/"), "text/plain", strings.NewReader("x"))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		s.head(t)
	}
	if n := s.conns.Load(); n != 2 {
		t.Fatalf("%d connections, want 2: a closed one was reused", n)
	}
}

func TestAClientThatKeepsNoConnectionOpensOneEveryTime(t *testing.T) {
	s := newWireServer(t, nil)
	o := loopbackOptions(t)
	o.TLS = &tls.Config{RootCAs: s.roots}
	o.DisableKeepAlives = true
	c := officialLane(NewProfiled(o, ProfileClaudeCode))
	for i := 0; i < 2; i++ {
		resp, err := c.Post(s.url("/"), "text/plain", strings.NewReader("x"))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		head := s.head(t)
		for _, l := range head {
			if strings.HasPrefix(l, "Connection:") && l != "Connection: close" {
				t.Errorf("%q", l)
			}
		}
	}
	if n := s.conns.Load(); n != 2 {
		t.Fatalf("%d connections, want 2", n)
	}
}

func TestACancelledRequestClosesItsConnection(t *testing.T) {
	released := make(chan struct{})
	s := newWireServer(t, func(c net.Conn, _ []string, _ []byte) {
		_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\npartial"))
		// The rest never comes; the connection must end when the client gives up.
		buf := make([]byte, 1)
		_, _ = c.Read(buf)
		close(released)
	})
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, s.url("/"), strings.NewReader("x"))
	resp, err := s.client(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("the connection outlived a cancelled request")
	}
}

func gz(s string) string {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.String()
}

func TestAGzipAnswerIsDecodedAndOneWeDidNotAskForIsLeftAlone(t *testing.T) {
	s := newWireServer(t, func(c net.Conn, _ []string, _ []byte) {
		writeReply(c, 200, gz("hello"), []string{"Content-Encoding: gzip"})
	})
	resp, err := s.client(t).Post(s.url("/"), "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "hello" || resp.Header.Get("Content-Encoding") != "" || resp.ContentLength != -1 {
		t.Fatalf("%q %q %d", body, resp.Header.Get("Content-Encoding"), resp.ContentLength)
	}

	other := newWireServer(t, func(c net.Conn, _ []string, _ []byte) {
		writeReply(c, 200, "compress-bytes", []string{"Content-Encoding: compress"})
	})
	resp, err = other.client(t).Post(other.url("/"), "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "compress-bytes" || resp.Header.Get("Content-Encoding") != "compress" {
		t.Fatalf("an encoding the lane did not advertise was touched: %q", body)
	}
}

// "deflate" is zlib-wrapped data; a server that sends the bare stream is read too.
func TestADeflateAnswerIsReadWrappedAndBare(t *testing.T) {
	wrapped := func() string {
		var b bytes.Buffer
		w := zlib.NewWriter(&b)
		_, _ = w.Write([]byte("hello"))
		_ = w.Close()
		return b.String()
	}()
	bare := func() string {
		var b bytes.Buffer
		w, _ := flate.NewWriter(&b, flate.BestSpeed)
		_, _ = w.Write([]byte("hello"))
		_ = w.Close()
		return b.String()
	}()
	for name, payload := range map[string]string{"zlib": wrapped, "bare": bare} {
		s := newWireServer(t, func(c net.Conn, _ []string, _ []byte) {
			writeReply(c, 200, payload, []string{"Content-Encoding: deflate"})
		})
		resp, err := s.client(t).Post(s.url("/"), "text/plain", strings.NewReader("x"))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || string(body) != "hello" {
			t.Errorf("%s: %q %v", name, body, err)
		}
	}
}

// What is not a token or a clean value is refused before a byte is written.
func TestARequestLineOrHeaderWithControlBytesIsRefused(t *testing.T) {
	s := newWireServer(t, nil)
	c := s.client(t)
	cases := map[string]func() *http.Request{
		"a control byte in a value": func() *http.Request {
			r, _ := http.NewRequest(http.MethodPost, s.url("/"), strings.NewReader("x"))
			r.Header["X-A"] = []string{"a\x01b"}
			return r
		},
		"a space in the method": func() *http.Request {
			r, _ := http.NewRequest(http.MethodPost, s.url("/"), strings.NewReader("x"))
			r.Method = "PO ST"
			return r
		},
		"a line break in the target": func() *http.Request {
			r, _ := http.NewRequest(http.MethodPost, s.url("/"), strings.NewReader("x"))
			r.URL.RawQuery = "a=1\r\nX: y"
			return r
		},
	}
	for name, mk := range cases {
		if resp, err := c.Do(mk()); err == nil {
			_ = resp.Body.Close()
			t.Errorf("%s: the request was sent", name)
		}
	}
	select {
	case h := <-s.heads:
		t.Fatalf("a refused request still reached the wire: %v", h)
	default:
	}
}

func zst(t *testing.T, s string, opts ...zstd.EOption) string {
	t.Helper()
	var b bytes.Buffer
	w, err := zstd.NewWriter(&b, opts...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestAZstdAnswerIsDecodedLikeAGzipOne(t *testing.T) {
	s := newWireServer(t, func(c net.Conn, _ []string, _ []byte) {
		writeReply(c, 200, zst(t, "hello"), []string{"Content-Encoding: zstd"})
	})
	resp, err := s.client(t).Post(s.url("/"), "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || string(body) != "hello" || resp.Header.Get("Content-Encoding") != "" || resp.Header.Get("Content-Length") != "" || resp.ContentLength != -1 {
		t.Fatalf("%q %v %q %q %d", body, err, resp.Header.Get("Content-Encoding"), resp.Header.Get("Content-Length"), resp.ContentLength)
	}
}

// A frame may declare any window up to what its encoder chose; the decoder's own
// default is 512 MiB, so a hostile answer could make the lane reserve that much.
func TestAZstdFrameThatAsksForAHugeWindowIsRefusedNotAllocated(t *testing.T) {
	payload := strings.Repeat("a", 1<<20)
	s := newWireServer(t, func(c net.Conn, _ []string, _ []byte) {
		writeReply(c, 200, zst(t, payload, zstd.WithWindowSize(64<<20)), []string{"Content-Encoding: zstd"})
	})
	resp, err := s.client(t).Post(s.url("/"), "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !errors.Is(err, zstd.ErrWindowSizeExceeded) {
		t.Fatalf("a 64 MiB window was read: %v", err)
	}
}

type spyCloser struct {
	io.Reader
	closed bool
}

func (c *spyCloser) Close() error { c.closed = true; return nil }

// A decoder keeps buffers until it is closed, and closing the connection under it
// is not the same thing, so the body closes both.
func TestClosingADecodedBodyClosesTheDecoderAndTheConnection(t *testing.T) {
	src := &spyCloser{Reader: strings.NewReader("x")}
	dec := &spyCloser{Reader: strings.NewReader("y")}
	d := &decodedBody{src: src, wrap: func(io.Reader) (io.Reader, error) { return dec, nil }}
	if _, err := d.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if !dec.closed || !src.closed {
		t.Fatalf("decoder closed %v, connection closed %v", dec.closed, src.closed)
	}
}

func TestClosingABodyThatWasNeverReadClosesTheConnection(t *testing.T) {
	src := &spyCloser{Reader: strings.NewReader("x")}
	d := &decodedBody{src: src, wrap: func(io.Reader) (io.Reader, error) { t.Fatal("wrapped without a read"); return nil, nil }}
	if err := d.Close(); err != nil || !src.closed {
		t.Fatalf("%v %v", err, src.closed)
	}
}

func TestTheLaneBoundsAnAnswerThatNeverSendsItsHeaders(t *testing.T) {
	s := newWireServer(t, func(c net.Conn, _ []string, _ []byte) { time.Sleep(3 * time.Second) })
	o := loopbackOptions(t)
	o.TLS = &tls.Config{RootCAs: s.roots}
	o.ConnectTimeout = 300 * time.Millisecond
	c := officialLane(NewProfiled(o, ProfileClaudeCode))
	start := time.Now()
	_, err := c.Post(s.url("/"), "text/plain", strings.NewReader("x"))
	if err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("no bound on the wait for headers: %v after %v", err, time.Since(start))
	}
	var to interface{ Timeout() bool }
	if !errors.As(err, &to) || !to.Timeout() {
		t.Errorf("the failure is not a timeout: %v", err)
	}
}

func TestTheClaudeCodeProfileBuildsTheOrderedTransportAndKeepsTheClientWrapper(t *testing.T) {
	c := NewProfiled(Options{}, ProfileClaudeCode)
	named, ok := c.Transport.(namedTransport)
	if !ok {
		t.Fatalf("%T", c.Transport)
	}
	if _, ok := named.next.(*claudeTransport); !ok {
		t.Fatalf("the lane's transport is %T", named.next)
	}
	if _, ok := named.WithResponseHeaderTimeout(time.Second).(namedTransport); !ok {
		t.Fatal("a provider's own header bound is not applied")
	}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://example.invalid/", nil)
	if err := c.CheckRedirect(req, make([]*http.Request, defaultMaxRedirects+1)); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("the redirect cap was lost: %v", err)
	}
}

func TestTheLaneNeverCallsAPrivateAddressTheGuardRefuses(t *testing.T) {
	c := NewProfiled(Options{ConnectTimeout: time.Second, MaxRedirects: -1}, ProfileClaudeCode)
	for _, target := range []string{"https://127.0.0.1:1/", "https://10.0.0.5/", "https://169.254.169.254/latest/meta-data/", "https://[::1]:1/"} {
		if _, err := c.Get(target); !errors.Is(err, ErrBlocked) {
			t.Errorf("%s: %v, want ErrBlocked", target, err)
		}
	}
}

// A request the lane is handed for a plain http address must be refused, never
// written in the clear: the head carries the token. A listener that answers a
// clear request is what tells a refusal from a failed handshake.
func TestAPlainHTTPRequestThroughTheLaneIsRefusedBeforeAnySocketIsOpened(t *testing.T) {
	var dials atomic.Int32
	tr := newClaudeTransport(loopbackOptions(t), NewDialer(time.Second, loopbackOptions(t).Allow), time.Second)
	tr.dial = func(context.Context, string) (net.Conn, error) {
		dials.Add(1)
		return nil, errors.New("dialed")
	}
	req, _ := http.NewRequest(http.MethodPost, "http://127.0.0.1:1/", strings.NewReader("x"))
	req.Header.Set("Authorization", "Bearer secret")
	if resp, err := tr.RoundTrip(req); err == nil {
		_ = resp.Body.Close()
		t.Fatal("a token-bearing request left through the Claude Code lane over plain http")
	}
	if dials.Load() != 0 {
		t.Fatal("a socket was opened for a plain http address")
	}
}

func TestACallerThatNamesHostOrLengthCannotMakeThemLie(t *testing.T) {
	s := newWireServer(t, nil)
	req, _ := http.NewRequest(http.MethodPost, s.url("/"), strings.NewReader("12345"))
	req.Header["Host"] = []string{"evil.example"}
	req.Header["Content-Length"] = []string{"1"}
	resp, err := s.client(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	for _, l := range s.head(t) {
		if l == "Host: evil.example" || l == "Content-Length: 1" {
			t.Errorf("the caller overrode the lane's own value: %q", l)
		}
	}
}

// The request lines of a kept connection do not run together: a second request
// on the same connection is a complete request of its own.
func TestTwoRequestsOnOneConnectionAreTwoCompleteRequests(t *testing.T) {
	s := newWireServer(t, nil)
	c := s.client(t)
	for _, body := range []string{"first", "second-longer"} {
		resp, err := c.Post(s.url("/p"), "text/plain", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		head := s.head(t)
		if head[0] != "POST /p HTTP/1.1" {
			t.Fatalf("%q", head[0])
		}
		want := "Content-Length: " + strconv.Itoa(len(body))
		found := false
		for _, l := range head {
			found = found || l == want
		}
		if !found {
			t.Fatalf("%q missing from %v", want, head)
		}
	}
}

// A body the caller stops reading early leaves the rest of the answer on the
// connection, so the connection is not offered to the next request.
func TestAnAnswerNotReadToItsEndNeverPoisonsTheNextRequest(t *testing.T) {
	s := newWireServer(t, func(c net.Conn, _ []string, _ []byte) {
		writeReply(c, 200, strings.Repeat("a", 1000), nil)
	})
	c := s.client(t)
	resp, err := c.Post(s.url("/"), "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	one := make([]byte, 1)
	_, _ = resp.Body.Read(one)
	_ = resp.Body.Close() // stopped early
	s.head(t)
	resp, err = c.Post(s.url("/"), "text/plain", strings.NewReader("y"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if len(body) != 1000 || body[0] != 'a' {
		t.Fatalf("the second answer was read from the first's leftovers: %d bytes", len(body))
	}
	if n := s.conns.Load(); n != 2 {
		t.Fatalf("%d connections: the half-read one was reused", n)
	}
}

// Bytes that follow a finished answer (a 408 the server wrote before it closed)
// would be read as the answer to the next request, so that connection is dropped.
func TestAConnectionHoldingBytesAfterItsAnswerIsNotReused(t *testing.T) {
	s := newWireServer(t, func(c net.Conn, _ []string, _ []byte) {
		_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nokHTTP/1.1 408 Request Timeout\r\nContent-Length: 0\r\n\r\n"))
	})
	c := s.client(t)
	for i := 0; i < 2; i++ {
		resp, err := c.Post(s.url("/"), "text/plain", strings.NewReader("x"))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != 200 || string(body) != "ok" {
			t.Fatalf("request %d: %d %q: a stray answer was read as this one", i, resp.StatusCode, body)
		}
		s.head(t)
	}
	if n := s.conns.Load(); n != 2 {
		t.Fatalf("%d connections: the one holding stray bytes was reused", n)
	}
}

// A body read to its end and read again answers end of stream, and never touches
// the connection that has gone back to the pool for another request.
func TestAFinishedBodyReadAgainDoesNotTouchTheConnectionItGaveBack(t *testing.T) {
	s := newWireServer(t, nil)
	c := s.client(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, s.url("/"), strings.NewReader("x"))
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatal(err)
	}
	s.head(t)
	// The connection is idle now. A late read, then a cancel, must not close it.
	if n, err := resp.Body.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("%d %v", n, err)
	}
	cancel()
	time.Sleep(50 * time.Millisecond)
	second, err := c.Post(s.url("/"), "text/plain", strings.NewReader("y"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, second.Body)
	_ = second.Body.Close()
	if n := s.conns.Load(); n != 1 {
		t.Fatalf("%d connections: the idle one was closed by a late read of the first body", n)
	}
}

// An answer that is already buffered can be read to its end after a cancel has
// closed the socket under it. That connection is dead, so it must not go back to
// the pool for the next request to find.
func TestAConnectionACancelClosedIsNotGivenBackToThePool(t *testing.T) {
	s := newWireServer(t, nil)
	c := s.client(t)
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, s.url("/"), strings.NewReader("x"))
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	s.head(t)
	// Let the whole answer arrive in the lane's buffer, then cancel and let the
	// cancel's close run before the body is read.
	time.Sleep(100 * time.Millisecond)
	cancel()
	time.Sleep(100 * time.Millisecond)
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	tr := c.Transport.(namedTransport).next.(*claudeTransport)
	tr.mu.Lock()
	kept := 0
	for _, list := range tr.idle {
		kept += len(list)
	}
	tr.mu.Unlock()
	if kept != 0 {
		t.Fatalf("%d connections kept after a cancel closed the only one", kept)
	}
}

// A request body the lane will not send is still closed, as RoundTrip must.
type closeCounter struct {
	io.Reader
	closed atomic.Int32
}

func (c *closeCounter) Close() error { c.closed.Add(1); return nil }

func TestARequestBodyIsClosedOnEveryPath(t *testing.T) {
	s := newWireServer(t, nil)
	c := s.client(t)
	for name, mk := range map[string]func(b *closeCounter) *http.Request{
		"sent": func(b *closeCounter) *http.Request {
			r, _ := http.NewRequest(http.MethodPost, s.url("/"), b)
			return r
		},
		"sent with a body factory": func(b *closeCounter) *http.Request {
			r, _ := http.NewRequest(http.MethodPost, s.url("/"), b)
			r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("x")), nil }
			return r
		},
		"refused for a bad header": func(b *closeCounter) *http.Request {
			r, _ := http.NewRequest(http.MethodPost, s.url("/"), b)
			r.Header["X-A"] = []string{"a\x01"}
			return r
		},
		"refused for plain http": func(b *closeCounter) *http.Request {
			r, _ := http.NewRequest(http.MethodPost, strings.Replace(s.url("/"), "https", "http", 1), b)
			return r
		},
	} {
		body := &closeCounter{Reader: strings.NewReader("x")}
		if resp, err := c.Do(mk(body)); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
		if body.closed.Load() == 0 {
			t.Errorf("%s: the request body was never closed", name)
		}
	}
}

// Closing connections happens after the pool's lock is let go: a close that waits on
// the peer must not hold up another request for the same host.
type slowCloseConn struct {
	net.Conn
	release chan struct{}
}

func (c *slowCloseConn) Close() error { <-c.release; return c.Conn.Close() }

func TestAnIdleConnectionIsClosedOutsideThePoolsLock(t *testing.T) {
	s := newWireServer(t, nil)
	tr := newClaudeTransport(Options{TLS: &tls.Config{RootCAs: s.roots}, ConnectTimeout: 2 * time.Second, Allow: loopbackOptions(t).Allow}, NewDialer(2*time.Second, loopbackOptions(t).Allow), 0)
	release := make(chan struct{})
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	stale := &claudeConn{Conn: &slowCloseConn{Conn: a, release: release}, idle: time.Now().Add(-time.Hour)}
	tr.idle[s.addr] = []*claudeConn{stale}
	got := make(chan struct{})
	go func() { tr.takeIdle(s.addr); close(got) }()
	// While that close waits on the peer, the pool answers someone else.
	time.Sleep(50 * time.Millisecond)
	locked := make(chan struct{})
	go func() { _ = tr.takeIdle("somewhere-else:443"); close(locked) }()
	select {
	case <-locked:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("the pool's lock was held while a connection closed")
	}
	close(release)
	<-got
}

// stalledAnswer starts an answer of the given head and a few body bytes, then goes
// silent until the test ends.
func stalledAnswer(t *testing.T, head string) *wireServer {
	t.Helper()
	stall := make(chan struct{})
	t.Cleanup(func() { close(stall) })
	return newWireServer(t, func(c net.Conn, _ []string, _ []byte) {
		_, _ = c.Write([]byte(head))
		<-stall
	})
}

func within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("%s did not return", what)
	}
}

// Closing a body must not wait for the rest of an answer that has stopped coming:
// the stream guard closes a stalled stream, and that is the call that frees it.
func TestClosingAStalledAnswerReturnsAtOnce(t *testing.T) {
	s := stalledAnswer(t, "HTTP/1.1 200 OK\r\nContent-Length: 1000\r\n\r\nabc")
	resp, err := s.client(t).Post(s.url("/"), "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = resp.Body.Read(make([]byte, 1))
	within(t, "Close", func() { _ = resp.Body.Close() })
}

// A read that is waiting and a close that ends it run on two goroutines; the
// decoder is built on the first read, so the pair must not share it unguarded.
func TestClosingADecodedAnswerThatIsBeingReadEndsTheRead(t *testing.T) {
	s := stalledAnswer(t, "HTTP/1.1 200 OK\r\nContent-Encoding: gzip\r\nContent-Length: 1000\r\n\r\n")
	resp, err := s.client(t).Post(s.url("/"), "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	go func() {
		_, err := resp.Body.Read(make([]byte, 8))
		read <- err
	}()
	time.Sleep(100 * time.Millisecond)
	within(t, "Close", func() { _ = resp.Body.Close() })
	select {
	case err := <-read:
		if err == nil {
			t.Fatal("a closed body returned data")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the waiting read was not ended by Close")
	}
}

// The request was written in full, so an answer that began and then broke is not
// a reason to send it again: the upstream may have run it.
func TestARequestIsNotSentAgainAfterTheAnswerBegan(t *testing.T) {
	var n atomic.Int32
	s := newWireServer(t, func(c net.Conn, _ []string, _ []byte) {
		if n.Add(1) == 1 {
			writeReply(c, 200, "ok", nil)
			return
		}
		_, _ = c.Write([]byte("HTTP/1.1 20"))
		_ = c.Close()
	})
	c := s.client(t)
	resp, err := c.Post(s.url("/"), "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp, err := c.Post(s.url("/"), "text/plain", strings.NewReader("y")); err == nil {
		_ = resp.Body.Close()
		t.Fatal("half a status line was taken for an answer")
	}
	if got := n.Load(); got != 2 {
		t.Fatalf("the server saw %d requests, want 2", got)
	}
}

// A slow body is not cut by the header bound: it only guards the wait for the
// first bytes, as net/http's own ResponseHeaderTimeout does.
func TestTheHeaderBoundNeverCutsAnAnswerThatAlreadyStarted(t *testing.T) {
	s := newWireServer(t, func(c net.Conn, _ []string, _ []byte) {
		_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\nab"))
		time.Sleep(700 * time.Millisecond)
		_, _ = c.Write([]byte("cd"))
	})
	o := loopbackOptions(t)
	o.TLS = &tls.Config{RootCAs: s.roots}
	o.ConnectTimeout = 300 * time.Millisecond
	resp, err := officialLane(NewProfiled(o, ProfileClaudeCode)).Post(s.url("/"), "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || string(body) != "abcd" {
		t.Fatalf("%q %v", body, err)
	}
}

func TestAKeptConnectionThatDiedWhileIdleIsReplacedOnce(t *testing.T) {
	var n atomic.Int32
	s := newWireServer(t, func(c net.Conn, _ []string, _ []byte) {
		writeReply(c, 200, "ok", nil)
		if n.Add(1) == 1 {
			_ = c.Close() // the first connection dies after answering once
		}
	})
	c := s.client(t)
	for i := 0; i < 2; i++ {
		resp, err := c.Post(s.url("/"), "text/plain", strings.NewReader("x"))
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	if got := s.conns.Load(); got != 2 {
		t.Fatalf("%d connections, want the dead one replaced by one more", got)
	}
}

func TestAnAnswerThatNeverSendsItsHeadersOnAFreshConnectionIsNotRetried(t *testing.T) {
	var n atomic.Int32
	s := newWireServer(t, func(c net.Conn, _ []string, _ []byte) {
		n.Add(1)
		_ = c.Close() // a fresh connection that answers nothing
	})
	if resp, err := s.client(t).Post(s.url("/"), "text/plain", strings.NewReader("x")); err == nil {
		_ = resp.Body.Close()
		t.Fatal("an empty answer was taken for a response")
	}
	if n.Load() != 1 {
		t.Fatalf("%d attempts: a fresh connection was retried", n.Load())
	}
}

// resp.Close is net/http's reading of the answer's own "Connection: close"; the
// server here also drops the socket, so the proof that the lane honours the
// header, and not a dead socket, is an answer that says close and keeps the
// socket open: the next request must not be sent on it.
func TestAnAnswerThatSaysCloseIsNotKeptEvenWhenTheSocketStaysOpen(t *testing.T) {
	var held []net.Conn
	var mu sync.Mutex
	s := newWireServer(t, func(c net.Conn, _ []string, _ []byte) {
		mu.Lock()
		held = append(held, c)
		mu.Unlock()
		writeReply(c, 200, "ok", []string{"Connection: close"})
	})
	c := s.client(t)
	for i := 0; i < 2; i++ {
		resp, err := c.Post(s.url("/"), "text/plain", strings.NewReader("x"))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		s.head(t)
	}
	if n := s.conns.Load(); n != 2 {
		t.Fatalf("%d connections: a connection that said close was reused", n)
	}
}

// A kept connection is what a client with keep-alive off must not leave behind.
func TestAClientThatKeepsNoConnectionLeavesNoIdleOneBehind(t *testing.T) {
	s := newWireServer(t, nil)
	o := loopbackOptions(t)
	o.TLS = &tls.Config{RootCAs: s.roots}
	o.DisableKeepAlives = true
	c := officialLane(NewProfiled(o, ProfileClaudeCode))
	resp, err := c.Post(s.url("/"), "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	s.head(t)
	tr := c.Transport.(namedTransport).next.(*claudeTransport)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	for addr, list := range tr.idle {
		if len(list) != 0 {
			t.Fatalf("%d connections left idle for %s", len(list), addr)
		}
	}
}

func TestTheIdlePoolOfAHostIsBounded(t *testing.T) {
	s := newWireServer(t, nil)
	tr := s.client(t).Transport.(namedTransport).next.(*claudeTransport)
	for i := 0; i < claudeIdlePerHost+5; i++ {
		a, b := net.Pipe()
		t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
		tr.release("h:443", newClaudeConn(a))
	}
	tr.mu.Lock()
	n := len(tr.idle["h:443"])
	tr.mu.Unlock()
	if n != claudeIdlePerHost {
		t.Fatalf("%d idle connections, want the bound %d", n, claudeIdlePerHost)
	}
}

func TestAnIdleConnectionPastItsTimeIsDroppedNotReused(t *testing.T) {
	s := newWireServer(t, nil)
	tr := s.client(t).Transport.(namedTransport).next.(*claudeTransport)
	a, b := net.Pipe()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	tr.mu.Lock()
	tr.idle["h:443"] = []*claudeConn{func() *claudeConn { c := newClaudeConn(a); c.idle = time.Now().Add(-2 * claudeIdleTimeout); return c }()}
	tr.mu.Unlock()
	if c := tr.takeIdle("h:443"); c != nil {
		t.Fatal("a connection idle past its time was handed out")
	}
	tr.CloseIdleConnections()
}

// A cancelled request must end the exchange even while the lane is still writing
// or waiting for the first byte, not only once a body is being read.
func TestACancelledRequestEndsTheWaitForTheFirstByte(t *testing.T) {
	s := newWireServer(t, func(c net.Conn, _ []string, _ []byte) { time.Sleep(5 * time.Second) })
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(150*time.Millisecond, cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, s.url("/"), strings.NewReader("x"))
	start := time.Now()
	_, err := s.client(t).Do(req)
	if err == nil || time.Since(start) > 2*time.Second || !errors.Is(err, context.Canceled) {
		t.Fatalf("%v after %v, want a prompt context.Canceled", err, time.Since(start))
	}
}

// Two idle connections that both died: the first request meets one dead socket,
// is replaced once, and the replacement may itself be the second dead one. It is
// not tried a third time.
func TestARequestIsReplacedOnceOnADeadKeptConnectionNotWithoutEnd(t *testing.T) {
	s := newWireServer(t, nil)
	tr := s.client(t).Transport.(namedTransport).next.(*claudeTransport)
	for i := 0; i < 3; i++ {
		a, b := net.Pipe()
		_ = b.Close() // both ends gone: a write or read on a fails
		tr.release(s.addr, newClaudeConn(a))
	}
	req, _ := http.NewRequest(http.MethodPost, s.url("/"), strings.NewReader("x"))
	_, err := tr.RoundTrip(req)
	if err == nil {
		t.Fatal("two dead kept connections in a row answered a request")
	}
	tr.mu.Lock()
	left := len(tr.idle[s.addr])
	tr.mu.Unlock()
	if left != 1 {
		t.Fatalf("%d dead connections left: more than one replacement was tried", left)
	}
}

// A wait that ran out on a kept connection is the server being slow, not a dead
// socket: it is not sent again, because the server may already have the request.
func TestAHeaderTimeoutOnAKeptConnectionIsNotSentAgain(t *testing.T) {
	var seen atomic.Int32
	s := newWireServer(t, func(c net.Conn, _ []string, _ []byte) {
		if seen.Add(1) == 1 {
			writeReply(c, 200, "ok", nil)
			return
		}
		time.Sleep(2 * time.Second)
	})
	o := loopbackOptions(t)
	o.TLS = &tls.Config{RootCAs: s.roots}
	o.ConnectTimeout = 300 * time.Millisecond
	c := officialLane(NewProfiled(o, ProfileClaudeCode))
	resp, err := c.Post(s.url("/"), "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if _, err := c.Post(s.url("/"), "text/plain", strings.NewReader("y")); err == nil {
		t.Fatal("a slow answer was not a timeout")
	}
	time.Sleep(300 * time.Millisecond)
	if n := seen.Load(); n != 2 {
		t.Fatalf("the server saw %d requests, want 2: a timed-out request was sent again", n)
	}
}

// net/http-style callers canonicalise a name on the way in ("X-App", "Anthropic-
// Beta"), so the lane gives the names it knows the casing Claude Code writes.
func TestANameThatArrivedCanonicalisedIsWrittenInClaudeCodesCasing(t *testing.T) {
	s := newWireServer(t, nil)
	req, _ := http.NewRequest(http.MethodPost, s.url("/"), strings.NewReader("x"))
	for k, v := range map[string]string{
		"X-App": "cli", "Anthropic-Beta": "b", "Anthropic-Version": "v", "X-Stainless-Os": "MacOS", "X-Client-Request-Id": "r",
		"Anthropic-Dangerous-Direct-Browser-Access": "true", "X-Claude-Code-Session-Id": "s",
	} {
		req.Header.Set(k, v)
	}
	resp, err := s.client(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	got := strings.Join(names(s.head(t)), ",")
	want := "X-Claude-Code-Session-Id,X-Stainless-OS,anthropic-beta,anthropic-dangerous-direct-browser-access,anthropic-version,x-app,x-client-request-id,Connection,Host,Accept-Encoding,Content-Length"
	if got != want {
		t.Fatalf("\n got  %s\n want %s", got, want)
	}
}

// Only Anthropic's own host is written this way. Any other host the Claude entry
// is pointed at goes through an ordinary guarded call, in the standard hello and
// the standard header order.
func TestAHostOtherThanAnthropicsOwnTakesTheStandardPath(t *testing.T) {
	var proto atomic.Pointer[string]
	var hdr atomic.Pointer[http.Header]
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.Proto
		proto.Store(&p)
		h := r.Header.Clone()
		hdr.Store(&h)
		_, _ = w.Write([]byte("ok"))
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	c := NewProfiled(trusting(t, srv), ProfileClaudeCode)
	resp, err := c.Get("https://127.0.0.1:" + portOf(srv))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "ok" || proto.Load() == nil || *proto.Load() != "HTTP/2.0" {
		t.Fatalf("a host that is not Anthropic's was not served by the standard transport: %v %q", proto.Load(), body)
	}
	if !strings.Contains(hdr.Load().Get("User-Agent"), "Mozilla") && hdr.Load().Get("User-Agent") == "" {
		t.Errorf("the standard path lost its user agent: %v", hdr.Load())
	}
}

func portOf(srv *httptest.Server) string {
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	return port
}

func TestTheOfficialHostIsAnthropicsAndNothingLikeIt(t *testing.T) {
	c := NewProfiled(Options{}, ProfileClaudeCode)
	tr := c.Transport.(namedTransport).next.(*claudeTransport)
	for host, want := range map[string]bool{
		"api.anthropic.com": true, "API.ANTHROPIC.COM": false, "api.anthropic.com.evil.example": false, "evil-api.anthropic.com": false,
		"anthropic.com": false, "": false, "127.0.0.1": false,
	} {
		if got := tr.official(host); got != want {
			t.Errorf("official(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestAnUnknownNameKeepsTheCasingTheCallerWroteAndFollowsTheKnownOnes(t *testing.T) {
	s := newWireServer(t, nil)
	req, _ := http.NewRequest(http.MethodPost, s.url("/"), strings.NewReader("x"))
	req.Header["X-mIxEd-CaSe"] = []string{"v"}
	resp, err := s.client(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	head := s.head(t)
	last := head[len(head)-1]
	if last != "X-mIxEd-CaSe: v" {
		t.Fatalf("an unknown header was not written last as given: %v", head)
	}
}

// Releasing the pools must reach both sides: the lane's own connections and the
// standard transport that serves every other host.
func TestClosingIdleConnectionsReachesTheStandardSideToo(t *testing.T) {
	c := NewProfiled(Options{}, ProfileClaudeCode)
	tr := c.Transport.(namedTransport).next.(*claudeTransport)
	spy := &closeSpy{}
	tr.other = spy
	c.CloseIdleConnections()
	if !spy.closed {
		t.Fatal("the standard transport kept its idle connections")
	}
}

type closeSpy struct{ closed bool }

func (c *closeSpy) RoundTrip(*http.Request) (*http.Response, error) { return nil, errors.New("unused") }
func (c *closeSpy) CloseIdleConnections()                           { c.closed = true }

// executor.Default gives a provider's own header wait a pool of its own through
// this method, and must get a transport that still dials through the guard.
func TestAHeaderBoundCopyKeepsTheGuardAndTheLane(t *testing.T) {
	c := NewProfiled(Options{ConnectTimeout: time.Second, MaxRedirects: -1}, ProfileClaudeCode)
	copied := c.Transport.(namedTransport).WithResponseHeaderTimeout(250 * time.Millisecond)
	named, ok := copied.(namedTransport)
	if !ok {
		t.Fatalf("%T", copied)
	}
	tr, ok := named.next.(*claudeTransport)
	if !ok || tr.headers != 250*time.Millisecond {
		t.Fatalf("%T headers=%v", named.next, tr)
	}
	tr.official = func(string) bool { return true }
	req, _ := http.NewRequest(http.MethodPost, "https://10.0.0.5/", strings.NewReader("x"))
	if _, err := (&http.Client{Transport: tr}).Do(req); !errors.Is(err, ErrBlocked) {
		t.Fatalf("a header-bound copy dials around the guard: %v", err)
	}
}

// A server that never ends its header block cannot make the lane buffer without
// end: past the bound the answer is refused.
func TestAnEndlessHeaderBlockIsRefusedPastTheBound(t *testing.T) {
	s := newWireServer(t, func(c net.Conn, _ []string, _ []byte) {
		_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\n"))
		line := []byte("X-Pad: " + strings.Repeat("a", 1000) + "\r\n")
		for i := 0; i < 2000; i++ {
			if _, err := c.Write(line); err != nil {
				return
			}
		}
		_, _ = c.Write([]byte("\r\n"))
	})
	_, err := s.client(t).Post(s.url("/"), "text/plain", strings.NewReader("x"))
	if !errors.Is(err, errHeadTooLarge) {
		t.Fatalf("a header block far past the bound: %v", err)
	}
}

// The reader is cut at the bound, not a byte past it, and a fresh head starts
// from zero on a kept connection.
func TestTheHeadBoundCutsAtTheLimitAndStartsOverForTheNextAnswer(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	go func() { _, _ = b.Write(bytes.Repeat([]byte("x"), claudeMaxHead+100)); _ = b.Close() }()
	h := &headBound{Conn: a}
	got, err := io.ReadAll(h)
	if len(got) != claudeMaxHead || !errors.Is(err, errHeadTooLarge) {
		t.Fatalf("read %d bytes, err %v; want exactly %d and the bound's error", len(got), err, claudeMaxHead)
	}

	// Each answer's head is 60% of the bound. Two on one connection pass it in
	// sum, so a count that is not started over for each would refuse the third.
	s := newWireServer(t, func(c net.Conn, _ []string, _ []byte) {
		writeReply(c, 200, "ok", []string{"X-Pad: " + strings.Repeat("a", claudeMaxHead*3/5)})
	})
	c := s.client(t)
	for i := 0; i < 3; i++ {
		resp, err := c.Post(s.url("/"), "text/plain", strings.NewReader("x"))
		if err != nil {
			t.Fatalf("answer %d: the head count did not start over: %v", i, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		s.head(t)
	}
	if n := s.conns.Load(); n != 1 {
		t.Fatalf("%d connections: a bound that was not started over broke and replaced the kept one", n)
	}
}

func TestAHeaderBlockUnderTheBoundIsAccepted(t *testing.T) {
	s := newWireServer(t, func(c net.Conn, _ []string, _ []byte) {
		extra := make([]string, 0, 20)
		for i := 0; i < 20; i++ {
			extra = append(extra, "X-Pad: "+strings.Repeat("a", 1000))
		}
		writeReply(c, 200, "ok", extra)
	})
	resp, err := s.client(t).Post(s.url("/"), "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}

// The bound is on the head only. A body far larger than it, and a second one on
// the same connection, are read whole.
func TestABodyFarPastTheHeadBoundIsReadWholeOnAKeptConnection(t *testing.T) {
	big := strings.Repeat("b", 3*claudeMaxHead)
	s := newWireServer(t, func(c net.Conn, _ []string, _ []byte) { writeReply(c, 200, big, nil) })
	c := s.client(t)
	for i := 0; i < 2; i++ {
		resp, err := c.Post(s.url("/"), "text/plain", strings.NewReader("x"))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || len(body) != len(big) {
			t.Fatalf("request %d: read %d of %d bytes: %v", i, len(body), len(big), err)
		}
		s.head(t)
	}
}
