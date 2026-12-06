package handler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/gateway/saver/headroom"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// Headroom sidecar bounds.
const (
	headroomProbeWait   = 1500 * time.Millisecond
	headroomProbeLength = 4 << 10
	maxHeadroomBody     = 8 << 20
)

// errEmptySidecar refuses a stored address that is not a plain http(s) URL.
var errEmptySidecar = errors.New("handler: the sidecar address is not usable")

// Headroom answers the sidecar's dashboard routes: a reachability
// probe and a strict reverse proxy. The router never installs, starts or stops
// the sidecar, and the address always comes from the operator's setting.
type Headroom struct {
	DB func() *repository.Store
	// Client builds the guarded HTTP client for one sidecar host.
	Client func(host string) *http.Client
	// DefaultURL is the configured address used when the settings row holds none.
	DefaultURL string

	mu      sync.Mutex
	clients map[string]*http.Client
}

// headroomStatus is the answer to GET /api/headroom/status.
type headroomStatus struct {
	URL       string `json:"url"`
	Reachable bool   `json:"reachable"`
}

// Status answers GET /api/headroom/status with the configured address and
// whether it answers its health route.
func (h *Headroom) Status(c *gin.Context) {
	target, ok := h.target(c)
	if !ok {
		flat(c, http.StatusServiceUnavailable, "The settings are not available")
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, headroomStatus{URL: maskURL(target), Reachable: h.probe(c, target)})
}

// probe reports whether the sidecar answers /health within the bound.
func (h *Headroom) probe(c *gin.Context, base string) bool {
	pctx, cancel := context.WithTimeout(c.Request.Context(), headroomProbeWait)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, strings.TrimSuffix(base, "/")+"/health", nil)
	if err != nil {
		return false
	}
	cl := h.client(base)
	if cl == nil {
		return false
	}
	res, err := cl.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, headroomProbeLength))
	return res.StatusCode >= 200 && res.StatusCode <= 299
}

// Proxy forwards one dashboard request to the sidecar and relays the answer. It
// strips hop-by-hop headers, never forwards the router's own session cookie or
// key to any sidecar, and does not follow a redirect.
func (h *Headroom) Proxy(c *gin.Context) {
	origin := c.Request
	w := c.Writer
	base, ok := h.target(c)
	if !ok {
		flat(c, http.StatusServiceUnavailable, "The settings are not available")
		return
	}
	target, err := sidecarURL(base, c.Param("path"), origin.URL.RawQuery)
	if err != nil {
		flat(c, http.StatusBadRequest, "The sidecar address is not usable")
		return
	}

	out, err := http.NewRequestWithContext(origin.Context(), origin.Method, target, proxyBody(w, origin))
	if err != nil {
		flat(c, http.StatusBadRequest, "The request cannot be forwarded")
		return
	}
	copyProxyHeaders(out.Header, origin.Header)
	out.Host = ""
	cl := h.client(target)
	if cl == nil {
		flat(c, http.StatusServiceUnavailable, "The sidecar address is not usable")
		return
	}
	res, err := cl.Do(out)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			flat(c, http.StatusRequestEntityTooLarge, "The request is too large")
			return
		}
		flat(c, http.StatusBadGateway, "The sidecar did not answer")
		return
	}
	defer func() { _ = res.Body.Close() }()
	copyProxyHeaders(w.Header(), res.Header)
	// The sidecar's page runs on the dashboard's origin, so it is boxed in: no
	// script, no form, no sniffing into another type.
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Del("Content-Length")
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(res.Body, maxHeadroomBody))
}

// target is the sidecar's base address from the settings row, then the
// configuration, then the default.
func (h *Headroom) target(c *gin.Context) (string, bool) {
	st := storeOf(h.DB)
	if st == nil {
		return "", false
	}
	d, err := st.Settings().Effective(c.Request.Context())
	if err != nil {
		return "", false
	}
	return text.FirstNonEmpty(strings.TrimSpace(d.Str("headroomUrl", "")), strings.TrimSpace(h.DefaultURL), headroom.DefaultURL), true
}

// client is the guarded client for the sidecar's host, built once per host: a
// new one per call would leave an idle pool behind on every status and proxy.
func (h *Headroom) client(target string) *http.Client {
	if h.Client == nil {
		return nil
	}
	u, err := url.Parse(target)
	if err != nil {
		return nil
	}
	host := u.Hostname()
	h.mu.Lock()
	defer h.mu.Unlock()
	if made, ok := h.clients[host]; ok {
		return made
	}
	made := h.Client(host)
	if h.clients == nil {
		h.clients = map[string]*http.Client{}
	}
	h.clients[host] = made
	return made
}

// proxyBody streams the request body under a cap, or nothing for a method that
// carries none. A body over the cap fails the read, so the sidecar never gets a
// silently cut copy.
func proxyBody(w http.ResponseWriter, r *http.Request) io.Reader {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodDelete:
		return nil
	}
	return http.MaxBytesReader(w, r.Body, maxHeadroomBody)
}

// hopHeaders never travel through a proxy.
var hopHeaders = map[string]bool{
	"Connection": true, "Keep-Alive": true, "Proxy-Authenticate": true, "Proxy-Authorization": true,
	"Te": true, "Trailer": true, "Transfer-Encoding": true, "Upgrade": true,
}

// credentialHeaders never cross the proxy in either direction: the router's own
// session and every header a client key travels in go nowhere, and a sidecar may not set a cookie on the
// dashboard's origin.
var credentialHeaders = map[string]bool{
	"Cookie": true, "Authorization": true, "Set-Cookie": true, "X-Api-Key": true, "X-Goog-Api-Key": true,
}

// copyProxyHeaders copies headers minus the hop-by-hop and credential sets.
func copyProxyHeaders(dst, src http.Header) {
	for k, vals := range src {
		if hopHeaders[k] || credentialHeaders[k] {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

// sidecarURL joins the sidecar's base address with the forwarded path and query.
func sidecarURL(base, path, query string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" ||
		(u.Scheme != "http" && u.Scheme != "https") {
		return "", errEmptySidecar
	}
	u.Path = strings.TrimSuffix(u.Path, "/") + "/" + strings.TrimPrefix(path, "/")
	u.RawQuery = query
	return u.String(), nil
}

// maskURL removes any user info before an address is shown, so a stored
// credential never reaches the dashboard.
func maskURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.User = nil
	u.Fragment = ""
	return u.String()
}
