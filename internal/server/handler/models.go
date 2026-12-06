package handler

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/gateway/catalog"
	"github.com/dimaskiddo/rllmx/internal/gateway/probe"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/failure"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// Models serves the model catalog to API clients.
type Models struct {
	// Catalog returns the catalog, building it on first use. It fails while the
	// stores are not open.
	Catalog func() (*catalog.Catalog, error)
	// Probe tests one model through the pipeline; nil leaves the route
	// unavailable.
	Probe func() (*probe.Prober, error)
	// Registry, Caps and DB serve the dashboard's model management; nil leaves
	// those routes out.
	Registry *upstream.Registry
	Caps     *upstream.Capabilities
	DB       func() *repository.Store
	// CatalogSync runs the models.dev sync and reports it; nil leaves the
	// catalog routes answering unavailable.
	CatalogSync func() CatalogSyncer
	// Changed drops the routing view after an alias write.
	Changed func()
	Log     redactor.Log
}

func (m *Models) list(c *gin.Context) (*catalog.Catalog, []catalog.Entry, bool) {
	r := c.Request
	w := c.Writer
	format := failure.ForPath(r.URL.Path)
	caller, ok := server.CallerFrom(c)
	if !ok {
		failure.Write(w, format, http.StatusUnauthorized, "API key required")
		return nil, nil, false
	}
	cat, err := m.Catalog()
	if err != nil || cat == nil {
		if err != nil && m.Log != nil {
			m.Log.Warnf("models: catalog unavailable: %v", err)
		}
		failure.Write(w, format, http.StatusServiceUnavailable, "")
		return nil, nil, false
	}
	entries, err := cat.List(r.Context(), caller)
	if err != nil {
		if m.Log != nil {
			m.Log.Warnf("models: listing failed: %v", err)
		}
		failure.Write(w, format, http.StatusInternalServerError, "")
		return nil, nil, false
	}
	return cat, entries, true
}

func respondJSON(c *gin.Context, status int, v any) {
	body, err := codec.Marshal(v)
	if err != nil {
		failure.Write(c.Writer, failure.OpenAI, http.StatusInternalServerError, "")
		return
	}
	w := c.Writer
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// List answers GET /v1/models.
func (m *Models) List(c *gin.Context) {
	cat, entries, ok := m.list(c)
	if !ok {
		return
	}
	data := make([]catalog.OpenAIModel, 0, len(entries))
	for _, e := range entries {
		data = append(data, e.OpenAI(cat.Created))
	}
	respondJSON(c, http.StatusOK, map[string]any{"object": "list", "data": data})
}

// Gemini answers GET /v1beta/models.
func (m *Models) Gemini(c *gin.Context) {
	_, entries, ok := m.list(c)
	if !ok {
		return
	}
	data := make([]catalog.GeminiModel, 0, len(entries))
	for _, e := range entries {
		data = append(data, e.Gemini())
	}
	respondJSON(c, http.StatusOK, map[string]any{"models": data})
}

// Show answers GET /v1/models/info?id= and GET /v1/models/{provider}/{model}.
func (m *Models) Show(c *gin.Context) {
	r := c.Request
	id, info := strings.TrimPrefix(r.URL.Path, "/v1/models/"), false
	if id == "info" {
		id, info = r.URL.Query().Get("id"), true
		if id == "" {
			failure.Write(c.Writer, failure.OpenAI, http.StatusBadRequest, "Missing required query parameter: id")
			return
		}
	}
	cat, entries, ok := m.list(c)
	if !ok {
		return
	}
	for _, e := range entries {
		switch {
		case e.ID != id:
		case info:
			respondJSON(c, http.StatusOK, e.Info())
			return
		default:
			respondJSON(c, http.StatusOK, e.OpenAI(cat.Created))
			return
		}
	}
	failure.Write(c.Writer, failure.OpenAI, http.StatusNotFound, "The model '"+id+"' does not exist or you do not have access to it.")
}

// tag is one entry of GET /api/tags, Ollama's model list shape.
type tag struct {
	Name       string    `json:"name"`
	Model      string    `json:"model"`
	ModifiedAt string    `json:"modified_at"`
	Size       int64     `json:"size"`
	Digest     string    `json:"digest"`
	Details    tagDetail `json:"details"`
}

type tagDetail struct {
	Format            string `json:"format"`
	Family            string `json:"family"`
	ParameterSize     string `json:"parameter_size"`
	QuantizationLevel string `json:"quantization_level"`
}

// Tags answers GET /api/tags: the caller's own catalog in Ollama's list shape,
// so an Ollama client pointed at this router lists what it may call. The
// reference answers a fixed fake list behind the dashboard, where no Ollama
// client can reach it.
func (m *Models) Tags(c *gin.Context) {
	cat, entries, ok := m.list(c)
	if !ok {
		return
	}
	modified := time.Unix(cat.Created, 0).UTC().Format(time.RFC3339)
	out := make([]tag, 0, len(entries))
	for _, e := range entries {
		sum := sha256.Sum256([]byte(e.ID))
		family := e.Provider
		if family == "" {
			family = e.OwnedBy
		}
		out = append(out, tag{
			Name: e.ID, Model: e.ID, ModifiedAt: modified, Digest: hex.EncodeToString(sum[:]),
			Details: tagDetail{Format: "safetensors", Family: family},
		})
	}
	respondJSON(c, http.StatusOK, map[string]any{"models": out})
}

// Test answers POST /api/models/test: one named model, through the pipeline
// with the normal account selection. Only chat models: a media model answers
// through its own route and its own probe.
func (m *Models) Test(c *gin.Context) {
	var b struct {
		Model string `json:"model"`
		Kind  string `json:"kind"`
	}
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &b, modelTestRules, nil) {
		return
	}
	if m.Probe == nil {
		flat(c, http.StatusServiceUnavailable, "Storage is not available")
		return
	}
	p, err := m.Probe()
	if err != nil {
		flat(c, http.StatusServiceUnavailable, "Storage is not available")
		return
	}
	r := p.Model(c.Request.Context(), b.Model)
	out := gin.H{"ok": r.OK, "latencyMs": r.LatencyMs, "status": r.Status}
	if !r.OK {
		out["error"] = r.Error
	}
	c.JSON(http.StatusOK, out)
}
