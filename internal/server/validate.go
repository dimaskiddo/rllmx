package server

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/platform/failure"
	"github.com/dimaskiddo/rllmx/internal/rules"
)

// Check runs rules over a decoded request body and answers 400 with the first
// failure. The decoded value is checked, not the request map, so a body field
// missing from the body cannot be supplied by a query parameter of the same
// name. true means the handler may go on.
func Check(c *gin.Context, data any, checks map[string]any, attrs map[string]string) bool {
	msg, known := rules.Check(data, checks, attrs)
	if !known {
		// A rule string this package does not implement is a defect in the
		// handler, not in the request.
		failure.WriteFor(c.Writer, c.Request, http.StatusInternalServerError, "")
		return false
	}
	if msg == "" {
		return true
	}
	failure.WriteFor(c.Writer, c.Request, http.StatusBadRequest, msg)
	return false
}
