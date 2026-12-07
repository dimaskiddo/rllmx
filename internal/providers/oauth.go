package providers

import (
	"context"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/dialects"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/freebuff"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/github"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/google"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth/xiaomi"
	"github.com/dimaskiddo/rllmx/internal/llm/quota"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/llm/zed"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/internal/store/data"
)

// newLogin builds the account login service and the refresher that keeps its
// tokens alive. The store opens in a runner after every provider registered, so
// accounts are looked up on use.
func newLogin(app *App, reg *upstream.Registry, cfg *settings.OAuth, up *settings.Upstream) (*oauth.Service, *oauth.Refresher, *github.Minter, *Google, *zed.Client, *freebuff.Sessions) {
	sessions := oauth.NewSessions()
	listeners := &oauth.Listeners{Host: cfg.CallbackHost, Sessions: sessions, Log: app.Log}
	tokens := oauth.NewTokenClient(up.Allow)
	table := dialects.Default()
	tokens.Dialects = table
	svc := &oauth.Service{
		Registry: reg, ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, Sessions: sessions,
		Tokens: tokens, Listeners: listeners, Log: app.Log, Now: time.Now, Dialects: table,
		Reconnected: func(id string) { quota.ForgetClaudeAccount(app.Cache(), id) },
		Accounts: func() oauth.Accounts {
			store := app.Data().Runner.Store()
			if store == nil {
				return nil
			}
			return store.Connections()
		},
	}
	listeners.Handle = svc.Listened
	refresher := &oauth.Refresher{
		Flow: func(provider string) (oauth.Flow, bool) {
			f, err := oauth.FlowFor(reg, cfg.ClientID, cfg.ClientSecret, provider)
			return f, err == nil
		},
		Tokens: tokens, Cache: app.Cache(), Log: app.Log, Now: time.Now,
		Dialects: table, SlowGap: cfg.RefreshGoogleDelay,
		Store: func() oauth.Store {
			store := app.Data().Runner.Store()
			if store == nil {
				return nil
			}
			return store.Connections()
		},
	}
	minter := &github.Minter{
		Registry: reg, Tokens: tokens, Cache: app.Cache(), Log: app.Log, Now: time.Now,
		Store: func() github.PSDStore {
			store := app.Data().Runner.Store()
			if store == nil {
				return nil
			}
			return store.Connections()
		},
	}
	google := &Google{
		Projects: &google.ProjectResolver{
			Registry: reg, Tokens: tokens, Cache: app.Cache(), Log: app.Log,
			Store: func() google.ProjectStore {
				store := app.Data().Runner.Store()
				if store == nil {
					return nil
				}
				return store.Connections()
			},
		},
		Vertex: google.VertexTokens{Minter: &google.GoogleMinter{Tokens: tokens, Cache: app.Cache(), Log: app.Log, Now: time.Now}},
		Mimo:   &xiaomi.MimoCookies{Tokens: tokens, Cache: app.Cache(), Log: app.Log},
		Quota:  newQuotaGate(reg, tokens.HTTP),
	}
	hosted := &zed.Client{HTTP: controlClient(up, -1), Cache: app.Cache()}
	fb := &freebuff.Sessions{HTTP: controlClient(up, -1), Cache: app.Cache(), Log: app.Log}
	return svc, refresher, minter, google, hosted, fb
}

// Google holds what the Google providers need beside the common login: the
// resolver that finds a Cloud Code account's project, the source that trades a
// Vertex key for a token, and the Antigravity quota gate.
type Google struct {
	Projects *google.ProjectResolver
	Vertex   google.VertexTokens
	Quota    *quota.Gate
	// Mimo trades a MiMo desktop account's pass token for a session cookie.
	Mimo *xiaomi.MimoCookies
}

// newQuotaGate builds the Antigravity quota gate from the provider's own data: the
// calls it makes and the client it says it is. A registry without Antigravity
// gets a gate that never learns anything, which skips nothing.
func newQuotaGate(reg *upstream.Registry, client quota.HTTP) *quota.Gate {
	e, ok := reg.ByID("antigravity")
	if !ok {
		return quota.New(nil)
	}
	f, ok := quota.FetcherFor(e, client)
	if !ok {
		return quota.New(nil)
	}
	return quota.New(f.Fetch)
}

// oauthRunner owns what the login keeps running: the callback listeners, which
// close with the server, and the background renewal, which waits for the data
// to be ready, then passes every few minutes until shutdown.
type oauthRunner struct {
	listeners *oauth.Listeners
	refresher *oauth.Refresher
	gate      *data.Gate
	enabled   bool
	delay     time.Duration
	ctx       context.Context
	cancel    context.CancelFunc
	life      runGuard
}

func newOAuthRunner(app *App, h *HTTP, cfg *settings.OAuth) *oauthRunner {
	ctx, cancel := context.WithCancel(app.Context())
	return &oauthRunner{
		listeners: h.OAuth.Listeners, refresher: h.Refresher, gate: app.Data().Gate,
		enabled: cfg.BackgroundRefresh, delay: cfg.RefreshDelay, ctx: ctx, cancel: cancel,
	}
}

// Run starts the background renewal once the stores are open. It returns when
// shutdown cancels it, or at once when the renewal is switched off.
func (r *oauthRunner) Run() error {
	defer r.life.enter()()
	if !r.enabled {
		return nil
	}
	if r.gate != nil && !r.gate.Wait(r.ctx) {
		return nil
	}
	r.refresher.Loop(r.ctx, r.delay)
	return nil
}

func (r *oauthRunner) Shutdown() error {
	r.cancel()
	r.listeners.Close()
	r.life.wait(runnerGrace)
	return nil
}
