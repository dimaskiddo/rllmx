package handler

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// Version answers the version route. It never contacts a package
// registry: the updater is out of scope, and an unreachable registry must not
// show up as an error on a public route.
type Version struct {
	version string
	commit  string
}

// NewVersion builds the handler the version route serves.
func NewVersion(version, commit string) *Version {
	return &Version{version: version, commit: commit}
}

// Index answers the version the binary was built with. latestVersion is null and
// hasUpdate false, the shape the reference answers when its lookup fails.
func (r *Version) Index(c *gin.Context) {
	body := gin.H{
		"currentVersion": r.version,
		"commit":         r.commit,
		"latestVersion":  nil,
		"hasUpdate":      false,
	}
	if c.Request.Method == http.MethodHead {
		c.Header("Content-Type", "application/json")
		return
	}
	c.JSON(http.StatusOK, body)
}
