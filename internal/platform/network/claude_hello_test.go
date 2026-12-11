package network

import (
	"slices"
	"strings"
	"testing"
	"time"

	utls "github.com/refraction-networking/utls"
)

// The extension order, groups, suites and ALPN of Claude Code's own hello. The
// reference states them; the test reads the first TLS record this client sends
// and holds the hello to them.
// claudeExtensionOrderAsStated is the order the reference lists by name: server
// name, extended master secret, renegotiation info, supported groups, point
// formats, session ticket, ALPN, status request, signature algorithms, signed
// certificate timestamp, key share, PSK modes, supported versions.
var claudeExtensionOrderAsStated = []uint16{0, 23, 65281, 10, 11, 35, 16, 5, 13, 18, 51, 45, 43}

var claudeSuites = []uint16{
	0x1301, 0x1302, 0x1303,
	0xc02b, 0xc02f, 0xc02c, 0xc030, 0xcca9, 0xcca8,
	0xc009, 0xc013, 0xc00a, 0xc014,
	0x009c, 0x009d, 0x002f, 0x0035,
}

func claudeHello(t *testing.T) hello {
	t.Helper()
	return captureHello(t, func(addr string) {
		c := officialLane(NewProfiled(loopbackOptions(t, "localhost"), ProfileClaudeCode))
		c.Timeout = 3 * time.Second
		_, _ = c.Get("https://localhost:" + addr[strings.LastIndex(addr, ":")+1:])
	})
}

func TestTheClaudeCodeHelloIsTheOneTheReferenceCaptured(t *testing.T) {
	h := claudeHello(t)
	if !slices.Equal(h.extensions, claudeExtensionOrderAsStated) {
		t.Errorf("extensions %v, want %v", h.extensions, claudeExtensionOrderAsStated)
	}
	if !slices.Equal(h.suites, claudeSuites) {
		t.Errorf("suites %x, want %x", h.suites, claudeSuites)
	}
	if !slices.Equal(h.groups, []uint16{0x11ec, 0x001d, 0x0017, 0x0018}) {
		t.Errorf("groups %x, want X25519MLKEM768, X25519, P-256, P-384", h.groups)
	}
	if !slices.Equal(h.alpn, []string{"http/1.1"}) {
		t.Errorf("ALPN %v, want only http/1.1", h.alpn)
	}
	if h.hasGrease() || slices.ContainsFunc(h.suites, grease) || slices.ContainsFunc(h.extensions, grease) || slices.ContainsFunc(h.groups, grease) {
		t.Errorf("a GREASE value: %+v", h)
	}
	if slices.Contains(h.extensions, 41) {
		t.Error("a pre-shared key extension on a first connection")
	}
	if !slices.Contains(h.extensions, 35) {
		t.Error("no session ticket extension")
	}
}

func TestTheClaudeCodeHelloDoesNotChangeBetweenConnections(t *testing.T) {
	a, b := claudeHello(t), claudeHello(t)
	if !slices.Equal(a.extensions, b.extensions) || !slices.Equal(a.suites, b.suites) || !slices.Equal(a.groups, b.groups) {
		t.Fatalf("the hello is not deterministic:\n%+v\n%+v", a, b)
	}
}

func TestTheClaudeCodeHelloIsNotTheChromeOne(t *testing.T) {
	chrome := captureHello(t, func(addr string) {
		c := NewProfiled(loopbackOptions(t, "localhost"), ProfileChromeAuto)
		c.Timeout = 3 * time.Second
		_, _ = c.Get("https://localhost:" + addr[strings.LastIndex(addr, ":")+1:])
	})
	if h := claudeHello(t); slices.Equal(h.suites, chrome.suites) || slices.Equal(h.alpn, chrome.alpn) {
		t.Fatalf("the Claude Code profile presents Chrome's hello: %+v", h)
	}
}

// uTLS writes key shares into the extensions of the spec it is given, so two
// connections must never be handed the same extension values.
func TestEveryConnectionGetsASpecOfItsOwn(t *testing.T) {
	a, b := claudeCodeSpec(), claudeCodeSpec()
	if a == b || len(a.Extensions) != len(b.Extensions) {
		t.Fatal("two connections share one spec")
	}
	// Zero-size extensions share one address in Go, so only the ones that hold
	// state can be told apart: the key shares are the ones uTLS writes into.
	for i := range a.Extensions {
		if ka, ok := a.Extensions[i].(*utls.KeyShareExtension); ok {
			if kb := b.Extensions[i].(*utls.KeyShareExtension); ka == kb || &ka.KeyShares[0] == &kb.KeyShares[0] {
				t.Fatal("the key shares are shared between two connections")
			}
		}
	}
}
