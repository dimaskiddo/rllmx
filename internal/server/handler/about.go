package handler

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

// ReleasesURL is the newest release of this repository. It is a constant, like
// the catalog a sync falls back to, so no request can name another address.
const ReleasesURL = "https://api.github.com/repos/dimaskiddo/rllmx/releases/latest"

// aboutTimeout bounds the one outbound call the About page can make.
const aboutTimeout = 8 * time.Second

// maxReleaseField bounds a field read from the release answer.
const maxReleaseField = 256

// About answers the update check the About page asks for. The check
// runs only when a reader asks: nothing here polls on a page load.
type About struct {
	Version string
	Commit  string
	// Fetch reads the release answer through the guarded client; nil answers 503.
	Fetch func(ctx context.Context, address string) ([]byte, error)
	// Upgrade installs the newest release and answers its version and the path
	// of the swapped binary; nil leaves the action out.
	Upgrade func(ctx context.Context) (latest, exe string, err error)
	// Restart replaces this process with the binary at exe; nil keeps it as it
	// is, for a build that cannot restart itself.
	Restart func(exe string)

	// installing refuses a second install while one runs: two would race on the
	// binary's rename and could leave none on disk.
	installing sync.Mutex
}

// release is the part of GitHub's answer the page shows.
type release struct {
	TagName     string `json:"tag_name"`
	HTMLURL     string `json:"html_url"`
	PublishedAt string `json:"published_at"`
}

// Update answers GET /api/about/update with the newest release beside this build.
func (h *About) Update(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if h.Fetch == nil {
		flat(c, http.StatusServiceUnavailable, "The update check is not available")
		return
	}
	rc, cancel := context.WithTimeout(c.Request.Context(), aboutTimeout)
	defer cancel()
	body, err := h.Fetch(rc, ReleasesURL)
	if err != nil {
		flat(c, http.StatusBadGateway, "Could not reach GitHub")
		return
	}
	var rel release
	if err := codec.Unmarshal(body, &rel); err != nil {
		flat(c, http.StatusBadGateway, "Could not reach GitHub")
		return
	}
	latest := versionOf(rel.TagName)
	if latest == "" {
		flat(c, http.StatusBadGateway, "Could not reach GitHub")
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"latestVersion": latest,
		"url":           cutField(rel.HTMLURL),
		"publishedAt":   cutField(rel.PublishedAt),
		"hasUpdate":     latest != versionOf(h.Version) && versionOf(h.Version) != "dev",
	})
}

// RunUpgrade answers POST /api/about/upgrade: it installs the newest release and
// then replaces the process with it. The answer leaves first, so the caller is
// not left waiting for a connection that is about to end.
func (h *About) RunUpgrade(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if h.Upgrade == nil || h.Restart == nil {
		flat(c, http.StatusServiceUnavailable, "The update action is not available")
		return
	}
	if !h.installing.TryLock() {
		flat(c, http.StatusConflict, "An update is already being installed")
		return
	}
	defer h.installing.Unlock()
	rc, cancel := context.WithTimeout(c.Request.Context(), 5*time.Minute)
	defer cancel()
	latest, exe, err := h.Upgrade(rc)
	if err != nil {
		flat(c, http.StatusBadGateway, "The update could not be installed")
		return
	}
	time.AfterFunc(300*time.Millisecond, func() { h.Restart(exe) })
	c.JSON(http.StatusOK, gin.H{"latestVersion": latest, "restarting": true})
}

// versionOf trims a tag and cuts the "v" a release tag carries, so one spelling
// of the same version compares equal.
func versionOf(v string) string {
	v = text.CutBytes(strings.TrimSpace(v), maxReleaseField)
	return strings.TrimPrefix(v, "v")
}

// cutField bounds what the page shows, so a hostile answer cannot fill it.
func cutField(v string) string {
	return text.CutBytes(strings.TrimSpace(v), maxReleaseField)
}
