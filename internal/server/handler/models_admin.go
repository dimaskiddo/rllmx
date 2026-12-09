package handler

import (
	"context"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/gateway/catalog"
	"github.com/dimaskiddo/rllmx/internal/llm/routing"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/document"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

const maxDisabledIDs = 2000

// The model, alias and owner bounds are the ones routing and the stored keys
// already use.
var (
	modelRule = "bail|required|string|max_bytes:" + strconv.Itoa(comboModelBytes) + "|printable"
	ownerRule = "bail|required|string|max_bytes:" + strconv.Itoa(comboNameBytes) + "|printable"

	modelTestRules = map[string]any{
		"model": modelRule,
		"kind":  "bail|sometimes|string|in:llm",
	}
	aliasRules = map[string]any{
		"model": modelRule,
		"alias": ownerRule,
	}
	aliasDeleteRules = map[string]any{"alias": ownerRule}
	customModelRules = map[string]any{
		"providerAlias": ownerRule,
		"id":            modelRule,
		"name":          "bail|sometimes|string|max_bytes:" + strconv.Itoa(comboModelBytes) + "|printable",
		"type":          "bail|sometimes|string|max_bytes:32|printable",
	}
	customModelQueryRules = map[string]any{
		"providerAlias": ownerRule,
		"id":            modelRule,
		"type":          "bail|sometimes|string|max_bytes:32|printable",
	}
	disableModelsRules = map[string]any{
		"providerAlias": ownerRule,
		"ids":           "bail|required|array|max:" + strconv.Itoa(maxDisabledIDs),
		"ids.*":         "bail|string|max_bytes:" + strconv.Itoa(comboModelBytes) + "|printable",
	}
	enableModelsRules = map[string]any{
		"providerAlias": ownerRule,
		"id":            "bail|sometimes|string|max_bytes:" + strconv.Itoa(comboModelBytes) + "|printable",
	}
	clearCooldownRules = map[string]any{
		"action":   "bail|required|in:clearCooldown",
		"provider": ownerRule,
		"model":    modelRule,
	}
)

// modelAdminCaps is the capability part the model page reads.
type modelAdminCaps struct {
	Vision        bool `json:"vision"`
	Audio         bool `json:"audio"`
	Search        bool `json:"search"`
	Reasoning     bool `json:"reasoning"`
	ContextWindow int  `json:"contextWindow"`
	MaxOutput     int  `json:"maxOutput"`
}

// modelAdminView is one model as the dashboard lists it.
type modelAdminView struct {
	Provider string `json:"provider"`
	// ProviderID is the registry id a request resolves to, while Provider is the
	// alias the page shows. A member named by a probe carries the id.
	ProviderID  string         `json:"providerId"`
	Model       string         `json:"model"`
	Name        string         `json:"name"`
	FullModel   string         `json:"fullModel"`
	RoutedModel string         `json:"routedModel"`
	Alias       string         `json:"alias"`
	Caps        modelAdminCaps `json:"caps"`
	Source      string         `json:"source"`
	Kind        string         `json:"kind,omitempty"`
}

func (m *Models) store() *repository.Store { return storeOf(m.DB) }

func (m *Models) changed() {
	if m.Changed != nil {
		m.Changed()
	}
}

// AdminList answers GET /api/models: every registry model with its capabilities
// and the alias that resolves to it.
func (m *Models) AdminList(c *gin.Context) {
	st := m.store()
	if st == nil || m.Registry == nil {
		storageDown(c)
		return
	}
	rc := c.Request.Context()
	aliases, err := st.KV().List(rc, repository.ScopeModelAliases)
	if err != nil {
		storageDown(c)
		return
	}
	m.refreshDeclared(rc)
	entries := m.Registry.All()
	lists, err := catalog.RegistryAll(rc, st.KV(), entries)
	if err != nil {
		storageDown(c)
		return
	}
	byTarget := aliasTargets(m.Registry, aliases)
	out := make([]modelAdminView, 0, len(entries))
	for i, e := range entries {
		owner := e.Alias
		if owner == "" {
			owner = e.ID
		}
		for _, mm := range lists[i] {
			full := owner + "/" + mm.ID
			v := modelAdminView{
				Provider: owner, ProviderID: e.ID, Model: mm.ID, Name: mm.Name, FullModel: full,
				RoutedModel: full, Alias: mm.ID, Source: mm.Source, Kind: mm.Kind,
			}
			if a, ok := byTarget[e.ID+"/"+mm.ID]; ok {
				v.Alias = a
			}
			if m.Caps != nil {
				c := m.Caps.For(e.ID, mm.ID)
				v.Caps = modelAdminCaps{Vision: c.Vision, Audio: c.AudioInput, Search: c.Search, Reasoning: c.Reasoning, ContextWindow: c.ContextWindow, MaxOutput: c.MaxOutput}
			}
			out = append(out, v)
		}
	}
	c.JSON(http.StatusOK, gin.H{"models": out})
}

// aliasTargets maps "<provider id>/<model>" to the first alias naming it, so the
// list answers in the direction the resolver reads.
func aliasTargets(reg *upstream.Registry, aliases map[string]string) map[string]string {
	names := make([]string, 0, len(aliases))
	for k := range aliases {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make(map[string]string, len(names))
	for _, a := range names {
		p, model, ok := routing.ParseAlias(aliases[a])
		if !ok {
			continue
		}
		id := p
		if resolved, ok := reg.Resolve(p); ok {
			id = resolved
		}
		if _, seen := out[id+"/"+model]; !seen {
			out[id+"/"+model] = a
		}
	}
	return out
}

// Aliases answers GET /api/models/alias: the stored map, alias to target.
func (m *Models) Aliases(c *gin.Context) {
	st := m.store()
	if st == nil {
		storageDown(c)
		return
	}
	raw, err := st.KV().List(c.Request.Context(), repository.ScopeModelAliases)
	if err != nil {
		storageDown(c)
		return
	}
	out := make(map[string]string, len(raw))
	for alias, v := range raw {
		if p, model, ok := routing.ParseAlias(v); ok {
			out[alias] = p + "/" + model
		}
	}
	c.JSON(http.StatusOK, gin.H{"aliases": out})
}

// SetAlias answers PUT /api/models/alias. The map is stored alias to target,
// the one direction the resolver reads.
func (m *Models) SetAlias(c *gin.Context) {
	st := m.store()
	if st == nil {
		storageDown(c)
		return
	}
	var b struct {
		Model string `json:"model"`
		Alias string `json:"alias"`
	}
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &b, aliasRules, nil) {
		return
	}
	model, alias := strings.TrimSpace(b.Model), strings.TrimSpace(b.Alias)
	if !strings.Contains(model, "/") {
		flat(c, http.StatusBadRequest, "The model must be provider/model")
		return
	}
	if strings.Contains(alias, "/") {
		flat(c, http.StatusBadRequest, "Invalid alias")
		return
	}
	rc := c.Request.Context()
	if msg, err := m.aliasBlocked(rc, st, alias); err != nil {
		storageDown(c)
		return
	} else if msg != "" {
		flat(c, http.StatusBadRequest, msg)
		return
	}
	existing, ok, err := st.KV().Get(rc, repository.ScopeModelAliases, alias)
	if err != nil {
		storageDown(c)
		return
	}
	if ok {
		if p, mm, parsed := routing.ParseAlias(existing); !parsed || p+"/"+mm != model {
			flat(c, http.StatusConflict, "The alias already names another model")
			return
		}
	}
	if err := st.KV().Set(rc, repository.ScopeModelAliases, alias, document.Encode(model)); err != nil {
		flat(c, http.StatusInternalServerError, "Failed to update alias")
		return
	}
	m.changed()
	c.JSON(http.StatusOK, gin.H{"success": true, "model": model, "alias": alias})
}

// DeleteAlias answers DELETE /api/models/alias?alias=.
func (m *Models) DeleteAlias(c *gin.Context) {
	st := m.store()
	if st == nil {
		storageDown(c)
		return
	}
	query := map[string]any{"alias": c.Query("alias")}
	if !server.Check(c, query, aliasDeleteRules, nil) {
		return
	}
	alias := strings.TrimSpace(c.Query("alias"))
	if err := st.KV().Delete(c.Request.Context(), repository.ScopeModelAliases, alias); err != nil {
		flat(c, http.StatusInternalServerError, "Failed to delete alias")
		return
	}
	m.changed()
	c.JSON(http.StatusOK, gin.H{"success": true})
}

// aliasBlocked refuses an alias that would shadow a name routing already uses.
func (m *Models) aliasBlocked(rc context.Context, st *repository.Store, alias string) (string, error) {
	if m.Registry != nil && m.Registry.Reserved(alias) {
		return "The alias is a provider name", nil
	}
	combos, err := st.Combos().List(rc)
	if err != nil {
		return "", err
	}
	for _, c := range combos {
		if c.Name == alias {
			return "The alias is a combo name", nil
		}
	}
	nodes, err := st.Nodes().List(rc, "")
	if err != nil {
		return "", err
	}
	for _, n := range nodes {
		if p, _ := n.Doc().GetString("prefix"); p != "" && p == alias {
			return "The alias is a node prefix", nil
		}
	}
	return "", nil
}

// CustomModels answers GET /api/models/custom with the stored values.
func (m *Models) CustomModels(c *gin.Context) {
	st := m.store()
	if st == nil {
		storageDown(c)
		return
	}
	raw, err := st.KV().List(c.Request.Context(), repository.ScopeCustomModels)
	if err != nil {
		storageDown(c)
		return
	}
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]codec.RawMessage, 0, len(keys))
	for _, k := range keys {
		out = append(out, codec.RawMessage(raw[k]))
	}
	c.JSON(http.StatusOK, gin.H{"models": out})
}

// refreshDeclared reloads what the operator declared about custom models, so a
// vision or reasoning custom model sorts and adapts as one. A read failure
// leaves the previous set alone.
func (m *Models) refreshDeclared(rc context.Context) {
	if m.Caps == nil {
		return
	}
	st := m.store()
	if st == nil {
		return
	}
	if err := catalog.LoadDeclared(rc, st.KV(), m.Caps); err != nil && m.Log != nil {
		m.Log.Warnf("models: reloading custom model capabilities failed: %v", err)
	}
}

// AddCustomModel answers POST /api/models/custom: one upsert.
func (m *Models) AddCustomModel(c *gin.Context) {
	st := m.store()
	if st == nil {
		storageDown(c)
		return
	}
	var b struct {
		ProviderAlias string           `json:"providerAlias"`
		ID            string           `json:"id"`
		Type          string           `json:"type"`
		Name          string           `json:"name"`
		Caps          map[string]*bool `json:"caps"`
		Transport     string           `json:"transport"`
	}
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &b, customModelRules, nil) {
		return
	}
	owner, id, kind, msg := m.customTarget(c, st, b.ProviderAlias, b.ID, b.Type)
	if msg != "" {
		flat(c, http.StatusBadRequest, msg)
		return
	}
	rc := c.Request.Context()
	key := catalog.CustomKey(owner, id, kind)
	stored := catalog.CustomModel{}
	existing, ok, err := st.KV().Get(rc, repository.ScopeCustomModels, key)
	if err != nil {
		storageDown(c)
		return
	}
	if ok {
		_ = codec.Unmarshal([]byte(existing), &stored)
	}
	stored.ProviderAlias, stored.ID, stored.Type = owner, id, kind
	if name := strings.TrimSpace(b.Name); name != "" {
		if len(name) > comboModelBytes || text.HasControl(name) {
			flat(c, http.StatusBadRequest, "Invalid custom model name")
			return
		}
		stored.Name = name
	} else if stored.Name == "" {
		stored.Name = id
	}
	if len(b.Caps) > 0 {
		// A flag the dialog did not send stays undeclared: the resolved table
		// decides it, and an omitted box on the add form is not "off".
		stored.Caps = map[string]bool{}
		for _, k := range []string{"vision", "reasoning", "audio"} {
			if v, ok := b.Caps[k]; ok && v != nil {
				stored.Caps[k] = *v
			}
		}
	}
	if kind == upstream.KindSTT && strings.TrimSpace(b.Transport) == "gemini-live" {
		stored.Transport = "gemini-live"
	} else if kind != upstream.KindSTT {
		stored.Transport = ""
	}
	body, err := codec.Marshal(stored)
	if err != nil {
		flat(c, http.StatusInternalServerError, "Failed to add custom model")
		return
	}
	if err := st.KV().Set(rc, repository.ScopeCustomModels, key, string(body)); err != nil {
		flat(c, http.StatusInternalServerError, "Failed to add custom model")
		return
	}
	m.refreshDeclared(rc)
	c.JSON(http.StatusOK, gin.H{"success": true, "added": !ok})
}

// DeleteCustomModel answers DELETE /api/models/custom?providerAlias&id&type.
func (m *Models) DeleteCustomModel(c *gin.Context) {
	st := m.store()
	if st == nil {
		storageDown(c)
		return
	}
	q := c.Request
	query := map[string]any{"providerAlias": q.URL.Query().Get("providerAlias"), "id": q.URL.Query().Get("id"), "type": q.URL.Query().Get("type")}
	if !server.Check(c, query, customModelQueryRules, nil) {
		return
	}
	owner, id, kind, msg := m.customTarget(c, st, q.URL.Query().Get("providerAlias"), q.URL.Query().Get("id"), q.URL.Query().Get("type"))
	if msg != "" {
		flat(c, http.StatusBadRequest, msg)
		return
	}
	rc := c.Request.Context()
	if err := st.KV().Delete(rc, repository.ScopeCustomModels, catalog.CustomKey(owner, id, kind)); err != nil {
		flat(c, http.StatusInternalServerError, "Failed to delete custom model")
		return
	}
	m.refreshDeclared(rc)
	c.JSON(http.StatusOK, gin.H{"success": true})
}

// customTarget validates a custom model's owner, id and kind.
func (m *Models) customTarget(c *gin.Context, st *repository.Store, provider, id, kind string) (string, string, string, string) {
	provider, id = strings.TrimSpace(provider), strings.TrimSpace(id)
	if provider == "" || id == "" {
		return "", "", "", "providerAlias and id required"
	}
	if !m.knownProvider(c.Request.Context(), st, provider) {
		return "", "", "", "Unknown provider"
	}
	kind = strings.TrimSpace(kind)
	if kind == "" {
		kind = upstream.KindLLM
	}
	if !upstream.KnownKind(kind) {
		return "", "", "", "Unknown model type"
	}
	return provider, id, kind, ""
}

// knownProvider reports whether a name is a registry provider or a node.
func (m *Models) knownProvider(rc context.Context, st *repository.Store, name string) bool {
	if m.Registry != nil && m.Registry.Reserved(name) {
		return true
	}
	nodes, err := st.Nodes().List(rc, "")
	if err != nil {
		return false
	}
	for _, n := range nodes {
		if p, _ := n.Doc().GetString("prefix"); n.ID == name || (p != "" && p == name) {
			return true
		}
	}
	return false
}

// DisabledModels answers GET /api/models/disabled, one owner or every owner.
func (m *Models) DisabledModels(c *gin.Context) {
	st := m.store()
	if st == nil {
		storageDown(c)
		return
	}
	rc := c.Request.Context()
	if name := strings.TrimSpace(c.Query("providerAlias")); name != "" {
		list, err := st.KV().DisabledModels(rc, name)
		if err != nil {
			storageDown(c)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ids": list})
		return
	}
	raw, err := st.KV().List(rc, repository.ScopeDisabledModels)
	if err != nil {
		storageDown(c)
		return
	}
	out := make(map[string][]string, len(raw))
	for k, v := range raw {
		out[k] = repository.StoredStrings(v)
	}
	c.JSON(http.StatusOK, gin.H{"disabled": out})
}

// DisableModels answers POST /api/models/disabled: the request's ids are added
// to the owner's list as a set union.
func (m *Models) DisableModels(c *gin.Context) {
	st := m.store()
	if st == nil {
		storageDown(c)
		return
	}
	var b struct {
		ProviderAlias string   `json:"providerAlias"`
		IDs           []string `json:"ids"`
	}
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &b, disableModelsRules, nil) {
		return
	}
	owner := strings.TrimSpace(b.ProviderAlias)
	rc := c.Request.Context()
	current, err := st.KV().DisabledModels(rc, owner)
	if err != nil {
		storageDown(c)
		return
	}
	seen := make(map[string]bool, len(current)+len(b.IDs))
	list := make([]string, 0, len(current)+len(b.IDs))
	for _, id := range append(current, b.IDs...) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		if len(id) > comboModelBytes || text.HasControl(id) {
			flat(c, http.StatusBadRequest, "Invalid model id")
			return
		}
		seen[id] = true
		list = append(list, id)
	}
	if len(list) > maxDisabledIDs {
		flat(c, http.StatusBadRequest, "Too many disabled models for one provider")
		return
	}
	if err := st.KV().Set(rc, repository.ScopeDisabledModels, owner, repository.StoredStringsValue(list)); err != nil {
		flat(c, http.StatusInternalServerError, "Failed to disable models")
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true})
}

// EnableModels answers DELETE /api/models/disabled?providerAlias[&id].
func (m *Models) EnableModels(c *gin.Context) {
	st := m.store()
	if st == nil {
		storageDown(c)
		return
	}
	q := c.Request
	query := map[string]any{"providerAlias": q.URL.Query().Get("providerAlias"), "id": q.URL.Query().Get("id")}
	if !server.Check(c, query, enableModelsRules, nil) {
		return
	}
	owner := strings.TrimSpace(q.URL.Query().Get("providerAlias"))
	rc := c.Request.Context()
	id := strings.TrimSpace(q.URL.Query().Get("id"))
	if id == "" {
		if err := st.KV().Delete(rc, repository.ScopeDisabledModels, owner); err != nil {
			flat(c, http.StatusInternalServerError, "Failed to enable models")
			return
		}
		c.JSON(http.StatusOK, gin.H{"success": true})
		return
	}
	current, err := st.KV().DisabledModels(rc, owner)
	if err != nil {
		storageDown(c)
		return
	}
	list := make([]string, 0, len(current))
	for _, v := range current {
		if v != id {
			list = append(list, v)
		}
	}
	if len(list) == len(current) {
		c.JSON(http.StatusOK, gin.H{"success": true})
		return
	}
	if len(list) == 0 {
		err = st.KV().Delete(rc, repository.ScopeDisabledModels, owner)
	} else {
		err = st.KV().Set(rc, repository.ScopeDisabledModels, owner, repository.StoredStringsValue(list))
	}
	if err != nil {
		flat(c, http.StatusInternalServerError, "Failed to enable models")
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true})
}

// availabilityView is one lock or one unavailable account, as the badge reads it.
type availabilityView struct {
	Provider       string  `json:"provider"`
	Model          string  `json:"model"`
	Status         string  `json:"status"`
	Until          string  `json:"until,omitempty"`
	ConnectionID   string  `json:"connectionId"`
	ConnectionName string  `json:"connectionName"`
	LastError      *string `json:"lastError"`
}

// Availability answers GET /api/models/availability: the locks that still hold,
// and the accounts marked unavailable that hold none.
func (m *Models) Availability(c *gin.Context) {
	st := m.store()
	if st == nil {
		storageDown(c)
		return
	}
	rows, err := st.Connections().List(c.Request.Context(), repository.ConnFilter{})
	if err != nil {
		storageDown(c)
		return
	}
	now := time.Now()
	out := make([]availabilityView, 0, len(rows))
	for _, c := range rows {
		if c.Corrupt {
			continue
		}
		d := document.From(c.Data)
		var last *string
		if v, ok := d.GetString("lastError"); ok && v != "" {
			last = &v
		}
		locked := false
		for _, k := range d.Keys() {
			if !strings.HasPrefix(k, repository.LockPrefix) {
				continue
			}
			v, ok := d.GetString(k)
			if !ok {
				continue
			}
			until, err := dialect.ParseTimestamp(v)
			if err != nil || !until.After(now) {
				continue
			}
			locked = true
			model := strings.TrimPrefix(k, repository.LockPrefix)
			if model == "" {
				model = repository.AccountLockModel
			}
			out = append(out, availabilityView{
				Provider: c.Provider, Model: model, Status: "cooldown", Until: v,
				ConnectionID: c.ID, ConnectionName: connectionName(c), LastError: last,
			})
		}
		if status, _ := d.GetString("testStatus"); !locked && status == "unavailable" {
			out = append(out, availabilityView{
				Provider: c.Provider, Model: repository.AccountLockModel, Status: "unavailable",
				ConnectionID: c.ID, ConnectionName: connectionName(c), LastError: last,
			})
		}
	}
	c.JSON(http.StatusOK, gin.H{"models": out, "unavailableCount": len(out)})
}

func connectionName(c repository.Connection) string {
	switch {
	case c.Name != "":
		return c.Name
	case c.Email != "":
		return c.Email
	}
	return c.ID
}

// ClearCooldown answers POST /api/models/availability: it drops the lock a row
// names. "__all" is the account lock, addressed by its real key.
func (m *Models) ClearCooldown(c *gin.Context) {
	st := m.store()
	if st == nil {
		storageDown(c)
		return
	}
	var b struct {
		Action   string `json:"action"`
		Provider string `json:"provider"`
		Model    string `json:"model"`
	}
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request")
		return
	}
	if !server.Check(c, &b, clearCooldownRules, nil) {
		return
	}
	provider, model := strings.TrimSpace(b.Provider), strings.TrimSpace(b.Model)
	if m.Registry != nil {
		if id, ok := m.Registry.Resolve(provider); ok {
			provider = id
		}
	}
	rc := c.Request.Context()
	rows, err := st.Connections().List(rc, repository.ConnFilter{Provider: provider})
	if err != nil {
		storageDown(c)
		return
	}
	now := time.Now()
	for _, conn := range rows {
		if _, ok := document.From(conn.Data).GetString(repository.LockKey(model)); !ok {
			continue
		}
		if err := st.Connections().ClearLocks(rc, conn.ID, model, now, time.Time{}); err != nil {
			flat(c, http.StatusInternalServerError, "Failed to clear cooldown")
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
