package handler

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"
)

// Init answers the setup-state route the dashboard calls at load.
type Init struct {
	// connections counts the configured providers. nil means unknown.
	connections func(ctx context.Context) (int64, error)
}

// NewInit builds the handler the init route serves.
func NewInit(connections func(ctx context.Context) (int64, error)) *Init {
	return &Init{connections: connections}
}

// Index reports whether any provider is configured, so the dashboard can send a
// fresh install to the setup wizard. An unreadable count answers "no setup
// needed" rather than turning a broken store into a setup prompt.
func (r *Init) Index(c *gin.Context) {
	needsSetup := false
	if r.connections != nil {
		n, err := r.connections(c.Request.Context())
		needsSetup = err == nil && n == 0
	}
	body := gin.H{"initialized": true, "needsSetup": needsSetup}
	if c.Request.Method == http.MethodHead {
		c.Header("Content-Type", "application/json")
		return
	}
	c.JSON(http.StatusOK, body)
}
