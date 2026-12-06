package providers

import (
	"context"

	"github.com/dimaskiddo/rllmx/internal/platform/cache"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
)

// App is the wiring the route builders and the commands read: the resolved
// settings, the logger, the process context and the pieces built once.
type App struct {
	Config *settings.Config
	Log    redactor.Log

	ctx   context.Context
	cache *cache.Cache
	data  *Data
	http  *HTTP
}

// New builds the wiring surface in order: the cache, then the data pieces,
// neither of which opens a store. Run once at start, before any provider.
func New(ctx context.Context, cfg *settings.Config, log redactor.Log, version string) *App {
	a := &App{Config: cfg, Log: log, ctx: ctx}
	a.cache = newCache(a)
	a.data = newData(a, version)
	return a
}

// Context is the process context: every runner stops when it ends.
func (a *App) Context() context.Context { return a.ctx }

// Cache is the grouped cache the request path reads.
func (a *App) Cache() *cache.Cache { return a.cache }

// Data is the store wiring the runner opens.
func (a *App) Data() *Data { return a.data }

// HTTP is the server wiring, or nil before NewHTTP has run.
func (a *App) HTTP() *HTTP { return a.http }

// SetHTTP attaches the server wiring NewHTTP built.
func (a *App) SetHTTP(h *HTTP) { a.http = h }

// Runner is a long-running piece: started once, stopped at shutdown.
type Runner interface {
	Run() error
}

// Shutdowner is a runner holding a resource that must be released.
type Shutdowner interface {
	Shutdown() error
}
