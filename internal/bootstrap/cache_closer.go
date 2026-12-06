package bootstrap

import (
	"github.com/dimaskiddo/rllmx/internal/platform/cache"
)

// cacheCloser releases the shared cache's connections at shutdown. It has no
// work of its own, so Run returns at once.
type cacheCloser struct{ cache *cache.Cache }

func (cacheCloser) Run() error { return nil }

func (c cacheCloser) Shutdown() error {
	if c.cache == nil {
		return nil
	}
	return c.cache.Close()
}
