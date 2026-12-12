package handler

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/sync/errgroup"

	"github.com/dimaskiddo/rllmx/internal/gateway/catalog"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/store/document"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// outcomeStatus is the HTTP status a failed model-list fetch answers with.
var outcomeStatus = map[Outcome]int{
	OutcomeInvalidKey:    http.StatusUnauthorized,
	OutcomeBlocked:       http.StatusBadGateway,
	OutcomeNoConnect:     http.StatusBadGateway,
	OutcomeTimedOut:      http.StatusGatewayTimeout,
	OutcomeCertificate:   http.StatusBadGateway,
	OutcomeRedirected:    http.StatusBadGateway,
	OutcomeTooLarge:      http.StatusBadGateway,
	OutcomeNotFound:      http.StatusBadGateway,
	OutcomeProviderError: http.StatusBadGateway,
	OutcomeUnexpected:    http.StatusBadGateway,
	OutcomeUnsupported:   http.StatusNotImplemented,
	OutcomeReconnect:     http.StatusConflict,
	OutcomeRefreshFailed: http.StatusBadGateway,
	OutcomeNoToken:       http.StatusConflict,
}

// verdict is the wire form of a check: valid, or one fixed message.
func verdict(r Result) gin.H {
	out := gin.H{"valid": r.Valid()}
	if !r.Valid() {
		out["error"] = r.Outcome.Message()
	}
	if r.Outcome == OutcomeUnsupported {
		// A caller that gates a save on the answer must not read "cannot be
		// checked" as "the key is bad".
		out["unsupported"] = true
	}
	if r.Method != "" {
		out["method"] = r.Method
	}
	if r.Dimensions > 0 {
		out["dimensions"] = r.Dimensions
	}
	if r.Warning {
		out["warning"] = true
	}
	return out
}

type validateBody struct {
	Provider string `json:"provider"`
	APIKey   string `json:"apiKey"`
	ModelID  string `json:"modelId"`
}

var (
	providerValidateRules = map[string]any{
		"provider": "bail|required|string|max_bytes:100|printable",
		"apiKey":   secretRule,
		"modelId":  optionalName,
	}
	providerValidateAttrs = map[string]string{"apiKey": "API key", "modelId": "model id"}
	batchRules            = map[string]any{
		"mode":       "bail|sometimes|string|max_bytes:32|printable",
		"providerId": "bail|sometimes|string|max_bytes:100|printable",
	}
	nodeValidateRules = map[string]any{
		"baseUrl": "bail|required|string|max_bytes:" + strconv.Itoa(maxBaseURL) + "|printable",
		"apiKey":  "bail|required|string|max_bytes:" + strconv.Itoa(maxSecretBytes) + "|printable",
		"type":    "bail|sometimes|string|in:" + upstream.NodeTypeOpenAI + "," + upstream.NodeTypeAnthropic + "," + upstream.NodeTypeEmbedding,
		"modelId": optionalName,
	}
	nodeValidateAttrs = map[string]string{"baseUrl": "base URL", "apiKey": "API key", "modelId": "model id", "type": "node type"}
)

// Validate answers POST /api/providers/validate: does this key work for this
// provider. A node is probed at the base URL it is stored with, never one the
// caller sent. Nothing is written.
func (h *Providers) Validate(c *gin.Context) {
	st := h.store()
	if st == nil || h.Checker == nil {
		storageDown(c)
		return
	}
	var b validateBody
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &b, providerValidateRules, providerValidateAttrs) {
		return
	}
	provider := strings.TrimSpace(b.Provider)
	if id, ok := h.Registry.Resolve(provider); ok {
		provider = id
	}
	rc := c.Request.Context()
	if kind := upstream.NodeKind(provider); kind != "" {
		node, found, err := st.Nodes().Get(rc, provider)
		if err != nil {
			storageDown(c)
			return
		}
		if !found {
			flat(c, http.StatusNotFound, "Provider node not found")
			return
		}
		base, _ := node.Doc().GetString("baseUrl")
		c.JSON(http.StatusOK, verdict(h.Checker.CheckNode(rc, Node{Type: node.Type, BaseURL: base}, b.APIKey, b.ModelID, false)))
		return
	}
	entry, ok := h.Registry.ByID(provider)
	if !ok {
		flat(c, http.StatusBadRequest, "Invalid provider")
		return
	}
	if entry.Category == upstream.CategoryCookie {
		c.JSON(http.StatusOK, verdict(h.Checker.CheckWeb(rc, entry.ID, b.APIKey)))
		return
	}
	if entry.ID == "deepseek-web" {
		c.JSON(http.StatusOK, verdict(h.Checker.CheckDeepSeekWeb(rc, b.APIKey)))
		return
	}
	c.JSON(http.StatusOK, verdict(h.Checker.CheckRegistry(rc, entry, b.APIKey)))
}

// Test answers POST /api/providers/{id}/test: check a saved connection with its
// stored key and record the outcome on it. A provider the generic prober cannot
// judge answers "test not supported yet" and the row is not touched.
func (h *Providers) Test(c *gin.Context) {
	st := h.store()
	if st == nil || h.Checker == nil {
		storageDown(c)
		return
	}
	id := c.Param("id")
	conn, ok, err := st.Connections().Get(c.Request.Context(), id)
	if err != nil {
		storageDown(c)
		return
	}
	if !ok {
		flat(c, http.StatusNotFound, "Connection not found")
		return
	}
	res, status, msg := h.checkOne(c.Request.Context(), st, conn)
	if status != 0 {
		flat(c, status, msg)
		return
	}
	out := verdict(res.result)
	if res.refreshed {
		out["refreshed"] = true
	}
	out["latencyMs"] = res.latency
	out["testedAt"] = res.at.UTC().Format(time.RFC3339)
	c.JSON(http.StatusOK, out)
}

// CheckStored checks a stored connection's credential and records the outcome,
// for a background caller that has no request to answer.
func (h *Providers) CheckStored(ctx context.Context, st *repository.Store, conn repository.Connection) error {
	if _, status, msg := h.checkOne(ctx, st, conn); status != 0 {
		return errors.New(msg)
	}
	return nil
}

// checkResult is what one connection's key check came to.
type checkResult struct {
	result    Result
	refreshed bool
	latency   int64
	at        time.Time
}

// checkOne runs the key check and records the outcome. A non-zero status is a
// failure with that HTTP status and message; the single route and the batch
// share both rules.
func (h *Providers) checkOne(ctx context.Context, st *repository.Store, conn repository.Connection) (checkResult, int, string) {
	if conn.Corrupt {
		return checkResult{}, http.StatusConflict, "Connection data is unreadable"
	}
	key, _ := conn.Doc().GetString("apiKey")
	started := time.Now()

	var res Result
	refreshed := false
	switch {
	case upstream.NodeKind(conn.Provider) != "":
		node, found, nerr := st.Nodes().Get(ctx, conn.Provider)
		if nerr != nil {
			return checkResult{}, http.StatusServiceUnavailable, "Storage is not available"
		}
		if !found {
			return checkResult{}, http.StatusNotFound, "Provider node not found"
		}
		base, _ := node.Doc().GetString("baseUrl")
		model, _ := conn.Doc().GetString("defaultModel")
		res = h.Checker.CheckNode(ctx, Node{Type: node.Type, BaseURL: base}, key, model, true)
	case conn.AuthType == "oauth" && h.oauthEntry(conn.Provider):
		res, refreshed = h.checkLogin(ctx, conn.ID)
	case conn.AuthType == "cookie":
		res = h.Checker.CheckWeb(ctx, conn.Provider, key)
	case conn.Provider == "deepseek-web":
		res = h.Checker.CheckDeepSeekWeb(ctx, key)
	case conn.AuthType != "apikey":
		res = Result{Outcome: OutcomeUnsupported}
	default:
		entry, found := h.Registry.ByID(conn.Provider)
		if !found {
			res = Result{Outcome: OutcomeUnsupported}
		} else {
			res = h.Checker.CheckRegistry(ctx, entry, key)
		}
	}

	at := time.Now()
	if res.Outcome != OutcomeUnsupported {
		if err := st.Connections().RecordTest(ctx, conn.ID, res.Valid(), res.Outcome.Message(), at); err != nil {
			if errors.Is(err, document.ErrCorruptRow) {
				return checkResult{}, http.StatusConflict, "Connection data is unreadable"
			}
			return checkResult{}, http.StatusInternalServerError, "Failed to record the test"
		}
	}
	return checkResult{result: res, refreshed: refreshed, latency: at.Sub(started).Milliseconds(), at: at}, 0, ""
}

// ModelsList answers GET /api/providers/{id}/models. A node connection asks the
// node's own list with the saved key; a registry provider answers from the
// embedded list, its custom models added and its disabled ones removed, without
// a request.
func (h *Providers) ModelsList(c *gin.Context) {
	st := h.store()
	if st == nil || h.Checker == nil {
		storageDown(c)
		return
	}
	id := c.Param("id")
	rc := c.Request.Context()
	conn, ok, err := st.Connections().Get(rc, id)
	if err != nil {
		storageDown(c)
		return
	}
	if !ok {
		flat(c, http.StatusNotFound, "Connection not found")
		return
	}
	if conn.Corrupt {
		flat(c, http.StatusConflict, "Connection data is unreadable")
		return
	}

	if upstream.NodeKind(conn.Provider) != "" {
		node, found, nerr := st.Nodes().Get(rc, conn.Provider)
		if nerr != nil {
			storageDown(c)
			return
		}
		if !found {
			flat(c, http.StatusNotFound, "Provider node not found")
			return
		}
		base, _ := node.Doc().GetString("baseUrl")
		key, _ := conn.Doc().GetString("apiKey")
		list, out := h.Checker.ListNodeModels(rc, Node{Type: node.Type, BaseURL: base}, key)
		if out != OutcomeValid {
			flat(c, outcomeStatus[out], "Failed to fetch models: "+out.Message())
			return
		}
		c.JSON(http.StatusOK, gin.H{"provider": conn.Provider, "connectionId": conn.ID, "models": list})
		return
	}

	entry, found := h.Registry.ByID(conn.Provider)
	if !found {
		flat(c, http.StatusBadRequest, "Provider does not support models listing")
		return
	}
	models, err := catalog.RegistryModels(rc, st.KV(), entry)
	if err != nil {
		storageDown(c)
		return
	}
	// An OAuth account's provider can name its live list, which replaces the
	// embedded one; a provider whose list only describes models adds to it. Either
	// falls back to the embedded list when the live one cannot be read.
	if h.LiveCatalog != nil {
		listed := h.LiveCatalog.HasList(conn.Provider)
		if listed || conn.AuthType == "oauth" || conn.AuthType == "access_token" {
			if ids, live := h.LiveCatalog.Live(rc, conn.Provider, conn); live {
				build := catalog.LiveList
				if listed {
					build = catalog.MergedList
				}
				if fresh, lerr := build(rc, st.KV(), entry, ids); lerr == nil {
					models = fresh
				}
			}
		}
	}
	c.JSON(http.StatusOK, gin.H{"provider": conn.Provider, "connectionId": conn.ID, "models": models})
}

// Validate answers POST /api/provider-nodes/validate: does this address and
// key work, before a node exists. The address passes the same checks as a
// node's, and the dial guard decides about private addresses at connect time.
func (h *Nodes) Validate(c *gin.Context) {
	if h.Checker == nil {
		storageDown(c)
		return
	}
	var b struct {
		BaseURL string `json:"baseUrl"`
		APIKey  string `json:"apiKey"`
		Type    string `json:"type"`
		ModelID string `json:"modelId"`
	}
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &b, nodeValidateRules, nodeValidateAttrs) {
		return
	}
	typ := b.Type
	if typ == "" {
		typ = upstream.NodeTypeOpenAI
	}
	switch typ {
	case upstream.NodeTypeOpenAI, upstream.NodeTypeAnthropic, upstream.NodeTypeEmbedding:
	default:
		flat(c, http.StatusBadRequest, "Invalid provider node type")
		return
	}
	base, msg := cleanBaseURL(typ, strings.TrimSpace(b.BaseURL))
	if msg != "" {
		flat(c, http.StatusBadRequest, msg)
		return
	}
	if typ == upstream.NodeTypeEmbedding && strings.TrimSpace(b.ModelID) == "" {
		c.JSON(http.StatusOK, gin.H{"valid": false, "error": "Model ID required for embedding validation"})
		return
	}
	res := h.Checker.CheckNode(c.Request.Context(), Node{Type: typ, BaseURL: base}, b.APIKey, strings.TrimSpace(b.ModelID), false)
	c.JSON(http.StatusOK, verdict(res))
}

// oauthEntry reports whether a registry provider has a login, so its OAuth
// accounts can be checked here.
func (h *Providers) oauthEntry(provider string) bool {
	e, ok := h.Registry.ByID(provider)
	return ok && e.OAuth != nil && h.Refresher != nil
}

// checkLogin checks an OAuth account without asking the provider: it renews the
// token when it is due, then looks for one that has not run out. The outcome is
// one of a few fixed words.
func (h *Providers) checkLogin(ctx context.Context, id string) (Result, bool) {
	refreshed, err := h.Refresher.Ensure(ctx, id)
	switch {
	case err == nil:
		return Result{Outcome: OutcomeValid, Method: "refresh"}, refreshed
	case errors.Is(err, oauth.ErrExpired):
		return Result{Outcome: OutcomeReconnect}, false
	case errors.Is(err, oauth.ErrNoToken):
		return Result{Outcome: OutcomeNoToken}, false
	case errors.Is(err, oauth.ErrStorage):
		return Result{Outcome: OutcomeRefreshFailed}, false
	}
	return Result{Outcome: OutcomeRefreshFailed}, false
}

// batchModes are the connection groups POST /api/providers/test-batch accepts.
var batchModes = map[string]bool{
	"provider": true, "oauth": true, "free": true, "apikey": true, "compatible": true, "all": true,
}

const (
	// batchParallel is how many connections one batch tests at once.
	batchParallel = 3
	batchTimeout  = 5 * time.Minute
	modelsTimeout = 2 * time.Minute
)

type batchBody struct {
	Mode       string `json:"mode"`
	ProviderID string `json:"providerId"`
}

// TestBatch answers POST /api/providers/test-batch: every active connection in
// one group, each checked and recorded exactly as the single route does.
func (h *Providers) TestBatch(c *gin.Context) {
	st := h.store()
	if st == nil || h.Checker == nil {
		storageDown(c)
		return
	}
	var b batchBody
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &b, batchRules, nil) {
		return
	}
	if !batchModes[b.Mode] {
		flat(c, http.StatusBadRequest, "Invalid mode")
		return
	}
	if b.Mode == "provider" && b.ProviderID == "" {
		flat(c, http.StatusBadRequest, "providerId is required for this mode")
		return
	}
	rc := c.Request.Context()
	all, err := st.Connections().List(rc, repository.ConnFilter{})
	if err != nil {
		storageDown(c)
		return
	}
	conns := make([]repository.Connection, 0, len(all))
	for _, conn := range all {
		if conn.IsActive && h.inBatch(b, conn) {
			conns = append(conns, conn)
		}
	}
	bctx, cancel := context.WithTimeout(rc, batchTimeout)
	defer cancel()
	rows := make([]gin.H, len(conns))
	var g errgroup.Group
	g.SetLimit(batchParallel)
	for i, conn := range conns {
		g.Go(func() error {
			rows[i] = h.batchRow(bctx, st, conn)
			return nil
		})
	}
	_ = g.Wait()
	passed := 0
	for _, row := range rows {
		if row["valid"] == true {
			passed++
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"mode": b.Mode, "providerId": b.ProviderID, "results": rows,
		"testedAt": time.Now().UTC().Format(time.RFC3339),
		"summary":  gin.H{"total": len(rows), "passed": passed, "failed": len(rows) - passed},
	})
}

// inBatch reports whether one connection belongs to the requested group.
func (h *Providers) inBatch(b batchBody, conn repository.Connection) bool {
	node := upstream.NodeKind(conn.Provider) != ""
	switch b.Mode {
	case "all":
		return true
	case "compatible":
		return node
	case "provider":
		return conn.Provider == b.ProviderID
	case "oauth":
		return !node && conn.AuthType == "oauth"
	case "apikey":
		return !node && conn.AuthType == "apikey"
	case "free":
		e, ok := h.Registry.ByID(conn.Provider)
		return !node && ok && (e.Category == upstream.CategoryFree || e.Category == upstream.CategoryFreeTier)
	}
	return false
}

// batchRow is one connection's line in a batch answer. A connection that could
// not be checked is that line's failure, never the whole request's.
func (h *Providers) batchRow(ctx context.Context, st *repository.Store, conn repository.Connection) gin.H {
	row := gin.H{
		"provider": conn.Provider, "connectionId": conn.ID, "connectionName": conn.Name,
		"authType": conn.AuthType, "valid": false,
	}
	res, status, msg := h.checkOne(ctx, st, conn)
	if status != 0 {
		row["error"] = msg
		return row
	}
	if res.result.Valid() {
		row["valid"] = true
	} else {
		row["error"] = res.result.Outcome.Message()
	}
	row["latencyMs"] = res.latency
	row["testedAt"] = res.at.UTC().Format(time.RFC3339)
	return row
}

// TestModels answers POST /api/providers/{id}/test-models: a forced probe of the
// connection's own models, up to the list ceiling.
func (h *Providers) TestModels(c *gin.Context) {
	st := h.store()
	if st == nil || h.Probe == nil {
		storageDown(c)
		return
	}
	rc := c.Request.Context()
	conn, ok, err := st.Connections().Get(rc, c.Param("id"))
	if err != nil {
		storageDown(c)
		return
	}
	if !ok {
		flat(c, http.StatusNotFound, "Connection not found")
		return
	}
	if conn.Corrupt {
		flat(c, http.StatusConflict, "Connection data is unreadable")
		return
	}
	p, err := h.Probe()
	if err != nil {
		storageDown(c)
		return
	}
	pctx, cancel := context.WithTimeout(rc, modelsTimeout)
	defer cancel()
	results, err := p.All(pctx, conn)
	if err != nil {
		flat(c, http.StatusBadRequest, "This connection's models cannot be listed")
		return
	}
	if len(results) == 0 {
		flat(c, http.StatusBadRequest, "This connection names no model to test")
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"provider": conn.Provider, "connectionId": conn.ID, "results": results,
	})
}
