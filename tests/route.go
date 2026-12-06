package tests

import (
	"testing"

	"github.com/gin-gonic/gin"
)

// NewEngine builds an engine with no middleware, for a test that installs its
// own and drives it with httptest.
func NewEngine(t testing.TB) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	return gin.New()
}

// Use installs middleware in order. An item may be a gin.HandlerFunc or a value
// with a Handle(*gin.Context) method, which is how the program's own middleware
// is written.
func Use(r *gin.Engine, mws ...any) {
	for _, m := range mws {
		switch v := m.(type) {
		case gin.HandlerFunc:
			r.Use(v)
		case func(*gin.Context):
			r.Use(v)
		case interface{ Handle(*gin.Context) }:
			r.Use(v.Handle)
		}
	}
}
