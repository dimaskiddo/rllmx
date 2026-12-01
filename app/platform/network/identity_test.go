package network

import (
	"context"
	"io"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// loopbackClient is a guarded client the test server answers.
func loopbackClient(t *testing.T) *nethttp.Client {
	t.Helper()
	allow, err := ParseAllow("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	return NewClient(Options{ConnectTimeout: 2 * time.Second, Allow: allow})
}

// uaServer answers 200 and reports the User-Agent it was sent.
func uaServer(t *testing.T) (*httptest.Server, *string) {
	t.Helper()
	var seen string
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		seen = r.Header.Get("User-Agent")
		_, _ = io.WriteString(w, "{}")
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func sendGet(t *testing.T, c *nethttp.Client, url string, header map[string]string) *nethttp.Request {
	t.Helper()
	req, err := nethttp.NewRequestWithContext(context.Background(), nethttp.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return req
}

// Every guarded client leaves a request that names nothing as the browser, and
// leaves the caller's request as it was.
func TestAnUnnamedRequestLeavesAsTheBrowser(t *testing.T) {
	srv, seen := uaServer(t)
	req := sendGet(t, loopbackClient(t), srv.URL, nil)
	if *seen != EdgeUserAgent() {
		t.Fatalf("the request carried %q", *seen)
	}
	if got := req.Header.Get("User-Agent"); got != "" {
		t.Fatalf("the caller's request was modified: %q", got)
	}
}

func TestACallerNamedUserAgentIsKept(t *testing.T) {
	srv, seen := uaServer(t)
	sendGet(t, loopbackClient(t), srv.URL, map[string]string{"User-Agent": "MyTool/1.0"})
	if *seen != "MyTool/1.0" {
		t.Fatalf("the request carried %q", *seen)
	}
}

// A request that already names a client is never given the browser value
// beside it, because two identities in one request contradict each other.
// A key held with an empty value asks for no user agent: Go leaves the header
// out, and the guarded transport must not put the browser one back.
func TestAnEmptyUserAgentIsRespected(t *testing.T) {
	srv, seen := uaServer(t)
	sendGet(t, loopbackClient(t), srv.URL, map[string]string{"User-Agent": ""})
	if *seen != "" {
		t.Fatalf("the request carried %q", *seen)
	}
}

func TestAClientIdentityIsNeverMixedWithTheBrowser(t *testing.T) {
	for _, name := range []string{"Originator", "X-App", "X-Client", "X-Grok-Client-Identifier"} {
		srv, seen := uaServer(t)
		sendGet(t, loopbackClient(t), srv.URL, map[string]string{name: "codex_cli_rs"})
		if *seen == EdgeUserAgent() {
			t.Fatalf("%s: the browser identity was added beside a client identity", name)
		}
	}
}

func TestTheWrappedTransportIsReachable(t *testing.T) {
	c := loopbackClient(t)
	named, ok := c.Transport.(namedTransport)
	if !ok {
		t.Fatalf("the transport is %T", c.Transport)
	}
	if _, ok := named.Unwrap().(*nethttp.Transport); !ok {
		t.Fatalf("the guarded transport is %T", named.Unwrap())
	}
}

func TestTheNamedTransportKeepsTheProvidersHeaderBound(t *testing.T) {
	c := loopbackClient(t)
	named, ok := c.Transport.(namedTransport)
	if !ok {
		t.Fatalf("the transport is %T", c.Transport)
	}
	bounded, ok := named.WithResponseHeaderTimeout(time.Second).(namedTransport)
	if !ok {
		t.Fatal("a bounded copy lost the naming transport")
	}
	if inner, ok := bounded.next.(*nethttp.Transport); !ok || inner.ResponseHeaderTimeout != time.Second {
		t.Fatalf("the guarded transport is %T", bounded.next)
	}
}

// The wrapper hands a provider's own header bound through without mutating the
// shared transport, which is what executor.Default asks of every client.
func TestAHeaderBoundReachesTheTransportUnderneath(t *testing.T) {
	shared := &nethttp.Transport{}
	wrapped := namedTransport{next: shared}
	bound, ok := wrapped.WithResponseHeaderTimeout(3 * time.Second).(namedTransport)
	if !ok {
		t.Fatal("the bound is not a named transport")
	}
	if got := bound.next.(*nethttp.Transport).ResponseHeaderTimeout; got != 3*time.Second {
		t.Fatalf("the copy took %v", got)
	}
	if shared.ResponseHeaderTimeout != 0 {
		t.Fatal("the shared transport was mutated")
	}
}

func TestHeaderNameAcceptsLettersDigitsAndDashesOnly(t *testing.T) {
	for _, ok := range []string{"X-Api-Key", "x", "A1-b2", strings.Repeat("a", 128)} {
		if !HeaderName(ok) {
			t.Errorf("%q was refused", ok)
		}
	}
	for _, bad := range []string{"", "a b", "a:b", "a_b", "é", "a\nb", "a\x00", strings.Repeat("a", 129)} {
		if HeaderName(bad) {
			t.Errorf("%q was accepted", bad)
		}
	}
}
