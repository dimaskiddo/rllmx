package handler

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/llm/routing"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// comboStrategiesKey holds the per-combo strategy a rename must carry and a
// delete must drop.
const comboStrategiesKey = "comboStrategies"

var (
	comboCreateRules = map[string]any{
		"name":     "bail|required|string|max_bytes:" + strconv.Itoa(comboNameBytes) + "|printable",
		"kind":     "bail|sometimes|string|max_bytes:32|printable",
		"models":   "bail|sometimes|array|max:" + strconv.Itoa(comboModelsMax),
		"models.*": "bail|string|max_bytes:" + strconv.Itoa(comboModelBytes) + "|printable",
	}
	comboUpdateRules = map[string]any{
		"name":     "bail|sometimes|nullable|string|max_bytes:" + strconv.Itoa(comboNameBytes) + "|printable",
		"kind":     "bail|sometimes|nullable|string|max_bytes:32|printable",
		"models":   "bail|sometimes|nullable|array|max:" + strconv.Itoa(comboModelsMax),
		"models.*": "bail|string|max_bytes:" + strconv.Itoa(comboModelBytes) + "|printable",
	}
	comboPresetRules = map[string]any{
		"source": "bail|required|string|in:claude,cursor",
	}
)

// List answers GET /api/combos.
func (h *Combos) List(c *gin.Context) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	rows, err := st.Combos().List(c.Request.Context())
	if err != nil {
		storageDown(c)
		return
	}
	out := make([]gin.H, 0, len(rows))
	for _, row := range rows {
		out = append(out, comboJSON(row))
	}
	c.JSON(http.StatusOK, gin.H{"combos": out})
}

// Show answers GET /api/combos/{id}.
func (h *Combos) Show(c *gin.Context) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	row, ok, err := st.Combos().GetByID(c.Request.Context(), c.Param("id"))
	if err != nil {
		storageDown(c)
		return
	}
	if !ok {
		flat(c, http.StatusNotFound, "Combo not found")
		return
	}
	c.JSON(http.StatusOK, comboJSON(row))
}

// comboBody is a create request. Models may be empty: a media combo is filled
// after it is created.
type comboBody struct {
	Name   string   `json:"name"`
	Models []string `json:"models"`
	Kind   string   `json:"kind"`
}

// Create answers POST /api/combos.
func (h *Combos) Create(c *gin.Context) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	var b comboBody
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &b, comboCreateRules, nil) {
		return
	}
	name, models, msg := validCombo(acceptBody{Name: b.Name, Models: b.Models}, 0)
	if msg != "" {
		flat(c, http.StatusBadRequest, msg)
		return
	}
	kind, msg := comboKind(b.Kind)
	if msg != "" {
		flat(c, http.StatusBadRequest, msg)
		return
	}
	created, err := st.Combos().Create(c.Request.Context(), name, kind, models)
	if errors.Is(err, repository.ErrComboNameTaken) {
		flat(c, http.StatusConflict, "A combo with that name exists")
		return
	}
	if err != nil {
		flat(c, http.StatusInternalServerError, "Failed to create combo")
		return
	}
	h.changed(created.Name)
	c.JSON(http.StatusCreated, comboJSON(created))
}

// Update answers PUT /api/combos/{id}. A rename carries the combo's strategy
// with it, which the reference leaves behind under the old name.
func (h *Combos) Update(c *gin.Context) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	rc := c.Request.Context()
	id := c.Param("id")
	prev, ok, err := st.Combos().GetByID(rc, id)
	if err != nil {
		storageDown(c)
		return
	}
	if !ok {
		flat(c, http.StatusNotFound, "Combo not found")
		return
	}
	var b struct {
		Name   *string   `json:"name"`
		Kind   *string   `json:"kind"`
		Models *[]string `json:"models"`
	}
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &b, comboUpdateRules, nil) {
		return
	}
	patch := repository.ComboPatch{Kind: b.Kind, Models: b.Models}
	if b.Name != nil {
		name, msg := comboName(*b.Name)
		if msg != "" {
			flat(c, http.StatusBadRequest, msg)
			return
		}
		patch.Name = &name
	}
	if b.Kind != nil {
		kind, msg := comboKind(*b.Kind)
		if msg != "" {
			flat(c, http.StatusBadRequest, msg)
			return
		}
		patch.Kind = &kind
	}
	if b.Models != nil {
		models, msg := comboModels(*b.Models, 0)
		if msg != "" {
			flat(c, http.StatusBadRequest, msg)
			return
		}
		patch.Models = &models
	}
	updated, err := st.Combos().Update(rc, id, patch)
	switch {
	case errors.Is(err, repository.ErrComboNameTaken):
		flat(c, http.StatusConflict, "A combo with that name exists")
		return
	case errors.Is(err, repository.ErrNotFound):
		flat(c, http.StatusNotFound, "Combo not found")
		return
	case err != nil:
		flat(c, http.StatusInternalServerError, "Failed to update combo")
		return
	}
	if updated.Name != prev.Name {
		if err := st.Settings().RenameObjectField(rc, comboStrategiesKey, prev.Name, updated.Name); err != nil {
			if h.Log != nil {
				h.Log.Warnf("combos: strategy of %q did not move to %q: %v", prev.Name, updated.Name, err)
			}
			flat(c, http.StatusInternalServerError, "The combo was renamed but its strategy did not move")
			return
		}
	}
	h.changed(prev.Name, updated.Name)
	c.JSON(http.StatusOK, comboJSON(updated))
}

// Delete answers DELETE /api/combos/{id}, dropping the combo's strategy too.
func (h *Combos) Delete(c *gin.Context) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	rc := c.Request.Context()
	prev, ok, err := st.Combos().GetByID(rc, c.Param("id"))
	if err != nil {
		storageDown(c)
		return
	}
	if !ok {
		flat(c, http.StatusNotFound, "Combo not found")
		return
	}
	deleted, err := st.Combos().Delete(rc, prev.ID)
	if err != nil {
		flat(c, http.StatusInternalServerError, "Failed to delete combo")
		return
	}
	if !deleted {
		flat(c, http.StatusNotFound, "Combo not found")
		return
	}
	if err := st.Settings().MergeObjectField(rc, comboStrategiesKey, prev.Name, "null"); err != nil && h.Log != nil {
		h.Log.Warnf("combos: strategy of %q was left behind: %v", prev.Name, err)
	}
	h.changed(prev.Name)
	c.JSON(http.StatusOK, gin.H{"success": true})
}

// presetItem is one combo a preset list would create.
type presetItem struct {
	Name   string   `json:"name"`
	Models []string `json:"models"`
	Exists bool     `json:"exists"`
}

// Presets answers GET /api/combos/presets?source=.
func (h *Combos) Presets(c *gin.Context) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	rc := c.Request.Context()
	source := strings.TrimSpace(c.Query("source"))
	if source != "claude" && source != "cursor" {
		flat(c, http.StatusBadRequest, "source must be 'cursor' or 'claude'")
		return
	}
	items, err := h.presetItems(rc, st, source)
	if err != nil {
		storageDown(c)
		return
	}
	toCreate := 0
	for _, it := range items {
		if !it.Exists {
			toCreate++
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"source": source, "items": items, "toCreate": toCreate, "toSkip": len(items) - toCreate,
	})
}

// ApplyPresets answers POST /api/combos/presets: the missing presets are
// created, and an existing name is never overwritten.
func (h *Combos) ApplyPresets(c *gin.Context) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	var b struct {
		Source string `json:"source"`
	}
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &b, comboPresetRules, map[string]string{"source": "source"}) {
		return
	}
	source := strings.TrimSpace(b.Source)
	rc := c.Request.Context()
	items, err := h.presetItems(rc, st, source)
	if err != nil {
		storageDown(c)
		return
	}
	created := make([]gin.H, 0, len(items))
	skipped := make([]string, 0, len(items))
	for _, it := range items {
		if it.Exists {
			skipped = append(skipped, it.Name)
			continue
		}
		row, err := st.Combos().Create(rc, it.Name, "", it.Models)
		if errors.Is(err, repository.ErrComboNameTaken) {
			skipped = append(skipped, it.Name)
			continue
		}
		if err != nil {
			flat(c, http.StatusInternalServerError, "Failed to create combo presets")
			return
		}
		created = append(created, comboJSON(row))
	}
	if len(created) > 0 {
		h.changed()
	}
	c.JSON(http.StatusOK, gin.H{
		"source": source, "created": created, "skipped": skipped,
		"createdCount": len(created), "skippedCount": len(skipped),
	})
}

// presetItems builds a source's list, de-duplicated by name, with the names that
// already exist marked. A name or member list a combo could not hold is dropped.
func (h *Combos) presetItems(rc context.Context, st *repository.Store, source string) ([]presetItem, error) {
	var raw []presetItem
	switch source {
	case "claude":
		raw = h.registryPresets("claude")
		aliases, err := st.KV().List(rc, repository.ScopeModelAliases)
		if err != nil {
			return nil, err
		}
		raw = append(raw, h.aliasPresets(aliases, "claude")...)
	case "cursor":
		raw = h.registryPresets("cursor")
	}
	rows, err := st.Combos().List(rc)
	if err != nil {
		return nil, err
	}
	taken := make(map[string]bool, len(rows))
	for _, r := range rows {
		taken[r.Name] = true
	}
	seen := make(map[string]bool, len(raw))
	out := make([]presetItem, 0, len(raw))
	for _, it := range raw {
		name, msg := comboName(it.Name)
		if msg != "" || seen[name] {
			continue
		}
		models, msg := comboModels(it.Models, 1)
		if msg != "" {
			continue
		}
		seen[name] = true
		out = append(out, presetItem{Name: name, Models: models, Exists: taken[name]})
	}
	return out, nil
}

// registryPresets is every chat model of one provider, named by its id.
func (h *Combos) registryPresets(id string) []presetItem {
	if h.Registry == nil {
		return nil
	}
	e, ok := h.Registry.ByID(id)
	if !ok {
		return nil
	}
	owner := e.Alias
	if owner == "" {
		owner = e.ID
	}
	out := make([]presetItem, 0, len(e.Models))
	for _, m := range e.Models {
		if m.Kind != "" && m.Kind != upstream.KindLLM {
			continue
		}
		out = append(out, presetItem{Name: m.ID, Models: []string{owner + "/" + m.ID}})
	}
	return out
}

// aliasPresets names the stored aliases that point at one provider.
func (h *Combos) aliasPresets(aliases map[string]string, id string) []presetItem {
	if h.Registry == nil {
		return nil
	}
	names := make([]string, 0, len(aliases))
	for k := range aliases {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]presetItem, 0, len(names))
	for _, alias := range names {
		p, _, ok := routing.ParseAlias(aliases[alias])
		if !ok {
			continue
		}
		resolved := p
		if r, ok := h.Registry.Resolve(p); ok {
			resolved = r
		}
		if resolved != id || text.HasControl(alias) {
			continue
		}
		out = append(out, presetItem{Name: alias, Models: []string{alias}})
	}
	return out
}
