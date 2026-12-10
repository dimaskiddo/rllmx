package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/access/quota"
	"github.com/dimaskiddo/rllmx/internal/access/saml"
	"github.com/dimaskiddo/rllmx/internal/access/sso"
	"github.com/dimaskiddo/rllmx/internal/config"
	"github.com/dimaskiddo/rllmx/internal/gateway/skill"
	"github.com/dimaskiddo/rllmx/internal/platform/cache"
	"github.com/dimaskiddo/rllmx/internal/platform/file"
	"github.com/dimaskiddo/rllmx/internal/platform/logx"
	"github.com/dimaskiddo/rllmx/internal/platform/network"
	"github.com/dimaskiddo/rllmx/internal/platform/upgrade"
	"github.com/dimaskiddo/rllmx/internal/providers"
	"github.com/dimaskiddo/rllmx/internal/server/handler"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/internal/web"
)

// App is the built program: the runners and the stop that ends them. Build
// declares every route and opens nothing; Run starts the runners. The binary an
// update asked to start once this process has stopped is kept here as well, and
// Relaunch starts it.
type App struct {
	ctx     context.Context
	stop    context.CancelFunc
	runners []providers.Runner
	pending atomic.Pointer[string]
}

// Build resolves the configuration, wires the server and declares the routes.
// Anything that opens a store or listens runs later, in Run.
func Build(ctx context.Context, version, commit string) (*App, error) {
	runCtx, stop := context.WithCancel(ctx)
	app := providers.New(runCtx, config.Current(), logx.L(), version)
	built := &App{ctx: runCtx, stop: stop}
	// The server builds the engine and the guards; the routes need both.
	h, err := providers.NewHTTP(app)
	if err != nil {
		stop()
		return nil, err
	}
	app.SetHTTP(h)
	if err := declareRoutes(app, built, version, commit); err != nil {
		stop()
		return nil, err
	}

	runners := runnerList(app.Data().Runner, h.Runners(app), newScheduleRunner(app))
	// First in, so last out: the shared cache's connections outlive every runner
	// that may still read it.
	built.runners = append([]providers.Runner{cacheCloser{app.Cache()}}, runners...)
	return built, nil
}

// runnerList puts the data runner first and the listener last, so Run's reverse
// shutdown stops the listener first and closes the stores last.
func runnerList(data providers.Runner, httpRunners []providers.Runner, schedule providers.Runner) []providers.Runner {
	out := make([]providers.Runner, 0, len(httpRunners)+2)
	out = append(out, data)
	out = append(out, httpRunners[1:]...)
	if schedule != nil {
		out = append(out, schedule)
	}
	return append(out, httpRunners[0])
}

// Run starts every runner and waits for the process to stop. The first runner
// to fail ends the rest; they are shut down in reverse start order, so the
// server stops before the stores close under it.
func (a *App) Run() error {
	runners := a.runners
	errs := make(chan error, len(runners))
	for _, r := range runners {
		go func(r providers.Runner) {
			// A runner that starts and returns is done; only a failure ends the
			// process.
			if err := r.Run(); err != nil {
				errs <- err
			}
		}(r)
	}
	var err error
	select {
	case err = <-errs:
	case <-a.ctx.Done():
	}
	a.stop()
	for i := len(runners) - 1; i >= 0; i-- {
		r := runners[i]
		if s, ok := r.(providers.Shutdowner); ok {
			if serr := s.Shutdown(); serr != nil && err == nil {
				err = serr
			}
		}
	}
	if err != nil && errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// declareRoutes builds every handler from the wired pieces and declares the
// route tables. The store and the pipeline open later, in runners, so each
// handler takes them through a closure.
func declareRoutes(app *providers.App, program *App, version, commit string) error {
	h := app.HTTP()
	db := func() *repository.Store { return app.Data().Runner.Store() }
	base := routeBase(app, version, commit)
	var err error
	if base.Auth, err = handler.NewAuth(h.Auth, h.Trust); err != nil {
		return err
	}
	base.Auth.Captcha, base.Auth.CaptchaKey = h.Captcha, h.CaptchaKey
	base.Auth.Log = app.Log
	base.OIDC = oidcHandler(app, h)
	base.SAML = samlHandler(app, h)
	base.Providers = &handler.Providers{Registry: h.Registry, OAuth: h.OAuth, DB: db, Checker: h.Checker, Refresher: h.Refresher, Enqueue: h.Probes.Enqueue, Probe: h.Probes.Prober, Agents: h.Agents,
		LiveCatalog: providers.CatalogGuard(h, app),
		Fetch:       guardedFetch("application/json", 8<<20)}
	base.Nodes = &handler.Nodes{Registry: h.Registry, DB: db, Checker: h.Checker, Changed: h.Snapshot.Invalidate}
	base.OAuth = &handler.OAuth{Service: h.OAuth, Auth: h.Auth, Server: h.Settings, DB: db}
	base.Pages = &handler.Pages{Files: web.Static}
	base.Health = &handler.Health{DB: db, Tracker: h.Health, ShowBuild: h.Settings.HealthBuildInfo}
	// The dashboard's two skill-aware handlers and the request pipeline share
	// one registry, so a setting the Studio writes is validated by the same
	// manifests a request routes with, and a skill it saves is read by the next one.
	dir := app.Data().Settings.DataDir
	skills := h.Skills
	base.Guardrails = &handler.Guardrails{Allow: h.GuardAllow()}
	base.Settings = &handler.Settings{DB: db, Auth: h.Auth, Skills: skills, Secure: h.Trust.SecureRequest, Reset: h.ResetComboState}
	base.About = &handler.About{
		Version: version, Commit: commit,
		Fetch:   guardedFetch("application/vnd.github+json", 64<<10),
		Upgrade: func(ctx context.Context) (string, string, error) { return installRelease(version, ctx) },
		Restart: program.restart,
	}
	base.Logs = &handler.Logs{Book: config.ConsoleLog()}
	if h.Metrics.Enabled() {
		base.Metrics = &handler.Metrics{
			Reg: h.Meter, Token: h.Metrics.Token, Username: h.Metrics.Username, Password: h.Metrics.Password,
			Inflight: h.Inflight, DB: db, Users: h.Auth.Users, Version: version, Commit: commit,
			Trust: h.Trust, Limiter: h.Auth.Limiter, Queued: h.Gate.Queued,
		}
	}
	base.Keys = keysHandler(app, h, db)
	clientRoutes(app, &base, h, db)
	dashboardRoutes(app, &base, h, db, skills, dir)
	handler.Register(h.Engine, h.Guard, base)
	return nil
}

// clientRoutes fills the handlers an API client calls: chat, media and the
// model lists.
func clientRoutes(app *providers.App, base *handler.Base, h *providers.HTTP, db func() *repository.Store) {
	media := providers.NewMediaSource(app)
	base.Chat = &handler.Chat{Pipe: h.Pipe.Get, Log: app.Log, Standing: clientStanding(app, h)}
	base.Media = &handler.Media{
		EmbeddingsPipe: media.Get, ImagesPipe: media.Get, SpeechPipe: media.Get,
		TranscribePipe: media.Get, VoicesPipe: media.Get, VideosPipe: media.Get,
		SearchPipe: media.Get, FetchPipe: media.Get, Log: app.Log,
	}
	base.ClientUsage = &handler.ClientUsage{Standing: clientStanding(app, h)}
	base.Models = &handler.Models{
		Catalog: providers.NewCatalogSource(app).Get, Probe: h.Probes.Prober, Log: app.Log,
		Registry: h.Registry, Caps: h.Capabilities, DB: db, Changed: h.Snapshot.Invalidate,
		CatalogSync: func() handler.CatalogSyncer {
			if h.CatalogSync == nil {
				return nil
			}
			return h.CatalogSync
		},
	}
}

// clientStanding reads a key's budget standing over the same analytics store and
// writer the budget check uses, so what a client is told is what would refuse it.
func clientStanding(app *providers.App, h *providers.HTTP) func(context.Context, string) (quota.Standings, error) {
	// Built once: the check keeps each window's stored total for a second, and a
	// check built per request would never reuse it.
	budget := providers.Budget(h.Limits, app.Data().Runner)
	return func(ctx context.Context, keyID string) (quota.Standings, error) {
		return budget.Standing(ctx, keyID)
	}
}

// dashboardRoutes fills the handlers behind the dashboard's own pages.
func dashboardRoutes(app *providers.App, base *handler.Base, h *providers.HTTP, db func() *repository.Store, skills *skill.Registry, dir string) {
	base.Combos = &handler.Combos{
		DB: db, Probe: h.Probes.Prober, Tracker: h.Health, Prices: h.Prices.Get, Log: app.Log,
		Registry: h.Registry, Changed: h.Snapshot.Invalidate, Reset: h.ResetCombo,
	}
	base.Pricing = &handler.Pricing{
		DB: db, Table: h.Prices.Get, Log: app.Log,
		Reload: func() {
			h.Prices.Reset()
			if _, err := h.Prices.Get(); err != nil {
				app.Log.Warnf("pricing: the table did not reload: %v", err)
			}
		},
	}
	base.Usage = &handler.Usage{
		Analytics: func() handler.UsageReader {
			if s := app.Data().Runner.Analytics(); s != nil {
				return s
			}
			return nil
		},
		Flushed: func() uint64 {
			if w := app.Data().Runner.Writer(); w != nil {
				return w.Flushed()
			}
			return 0
		},
		DB: db, Registry: h.Registry, Inflight: h.Inflight, Log: app.Log,
		Users: h.Auth.Users,
		Quota: func() handler.QuotaReader {
			if h.Quota == nil {
				return nil
			}
			return h.Quota
		},
	}
	base.Headroom = &handler.Headroom{
		DB: db, Client: providers.HeadroomClient(h), DefaultURL: providers.SaverURL(h),
	}
	base.Skills = &handler.Skills{DB: db, Dir: dir, Reg: skills, Log: app.Log}
	base.Users = &handler.Users{Users: h.Auth.Users, Pass: h.Auth.Pass, Log: app.Log}
}

// guardedFetch reads one https address through the guarded client. The cap is
// the most it will hold; a release archive needs a large one, a release answer
// a small one.
func guardedFetch(accept string, cap int64) func(context.Context, string) ([]byte, error) {
	client := network.NewClient(network.Options{
		ConnectTimeout: 10 * time.Second, MaxRedirects: 4, BodyCap: cap, DisableKeepAlives: true,
	})
	return func(ctx context.Context, address string) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", accept)
		req.Header.Set("User-Agent", network.EdgeUserAgent())
		res, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("fetch: status %d", res.StatusCode)
		}
		// A release body larger than the cap is refused, not cut: a cut archive
		// would pass the size check below and fail its checksum instead.
		body, err := file.ReadCapped(res.Body, cap)
		if err != nil {
			return nil, err
		}
		return body, nil
	}
}

// githubJSON is the Accept value the release API answers; it refuses any other.
const githubJSON = "application/vnd.github+json"

// releaseAccept names what an address is read as: the release API as JSON, a
// release file as bytes.
func releaseAccept(address string) string {
	if strings.HasPrefix(address, "https://api.github.com/") {
		return githubJSON
	}
	return "application/octet-stream"
}

// ReleaseFetch reads the release answer and its files, each with its own Accept.
func ReleaseFetch() func(context.Context, string) ([]byte, error) {
	meta := guardedFetch(githubJSON, 1<<20)
	file := guardedFetch("application/octet-stream", 64<<20)
	return func(ctx context.Context, address string) ([]byte, error) {
		if releaseAccept(address) == githubJSON {
			return meta(ctx, address)
		}
		return file(ctx, address)
	}
}

// installRelease replaces this binary with the newest release for this platform
// and answers its version and the path it now lives at.
func installRelease(version string, ctx context.Context) (latest, exe string, err error) {
	res, err := upgrade.Install(ctx, upgrade.Options{Version: version, Fetch: ReleaseFetch()})
	if err != nil {
		return "", "", err
	}
	return res.Latest, res.Exe, nil
}

// restart stops the application the way a signal would, so the server drains
// and the usage writer flushes, and leaves the new binary to Relaunch. It names
// the path the install returned: the running file was renamed aside, so asking
// the system for its own path now would name the old one.
func (a *App) restart(exe string) {
	a.pending.Store(&exe)
	a.stop()
}

// Relaunch replaces the stopped process with the updated binary when an update
// asked for one. It returns nil when none did, and the error when the start
// failed, so the caller can exit non-zero and a supervisor restarts the program.
func (a *App) Relaunch() error {
	return a.relaunch(upgrade.Restart)
}

func (a *App) relaunch(start func(string) error) error {
	exe := a.pending.Swap(nil)
	if exe == nil {
		return nil
	}
	if err := start(*exe); err != nil {
		logx.L().Errorf("upgrade: the new binary could not be started: %v", err)
		return err
	}
	return nil
}

// keysHandler is the client-key handler with the codec and the machine id.
func keysHandler(app *providers.App, h *providers.HTTP, db func() *repository.Store) *handler.Keys {
	cfg := app.Config
	return &handler.Keys{
		DB: db, Quota: h.Limits, Rates: h.Rates, Codec: identity.NewKeys(cfg.Auth.APIKeySecret),
		Budget:  providers.Budget(h.Limits, app.Data().Runner),
		Machine: identity.NewMachine(cfg.Auth.MachineIDSalt),
		Dir:     cfg.App.DataDir,
		Users:   h.Auth.Users,
		Changed: h.Auth.Keys.Changed, Log: app.Log,
	}
}

// oidcHandler is the single sign-on handler, built from the bound HTTP pieces.
func oidcHandler(app *providers.App, h *providers.HTTP) *handler.OIDC {
	return &handler.OIDC{
		Auth: h.Auth, Trust: h.Trust, Server: h.Settings, Client: h.SSO,
		Cache:   app.Cache(),
		Log:     app.Log,
		DB:      func() *repository.Store { return app.Data().Runner.Store() },
		Pending: sso.NewPending(),
	}
}

// samlHandler is the SAML handler, built from the bound HTTP pieces. Its
// replay set is one per process, like the pending sign-in store.
func samlHandler(app *providers.App, h *providers.HTTP) *handler.SAML {
	return &handler.SAML{
		Auth: h.Auth, Trust: h.Trust, Server: h.Settings,
		Log:     app.Log,
		DB:      func() *repository.Store { return app.Data().Runner.Store() },
		Pending: sso.NewPending(),
		Replay:  sharedReplay(app.Cache()),
	}
}

// sharedReplay is the replay set with its claims made in the cache, so every
// instance on one Redis refuses an assertion another has used.
func sharedReplay(c *cache.Cache) *saml.Replay {
	r := saml.NewReplay()
	r.Shared = c
	return r
}

// routeBase is what the base routes report. The connection count is read per
// request, because the store opens in a runner and the routes are declared
// before any runner starts.
func routeBase(app *providers.App, version, commit string) handler.Base {
	return handler.Base{
		Version: version,
		Commit:  commit,
		Connections: func(ctx context.Context) (int64, error) {
			runner := app.Data().Runner
			store := runner.Store()
			if store == nil {
				return 0, errors.New("bootstrap: the store is not open")
			}
			return store.Connections().Count(ctx)
		},
	}
}
