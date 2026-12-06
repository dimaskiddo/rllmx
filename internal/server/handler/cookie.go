package handler

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// setCookie writes one cookie; the net/http package owns the SameSite mapping.
func setCookie(c *gin.Context, cookie http.Cookie) { http.SetCookie(c.Writer, &cookie) }
