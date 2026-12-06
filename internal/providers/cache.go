package providers

import (
	"context"

	"github.com/dimaskiddo/rllmx/internal/platform/cache"
)

// newCache builds the grouped cache. With no Redis host the shared groups stay
// in the process memory store, so no request fails because a store was never
// built; a Redis that did not answer at start also fails open.
func newCache(app *App) *cache.Cache {
	s := app.Config.Cache
	opts := []cache.Option{cache.WithLog(app.Log)}
	if !s.Shared {
		return cache.New(nil, append(opts, cache.WithoutShared())...)
	}
	shared, err := cache.NewRedis(context.Background(), cache.RedisOptions{
		Addr: s.Addr, Username: s.Username, Password: s.Password, DB: s.DB, TLS: s.TLS,
		Log: func(format string, args ...any) { app.Log.Warnf("cache: "+format, args...) },
	})
	if err != nil {
		app.Log.Warnf("cache: the shared store did not answer at start; values stay in process memory")
		return cache.New(nil, append(opts, cache.WithoutShared())...)
	}
	return cache.New(shared, opts...)
}
