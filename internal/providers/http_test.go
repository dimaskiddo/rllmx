package providers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/config"
	"github.com/dimaskiddo/rllmx/internal/gateway/skill"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/store/data"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/store"
)

// The start line names the two automatic hosts and nothing else of their
// addresses: a path can carry a token.
func TestTheStartupLineNamesOnlyTheSidecarHosts(t *testing.T) {
	cfg := &settings.Config{
		Saver: &settings.Saver{HeadroomURL: "http://sidecar.internal:8787/compress?token=s3cret"},
		Media: &settings.Media{SearxngURL: "http://localhost:8888/search"},
	}
	if got := sidecarHosts(cfg); got != "headroom=sidecar.internal,searxng=localhost" {
		t.Fatalf("sidecarHosts = %q", got)
	}
	if got := sidecarHosts(&settings.Config{}); got != "" {
		t.Fatalf("an empty configuration named %q", got)
	}
}

func TestAFailedSecretReadIsRetriedAndLoggedOnce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, jwtFile)
	if err := os.WriteFile(path, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logged []string
	get := fileSecret(dir, func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) })

	for range 3 {
		if got := get(); got != nil {
			t.Fatalf("a short file gave a secret: %q", got)
		}
	}
	if len(logged) != 1 {
		t.Fatalf("logged %d times, want once: %v", len(logged), logged)
	}

	good := strings.Repeat("a", 40)
	if err := os.WriteFile(path, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := string(get()); got != good {
		t.Fatalf("the failure was kept: got %q", got)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("b", 40)), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := string(get()); got != good {
		t.Fatal("a read secret changed while the process ran")
	}
}

// newApp builds the wiring over a test configuration; an empty one reads the
// resolved configuration, which answers every setting with its default.
func newApp(cfg *settings.Config) *App {
	if cfg == nil {
		cfg = config.Current()
	}
	return New(context.Background(), cfg, &tests.Log{}, "t")
}

func buildHTTPFor(t *testing.T, cfg *settings.Config) (*HTTP, error) {
	t.Helper()
	return NewHTTP(newApp(cfg))
}

func TestNewHTTPBuildsTheSettingsAndTheGuardTogether(t *testing.T) {
	values := tests.ServerValues()
	values["http.guard.trusted_proxies"] = "10.0.0.0/8"
	h, err := buildHTTPFor(t, tests.Config{Values: values}.Settings())
	if err != nil {
		t.Fatal(err)
	}
	if h.Settings == nil || h.Guard == nil {
		t.Fatalf("server = %#v", h)
	}
	if h.Settings.Port != 20128 || !h.Settings.TrustLoopback {
		t.Fatalf("settings = %+v", h.Settings)
	}
	if h.Stream == nil || h.Stream.UsageWait.Seconds() != 3 || h.Stream.Stall.Seconds() != 360 || h.Stream.FirstChunk.Seconds() != 200 {
		t.Fatalf("stream = %+v", h.Stream)
	}
	if h.Registry == nil {
		t.Fatal("the provider registry is not wired: the routes would reach a nil registry")
	}
	if _, found := h.Registry.ByID("anthropic"); !found {
		t.Fatal("the registry is empty")
	}
	if h.Capabilities == nil || !h.Capabilities.For("anthropic", "claude-opus-5").Reasoning {
		t.Fatal("the capability tables are not wired, or do not resolve a seed model")
	}
}

func TestNewHTTPBelievesTheConfiguredProxies(t *testing.T) {
	values := tests.ServerValues()
	values["http.guard.trusted_proxies"] = "10.0.0.0/8"
	h, err := buildHTTPFor(t, tests.Config{Values: values}.Settings())
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.1.2.3:5000"
	req.Header.Set("X-Forwarded-Proto", "https")
	if !h.Trust.SecureRequest(req) {
		t.Fatal("a configured proxy is not believed: SERVER_TRUSTED_PROXIES is still inert")
	}
}

// A trailing-slash or cleaned-path redirect is answered before the middleware
// runs, so it would carry no security headers and never meet the guard.
func TestTheEngineNeverRedirectsBeforeTheGuard(t *testing.T) {
	h, err := buildHTTPFor(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	if h.Engine.RedirectTrailingSlash || h.Engine.RedirectFixedPath {
		t.Fatalf("redirects on: trailing slash %v, fixed path %v", h.Engine.RedirectTrailingSlash, h.Engine.RedirectFixedPath)
	}
}

func TestNewHTTPBuildsOverTheResolvedConfiguration(t *testing.T) {
	if h, err := buildHTTPFor(t, nil); err != nil || h == nil {
		t.Fatalf("server %#v error %v", h, err)
	}
}

// The listener is first in this set; bootstrap.Build moves it last so the
// reverse start order in Run stops it first.
func TestRunnersStartWithTheServerAndEndWithItsPasses(t *testing.T) {
	app := newApp(tests.Config{Values: tests.ServerValues()}.Settings())
	h, err := NewHTTP(app)
	if err != nil {
		t.Fatal(err)
	}
	app.SetHTTP(h)
	runners := h.Runners(app)
	if len(runners) != 8 {
		t.Fatalf("runners = %d, want the listener and seven background passes", len(runners))
	}
	if _, ok := runners[0].(*server.HTTP); !ok {
		t.Fatalf("the first runner is %T, not the listener", runners[0])
	}
	if _, ok := runners[1].(*oauthRunner); !ok {
		t.Fatalf("the login runner is missing: %T", runners[1])
	}
	if shutdowner, ok := runners[1].(Shutdowner); ok {
		if err := shutdowner.Shutdown(); err != nil {
			t.Fatalf("shutdown: %v", err)
		}
	}
	if _, ok := runners[2].(*quotaPingRunner); !ok {
		t.Fatalf("the quota ping runner is missing: %T", runners[2])
	}
	if _, ok := runners[3].(*probeRunner); !ok {
		t.Fatalf("the probe runner is missing: %T", runners[3])
	}
	if _, ok := runners[4].(*catalogRunner); !ok {
		t.Fatalf("the catalog runner is missing: %T", runners[4])
	}
	if _, ok := runners[5].(*declaredRunner); !ok {
		t.Fatalf("the custom-capability runner is missing: %T", runners[5])
	}
	if _, ok := runners[6].(*skillStartRunner); !ok {
		t.Fatalf("the skills settings cleanup is missing: %T", runners[6])
	}
	if _, ok := runners[7].(*breakerRunner); !ok {
		t.Fatalf("the breaker check is missing: %T", runners[7])
	}
}

func TestTheTraceRunnerIsLeftOutWhileTracingIsOff(t *testing.T) {
	app := newApp(nil)
	h, err := NewHTTP(app)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range h.Runners(app) {
		if _, ok := r.(*traceRunner); ok {
			t.Fatal("a trace runner was built with tracing off")
		}
	}
}

func oauthRunnerOver(t *testing.T, enabled bool, gate *data.Gate) *oauthRunner {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	return &oauthRunner{
		listeners: &oauth.Listeners{Host: "127.0.0.1", Sessions: oauth.NewSessions()},
		refresher: &oauth.Refresher{Store: func() oauth.Store { return nil }, Now: time.Now,
			Wait: func(ctx context.Context, _ time.Duration) error { return ctx.Err() }},
		gate: gate, enabled: enabled, ctx: ctx, cancel: cancel,
	}
}

func TestTheBackgroundRenewalIsOffWhenSwitchedOff(t *testing.T) {
	r := oauthRunnerOver(t, false, data.NewGate())
	done := make(chan error, 1)
	go func() { done <- r.Run() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a switched-off renewal kept the runner busy")
	}
}

func TestTheBackgroundRenewalWaitsForTheDataGateAndStopsOnShutdown(t *testing.T) {
	gate := data.NewGate()
	r := oauthRunnerOver(t, true, gate)
	done := make(chan error, 1)
	go func() { done <- r.Run() }()
	select {
	case <-done:
		t.Fatal("the renewal started before the stores were open")
	case <-time.After(100 * time.Millisecond):
	}
	if err := r.Shutdown(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown did not stop the renewal")
	}
}

func TestAFailedDataStartEndsTheBackgroundRenewal(t *testing.T) {
	gate := data.NewGate()
	r := oauthRunnerOver(t, true, gate)
	done := make(chan error, 1)
	go func() { done <- r.Run() }()
	gate.Fail()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a failed start left the renewal waiting")
	}
}

// The password form is hidden only when a single sign-on can finish. The row is
// stored through the repository, the way both the settings API and auth:mode
// write it, and the authenticator reads it back, so this pins the wiring the
// unit tests of oidc and saml cannot see.
func TestAnUnusableSSOKeepsThePasswordForm(t *testing.T) {
	cases := map[string]struct {
		row  map[string]string
		want struct{ password, oidc bool }
	}{
		"oidc complete": {
			map[string]string{"authMode": `"oidc"`, "oidcIssuerUrl": `"https://idp.example.com"`, "oidcClientId": `"cid"`, "oidcClientSecret": `"s3cret"`},
			struct{ password, oidc bool }{false, true},
		},
		"oidc issuer with a path": {
			map[string]string{"authMode": `"oidc"`, "oidcIssuerUrl": `"https://idp.example.com/tenant"`, "oidcClientId": `"cid"`, "oidcClientSecret": `"s3cret"`},
			struct{ password, oidc bool }{true, false},
		},
		"oidc without a secret": {
			map[string]string{"authMode": `"oidc"`, "oidcIssuerUrl": `"https://idp.example.com"`, "oidcClientId": `"cid"`},
			struct{ password, oidc bool }{true, false},
		},
	}
	for name, c := range cases {
		s := store.Migrated(t)
		if err := s.Store.Settings().Patch(context.Background(), c.row); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		a := newAuthenticator(newApp(nil), tests.Config{Values: map[string]any{"auth.api_key_secret": "k"}}.Settings(),
			func() *repository.Store { return s.Store }, func() []byte { return []byte("0123456789abcdef0123456789abcdef") },
			server.NewTrust(nil))
		got := a.Mode(context.Background())
		if got.Password != c.want.password || got.OIDC != c.want.oidc {
			t.Errorf("%s: password %t oidc %t, want password %t oidc %t", name, got.Password, got.OIDC, c.want.password, c.want.oidc)
		}
	}
}

// A renewal pass that is mid-flight when shutdown begins is waited for, so the
// store is not closed under it.
func TestShutdownWaitsForARenewalThatIsStillRunning(t *testing.T) {
	gate := data.NewGate()
	gate.Open()
	release, entered := make(chan struct{}), make(chan struct{})
	var finished atomic.Bool
	r := oauthRunnerOver(t, true, gate)
	r.refresher.Wait = func(context.Context, time.Duration) error {
		close(entered)
		<-release
		finished.Store(true)
		return errors.New("stop")
	}
	go func() { _ = r.Run() }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the renewal never started")
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		close(release)
	}()
	if err := r.Shutdown(); err != nil {
		t.Fatal(err)
	}
	if !finished.Load() {
		t.Fatal("Shutdown returned while the renewal was running")
	}
}

func TestTheStartPassWaitsForAStudioWriteInFlight(t *testing.T) {
	st := store.Migrated(t)
	reg := skill.NewRegistry(t.TempDir(), skill.Builtin())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := &skillStartRunner{reg: reg, ctx: ctx, cancel: cancel}

	reg.Lock()
	done := make(chan struct{})
	go func() {
		r.pass(st.Store)
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("the start pass ran while a Studio write held the lock")
	case <-time.After(100 * time.Millisecond):
	}
	reg.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the start pass never ran after the lock was released")
	}
}
