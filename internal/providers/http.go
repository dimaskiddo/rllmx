package providers

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/access/captcha"
	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/access/oidc"
	"github.com/dimaskiddo/rllmx/internal/access/quota"
	"github.com/dimaskiddo/rllmx/internal/access/saml"
	"github.com/dimaskiddo/rllmx/internal/access/sso"
	"github.com/dimaskiddo/rllmx/internal/gateway/combo"
	"github.com/dimaskiddo/rllmx/internal/gateway/guardrail"
	"github.com/dimaskiddo/rllmx/internal/gateway/health"
	"github.com/dimaskiddo/rllmx/internal/gateway/metrics"
	"github.com/dimaskiddo/rllmx/internal/gateway/skill"
	"github.com/dimaskiddo/rllmx/internal/llm/catalog"
	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/freebuff"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/github"
	llmquota "github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/llm/zed"
	"github.com/dimaskiddo/rllmx/internal/platform/file"
	"github.com/dimaskiddo/rllmx/internal/platform/network"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/internal/platform/trace"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/server/handler"
	"github.com/dimaskiddo/rllmx/internal/server/middleware"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// jwtFile holds the generated session secret when JWT_SECRET is unset.
const jwtFile = "jwt-secret"

// HTTP is what the binding holds: the checked settings, the one guard whose
// table every route is declared through, which peers are believed as proxies,
// and the authenticator the guard asks who is calling.
type HTTP struct {
	// Engine is the router every route is declared on.
	Engine   *gin.Engine
	Settings *settings.Server
	Guard    *server.Guard
	Trust    server.Trust
	Auth     *auth.Authenticator
	// SSO is the guarded identity-provider client and the sign-in store.
	SSO *sso.Client
	// Limits is every key's budget, read from the store and cached; the key API
	// writes it and the pipelines check it.
	Limits *quota.Limits
	// Rates is every key's admission limits and Gate holds the lines and counters
	// they act on; both are per process.
	Rates *quota.Rates
	Gate  *quota.Gate
	// Registry is the provider registry, validated at the bind: a bad data file
	// stops the start.
	Registry *upstream.Registry
	// Checker asks a provider whether a key works. It dials through the guard.
	Checker *handler.Checker
	// Capabilities resolves what a model can do, validated at the bind.
	Capabilities *upstream.Capabilities
	// Health is the per-provider breaker and latency table the pipeline feeds.
	Health *health.Tracker
	// Stream holds the timers every streamed answer runs under.
	Stream *settings.Stream
	// Upstream is the outbound network setting: connect timeout and allow list.
	Upstream *settings.Upstream
	// Browser is the clients of each browser profile, built once: the chat
	// executor and the media pipeline share them, so a lane that declares a
	// profile is served by one pool whichever pipeline it reaches.
	Browser map[network.Profile]executor.Browser
	// Media is the checked MEDIA_* configuration.
	Media *settings.Media
	// Saver is the checked SAVER_* configuration.
	Saver *settings.Saver
	// Unchecked is the checked GUARDRAIL_* configuration: where a request may go
	// unchecked.
	Unchecked *settings.Guardrail
	// Guardrails caches the compiled guardrail policy for the pipeline and the
	// dashboard's dry run.
	Guardrails *guardrail.Engine
	// OAuth runs account logins. Its listeners stop with the server.
	OAuth *oauth.Service
	// Refresher renews the tokens of logged-in accounts.
	Refresher *oauth.Refresher
	// Minter makes the Copilot token of a GitHub account.
	Minter *github.Minter
	// Google finds a Cloud Code project and trades a Vertex key for a token.
	Google *Google
	// Zed exchanges a Zed account's token for a hosted one and reads its catalog.
	Zed *zed.Client
	// Freebuff claims the session its backend binds an account to.
	Freebuff *freebuff.Sessions
	// OAuthSettings is the checked OAUTH_* configuration.
	OAuthSettings *settings.OAuth
	// Captcha verifies the challenge a remote sign-in passes. nil asks none.
	Captcha *captcha.Verifier
	// CaptchaKey is the public site key the sign-in page renders the widget with.
	CaptchaKey string
	// Metrics is the checked METRICS_* configuration.
	Metrics *settings.Metrics
	// Trace is the checked TRACE_* configuration, and Tracer the tracer it
	// built; nil when tracing is off.
	Trace  *settings.Trace
	Tracer *trace.Tracer
	// Heartbeat is the checked UPTIME_HEARTBEAT_* configuration; nil while no
	// push monitor is configured.
	Heartbeat *settings.Heartbeat
	// Meter holds the counters GET /metrics serves. Every finished request
	// records into it through the usage sink.
	Meter *metrics.Registry
	// Agents holds the agent CLI fingerprints every channel carries, refreshed
	// from the registry on the scheduler.
	Agents *upstream.Agents
	// Pipe builds the request pipeline on first use; the probe runner shares
	// it, so one pipeline holds the rotation and the caches.
	Pipe *PipelineSource
	// Probes probes a connection's models in the background and answers the
	// dashboard's explicit tests.
	Probes *ProbeSource
	// Prices prices a request and ranks a suggestion; one table, two readers.
	Prices *PriceSource
	// Snapshot is the one view of aliases, nodes and combos; a catalog write
	// invalidates it, so the next request routes the change.
	Snapshot *SnapshotSource
	// Rotation is each combo's round-robin position and Sticky its last smart
	// choice; a combo write resets both.
	Rotation *combo.Rotation
	Sticky   *combo.Sticky
	// Grace holds the members that timed out before their first token.
	Grace *combo.Grace
	// Inflight counts the requests running now, for the usage feed.
	Inflight *health.Inflight
	// Quota answers what is left of each connection's plan, for the dashboard.
	Quota *llmquota.Reader
	// CatalogSync writes and installs the synced model catalog.
	CatalogSync *CatalogSync
	// Skills is the one registry of installed skills: the request pipeline reads
	// it and the dashboard writes it, so a change made there is seen by the next
	// request.
	Skills *skill.Registry

	// guard is the live-catalog guard CatalogGuard builds on first use.
	guardOnce sync.Once
	guard     *catalog.Guard
}

// ResetCombo forgets a combo's rotation and sticky choice, for a combo whose
// members or name just changed.
func (h *HTTP) ResetCombo(names ...string) {
	for _, n := range names {
		h.Rotation.Reset(n)
		h.Sticky.Drop(n)
		h.Grace.Drop(n)
	}
}

// ResetComboState forgets every combo's rotation and every session's choice, for
// a settings write that changes how combos rotate or choose.
func (h *HTTP) ResetComboState() {
	h.Rotation.ResetAll()
	h.Sticky.DropAll()
	h.Grace.DropAll()
}

// NewHTTP wires the engine, the guard and the authenticator from the resolved
// settings. The store opens later, in the data runner, so what needs it takes a
// closure.
func NewHTTP(app *App) (*HTTP, error) {
	cfg := app.Config
	s := cfg.Server
	var logf func(string, ...any)
	if l := app.Log; l != nil {
		logf = l.Warnf
	}
	secret, err := sessionSecretSource(cfg, logf)
	if err != nil {
		return nil, err
	}
	upstreamCfg := cfg.Upstream
	registry, capabilities, err := loadUpstreamData()
	if err != nil {
		return nil, err
	}
	db := func() *repository.Store { return app.Data().Runner.Store() }
	trust := server.NewTrust(s.TrustedProxies)
	adminName := auth.AdminName(cfg.Auth.AdminUsername)
	if _, _, err := auth.CleanUser(adminName, ""); err != nil {
		return nil, fmt.Errorf("providers: AUTH_ADMIN_USERNAME: %w", err)
	}
	a := newAuthenticator(app, cfg, db, secret, trust)
	login, refresher, minter, google, hosted, freebuff := newLogin(app, registry, cfg.OAuth, upstreamCfg)
	pipe := NewPipelineSource(app)
	h := &HTTP{
		Pipe:          pipe,
		Probes:        NewProbeSource(app, pipe),
		Prices:        NewPriceSource(app),
		Snapshot:      NewSnapshotSource(app),
		Rotation:      combo.NewRotation(),
		Sticky:        combo.NewSticky(),
		Grace:         combo.NewGrace(),
		Settings:      s,
		Guard:         server.NewGuard(a, s.TrustLoopback),
		Trust:         trust,
		Auth:          a,
		Limits:        quota.NewLimits(db, time.Now),
		Rates:         quota.NewRates(db, time.Now),
		Gate:          quota.NewGate(quota.GateConfig{IPRPM: cfg.Auth.IPRateRPM, IPConcurrency: cfg.Auth.IPConcurrency}, time.Now),
		SSO:           sso.NewClient(upstreamCfg.Allow),
		Registry:      registry,
		Checker:       handler.NewChecker(upstreamCfg.Allow),
		Capabilities:  capabilities,
		Health:        health.NewTracker(time.Now),
		Inflight:      health.NewInflight(time.Now),
		Stream:        cfg.Stream,
		Upstream:      upstreamCfg,
		Browser:       browserClients(upstreamCfg),
		Media:         cfg.Media,
		Saver:         cfg.Saver,
		Unchecked:     cfg.Guard,
		Guardrails:    &guardrail.Engine{},
		OAuth:         login,
		Refresher:     refresher,
		Minter:        minter,
		Google:        google,
		Zed:           hosted,
		Freebuff:      freebuff,
		Agents:        upstream.NewAgents(upstreamCfg.ClaudeCLIVersion),
		OAuthSettings: cfg.OAuth,
		Metrics:       cfg.Metrics,
		Trace:         cfg.Trace,
		Heartbeat:     cfg.Heartbeat,
		Meter:         metrics.New(time.Now),
	}
	if h.Tracer, err = newTracer(cfg.Trace, upstreamCfg, app.Log); err != nil {
		return nil, err
	}
	if app.Log != nil {
		if hosts := sidecarHosts(cfg); hosts != "" {
			app.Log.Infof("startup sidecar_hosts=%s", hosts)
		}
	}
	wireCaptcha(h, cfg.Captcha, upstreamCfg)
	h.Quota = newQuotaReader(app, h, app.Cache())
	if err := wireCatalogSync(h, app, cfg); err != nil {
		return nil, err
	}
	challenge := ""
	if h.Captcha != nil {
		challenge = h.Captcha.Provider
	}
	gin.SetMode(gin.ReleaseMode)
	h.Engine = gin.New()
	// A redirect for a trailing slash or a cleaned path is decided before any
	// middleware runs, so it would skip the guard, the headers and the log.
	h.Engine.RedirectTrailingSlash = false
	h.Engine.RedirectFixedPath = false
	middleware.Stack(h.Engine, middleware.Options{
		Guard:       h.Guard,
		Trust:       h.Trust,
		Log:         app.Log,
		MaxBody:     int64(s.MaxBodyMB) << 20,
		LoginPolicy: middleware.LoginPolicy(challenge),
		Admission:   middleware.Admission(h.Gate, h.Rates, h.Trust, h.Meter),
	})
	return h, nil
}

// sidecarHosts names the hosts permitted automatically for their own calls: the
// configured Headroom and SearXNG addresses. Only the host is named, because a
// URL may carry a path token.
func sidecarHosts(cfg *settings.Config) string {
	var parts []string
	if cfg.Saver != nil {
		if host := urlHost(cfg.Saver.HeadroomURL); host != "" {
			parts = append(parts, "headroom="+host)
		}
	}
	if cfg.Media != nil {
		if host := urlHost(cfg.Media.SearxngURL); host != "" {
			parts = append(parts, "searxng="+host)
		}
	}
	if cfg.Heartbeat != nil {
		if host := urlHost(cfg.Heartbeat.URL); host != "" {
			parts = append(parts, "heartbeat="+host)
		}
	}
	return strings.Join(parts, ",")
}

// loadUpstreamData reads the provider registry and the capability tables built
// from it.
func loadUpstreamData() (*upstream.Registry, *upstream.Capabilities, error) {
	registry, err := upstream.Default()
	if err != nil {
		return nil, nil, err
	}
	capabilities, err := upstream.LoadCapabilities(registry)
	if err != nil {
		return nil, nil, err
	}
	return registry, capabilities, nil
}

// wireCaptcha gives the server its sign-in verifier when one is configured.
func wireCaptcha(h *HTTP, c *settings.Captcha, up *settings.Upstream) {
	if !c.Enabled() {
		return
	}
	h.CaptchaKey = c.SiteKey
	h.Captcha = captcha.New(c.Provider, c.Secret, network.NewClient(network.Options{
		ConnectTimeout: up.ConnectTimeout, MaxRedirects: -1, BodyCap: 64 << 10,
	}))
}

// newAuthenticator builds the dashboard and API-key authenticator, with the
// checks that say whether a single sign-on setting is usable.
func newAuthenticator(app *App, cfg *settings.Config, db func() *repository.Store, secret func() []byte, trust server.Trust) *auth.Authenticator {
	keys := auth.Keys{DB: db, Cache: app.Cache(), Codec: identity.NewKeys(cfg.Auth.APIKeySecret)}
	a := auth.NewAuthenticator(
		auth.NewStore(db),
		&keys,
		auth.Bcrypt{},
		cfg.Auth.InitialPassword,
		secret,
		cfg.Server.TrustLoopback,
		cfg.Auth.CookieSecure,
	)
	a.OIDCUsable = func(issuer, clientID, secret string) bool {
		return oidc.Settings{Issuer: issuer, ClientID: clientID, ClientSecret: secret}.Usable()
	}
	a.SAMLUsable = func(entryPoint, cert, idpEntity string) bool {
		return saml.Settings{EntryPoint: entryPoint, Cert: cert, IDPEntityID: idpEntity}.Usable()
	}
	a.Limiter.Shared = app.Cache()
	a.Accounts.Shared = app.Cache()
	a.SSOAdmin = sso.ParseAdmins(cfg.Auth.SSOAdmin).IsAdmin
	a.ClientAddr = trust.ClientAddr
	a.SessionTTL = cfg.Auth.SessionTTL
	a.AdminName = auth.AdminName(cfg.Auth.AdminUsername)
	users := auth.NewUserRepo(db, cfg.Auth.MaxUsers)
	users.Admin = a.AdminName
	a.Users = auth.NewUsers(users)
	return a
}

// wireCatalogSync gives the HTTP binding its model catalog sync, which owns the
// catalog file in DATA_DIR and fetches through the guarded client, and the one
// registry of installed skills, which lives in the same folder.
func wireCatalogSync(h *HTTP, app *App, cfg *settings.Config) error {
	dataDir := cfg.App.DataDir
	h.Skills = skill.NewRegistry(filepath.Join(dataDir, "skills"), skill.Builtin())
	h.CatalogSync = newCatalogSync(h.Capabilities, dataDir, func() *http.Client {
		return network.NewClient(network.Options{
			ConnectTimeout: h.Upstream.ConnectTimeout, MaxRedirects: 3, Allow: h.Upstream.Allow,
			BodyCap: upstream.MaxCatalogBytes, Curves: h.Upstream.Curves,
		})
	}, app.Log)
	h.CatalogSync.Enabled = cfg.Catalog.Sync
	return nil
}

// sessionSecretSource returns a getter for the session secret. JWT_SECRET wins;
// with none set, DATA_DIR/jwt-secret is read on first use, because the data
// runner creates it after every provider has registered.
func sessionSecretSource(cfg *settings.Config, logf func(format string, args ...any)) (func() []byte, error) {
	if raw := cfg.Auth.JWTSecret; raw != "" {
		return func() []byte { return []byte(raw) }, nil
	}
	return fileSecret(cfg.App.DataDir, logf), nil
}

// fileSecret reads DATA_DIR/jwt-secret on first use and keeps the value. A
// failed read is not kept, so a file that was briefly unreadable works on the
// next request; each failure is logged once per change of cause, never the value.
func fileSecret(dir string, logf func(format string, args ...any)) func() []byte {
	var mu sync.Mutex
	var secret []byte
	var lastErr string
	return func() []byte {
		mu.Lock()
		defer mu.Unlock()
		if secret != nil {
			return secret
		}
		s, err := readJWTFile(dir)
		if err != nil {
			if msg := err.Error(); logf != nil && msg != lastErr {
				lastErr = msg
				logf("session secret unavailable, every session is refused: %v", err)
			}
			return nil
		}
		secret = s
		return secret
	}
}

// EnsureSessionSecret creates DATA_DIR/jwt-secret when JWT_SECRET is unset and
// the file is missing. The data runner calls it once the store is open, so no
// provider bind and no command writes it.
func EnsureSessionSecret(cfg *settings.Config) error {
	if cfg.Auth.JWTSecret != "" {
		return nil
	}
	_, err := readJWTFile(cfg.App.DataDir)
	return err
}

// readJWTFile reads DATA_DIR/jwt-secret, creating it once with 32 random bytes in
// hex. A short existing file is an error: silently replacing it would end every
// session without a reason.
func readJWTFile(dataDir string) ([]byte, error) {
	path := filepath.Join(dataDir, jwtFile)
	b, err := os.ReadFile(path)
	if err == nil {
		raw := strings.TrimSpace(string(b))
		if len(raw) < 32 {
			return nil, errors.New("providers: DATA_DIR/jwt-secret is shorter than 32 characters; set JWT_SECRET or remove the file")
		}
		return []byte(raw), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("providers: read %s: %w", jwtFile, err)
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, errors.New("providers: the system random source failed")
	}
	secret := hex.EncodeToString(raw)
	if err := file.WritePrivate(dataDir, jwtFile, []byte(secret)); err != nil {
		return nil, err
	}
	return []byte(secret), nil
}

// Runners is the set of pieces the server starts: the listener first, then the
// maintenance passes that share its lifetime. A pass that has nothing to do is
// left out.
func (h *HTTP) Runners(app *App) []Runner {
	srv := server.NewHTTP(h.Settings, server.Rewrite(h.Engine), h.Guard, h.Engine.Routes, app.Log)
	srv.WaitFor(app.Data().Gate)
	out := []Runner{srv, newOAuthRunner(app, h, h.OAuthSettings), newQuotaPingRunner(app, h), newProbeRunner(app, h.Probes, h), newCatalogRunner(app, h.CatalogSync, h.CatalogSync.Enabled), newDeclaredRunner(app, h), newSkillStartRunner(app, h)}
	if h.Health != nil {
		out = append(out, newBreakerRunner(app, h))
	}
	if h.Tracer != nil {
		out = append(out, newTraceRunner(app, h.Tracer))
	}
	if h.Heartbeat != nil {
		out = append(out, newHeartbeatRunner(app, h))
	}
	return out
}
