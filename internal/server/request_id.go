package server

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"
)

// requestIDKey keeps the id out of a plain string key, so nothing else can
// overwrite it by accident.
type requestIDKey struct{}

// WithRequestID returns the request with its id attached.
func WithRequestID(r *http.Request, id string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), requestIDKey{}, id))
}

// RequestIDFrom returns the id the RequestID middleware gave the request, or "".
func RequestIDFrom(c *gin.Context) string {
	if c == nil {
		return ""
	}
	id, _ := c.Request.Context().Value(requestIDKey{}).(string)
	return id
}
