package middleware

import (
	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/server"
)

// Guard refuses an unregistered route and asks the route's class to decide. The
// policy and the route table live in internal/server.
func Guard(g *server.Guard) gin.HandlerFunc {
	return func(c *gin.Context) { g.Protect(c) }
}
