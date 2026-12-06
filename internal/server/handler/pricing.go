package handler

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
	"github.com/dimaskiddo/rllmx/internal/server"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// priceFields are the card fields a write accepts, the stored spellings.
var priceFields = map[string]bool{
	"input": true, "output": true, "cached": true, "reasoning": true,
	"cache_creation": true, "cacheCreation": true,
}

// pricingResetRules bound the names a reset may carry; naming neither clears the
// whole scope, which is the route's one destructive form.
var pricingResetRules = map[string]any{
	"provider": "bail|sometimes|string|max_bytes:100|printable",
	"model":    "bail|sometimes|string|max_bytes:256|printable",
}

// Pricing answers the pricing routes. The table is process-wide, so
// the handler reaches it through the source rather than holding it.
type Pricing struct {
	DB func() *repository.Store
	// Table returns the merged table the pipeline prices with.
	Table func() (*upstream.Table, error)
	// Reload drops the built table and warms it again, so the next request
	// prices with the new cards.
	Reload func()
	Log    redactor.Log
}

func (h *Pricing) store() *repository.Store { return storeOf(h.DB) }

// cards is the merged view the routes answer with.
func (h *Pricing) cards(c *gin.Context) {
	t, err := h.Table()
	if err != nil || t == nil {
		storageDown(c)
		return
	}
	c.JSON(http.StatusOK, t.Cards())
}

// Show answers GET /api/pricing.
func (h *Pricing) Show(c *gin.Context) {
	h.cards(c)
}

// Update answers PATCH /api/pricing: the request's cards are merged into the
// stored rows, one model at a time.
func (h *Pricing) Update(c *gin.Context) {
	st := h.store()
	if st == nil || h.Table == nil || h.Reload == nil {
		storageDown(c)
		return
	}
	var body map[string]codec.RawMessage
	if err := bindJSON(c, &body); err != nil || len(body) == 0 {
		flat(c, http.StatusBadRequest, "Invalid pricing data format")
		return
	}
	providers := make([]string, 0, len(body))
	for provider := range body {
		providers = append(providers, provider)
	}
	sort.Strings(providers)
	updates := make(map[string]map[string]upstream.Rates, len(body))
	for _, provider := range providers {
		if !priceName(provider, comboNameBytes) {
			flat(c, http.StatusBadRequest, "Invalid pricing for provider: "+provider)
			return
		}
		var models map[string]codec.RawMessage
		if err := codec.Unmarshal(body[provider], &models); err != nil || models == nil {
			flat(c, http.StatusBadRequest, "Invalid pricing for provider: "+provider)
			return
		}
		cards := make(map[string]upstream.Rates, len(models))
		for model, card := range models {
			if !priceName(model, comboModelBytes) {
				flat(c, http.StatusBadRequest, "Invalid pricing for model: "+provider+"/"+model)
				return
			}
			if msg := checkCard(provider, model, card); msg != "" {
				flat(c, http.StatusBadRequest, msg)
				return
			}
			r, err := upstream.ParseCard(card)
			if err != nil {
				flat(c, http.StatusBadRequest, "Invalid pricing for model: "+provider+"/"+model)
				return
			}
			cards[model] = r
		}
		updates[provider] = cards
	}
	rc := c.Request.Context()
	for _, provider := range providers {
		if err := mergeCards(rc, st, provider, updates[provider]); err != nil {
			flat(c, http.StatusInternalServerError, "Failed to update pricing")
			return
		}
	}
	h.Reload()
	h.cards(c)
}

// checkCard refuses an unknown field or a negative value by name, the words the
// pricing form shows.
func checkCard(provider, model string, card codec.RawMessage) string {
	obj := gjson.ParseBytes(card)
	if !obj.IsObject() {
		return "Invalid pricing for model: " + provider + "/" + model
	}
	var bad string
	obj.ForEach(func(k, v gjson.Result) bool {
		if !priceFields[k.String()] {
			bad = "Invalid pricing field: " + k.String() + " for " + provider + "/" + model
			return false
		}
		if v.Type != gjson.Number || v.Num < 0 {
			bad = "Invalid pricing value for " + k.String() + " in " + provider + "/" + model + ": must be non-negative number"
			return false
		}
		return true
	})
	return bad
}

// errPricingRow says a stored row is not a JSON object of cards.
var errPricingRow = errors.New("pricing: the stored row is not an object")

// mergeCards replaces each named model in the provider's stored row and keeps
// the rest as stored, including their spelling. A row that is not an object is
// an error, so a write never replaces what it cannot read.
func mergeCards(rc context.Context, st *repository.Store, provider string, cards map[string]upstream.Rates) error {
	row := "{}"
	raw, ok, err := st.KV().Get(rc, repository.ScopePricing, provider)
	if err != nil {
		return err
	}
	if ok {
		if !gjson.Parse(raw).IsObject() {
			return errPricingRow
		}
		row = raw
	}
	models := make([]string, 0, len(cards))
	for model := range cards {
		models = append(models, model)
	}
	sort.Strings(models)
	for _, model := range models {
		body, err := codec.Marshal(cards[model])
		if err != nil {
			return err
		}
		if row, err = sjson.SetRaw(row, text.EscapePath(model), string(body)); err != nil {
			return err
		}
	}
	return st.KV().Set(rc, repository.ScopePricing, provider, row)
}

// Reset answers DELETE /api/pricing?provider[&model]: the named rows go, or the
// whole scope when the request names nothing.
func (h *Pricing) Reset(c *gin.Context) {
	st := h.store()
	if st == nil || h.Reload == nil {
		storageDown(c)
		return
	}
	query := map[string]any{"provider": c.Query("provider"), "model": c.Query("model")}
	if !server.Check(c, query, pricingResetRules, nil) {
		return
	}
	rc := c.Request.Context()
	provider := strings.TrimSpace(c.Query("provider"))
	model := strings.TrimSpace(c.Query("model"))
	switch {
	case provider == "":
		if err := st.KV().DeleteScope(rc, repository.ScopePricing); err != nil {
			flat(c, http.StatusInternalServerError, "Failed to reset pricing")
			return
		}
	case model == "":
		if err := st.KV().Delete(rc, repository.ScopePricing, provider); err != nil {
			flat(c, http.StatusInternalServerError, "Failed to reset pricing")
			return
		}
	default:
		if err := dropCard(rc, st, provider, model); err != nil {
			flat(c, http.StatusInternalServerError, "Failed to reset pricing")
			return
		}
	}
	h.Reload()
	h.cards(c)
}

func dropCard(rc context.Context, st *repository.Store, provider, model string) error {
	raw, ok, err := st.KV().Get(rc, repository.ScopePricing, provider)
	if err != nil || !ok {
		return err
	}
	row := gjson.Parse(raw)
	if !row.IsObject() {
		return errPricingRow
	}
	path := text.EscapePath(model)
	if !row.Get(path).Exists() {
		return nil
	}
	next, err := sjson.Delete(raw, path)
	if err != nil {
		return err
	}
	if len(gjson.Parse(next).Map()) == 0 {
		return st.KV().Delete(rc, repository.ScopePricing, provider)
	}
	return st.KV().Set(rc, repository.ScopePricing, provider, next)
}

// priceName applies the name rule a provider and a model each get.
func priceName(name string, limit int) bool {
	return name != "" && len(name) <= limit && !text.HasControl(name)
}
