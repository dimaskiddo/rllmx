package handler

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/gateway/probe"
	"github.com/dimaskiddo/rllmx/internal/llm/catalog"
	"github.com/dimaskiddo/rllmx/internal/llm/oauth"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/store/document"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

const (
	maxBodyBytes   = 1 << 20
	maxPSDBytes    = 16 << 10
	maxPSDDepth    = 3
	maxNameBytes   = 256
	maxSecretBytes = 16 << 10

	maxOverrideHeaders = 20
	maxHeaderValue     = 8192
)

// The rule strings reuse the same bounds the storage path enforces, so a body
// refused by the rules could never have been stored.
var (
	providerAttrs = map[string]string{
		"apiKey": "API key", "displayName": "display name", "defaultModel": "default model",
		"globalPriority": "global priority",
	}
	nameRule     = "bail|sometimes|string|max_bytes:" + strconv.Itoa(maxNameBytes) + "|printable"
	secretRule   = "bail|sometimes|string|max_bytes:" + strconv.Itoa(maxSecretBytes) + "|printable"
	optionalName = "bail|sometimes|nullable|string|max_bytes:" + strconv.Itoa(maxNameBytes) + "|printable"

	providerCreateRules = map[string]any{
		"provider":       "bail|required|string|max_bytes:100|printable",
		"id":             "bail|sometimes|string|max_bytes:100|printable",
		"apiKey":         secretRule,
		"name":           nameRule,
		"displayName":    nameRule,
		"defaultModel":   optionalName,
		"globalPriority": "bail|sometimes|nullable|integer|between:0,1000000",
		"priority":       "bail|integer|between:1,1000000",
		"allowOverwrite": "bail|sometimes|boolean",
		"overwrite":      "bail|sometimes|boolean",
	}
	bulkAddRules = map[string]any{
		"provider": "bail|required|string|max_bytes:100|printable",
	}
	providerUpdateRules = map[string]any{
		"name":           "bail|sometimes|required|string|max_bytes:" + strconv.Itoa(maxNameBytes) + "|printable",
		"isActive":       "bail|sometimes|boolean",
		"priority":       "bail|sometimes|integer|between:1,1000000",
		"globalPriority": "bail|sometimes|nullable|integer|between:0,1000000",
		"defaultModel":   optionalName,
		"displayName":    optionalName,
		"apiKey":         secretRule,
	}
)

// blockedHeaders are request-structure and credential headers an override may
// never set.
var blockedHeaders = map[string]bool{
	"host": true, "content-length": true, "content-type": true, "connection": true,
	"transfer-encoding": true, "authorization": true, "cookie": true,
}

// Providers answers the provider-connection routes.
type Providers struct {
	Registry *upstream.Registry
	// OAuth says which logins the dashboard may offer; nil offers none.
	OAuth   *oauth.Service
	DB      func() *repository.Store
	Checker *Checker
	// Refresher renews and checks the tokens of OAuth accounts; nil leaves
	// those accounts untestable.
	Refresher LoginChecker
	// Enqueue asks for a background probe of a new or changed connection; nil
	// skips it.
	Enqueue func(connID string)
	// Probe tests a connection's models through the pipeline; nil leaves the
	// model-test route unavailable.
	Probe func() (*probe.Prober, error)
	// Agents carries the agent CLI versions a login sends; the headers the page
	// offers are rewritten to them so the page shows what the request will carry.
	Agents *upstream.Agents

	// LiveCatalog reads a provider's own live model list; nil leaves the
	// embedded list as the only answer.
	LiveCatalog *catalog.Guard

	// catalog is built on the first request and kept: the registry is read once
	// at start and the client ids never change while the process runs.
	catalog     []catalogProvider
	catalogOnce sync.Once

	// Fetch reads one fixed model-list address through the guarded client; nil
	// leaves the suggestion routes unavailable.
	Fetch func(ctx context.Context, address string) ([]byte, error)
	// The two lists are small and change slowly; each is kept for its own time.
	suggestMu   sync.Mutex
	suggestAt   map[string]time.Time
	suggestBody map[string][]suggestedModel
	kiloAt      time.Time
	kiloBody    []suggestedModel
}

// LoginChecker renews an OAuth account's token when it is due and says whether
// the account holds a usable one.
type LoginChecker interface {
	Ensure(ctx context.Context, id string) (refreshed bool, err error)
}

func (h *Providers) store() *repository.Store { return storeOf(h.DB) }

// storeOf opens a handler's store, or nil when the handler has none wired.
func storeOf(open func() *repository.Store) *repository.Store {
	if open == nil {
		return nil
	}
	return open()
}

// storageDown answers a failed or missing store without naming the cause.
func storageDown(c *gin.Context) {
	flat(c, http.StatusServiceUnavailable, "Storage is not available")
}

// List answers GET /api/providers.
func (h *Providers) List(c *gin.Context) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	rc := c.Request.Context()
	conns, err := st.Connections().List(rc, repository.ConnFilter{})
	if err != nil {
		storageDown(c)
		return
	}
	names := nodeNames(rc, st)
	out := make([]map[string]any, 0, len(conns))
	for _, conn := range conns {
		v := connectionView(conn)
		if upstream.NodeKind(conn.Provider) != "" && conn.Name == "" {
			if n := names[conn.Provider]; n != "" {
				v["name"] = n
			}
		}
		out = append(out, v)
	}
	// A provider that needs no credential is served by a virtual account, so it
	// reads Active on the page without a stored row.
	stored := map[string]bool{}
	for _, conn := range conns {
		stored[conn.Provider] = true
	}
	for _, e := range h.Registry.All() {
		if !e.NoAuth || stored[e.ID] {
			continue
		}
		out = append(out, map[string]any{
			"id": "noauth", "provider": e.ID, "name": "Public", "isActive": true, "noAuth": true,
		})
	}
	c.JSON(http.StatusOK, gin.H{"connections": out})
}

// nodeNames maps a provider node id to the name its page shows; a node with no
// name, or a store that cannot be read, adds nothing.
func nodeNames(ctx context.Context, st *repository.Store) map[string]string {
	out := map[string]string{}
	if st == nil {
		return out
	}
	nodes, err := st.Nodes().List(ctx, "")
	if err != nil {
		return out
	}
	for _, n := range nodes {
		if name := strings.TrimSpace(n.Name); name != "" {
			out[n.ID] = name
		}
	}
	return out
}

// Show answers GET /api/providers/{id}.
func (h *Providers) Show(c *gin.Context) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	conn, ok, err := st.Connections().Get(c.Request.Context(), c.Param("id"))
	if err != nil {
		storageDown(c)
		return
	}
	if !ok {
		flat(c, http.StatusNotFound, "Connection not found")
		return
	}
	c.JSON(http.StatusOK, gin.H{"connection": connectionView(conn)})
}

type createBody struct {
	ID                   string           `json:"id"`
	Provider             string           `json:"provider"`
	APIKey               string           `json:"apiKey"`
	Name                 string           `json:"name"`
	DisplayName          string           `json:"displayName"`
	GlobalPriority       *int64           `json:"globalPriority"`
	Priority             *int64           `json:"priority"`
	DefaultModel         *string          `json:"defaultModel"`
	AllowOverwrite       bool             `json:"allowOverwrite"`
	Overwrite            bool             `json:"overwrite"`
	ProviderSpecificData codec.RawMessage `json:"providerSpecificData"`
}

// Create answers POST /api/providers. Only pasted credentials are created here;
// an OAuth login has its own flow.
func (h *Providers) Create(c *gin.Context) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	var b createBody
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	shape := b
	shape.ProviderSpecificData = nil
	if !server.Check(c, &shape, providerCreateRules, providerAttrs) {
		return
	}
	conn, cerr := h.createConn(c.Request.Context(), st, b)
	if cerr != nil {
		h.createFailure(c, cerr)
		return
	}
	h.enqueue(conn.ID)
	c.JSON(http.StatusCreated, gin.H{"connection": connectionView(conn)})
}

// enqueue asks for a background probe of a changed connection; a nil hook does
// nothing, so a route wired without a probe runner still answers.
func (h *Providers) enqueue(id string) {
	if h.Enqueue != nil {
		h.Enqueue(id)
	}
}

// createFailure answers a failed create: a name conflict in its own shape, any
// other failure as a plain error.
func (h *Providers) createFailure(c *gin.Context, cerr *createErr) {
	if cerr.conflict != nil {
		c.JSON(http.StatusConflict, gin.H{
			"error": cerr.msg, "code": "PROVIDER_NAME_CONFLICT",
			"existingId": cerr.conflict.ExistingID, "existingName": cerr.conflict.ExistingName,
		})
		return
	}
	flat(c, cerr.status, cerr.msg)
}

// createErr is a create that failed: the status the caller answers with, or the
// name conflict it reports in its own shape.
type createErr struct {
	status   int
	msg      string
	conflict *repository.ErrNameConflict
}

// createTarget says what a new connection attaches to: a provider node, or a
// registry entry that takes a key or a cookie. cookie is true for the latter kind
// of secret.
func (h *Providers) createTarget(rc context.Context, st *repository.Store, provider string) (node *repository.Node, cookie bool, _ *createErr) {
	if upstream.NodeKind(provider) != "" {
		n, found, err := st.Nodes().Get(rc, provider)
		if err != nil {
			return nil, false, &createErr{status: http.StatusServiceUnavailable, msg: "Storage is not available"}
		}
		if !found {
			return nil, false, &createErr{status: http.StatusNotFound, msg: "Provider node not found"}
		}
		return &n, false, nil
	}
	e, ok := h.Registry.ByID(provider)
	if !ok {
		return nil, false, &createErr{status: http.StatusBadRequest, msg: "Invalid provider"}
	}
	switch e.Category {
	case upstream.CategoryAPIKey, upstream.CategoryFreeTier:
		return nil, false, nil
	case upstream.CategoryCookie:
		return nil, true, nil
	}
	return nil, false, &createErr{status: http.StatusBadRequest, msg: "Invalid provider"}
}

// cleanSecret validates the pasted key or cookie and returns what is stored.
func cleanSecret(raw string, cookie bool) (string, *createErr) {
	secretName := "API Key"
	if cookie {
		secretName = "Cookie value"
	}
	if strings.TrimSpace(raw) == "" {
		return "", &createErr{status: http.StatusBadRequest, msg: secretName + " is required"}
	}
	if len(raw) > maxSecretBytes || text.HasControl(raw) {
		return "", &createErr{status: http.StatusBadRequest, msg: "Invalid " + strings.ToLower(secretName)}
	}
	if !cookie {
		return raw, nil
	}
	// A pasted web credential is normalized before it is sealed: a bare token
	// stays as it is, a cookie header loses its spare spacing.
	parsed, ok := upstream.ParseWebCredential(raw)
	if !ok {
		return "", &createErr{status: http.StatusBadRequest, msg: "Invalid cookie value"}
	}
	return parsed, nil
}

// createConn runs one create after the request is bound and the store is known.
// Both the single add and the bulk add go through it, so a line of a pasted list
// is created exactly the way a filled form is.
func (h *Providers) createConn(rc context.Context, st *repository.Store, b createBody) (repository.Connection, *createErr) {
	provider := strings.TrimSpace(b.Provider)
	if id, ok := h.Registry.Resolve(provider); ok {
		provider = id
	}
	node, cookie, cerr := h.createTarget(rc, st, provider)
	if cerr != nil {
		return repository.Connection{}, cerr
	}
	secret, cerr := cleanSecret(b.APIKey, cookie)
	if cerr != nil {
		return repository.Connection{}, cerr
	}

	if text.HasControl(b.Name) || text.HasControl(b.DisplayName) || text.HasControl(b.Provider) {
		return repository.Connection{}, &createErr{status: http.StatusBadRequest, msg: "Invalid characters in the request"}
	}
	name := strings.TrimSpace(text.FirstNonEmpty(b.Name, b.DisplayName))
	if name == "" {
		if e, ok := h.Registry.ByID(provider); ok {
			name = e.Display.Name
		} else if node != nil {
			name = node.Name
		}
	}
	if name == "" {
		return repository.Connection{}, &createErr{status: http.StatusBadRequest, msg: "Name is required"}
	}
	if len(name) > maxNameBytes || text.HasControl(name) {
		return repository.Connection{}, &createErr{status: http.StatusBadRequest, msg: "Invalid name"}
	}

	psd, perr := cleanPSD(b.ProviderSpecificData)
	if perr != "" {
		return repository.Connection{}, &createErr{status: http.StatusBadRequest, msg: perr}
	}
	if node != nil {
		psd = nodeFields(*node)
	}

	fields := map[string]string{"apiKey": document.Encode(secret), "testStatus": `"unknown"`}
	if v := strings.TrimSpace(b.DisplayName); v != "" && len(v) <= maxNameBytes && !text.HasControl(v) {
		fields["displayName"] = document.Encode(v)
	}
	if b.GlobalPriority != nil {
		fields["globalPriority"] = strconv.FormatInt(*b.GlobalPriority, 10)
	}
	if b.DefaultModel != nil && len(*b.DefaultModel) <= maxNameBytes && !text.HasControl(*b.DefaultModel) {
		fields["defaultModel"] = document.Encode(*b.DefaultModel)
	}
	authType := "apikey"
	if cookie {
		authType = "cookie"
	}
	overwrite := b.ID != "" || b.AllowOverwrite || b.Overwrite
	var priority int64
	if b.Priority != nil {
		priority = *b.Priority
	}
	conn, err := st.Connections().Create(rc, repository.ConnInput{
		Provider: provider, AuthType: authType, Name: name, Fields: fields, PSD: psd, Priority: priority,
	}, &overwrite)
	if err != nil {
		var conflict *repository.ErrNameConflict
		if errors.As(err, &conflict) {
			return repository.Connection{}, &createErr{status: http.StatusConflict, msg: "A connection with this name already exists", conflict: conflict}
		}
		return repository.Connection{}, &createErr{status: http.StatusInternalServerError, msg: "Failed to create provider"}
	}
	return conn, nil
}

// maxBulkAdd bounds one pasted list.
const maxBulkAdd = 100

// bulkAddBody is one pasted list: a provider and one credential per line,
// written as "name|secret" or as a bare secret named after its place.
type bulkAddBody struct {
	Provider string `json:"provider"`
	Entries  string `json:"entries"`
}

// BulkCreate answers POST /api/providers/bulk: every line runs the same create
// a filled form runs, and the answer is one result per line. A failed line does
// not stop the others.
func (h *Providers) BulkCreate(c *gin.Context) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	var b bulkAddBody
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &b, bulkAddRules, nil) {
		return
	}
	provider := strings.TrimSpace(b.Provider)
	lines := strings.Split(b.Entries, "\n")
	results := make([]gin.H, 0, len(lines))
	rc := c.Request.Context()
	llmKeys := 0
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if len(results) >= maxBulkAdd {
			flat(c, http.StatusBadRequest, "Too many entries")
			return
		}
		// A key of the `LLM|id|secret` shape is one opaque credential, not a
		// `name|key` pair: it keeps every segment and is named for its kind.
		name, secret := "", line
		if strings.HasPrefix(strings.ToLower(line), "llm|") {
			llmKeys++
			name = "LLM " + strconv.Itoa(llmKeys)
		} else if n, s, ok := strings.Cut(line, "|"); ok {
			name, secret = strings.TrimSpace(n), strings.TrimSpace(s)
		}
		if name == "" {
			name = "Key " + strconv.Itoa(i+1)
		}
		entry := gin.H{"line": i + 1, "name": name}
		conn, cerr := h.createConn(rc, st, createBody{Provider: provider, Name: name, APIKey: secret})
		switch {
		case cerr != nil:
			entry["error"] = cerr.msg
			if cerr.conflict != nil {
				entry["existingId"] = cerr.conflict.ExistingID
			}
		default:
			entry["connectionId"] = conn.ID
		}
		results = append(results, entry)
	}
	c.JSON(http.StatusOK, gin.H{"results": results})
}

// nodeFields are the node values a connection copies, as a JSON object.
func nodeFields(n repository.Node) string {
	d := n.Doc()
	out := map[string]any{"nodeName": n.Name}
	for _, k := range []string{"prefix", "apiType", "baseUrl"} {
		if v, ok := d.GetString(k); ok {
			out[k] = v
		}
	}
	raw, _ := codec.Marshal(out)
	return string(raw)
}

// refusedUpdate are the fields only the server writes: credentials, health and
// locks, and the values a node connection copies from its node.
var refusedUpdate = []string{
	"accessToken", "refreshToken", "idToken", "expiresAt", "expiresIn", "tokenType", "scope", "projectId",
	"testStatus", "lastError", "lastErrorAt", "lastTested", "errorCode", "rateLimitedUntil", "backoffLevel",
	"consecutiveUseCount", "lastUsedAt", "lastRefreshAt", "provider", "authType", "email", "id", "createdAt", "updatedAt",
}

var nodeOwned = []string{"prefix", "apiType", "baseUrl", "nodeName"}

// Update answers PUT /api/providers/{id}.
func (h *Providers) Update(c *gin.Context) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	id := c.Param("id")
	rc := c.Request.Context()
	existing, ok, err := st.Connections().Get(rc, id)
	if err != nil {
		storageDown(c)
		return
	}
	if !ok {
		flat(c, http.StatusNotFound, "Connection not found")
		return
	}
	if existing.Corrupt {
		flat(c, http.StatusConflict, "Connection data is unreadable")
		return
	}

	var raw map[string]codec.RawMessage
	if err := bindJSON(c, &raw); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, patchValues(raw), providerUpdateRules, providerAttrs) {
		return
	}
	for _, f := range refusedUpdate {
		if _, set := raw[f]; set {
			flat(c, http.StatusBadRequest, "Field "+f+" cannot be changed here")
			return
		}
	}
	for _, f := range nodeOwned {
		if _, set := raw[f]; set {
			flat(c, http.StatusBadRequest, "Field "+f+" belongs to the provider node")
			return
		}
	}

	patch := repository.ConnPatch{Fields: map[string]string{}}
	var psdSet map[string]string
	var psdRemove []string
	for key, val := range raw {
		if key == "providerSpecificData" {
			set, remove, msg := splitPSD(val)
			if msg != "" {
				flat(c, http.StatusBadRequest, msg)
				return
			}
			psdSet, psdRemove = set, remove
			continue
		}
		if msg := patchField(&patch, existing, key, val); msg != "" {
			flat(c, http.StatusBadRequest, msg)
			return
		}
	}
	if len(psdSet) > 0 || len(psdRemove) > 0 {
		for _, k := range nodeOwned {
			if _, set := psdSet[k]; set && upstream.NodeKind(existing.Provider) != "" {
				flat(c, http.StatusBadRequest, "Field "+k+" belongs to the provider node")
				return
			}
		}
	}

	updated := existing
	if patch.Name != nil || patch.IsActive != nil || patch.Priority != nil || len(patch.Fields) > 0 {
		if updated, err = st.Connections().Update(rc, id, patch); err != nil {
			updateFailed(c, err)
			return
		}
	}
	if len(psdSet) > 0 || len(psdRemove) > 0 {
		if err := st.Connections().PatchPSD(rc, id, psdSet, psdRemove); err != nil {
			updateFailed(c, err)
			return
		}
		if updated, _, err = st.Connections().Get(rc, id); err != nil {
			storageDown(c)
			return
		}
	}
	if updated.IsActive {
		h.enqueue(updated.ID)
	}
	c.JSON(http.StatusOK, gin.H{"connection": connectionView(updated)})
}

// patchValues decodes the patch fields a rule names, which read a plain value.
// patchField still applies the raw form, and a field no rule names, such as the
// nested provider data, is never decoded here.
func patchValues(raw map[string]codec.RawMessage) map[string]any {
	out := make(map[string]any, len(providerUpdateRules))
	for key := range providerUpdateRules {
		val, ok := raw[key]
		if !ok {
			continue
		}
		var v any
		if codec.Unmarshal(val, &v) == nil {
			out[key] = v
		}
	}
	return out
}

// patchField folds one edited field into patch. It returns the refusal text,
// or "" when the field was taken or is not one the edit form may change.
func patchField(patch *repository.ConnPatch, existing repository.Connection, key string, val codec.RawMessage) string {
	switch key {
	case "name":
		var s string
		if codec.Unmarshal(val, &s) != nil || strings.TrimSpace(s) == "" || len(s) > maxNameBytes || text.HasControl(s) {
			return "Invalid name"
		}
		s = strings.TrimSpace(s)
		patch.Name = &s
	case "isActive":
		var v bool
		if codec.Unmarshal(val, &v) != nil {
			return "Invalid isActive"
		}
		patch.IsActive = &v
	case "priority":
		var v int64
		if codec.Unmarshal(val, &v) != nil || v < 1 || v > 1_000_000 {
			return "Invalid priority"
		}
		patch.Priority = &v
	case "globalPriority":
		var v *int64
		if codec.Unmarshal(val, &v) != nil || (v != nil && (*v < 0 || *v > 1_000_000)) {
			return "Invalid globalPriority"
		}
		if v == nil {
			patch.Fields[key] = "null"
		} else {
			patch.Fields[key] = strconv.FormatInt(*v, 10)
		}
	case "defaultModel", "displayName":
		var v *string
		if codec.Unmarshal(val, &v) != nil || (v != nil && (len(*v) > maxNameBytes || text.HasControl(*v))) {
			return "Invalid " + key
		}
		if v == nil {
			patch.Fields[key] = "null"
		} else {
			patch.Fields[key] = document.Encode(*v)
		}
	case "apiKey":
		return patchAPIKey(patch, existing, val)
	default:
		// Anything else is dropped rather than stored: the list is fixed.
	}
	return ""
}

// patchAPIKey rotates the stored secret. An empty key keeps the saved one: the
// edit form cannot read it back. A cookie row rotates like a key row; its value
// is normalized the same way a new one is.
func patchAPIKey(patch *repository.ConnPatch, existing repository.Connection, val codec.RawMessage) string {
	var v string
	if codec.Unmarshal(val, &v) != nil || len(v) > maxSecretBytes || text.HasControl(v) {
		return "Invalid api key"
	}
	if v == "" || (existing.AuthType != "apikey" && existing.AuthType != "cookie") {
		return ""
	}
	if existing.AuthType == "cookie" {
		parsed, ok := upstream.ParseWebCredential(v)
		if !ok {
			return "Invalid cookie value"
		}
		v = parsed
	}
	patch.Fields["apiKey"] = document.Encode(v)
	return ""
}

func updateFailed(c *gin.Context, err error) {
	if errors.Is(err, repository.ErrNotFound) {
		flat(c, http.StatusNotFound, "Connection not found")
		return
	}
	if errors.Is(err, document.ErrCorruptRow) {
		flat(c, http.StatusConflict, "Connection data is unreadable")
		return
	}
	flat(c, http.StatusInternalServerError, "Failed to update connection")
}

// Delete answers DELETE /api/providers/{id}.
func (h *Providers) Delete(c *gin.Context) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	deleted, err := st.Connections().Delete(c.Request.Context(), c.Param("id"))
	if err != nil {
		flat(c, http.StatusInternalServerError, "Failed to delete connection")
		return
	}
	if !deleted {
		flat(c, http.StatusNotFound, "Connection not found")
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Connection deleted successfully"})
}

// Overrides answers GET /api/providers/{id}/overrides.
func (h *Providers) Overrides(c *gin.Context) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	canonical, ok := h.canonical(c.Param("id"))
	if !ok {
		flat(c, http.StatusNotFound, "Provider not found")
		return
	}
	set, err := st.Settings().Effective(c.Request.Context())
	if err != nil {
		storageDown(c)
		return
	}
	headers := map[string]string{}
	if raw, found := set.GetRaw("providerOverrides"); found {
		headers = upstream.HeaderOverrides(raw, canonical)
	}
	builtin := map[string]string{}
	if e, ok := h.Registry.ByID(canonical); ok {
		builtin = e.BuiltinHeaders()
	}
	// A saved header often copies a built-in one, so both are shown and sent at
	// the live version rather than the one the operator happened to save.
	h.Agents.Rewrite(headers)
	h.Agents.Rewrite(builtin)
	c.JSON(http.StatusOK, gin.H{"headers": headers, "builtinHeaders": builtin})
}

// SetOverrides answers PUT /api/providers/{id}/overrides.
func (h *Providers) SetOverrides(c *gin.Context) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	canonical, ok := h.canonical(c.Param("id"))
	if !ok {
		flat(c, http.StatusNotFound, "Provider not found")
		return
	}
	var body struct {
		Headers map[string]any `json:"headers"`
	}
	if err := bindJSON(c, &body); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	clean, msg := cleanHeaders(body.Headers)
	if msg != "" {
		flat(c, http.StatusBadRequest, msg)
		return
	}
	value := "null"
	if len(clean) > 0 {
		raw, _ := codec.Marshal(map[string]any{"headers": clean})
		value = string(raw)
	}
	if err := st.Settings().MergeObjectField(c.Request.Context(), "providerOverrides", canonical, value); err != nil {
		flat(c, http.StatusInternalServerError, "Failed to save overrides")
		return
	}
	if clean == nil {
		clean = map[string]string{}
	}
	c.JSON(http.StatusOK, gin.H{"headers": clean})
}

// SetThinking answers PUT /api/providers/{id}/thinking: it fixes one provider's
// thinking level, or clears it with an empty level. The entry is written alone,
// so two providers saved back to back keep both.
func (h *Providers) SetThinking(c *gin.Context) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	canonical, ok := h.canonical(c.Param("id"))
	if !ok {
		flat(c, http.StatusNotFound, "Provider not found")
		return
	}
	var body struct {
		Level string `json:"level"`
	}
	if err := bindJSON(c, &body); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if body.Level != "" && !translate.ValidOverrideLevel(body.Level) {
		flat(c, http.StatusBadRequest, "Invalid thinking level")
		return
	}
	value := "null"
	if body.Level != "" {
		raw, _ := codec.Marshal(map[string]string{"mode": body.Level})
		value = string(raw)
	}
	if err := st.Settings().MergeObjectField(c.Request.Context(), "providerThinking", canonical, value); err != nil {
		flat(c, http.StatusInternalServerError, "Failed to save thinking level")
		return
	}
	c.JSON(http.StatusOK, gin.H{"level": body.Level})
}

// canonical turns an id or alias into the registry id; a node id is its own.
func (h *Providers) canonical(id string) (string, bool) {
	if upstream.NodeKind(id) != "" {
		return id, true
	}
	return h.Registry.Resolve(id)
}

// cleanHeaders validates an override payload. Empty values are dropped, and a
// payload with no headers left clears the override.
func cleanHeaders(in map[string]any) (map[string]string, string) {
	out := map[string]string{}
	for name, v := range in {
		if v == nil {
			continue
		}
		s, isString := v.(string)
		if !isString {
			return nil, "Invalid value for header " + safeName(name)
		}
		if s == "" {
			continue
		}
		if !headerName(name) {
			return nil, "Invalid header name"
		}
		if blockedHeaders[strings.ToLower(name)] {
			return nil, "Header " + name + " cannot be overridden"
		}
		if text.HasControl(s) {
			return nil, "Invalid value for header " + name
		}
		if len(s) > maxHeaderValue {
			return nil, "Header " + name + " value is too long"
		}
		out[name] = s
	}
	if len(out) > maxOverrideHeaders {
		return nil, "Too many headers"
	}
	if len(out) == 0 {
		return nil, ""
	}
	return out, ""
}

func headerName(n string) bool {
	if n == "" || len(n) > 128 {
		return false
	}
	for _, r := range n {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

func safeName(n string) string {
	if headerName(n) {
		return n
	}
	return "(invalid name)"
}

// bindJSON decodes the request body into v, refusing one over 1 MiB.
func bindJSON(c *gin.Context, v any) error { return bindJSONCapped(c, v, maxBodyBytes) }

// bindJSONCapped decodes one JSON value from the request body, refusing a body
// over limit bytes or one that holds more than one value.
func bindJSONCapped(c *gin.Context, v any, limit int64) error {
	r := c.Request
	r.Body = http.MaxBytesReader(c.Writer, r.Body, limit)
	dec := codec.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("more than one JSON value")
	}
	return nil
}

// cleanPSD validates a providerSpecificData object from a client and returns it
// as JSON text, or "" with a message.
func cleanPSD(raw codec.RawMessage) (string, string) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", ""
	}
	if len(raw) > maxPSDBytes {
		return "", "providerSpecificData is too large"
	}
	r := gjson.ParseBytes(raw)
	if !r.IsObject() {
		return "", "providerSpecificData must be an object"
	}
	if jsonDepth(r) > maxPSDDepth {
		return "", "providerSpecificData is nested too deeply"
	}
	return string(raw), ""
}

func jsonDepth(r gjson.Result) int {
	deepest := 0
	if r.IsObject() || r.IsArray() {
		r.ForEach(func(_, v gjson.Result) bool {
			deepest = max(deepest, jsonDepth(v))
			return true
		})
		return deepest + 1
	}
	return 0
}

// splitPSD turns an update's providerSpecificData into keys to set and keys to
// remove; a null value removes. The mask a view shows in place of a credential
// is never a value: a client that sends it back leaves the stored one alone.
func splitPSD(raw codec.RawMessage) (set map[string]string, remove []string, msg string) {
	if _, bad := cleanPSD(raw); bad != "" {
		return nil, nil, bad
	}
	r := gjson.ParseBytes(raw)
	if !r.IsObject() {
		return nil, nil, "providerSpecificData must be an object"
	}
	set = map[string]string{}
	r.ForEach(func(k, v gjson.Result) bool {
		if v.Type == gjson.Null {
			remove = append(remove, k.String())
		} else if v.String() != maskedValue {
			set[k.String()] = v.Raw
		}
		return true
	})
	return set, remove, ""
}
