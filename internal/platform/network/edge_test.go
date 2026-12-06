package network

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// testAttempt is the budget the tests give one read: long enough for a loopback
// answer, short enough that a deliberate stall ends quickly.
const testAttempt = time.Second

// stallAttempt is the budget of a test whose server never answers.
const stallAttempt = 200 * time.Millisecond

// resetEdge leaves the package's claimed release at the build's own.
func resetEdge(t *testing.T) {
	t.Helper()
	edgeLive.Store(nil)
	t.Cleanup(func() { edgeLive.Store(nil) })
}

func feedOf(t *testing.T, body string, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != EdgeUserAgent() {
			t.Errorf("the feed was read as %q", r.Header.Get("User-Agent"))
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestEdgeUserAgentClaimsTheBuildRelease(t *testing.T) {
	resetEdge(t)
	want := "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36 Edg/158.0.4370.45"
	if got := EdgeUserAgent(); got != want {
		t.Fatalf("EdgeUserAgent() = %q", got)
	}
}

func TestRefreshEdgeTakesTheNewestStableWindowsBuild(t *testing.T) {
	resetEdge(t)
	srv := feedOf(t, `[
		{"Product":"Dev","Releases":[{"Platform":"Windows","Architecture":"x64","ProductVersion":"162.0.1000.0"}]},
		{"Product":"Beta","Releases":[{"Platform":"Windows","Architecture":"x64","ProductVersion":"161.0.2000.0"}]},
		{"Product":"Stable","Releases":[
			{"Platform":"Windows","Architecture":"x64","ProductVersion":"158.0.4370.45"},
			{"Platform":"Windows","Architecture":"x64","ProductVersion":"159.0.1000.0"},
			{"Platform":"Windows","Architecture":"arm64","ProductVersion":"160.0.3000.0"},
			{"Platform":"MacOS","Architecture":"x64","ProductVersion":"160.0.4000.0"}
		]}
	]`, http.StatusOK)

	from, to, err := readEdge(context.Background(), srv.Client(), srv.URL, testAttempt)
	if err != nil {
		t.Fatal(err)
	}
	if from != edgeFloor || to != "159.0.1000.0" {
		t.Fatalf("from %q to %q", from, to)
	}
	if ua := EdgeUserAgent(); !strings.HasSuffix(ua, "Chrome/159.0.0.0 Safari/537.36 Edg/159.0.1000.0") {
		t.Fatalf("EdgeUserAgent() = %q", ua)
	}
}

func TestAnOlderEdgeAnswerNeverLowersTheClaim(t *testing.T) {
	resetEdge(t)
	live := "159.0.1000.0"
	edgeLive.Store(&live)

	srv := feedOf(t, `[{"Product":"Stable","Releases":[
		{"Platform":"Windows","Architecture":"x64","ProductVersion":"100.0.0.0"}]}]`, http.StatusOK)
	from, to, err := readEdge(context.Background(), srv.Client(), srv.URL, testAttempt)
	if err != nil {
		t.Fatal(err)
	}
	if from != live || to != live {
		t.Fatalf("from %q to %q", from, to)
	}
}

func TestAnUnusableEdgeFeedKeepsTheLastClaim(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"server fail":   {http.StatusBadGateway, `[]`},
		"not json":      {http.StatusOK, `nope`},
		"empty":         {http.StatusOK, `[]`},
		"no stable":     {http.StatusOK, `[{"Product":"Beta","Releases":[{"Platform":"Windows","Architecture":"x64","ProductVersion":"161.0.1.0"}]}]`},
		"no windows":    {http.StatusOK, `[{"Product":"Stable","Releases":[{"Platform":"MacOS","Architecture":"x64","ProductVersion":"161.0.1.0"}]}]`},
		"three parts":   {http.StatusOK, `[{"Product":"Stable","Releases":[{"Platform":"Windows","Architecture":"x64","ProductVersion":"161.0.1"}]}]`},
		"not a version": {http.StatusOK, `[{"Product":"Stable","Releases":[{"Platform":"Windows","Architecture":"x64","ProductVersion":"latest"}]}]`},
	} {
		t.Run(name, func(t *testing.T) {
			resetEdge(t)
			srv := feedOf(t, tc.body, tc.status)
			from, to, err := readEdge(context.Background(), srv.Client(), srv.URL, testAttempt)
			if err == nil {
				t.Fatalf("%s: %q -> %q was accepted", name, from, to)
			}
			if from != edgeFloor || to != edgeFloor {
				t.Fatalf("%s: %q -> %q", name, from, to)
			}
		})
	}
}

// A feed that is cut off mid-body is a read failure, and says so; only a body
// past the cap is called too large.
func TestAnEdgeFeedCutOffMidBodyIsNotCalledTooLarge(t *testing.T) {
	resetEdge(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "4096")
		_, _ = w.Write([]byte(`[{"Product":`))
	}))
	t.Cleanup(srv.Close)
	_, _, err := readEdge(context.Background(), srv.Client(), srv.URL, testAttempt)
	if err == nil || strings.Contains(err.Error(), "too large") {
		t.Fatalf("error %v, want a read failure", err)
	}

	big := feedOf(t, strings.Repeat("x", edgeMaxBytes+10), http.StatusOK)
	_, _, err = readEdge(context.Background(), big.Client(), big.URL, testAttempt)
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("error %v, want too large", err)
	}
}

// A read that never got an answer is asked once more, so a slow moment on the
// way to the feed costs one attempt instead of the claim.
func TestAStalledEdgeFeedIsAskedOnceMore(t *testing.T) {
	resetEdge(t)
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if asked.Add(1) == 1 {
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte(`[{"Product":"Stable","Releases":[{"Platform":"Windows","Architecture":"x64","ProductVersion":"159.0.1000.0"}]}]`))
	}))
	t.Cleanup(srv.Close)

	from, to, err := readEdge(context.Background(), srv.Client(), srv.URL, stallAttempt)
	if err != nil {
		t.Fatal(err)
	}
	if from != edgeFloor || to != "159.0.1000.0" {
		t.Fatalf("from %q to %q", from, to)
	}
	if n := asked.Load(); n != 2 {
		t.Fatalf("asked %d times, want 2", n)
	}
}

// Only an attempt that got no answer is repeated: a status, a body that does
// not parse, a caller that gave up and a second stall all end the read.
func TestAnEdgeFeedErrorIsNotAskedAgain(t *testing.T) {
	stall := func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	for name, tc := range map[string]struct {
		handler   http.HandlerFunc
		cancel    time.Duration
		attempt   time.Duration
		wantAsked int32
		wantCause error
	}{
		"server fail": {
			handler:   func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) },
			attempt:   testAttempt,
			wantAsked: 1,
		},
		"not json": {
			handler:   func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("nope")) },
			attempt:   testAttempt,
			wantAsked: 1,
		},
		"caller gave up": {
			handler:   stall,
			cancel:    100 * time.Millisecond,
			attempt:   testAttempt,
			wantAsked: 1,
			wantCause: context.Canceled,
		},
		"stalled twice": {
			handler:   stall,
			attempt:   stallAttempt,
			wantAsked: 2,
			wantCause: context.DeadlineExceeded,
		},
	} {
		t.Run(name, func(t *testing.T) {
			resetEdge(t)
			var asked atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked.Add(1)
				tc.handler(w, r)
			}))
			t.Cleanup(srv.Close)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancel > 0 {
				time.AfterFunc(tc.cancel, cancel)
			}
			from, to, err := readEdge(ctx, srv.Client(), srv.URL, tc.attempt)
			if err == nil {
				t.Fatalf("%s: the read was accepted", name)
			}
			if tc.wantCause != nil && !errors.Is(err, tc.wantCause) {
				t.Fatalf("%s: %v, want %v", name, err, tc.wantCause)
			}
			if n := asked.Load(); n != tc.wantAsked {
				t.Fatalf("%s: asked %d times, want %d", name, n, tc.wantAsked)
			}
			if from != edgeFloor || to != edgeFloor {
				t.Fatalf("%s: %q -> %q", name, from, to)
			}
		})
	}
}
