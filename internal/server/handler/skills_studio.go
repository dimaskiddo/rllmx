package handler

import (
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/gateway/skill"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

// studioItem is one skill as the Studio reads it: the manifest, the switch, the
// prompt and the rules, and whether this router may rewrite the folder.
type studioItem struct {
	skill.Manifest
	Enabled  bool             `json:"enabled"`
	Mode     string           `json:"mode"`
	Editable bool             `json:"editable"`
	Prompt   string           `json:"promptTemplate,omitempty"`
	Rules    codec.RawMessage `json:"rules,omitempty"`
}

// Get answers GET /api/skills/{id}: one installed skill, its prompt and rules.
func (h *Skills) Get(c *gin.Context) {
	id := c.Param("id")
	m, ok := h.Reg.Find(id)
	if !ok {
		flat(c, http.StatusNotFound, "No such skill")
		return
	}
	item, code, msg := h.studioItem(c, m)
	if code != http.StatusOK {
		flat(c, code, msg)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, item)
}

// Create answers POST /api/skills: a new custom skill under the skills folder.
func (h *Skills) Create(c *gin.Context) {
	h.write(c, http.StatusCreated, func(d skill.Draft) (string, error) {
		return skill.Create(h.skillsDir(), d)
	})
}

// Update answers PUT /api/skills/{id}. Only a custom folder is rewritten; a
// built-in, a catalog import or a hand-placed folder is refused.
func (h *Skills) Update(c *gin.Context) {
	id := c.Param("id")
	h.write(c, http.StatusOK, func(d skill.Draft) (string, error) {
		return id, skill.Update(h.skillsDir(), id, d)
	})
}

// Delete answers DELETE /api/skills/{id}.
func (h *Skills) Delete(c *gin.Context) {
	st := storeOf(h.DB)
	if st == nil {
		flat(c, http.StatusServiceUnavailable, "Storage is not available")
		return
	}
	h.Reg.Lock()
	defer h.Reg.Unlock()
	id := c.Param("id")
	ctx := c.Request.Context()
	m, found := h.Reg.Find(id)
	if found && skill.Editable(m) {
		if err := skill.Record(ctx, st, m); err != nil {
			if h.Log != nil {
				h.Log.Warnf("skills: recording the settings of a skill before its delete failed: %v", err)
			}
			flat(c, http.StatusInternalServerError, "The skill could not be deleted")
			return
		}
	}
	err := skill.Delete(h.skillsDir(), id)
	h.Reg.Invalidate()
	if err != nil {
		studioError(c, err)
		return
	}
	// The folder is already gone, so a failure here is not the caller's: the
	// ledger row Record wrote lets the next start remove the keys.
	if found {
		if _, err := skill.Forget(ctx, h.Reg, st, m); err != nil && h.Log != nil {
			h.Log.Warnf("skills: removing the settings of a deleted skill failed: %v", err)
		}
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, struct {
		Success bool `json:"success"`
	}{true})
}

// write runs one Studio change under the write lock and answers the stored
// skill. The change reports the id the skill was written under, which a create
// derives from the name.
func (h *Skills) write(c *gin.Context, status int, apply func(skill.Draft) (string, error)) {
	d, msg := readDraft(c)
	if msg != "" {
		flat(c, http.StatusBadRequest, msg)
		return
	}
	h.Reg.Lock()
	id, err := apply(d)
	h.Reg.Unlock()
	h.Reg.Invalidate()
	if err != nil {
		studioError(c, err)
		return
	}
	m, ok := h.Reg.Find(id)
	if !ok {
		flat(c, http.StatusInternalServerError, "The skill was written but could not be read back")
		return
	}
	item, code, msg := h.studioItem(c, m)
	if code != http.StatusOK {
		flat(c, code, msg)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(status, item)
}

// studioItem reads one skill's prompt, rules and effective switch.
func (h *Skills) studioItem(c *gin.Context, m skill.Manifest) (studioItem, int, string) {
	st := storeOf(h.DB)
	if st == nil {
		return studioItem{}, http.StatusServiceUnavailable, "Storage is not available"
	}
	doc, err := st.Settings().Effective(c.Request.Context())
	if err != nil {
		return studioItem{}, http.StatusServiceUnavailable, "Storage is not available"
	}
	get, legacy := skill.Readers(doc.GetRaw)
	enabled, mode := skill.Switch(m, get, legacy)
	rules, err := skill.RulesFile(h.skillsDir(), m.ID)
	if err != nil {
		return studioItem{}, http.StatusInternalServerError, "The skill's rules could not be read"
	}
	return studioItem{
		Manifest: m, Enabled: enabled, Mode: mode, Editable: skill.Editable(m),
		Prompt: h.Reg.Prompt(m.ID), Rules: rules,
	}, http.StatusOK, ""
}

// readDraft decodes one Studio body under the shared body cap and refuses the
// fields the router never accepts: anything that would name a process, or a
// value that claims the folder is the catalog's.
func readDraft(c *gin.Context) (skill.Draft, string) {
	r := c.Request
	r.Body = http.MaxBytesReader(c.Writer, r.Body, maxBodyBytes)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return skill.Draft{}, "Invalid request body"
	}
	var shape map[string]codec.RawMessage
	if err := codec.Unmarshal(raw, &shape); err != nil {
		return skill.Draft{}, "Invalid request body"
	}
	for _, key := range skill.RefusedDraft {
		if _, ok := shape[key]; ok {
			return skill.Draft{}, "The field " + key + " is not accepted"
		}
	}
	var d skill.Draft
	if err := codec.Unmarshal(raw, &d); err != nil {
		return skill.Draft{}, "Invalid request body"
	}
	return d, ""
}

// studioError maps a Studio refusal onto the status and message the dashboard
// reads. The message is the package's own text, cut and stripped, so a crafted
// manifest cannot inject control characters into the answer.
func studioError(c *gin.Context, err error) {
	msg := text.CutRunes(text.StripControl(err.Error()), 200)
	switch {
	case errors.Is(err, skill.ErrInvalid):
		flat(c, http.StatusBadRequest, msg)
		return
	case errors.Is(err, skill.ErrExists):
		flat(c, http.StatusConflict, "A skill with that id exists")
		return
	case errors.Is(err, skill.ErrNotFound):
		flat(c, http.StatusNotFound, "No such skill")
		return
	case errors.Is(err, skill.ErrNotCustom):
		flat(c, http.StatusForbidden, "Only a custom skill can be changed here")
		return
	}
	flat(c, http.StatusInternalServerError, "The skill could not be saved")
}
