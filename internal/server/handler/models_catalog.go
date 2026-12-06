package handler

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
)

// CatalogSyncer runs one catalog sync and reports its state. It is an interface
// here so a test answers without a network.
type CatalogSyncer interface {
	Run(ctx context.Context) (upstream.SyncResult, error)
	State() upstream.SyncState
}

func (m *Models) syncer() CatalogSyncer {
	if m.CatalogSync == nil {
		return nil
	}
	return m.CatalogSync()
}

// CatalogStatus answers GET /api/models/catalog-sync with the last sync and what
// the installed catalog holds.
func (m *Models) CatalogStatus(c *gin.Context) {
	s := m.syncer()
	if s == nil {
		flat(c, http.StatusServiceUnavailable, "Catalog sync is not available")
		return
	}
	c.JSON(http.StatusOK, s.State())
}

// CatalogRun answers POST /api/models/catalog-sync: it syncs now instead of
// waiting for the timer.
func (m *Models) CatalogRun(c *gin.Context) {
	s := m.syncer()
	if s == nil {
		flat(c, http.StatusServiceUnavailable, "Catalog sync is not available")
		return
	}
	res, err := s.Run(c.Request.Context())
	if errors.Is(err, upstream.ErrSyncRunning) {
		flat(c, http.StatusServiceUnavailable, "sync in progress")
		return
	}
	if err != nil {
		if m.Log != nil {
			m.Log.Warnf("models: catalog sync: %v", err)
		}
		flat(c, http.StatusServiceUnavailable, "The catalog sync failed")
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "result": res})
}
