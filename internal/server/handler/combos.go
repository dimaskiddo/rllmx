package handler

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/gateway/combo"
	"github.com/dimaskiddo/rllmx/internal/gateway/health"
	"github.com/dimaskiddo/rllmx/internal/gateway/probe"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

const (
	// suggestDefault and suggestMax bound how many models a suggestion names.
	suggestDefault = 7
	suggestMax     = 50
	// promptLimit bounds the prompt the ranking reads.
	promptLimit = 4000
	// comboNameBytes and comboModelBytes are the stored limits a browser form
	// may not slip past.
	comboNameBytes  = 100
	comboModelBytes = 256
	comboModelsMax  = 50
)

// Combos manages the combos and suggests one. It never spends on a
// suggestion: the ranking reads cached probe results, the health table and the
// price table.
type Combos struct {
	DB      func() *repository.Store
	Probe   func() (*probe.Prober, error)
	Tracker *health.Tracker
	Prices  func() (*upstream.Table, error)
	// Registry feeds the presets; nil leaves the preset routes out.
	Registry *upstream.Registry
	// Changed drops the routing view after a write.
	Changed func()
	// Reset forgets a combo's rotation and sticky choice after a write.
	Reset func(names ...string)
	Log   redactor.Log
}

// comboJSON is one combo as the dashboard reads it.
func comboJSON(c repository.Combo) gin.H {
	models := c.Models
	if models == nil {
		models = []string{}
	}
	return gin.H{
		"id": c.ID, "name": c.Name, "kind": c.Kind, "models": models,
		"createdAt": c.CreatedAt, "updatedAt": c.UpdatedAt,
	}
}

// changed runs the hooks a combo write needs: the routing view, the rotation
// and the sticky choice.
func (h *Combos) changed(names ...string) {
	if h.Reset != nil {
		h.Reset(names...)
	}
	if h.Changed != nil {
		h.Changed()
	}
}

// Suggest answers GET /api/combos/suggest.
func (h *Combos) Suggest(c *gin.Context) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	rctx := c.Request.Context()
	q := c.Request.URL.Query()
	weights := suggestWeights(q)
	profile := combo.Analyse(text.CutRunes(q.Get("prompt"), promptLimit))
	limit := suggestLimit(q)

	active := true
	conns, err := st.Connections().List(rctx, repository.ConnFilter{IsActive: &active})
	if err != nil {
		storageDown(c)
		return
	}
	states := map[string]health.State{}
	if h.Tracker != nil {
		states = h.Tracker.Snapshot()
	}
	p := h.prober()
	candidates := make([]combo.Candidate, 0, len(conns))
	tested := make([]probe.Result, 0, len(conns))
	for _, conn := range conns {
		if p == nil {
			break
		}
		for _, r := range p.Probed(rctx, conn) {
			tested = append(tested, r)
			if !r.OK {
				continue
			}
			candidates = append(candidates, h.candidate(conn, r, states))
		}
	}
	models := combo.Rank(candidates, weights, profile, limit)
	if len(models) == 0 {
		// Nothing has been probed yet: name the providers that have an account,
		// skipping a breaker that is open, so a first suggestion is still useful.
		models = h.unprobed(rctx, conns, p, limit)
	}
	working, failed := 0, 0
	for _, r := range tested {
		if r.OK {
			working++
		} else {
			failed++
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"models": models,
		"tested": tested,
		"summary": gin.H{
			"total": len(tested), "working": working, "failed": failed,
		},
		"weights": gin.H{
			"reliability": weights.Reliability, "latency": weights.Latency,
			"cost": weights.Cost, "quality": weights.Quality,
		},
		"context": gin.H{
			"reasoning": profile.Reasoning, "code": profile.Code, "mini": profile.Mini,
		},
	})
}

func (h *Combos) store() *repository.Store { return storeOf(h.DB) }

func (h *Combos) prober() *probe.Prober {
	if h.Probe == nil {
		return nil
	}
	p, err := h.Probe()
	if err != nil {
		return nil
	}
	return p
}

// candidate is one probed model as the ranking reads it.
func (h *Combos) candidate(conn repository.Connection, r probe.Result, states map[string]health.State) combo.Candidate {
	state := states[conn.Provider]
	latency := float64(r.LatencyMs)
	if latency <= 0 {
		latency = float64(state.EMALatency)
	}
	if latency <= 0 {
		latency = 1000
	}
	reliability := 1.0
	if state.SuccessRate != nil {
		reliability = *state.SuccessRate
	}
	out := combo.Candidate{Model: r.Model, Reliability: reliability, LatencyMs: latency}
	if h.Prices != nil {
		if table, err := h.Prices(); err == nil && table != nil {
			in, kin := table.Cost(conn.Provider, r.ModelID, upstream.Usage{Prompt: 1_000_000})
			spend, kout := table.Cost(conn.Provider, r.ModelID, upstream.Usage{Completion: 1_000_000})
			if kin && kout {
				out.CostPerM, out.KnownCost = (in+spend)/2, true
			}
		}
	}
	return out
}

// unprobed names one model per provider with an account, in connection order.
func (h *Combos) unprobed(ctx context.Context, conns []repository.Connection, p *probe.Prober, limit int) []string {
	out := make([]string, 0, limit)
	seen := map[string]bool{}
	for _, conn := range conns {
		if len(out) >= limit {
			break
		}
		name := conn.Provider
		if p != nil {
			if list, err := p.Models(ctx, conn); err == nil && len(list) > 0 {
				name = list[0]
			}
		}
		// The breaker is keyed on the model id the request carried, without the
		// prefix the prober names it under.
		_, model, _ := strings.Cut(name, "/")
		if h.Tracker != nil && h.Tracker.Open(conn.Provider, model) {
			continue
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// suggestWeights reads the weights, falling back to the defaults: this is a
// hint, and a typo must not fail the suggestion.
func suggestWeights(q url.Values) combo.Weights {
	w := combo.DefaultWeights
	if raw := strings.TrimSpace(q.Get("weights")); raw != "" {
		parts := strings.Split(raw, ",")
		if len(parts) < 3 || len(parts) > 4 {
			return combo.DefaultWeights
		}
		vals := make([]float64, 4)
		for i, part := range parts {
			v, ok := weightOf(part)
			if !ok {
				return combo.DefaultWeights
			}
			vals[i] = v
		}
		if len(parts) == 3 {
			vals[3] = combo.DefaultWeights.Quality
		}
		return combo.Weights{Reliability: vals[0], Latency: vals[1], Cost: vals[2], Quality: vals[3]}
	}
	set := func(name string, dst *float64) {
		if v, ok := weightOf(q.Get(name)); ok {
			*dst = v
		}
	}
	set("reliability", &w.Reliability)
	set("latency", &w.Latency)
	set("cost", &w.Cost)
	set("quality", &w.Quality)
	return w
}

func weightOf(raw string) (float64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}
	return v, true
}

func suggestLimit(q url.Values) int {
	raw := q.Get("limit")
	if raw == "" {
		raw = q.Get("count")
	}
	return intParam(raw, suggestDefault, suggestMax)
}

type acceptBody struct {
	Name   string   `json:"name"`
	Models []string `json:"models"`
}

// Accept answers POST /api/combos/suggest/accept: it creates the suggested
// combo as an auto combo and never overwrites one, whatever its kind.
func (h *Combos) Accept(c *gin.Context) {
	st := h.store()
	if st == nil {
		storageDown(c)
		return
	}
	var b acceptBody
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &b, comboCreateRules, nil) {
		return
	}
	name, models, msg := validCombo(b, 1)
	if msg != "" {
		flat(c, http.StatusBadRequest, msg)
		return
	}
	created, err := st.Combos().Create(c.Request.Context(), name, "auto", models)
	if errors.Is(err, repository.ErrComboNameTaken) {
		c.JSON(http.StatusConflict, gin.H{
			"error": "A combo with that name exists", "conflict": true,
		})
		return
	}
	if err != nil {
		flat(c, http.StatusInternalServerError, "Failed to create the combo")
		return
	}
	h.changed(name)
	c.JSON(http.StatusCreated, gin.H{"combo": comboJSON(created)})
}

// validCombo checks a name and a member list, and reports the first thing wrong
// in the words a form shows. min is how few members are allowed: a suggested
// combo needs one, a plain create may be filled later.
func validCombo(b acceptBody, min int) (string, []string, string) {
	name, msg := comboName(b.Name)
	if msg != "" {
		return "", nil, msg
	}
	models, msg := comboModels(b.Models, min)
	if msg != "" {
		return "", nil, msg
	}
	return name, models, ""
}

// comboName checks a combo name.
func comboName(raw string) (string, string) {
	name := strings.TrimSpace(raw)
	switch {
	case name == "":
		return "", "A combo needs a name"
	case len(name) > comboNameBytes || text.HasControl(name):
		return "", "Invalid combo name"
	case strings.Contains(name, "/"):
		return "", "A combo name cannot contain a slash"
	}
	return name, ""
}

// comboModels checks a member list of at least min and at most the stored
// maximum.
// comboModels checks a combo's model list and drops repeats, keeping the first:
// the dashboard keys its editor by model, and a pasted list often repeats one.
func comboModels(in []string, min int) ([]string, string) {
	if len(in) > comboModelsMax {
		if min == 0 {
			return nil, "A combo can have at most 50 models"
		}
		return nil, "A combo needs 1 to 50 models"
	}
	models := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, m := range in {
		m = strings.TrimSpace(m)
		if m == "" || len(m) > comboModelBytes || text.HasControl(m) {
			return nil, "Invalid model in the combo"
		}
		if seen[m] {
			continue
		}
		seen[m] = true
		models = append(models, m)
	}
	if len(models) < min {
		return nil, "A combo needs 1 to 50 models"
	}
	return models, ""
}

// comboKind checks the free-form kind a media combo carries.
func comboKind(raw string) (string, string) {
	kind := strings.TrimSpace(raw)
	if len(kind) > 32 || text.HasControl(kind) {
		return "", "Invalid combo kind"
	}
	return kind, ""
}
