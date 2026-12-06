package handler

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

// Pages serves the dashboard's embedded files: the page a provider
// sends the browser back to, and everything under /static.
type Pages struct {
	// Files is the embedded web folder, holding "static/...".
	Files fs.FS

	etags sync.Map
}

// assetTypes is every extension /static serves. A file type outside it is a
// 404 even when it is embedded, so a stray source or note never goes out.
var assetTypes = map[string]string{
	".css":  "text/css; charset=utf-8",
	".js":   "text/javascript; charset=utf-8",
	".mjs":  "text/javascript; charset=utf-8",
	".json": "application/json; charset=utf-8",
	".svg":  "image/svg+xml",
	".png":  "image/png",
	".ico":  "image/x-icon",
	".html": "text/html; charset=utf-8",
}

// assetName maps the wildcard of GET /static/*file to a name inside the embedded
// folder. A page template is the one HTML a script may fetch, and only from
// pages/, so the shell and the sign-in page stay behind their own routes.
func assetName(file string) (name, kind string, ok bool) {
	file = strings.TrimPrefix(file, "/")
	if file == "" || !fs.ValidPath(file) {
		return "", "", false
	}
	for seg := range strings.SplitSeq(file, "/") {
		if strings.HasPrefix(seg, ".") || strings.ContainsAny(seg, "\\:") {
			return "", "", false
		}
	}
	if text.HasASCIIControl(file) {
		return "", "", false
	}
	kind, ok = assetTypes[strings.ToLower(path.Ext(file))]
	if !ok || (strings.HasSuffix(file, ".html") && !strings.HasPrefix(file, "pages/")) {
		return "", "", false
	}
	return "static/" + file, kind, true
}

// Root answers GET /: the dashboard is the only entry point.
func (h *Pages) Root(c *gin.Context) {
	c.Redirect(http.StatusFound, "/dashboard")
}

// Callback answers GET /callback. The page carries a one-time code, so it is
// never stored.
func (h *Pages) Callback(c *gin.Context) {
	h.page(c, "static/callback.html", "no-store")
}

// Login answers GET /login.
func (h *Pages) Login(c *gin.Context) {
	h.page(c, "static/login.html", "no-cache")
}

// Dashboard answers GET /dashboard and every path under it: one shell, and the
// router in it picks the page.
func (h *Pages) Dashboard(c *gin.Context) {
	h.page(c, "static/shell.html", "no-cache")
}

// page serves one embedded HTML file with the policy's content type. The ETag
// lets an open browser revalidate after a build replaces the binary.
func (h *Pages) page(c *gin.Context, name, cacheControl string) {
	h.serve(c, name, "text/html; charset=utf-8", cacheControl)
}

// Asset answers GET /static/*file. The answer is revalidated on every load: the
// files ship inside the binary, so a new build must reach an open browser.
func (h *Pages) Asset(c *gin.Context) {
	name, kind, ok := assetName(c.Param("file"))
	if !ok {
		c.String(http.StatusNotFound, "Not found")
		return
	}
	h.serve(c, name, kind, "no-cache")
}

// serve answers one embedded file. The folder is embedded, so a file's tag never
// changes while the process runs: once it is known, a browser that already holds
// the file is answered from the tag without opening the file again.
func (h *Pages) serve(c *gin.Context, name, kind, cacheControl string) {
	c.Header("Cache-Control", cacheControl)
	if tag, ok := h.knownTag(name); ok && matches(c.GetHeader("If-None-Match"), tag) {
		c.Header("ETag", tag)
		c.Status(http.StatusNotModified)
		return
	}
	body, err := fs.ReadFile(h.Files, name)
	if err != nil {
		c.Header("Cache-Control", "no-store")
		c.String(http.StatusNotFound, "Not found")
		return
	}
	tag := h.etag(name, body)
	c.Header("ETag", tag)
	if matches(c.GetHeader("If-None-Match"), tag) {
		c.Status(http.StatusNotModified)
		return
	}
	c.Data(http.StatusOK, kind, body)
}

// knownTag is the tag a file got when it was first served, if it has been.
func (h *Pages) knownTag(name string) (string, bool) {
	v, ok := h.etags.Load(name)
	if !ok {
		return "", false
	}
	return v.(string), true
}

// etag hashes a file once and remembers the tag.
func (h *Pages) etag(name string, body []byte) string {
	if tag, ok := h.knownTag(name); ok {
		return tag
	}
	sum := sha256.Sum256(body)
	tag := `"` + hex.EncodeToString(sum[:8]) + `"`
	h.etags.Store(name, tag)
	return tag
}

// matches reports whether an If-None-Match list holds the tag, weak or strong.
func matches(header, tag string) bool {
	for v := range strings.SplitSeq(header, ",") {
		if v = strings.TrimPrefix(strings.TrimSpace(v), "W/"); v == tag || v == "*" {
			return true
		}
	}
	return false
}
