package network

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
	utls "github.com/refraction-networking/utls"
	"golang.org/x/net/http/httpguts"
)

// claudeHeaderOrder is the order, and the casing, Claude Code writes the headers
// of a /v1/messages request in. A header it does not name follows, in name order.
var claudeHeaderOrder = []string{
	"Accept",
	"Authorization",
	"Content-Type",
	"User-Agent",
	"X-Claude-Code-Session-Id",
	"X-Stainless-Arch",
	"X-Stainless-Lang",
	"X-Stainless-OS",
	"X-Stainless-Package-Version",
	"X-Stainless-Retry-Count",
	"X-Stainless-Runtime",
	"X-Stainless-Runtime-Version",
	"X-Stainless-Timeout",
	"anthropic-beta",
	"anthropic-dangerous-direct-browser-access",
	"anthropic-dispatch-id",
	"anthropic-version",
	"x-app",
	"x-claude-1p-request-class",
	"x-claude-code-prompt-id",
	"x-claude-code-request-class",
	"x-claude-code-sandy-plover",
	"x-client-request-id",
	"Connection",
	"Host",
	"Accept-Encoding",
	"Content-Length",
}

// claudeHost is the one host the lane is written for.
const claudeHost = "api.anthropic.com"

// claudeAcceptEncoding is what the lane asks for. It names only the codings it
// decodes itself.
const claudeAcceptEncoding = "gzip, deflate, br, zstd"

// claudeMaxZstdWindow is the window RFC 8878 tells a decoder to support at least.
// The library's own default is 512 MiB, which a hostile frame could ask for.
const claudeMaxZstdWindow = 8 << 20

const (
	claudeIdlePerHost = 8
	claudeIdleTimeout = 90 * time.Second
	// claudeMaxHead bounds the response head the lane reads.
	claudeMaxHead = 64 << 10
)

// claudeTransport is an HTTP/1.1 transport that writes the request head itself, so
// the header order and casing are the client's own: net/http sorts a header map
// and canonicalises its names, and neither can be turned off. The connection is
// dialed by the guard and wrapped in the Claude Code hello, and the certificate
// chain and the host name are verified like any other call.
type claudeTransport struct {
	// official reports a host the lane is for; any other goes to other.
	official func(host string) bool
	// other serves every other host: an ordinary guarded call.
	other     http.RoundTripper
	dial      func(ctx context.Context, addr string) (net.Conn, error)
	keepAlive bool
	headers   time.Duration
	handshake time.Duration
	// build is how a WithResponseHeaderTimeout copy dials, so it keeps the guard.
	build func(headers time.Duration) *claudeTransport

	mu   sync.Mutex
	idle map[string][]*claudeConn
}

type claudeConn struct {
	net.Conn
	r    *bufio.Reader
	idle time.Time
	// head counts the bytes read for the response head, so a server that never
	// ends its header block is cut at claudeMaxHead.
	head *headBound
}

// headBound refuses reads past a limit while a response head is being parsed.
type headBound struct {
	net.Conn
	n int
	// off lifts the bound once the head is parsed: a body may be any size.
	off bool
}

var errHeadTooLarge = errors.New("network: the response head is too large")

func (h *headBound) Read(p []byte) (int, error) {
	if h.off {
		return h.Conn.Read(p)
	}
	if h.n >= claudeMaxHead {
		return 0, errHeadTooLarge
	}
	if room := claudeMaxHead - h.n; len(p) > room {
		p = p[:room]
	}
	n, err := h.Conn.Read(p)
	h.n += n
	return n, err
}

// newClaudeConn wraps a dialed connection so its head reads are bounded.
func newClaudeConn(raw net.Conn) *claudeConn {
	b := &headBound{Conn: raw}
	return &claudeConn{Conn: raw, r: bufio.NewReaderSize(b, 4096), head: b}
}

func newClaudeTransport(o Options, guard *Guard, headers time.Duration) *claudeTransport {
	t := &claudeTransport{keepAlive: !o.DisableKeepAlives, headers: headers, handshake: o.connectTimeout(), idle: map[string][]*claudeConn{},
		official: func(host string) bool { return host == claudeHost }}
	// A host that is not Anthropic's own is an ordinary guarded call, so a custom
	// base URL on the Claude entry is never given Claude Code's hello.
	t.other = newTransport(o, guard)
	t.dial = func(ctx context.Context, addr string) (net.Conn, error) {
		return dialUTLS(ctx, guard, o.TLS, utls.HelloCustom, claudeCodeSpec, t.handshake, addr)
	}
	t.build = func(d time.Duration) *claudeTransport { return newClaudeTransport(o, guard, d) }
	return t
}

// RoundTrip sends one request over a kept or a new connection. A connection that
// had been idle and is found dead before the first byte comes back is replaced
// once, because nothing of the request was read.
func (t *claudeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !t.official(req.URL.Hostname()) {
		return t.other.RoundTrip(req)
	}
	if req.URL.Scheme != "https" {
		closeRequestBody(req)
		return nil, errors.New("network: the Claude Code lane speaks only https")
	}
	body, err := requestBody(req)
	if err != nil {
		return nil, err
	}
	addr := req.URL.Host
	if req.URL.Port() == "" {
		addr = net.JoinHostPort(req.URL.Hostname(), "443")
	}
	head, err := claudeHead(req, len(body), t.keepAlive)
	if err != nil {
		return nil, err
	}
	for attempt := 0; ; attempt++ {
		conn, reused, err := t.conn(req.Context(), addr)
		if err != nil {
			return nil, err
		}
		resp, err := t.exchange(req, conn, head, body, addr)
		if err == nil {
			return resp, nil
		}
		_ = conn.Close()
		if !reused || attempt > 0 || req.Context().Err() != nil || !errors.Is(err, errBeforeAnswer) {
			return nil, unwrapBefore(err)
		}
	}
}

// errBeforeAnswer marks a failure with nothing of the answer read, which on a
// kept connection means it had died while idle.
var errBeforeAnswer = errors.New("network: no answer read")

type beforeAnswer struct{ error }

func (b beforeAnswer) Unwrap() []error { return []error{b.error, errBeforeAnswer} }

func unwrapBefore(err error) error {
	var b beforeAnswer
	if errors.As(err, &b) {
		return b.error
	}
	return err
}

func requestBody(req *http.Request) ([]byte, error) {
	if req.Body == nil || req.Body == http.NoBody {
		return nil, nil
	}
	defer req.Body.Close()
	if req.GetBody != nil {
		rc, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		return io.ReadAll(rc)
	}
	return io.ReadAll(req.Body)
}

// closeRequestBody releases a body the lane will not read, as RoundTrip must.
func closeRequestBody(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
}

func (t *claudeTransport) conn(ctx context.Context, addr string) (*claudeConn, bool, error) {
	if c := t.takeIdle(addr); c != nil {
		return c, true, nil
	}
	raw, err := t.dial(ctx, addr)
	if err != nil {
		return nil, false, err
	}
	return newClaudeConn(raw), false, nil
}

func (t *claudeTransport) takeIdle(addr string) *claudeConn {
	var got *claudeConn
	var stale []*claudeConn
	t.mu.Lock()
	list := t.idle[addr]
	for len(list) > 0 && got == nil {
		c := list[len(list)-1]
		list = list[:len(list)-1]
		if time.Since(c.idle) < claudeIdleTimeout {
			got = c
		} else {
			stale = append(stale, c)
		}
	}
	if got != nil {
		t.idle[addr] = list
	} else {
		delete(t.idle, addr)
	}
	t.mu.Unlock()
	closeAll(stale)
	return got
}

func (t *claudeTransport) release(addr string, c *claudeConn) {
	if !t.keepAlive {
		_ = c.Close()
		return
	}
	c.idle = time.Now()
	kept := false
	t.mu.Lock()
	if len(t.idle[addr]) < claudeIdlePerHost {
		t.idle[addr] = append(t.idle[addr], c)
		kept = true
	}
	t.mu.Unlock()
	if !kept {
		_ = c.Close()
	}
}

// closeAll closes connections after the pool's lock is let go: closing a TLS
// connection writes an alert and may wait on the peer.
func closeAll(conns []*claudeConn) {
	for _, c := range conns {
		_ = c.Close()
	}
}

// exchange writes the request and reads the response head. The connection goes
// back to the pool when the body has been read to its end.
func (t *claudeTransport) exchange(req *http.Request, c *claudeConn, head, body []byte, addr string) (*http.Response, error) {
	ctx := req.Context()
	// A cancelled request closes the connection, which unblocks any read or write.
	// The body keeps this armed until it is finished, so a stream is cut the same way.
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	handed := false
	defer func() {
		if !handed {
			stop()
		}
	}()
	if t.headers > 0 {
		_ = c.SetReadDeadline(time.Now().Add(t.headers))
	}
	if _, err := c.Write(head); err != nil {
		return nil, beforeAnswer{err}
	}
	if len(body) > 0 {
		if _, err := c.Write(body); err != nil {
			return nil, beforeAnswer{err}
		}
	}
	c.head.n, c.head.off = 0, false
	resp, err := http.ReadResponse(c.r, req)
	c.head.off = true
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return nil, headerTimeout{}
		}
		// Only an answer that never began may be sent again: once a byte of it was
		// read the upstream has the request, and a second send could run it twice.
		if c.head.n == 0 {
			return nil, beforeAnswer{err}
		}
		return nil, err
	}
	_ = c.SetReadDeadline(time.Time{})
	handed = true
	resp.Body = &claudeBody{
		ReadCloser: resp.Body, conn: c, stop: stop,
		done: func(reuse bool) {
			// Bytes left in the reader belong to no request, so the connection is not
			// offered again.
			if reuse && !resp.Close && !req.Close && c.r.Buffered() == 0 {
				t.release(addr, c)
				return
			}
			_ = c.Close()
		},
	}
	decode(resp)
	return resp, nil
}

// claudeBody gives the connection back once the answer is read, and closes it
// when the caller stops early, because the rest of the answer is still on it.
type claudeBody struct {
	io.ReadCloser
	conn *claudeConn
	stop func() bool
	done func(reuse bool)
	once sync.Once
	eof  atomic.Bool
}

func (b *claudeBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		b.eof.Store(true)
		b.finish(true)
	}
	return n, err
}

// Close ends the connection first when the answer is unfinished: net/http's own
// close would read the rest of it, and a stream that has gone quiet never ends.
func (b *claudeBody) Close() error {
	if b.eof.Load() {
		b.finish(true)
		return b.ReadCloser.Close()
	}
	_ = b.conn.Close()
	_ = b.ReadCloser.Close()
	b.finish(false)
	return nil
}

func (b *claudeBody) finish(reuse bool) {
	b.once.Do(func() {
		// A cancel that already started has closed the connection.
		if !b.stop() {
			reuse = false
		}
		b.done(reuse)
	})
}

// claudeHead renders the request line and the headers in Claude Code's order. A
// name the order list knows is written the way Claude Code writes it, whatever
// casing the caller set; any other keeps the caller's. A value that holds a line
// break is refused, and Host, Content-Length, Connection and Accept-Encoding
// are the lane's own unless the caller named them.
func claudeHead(req *http.Request, n int, keepAlive bool) ([]byte, error) {
	uri := req.URL.RequestURI()
	if !httpguts.ValidHeaderFieldName(req.Method) || strings.IndexFunc(uri, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0 {
		return nil, errors.New("network: the request line is not valid")
	}
	have := map[string]headerLine{}
	var rest []string
	for name, vals := range req.Header {
		if len(vals) == 0 {
			continue
		}
		if !httpguts.ValidHeaderFieldName(name) {
			return nil, errors.New("network: a header name is not valid")
		}
		v := strings.Join(vals, ", ")
		if !httpguts.ValidHeaderFieldValue(v) {
			return nil, errors.New("network: a header value holds a control character")
		}
		have[strings.ToLower(name)] = headerLine{name: name, value: v}
	}
	conn := "keep-alive"
	if !keepAlive || req.Close {
		conn = "close"
	}
	setDefault := func(name, value string) {
		if _, ok := have[strings.ToLower(name)]; !ok {
			have[strings.ToLower(name)] = headerLine{name: name, value: value}
		}
	}
	setDefault("Connection", conn)
	setDefault("Accept-Encoding", claudeAcceptEncoding)
	have["host"] = headerLine{name: "Host", value: req.URL.Host}
	if req.Body != nil && req.Body != http.NoBody || req.Method == http.MethodPost {
		have["content-length"] = headerLine{name: "Content-Length", value: strconv.Itoa(n)}
	}

	var b bytes.Buffer
	b.WriteString(req.Method + " " + uri + " HTTP/1.1\r\n")
	for _, name := range claudeHeaderOrder {
		if h, ok := have[strings.ToLower(name)]; ok {
			writeLine(&b, name, h.value)
			delete(have, strings.ToLower(name))
		}
	}
	for _, h := range have {
		rest = append(rest, h.name)
	}
	sort.Strings(rest)
	for _, name := range rest {
		writeLine(&b, name, have[strings.ToLower(name)].value)
	}
	b.WriteString("\r\n")
	return b.Bytes(), nil
}

type headerLine struct{ name, value string }

func writeLine(b *bytes.Buffer, name, value string) {
	b.WriteString(name + ": " + value + "\r\n")
}

// decode undoes the codings the lane asked for, so a caller reads plain bytes as
// it would from net/http; a coding it did not ask for is left as it came.
func decode(resp *http.Response) {
	enc := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	var wrap func(io.Reader) (io.Reader, error)
	switch enc {
	case "gzip":
		wrap = func(r io.Reader) (io.Reader, error) { return gzip.NewReader(r) }
	case "deflate":
		wrap = inflate
	case "br":
		wrap = func(r io.Reader) (io.Reader, error) { return brotli.NewReader(r), nil }
	case "zstd":
		wrap = func(r io.Reader) (io.Reader, error) {
			z, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true), zstd.WithDecoderMaxWindow(claudeMaxZstdWindow))
			if err != nil {
				return nil, err
			}
			return z.IOReadCloser(), nil
		}
	default:
		return
	}
	resp.Header.Del("Content-Encoding")
	resp.Header.Del("Content-Length")
	resp.ContentLength = -1
	resp.Uncompressed = true
	resp.Body = &decodedBody{src: resp.Body, wrap: wrap}
}

// inflate reads a "deflate" answer. The coding is zlib-wrapped data, but some
// servers send the bare stream, so the two-byte zlib header decides which it is.
func inflate(r io.Reader) (io.Reader, error) {
	br := bufio.NewReader(r)
	if h, err := br.Peek(2); err == nil && h[0]&0x0f == 8 && (uint(h[0])<<8|uint(h[1]))%31 == 0 {
		return zlib.NewReader(br)
	}
	return flate.NewReader(br), nil
}

type decodedBody struct {
	src  io.ReadCloser
	wrap func(io.Reader) (io.Reader, error)
	// mu keeps Close from tearing down the decoder while a Read is inside it, as
	// the stream guard closes a body from another goroutine. It is held across the
	// read on purpose: Close ends that read first by closing src.
	mu  sync.Mutex
	r   io.Reader
	err error
}

func (d *decodedBody) Read(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.r == nil && d.err == nil {
		// A failed constructor may hand back a typed nil, which Close must not call.
		if r, err := d.wrap(d.src); err != nil {
			d.err = err
		} else {
			d.r = r
		}
	}
	if d.err != nil {
		return 0, d.err
	}
	return d.r.Read(p)
}

// Close also stops the decoder, which keeps goroutines until it is closed.
func (d *decodedBody) Close() error {
	err := d.src.Close()
	d.mu.Lock()
	defer d.mu.Unlock()
	if c, ok := d.r.(io.Closer); ok {
		_ = c.Close()
	}
	d.err = io.ErrClosedPipe
	return err
}

// CloseIdleConnections releases every kept connection.
func (t *claudeTransport) CloseIdleConnections() {
	if c, ok := t.other.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
	t.mu.Lock()
	idle := t.idle
	t.idle = map[string][]*claudeConn{}
	t.mu.Unlock()
	for _, list := range idle {
		closeAll(list)
	}
}

// WithResponseHeaderTimeout gives a provider's own header bound a pool of its own.
func (t *claudeTransport) WithResponseHeaderTimeout(d time.Duration) http.RoundTripper {
	return t.build(d)
}
