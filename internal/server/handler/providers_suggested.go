package handler

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// suggestedModel is one model a provider's own list names.
type suggestedModel struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	ContextLength int    `json:"contextLength,omitempty"`
}

const (
	// suggestedTTL keeps a provider's list for ten minutes; kilo's changes
	// slowly enough for an hour.
	suggestedTTL = 10 * time.Minute
	kiloTTL      = time.Hour
	kiloModels   = "https://api.kilo.ai/api/gateway/models"
)

// suggestedSources is the fixed address and filter of every provider the
// dashboard may ask about. A caller names a provider, never a URL, so this
// route cannot be used to read another host.
var suggestedSources = map[string]struct{ url, filter string }{
	"openrouter":          {"https://openrouter.ai/api/v1/models", "openrouter-free"},
	"kilocode":            {"https://api.kilo.ai/api/gateway/models", "openrouter-free"},
	"kilo-gateway":        {"https://api.kilo.ai/api/gateway/models", "openrouter-free"},
	"opencode":            {"https://opencode.ai/zen/v1/models", "opencode-free"},
	"opencode-zen":        {"https://opencode.ai/zen/v1/models", "opencode-free"},
	"opencode-go":         {"https://opencode.ai/inference/go/v1/models", "opencode-go"},
	"api-airforce":        {"https://api.airforce/v1/models", "airforce-free"},
	"minimax-code":        {"https://agent.minimax.io/mavis/api/v1/models?region=en&buildEnv=prod", "minimax-code"},
	"minimax-code-global": {"https://agent.minimax.io/mavis/api/v1/models?region=en&buildEnv=prod", "minimax-code"},
}

// SuggestedModels answers GET /api/providers/suggested-models?provider= with the
// provider's own list, filtered to the free models it serves.
func (h *Providers) SuggestedModels(c *gin.Context) {
	provider := strings.TrimSpace(c.Query("provider"))
	source, ok := suggestedSources[provider]
	if !ok || h.Fetch == nil {
		flat(c, http.StatusBadRequest, "Unknown provider")
		return
	}
	out, err := h.suggested(c.Request.Context(), provider, source.url, source.filter, suggestedTTL)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"data": []suggestedModel{}})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

// KiloFreeModels answers GET /api/providers/kilo/free-models with the gateway's
// free models, kept for an hour; a failed refresh answers what was kept.
func (h *Providers) KiloFreeModels(c *gin.Context) {
	if h.Fetch == nil {
		flat(c, http.StatusServiceUnavailable, "The model list is not available")
		return
	}
	h.suggestMu.Lock()
	kept, keptAt := h.kiloBody, h.kiloAt
	h.suggestMu.Unlock()
	if len(kept) > 0 && time.Since(keptAt) < kiloTTL {
		c.JSON(http.StatusOK, gin.H{"models": kept, "cached": true})
		return
	}
	body, err := h.Fetch(c.Request.Context(), kiloModels)
	if err != nil {
		stale := kept
		if len(stale) > 0 {
			c.JSON(http.StatusOK, gin.H{"models": stale, "cached": true, "warning": "the list could not be refreshed"})
			return
		}
		c.JSON(http.StatusBadGateway, gin.H{"models": []suggestedModel{}, "error": "the model list could not be read"})
		return
	}
	models := filterModels(body, "airforce-free", true)
	h.suggestMu.Lock()
	h.kiloBody, h.kiloAt = models, time.Now()
	h.suggestMu.Unlock()
	c.JSON(http.StatusOK, gin.H{"models": models, "cached": false})
}

// suggested answers one provider's list from the cache or by reading it.
func (h *Providers) suggested(ctx context.Context, provider, address, filter string, ttl time.Duration) ([]suggestedModel, error) {
	h.suggestMu.Lock()
	if at, ok := h.suggestAt[provider]; ok && time.Since(at) < ttl {
		body := h.suggestBody[provider]
		h.suggestMu.Unlock()
		return body, nil
	}
	h.suggestMu.Unlock()
	raw, err := h.Fetch(ctx, address)
	if err != nil {
		return nil, err
	}
	out := filterModels(raw, filter, false)
	h.suggestMu.Lock()
	if h.suggestAt == nil {
		h.suggestAt = map[string]time.Time{}
		h.suggestBody = map[string][]suggestedModel{}
	}
	h.suggestAt[provider], h.suggestBody[provider] = time.Now(), out
	h.suggestMu.Unlock()
	return out, nil
}

// filterModels applies one filter to a provider's answer. Kilo's list names its
// free models directly; every other filter derives the answer.
func filterModels(raw []byte, filter string, kilo bool) []suggestedModel {
	data := gjson.ParseBytes(raw)
	items := data.Get("data")
	if !items.IsArray() {
		items = data.Get("models")
	}
	out := make([]suggestedModel, 0, len(items.Array()))
	if filter == "minimax-code" {
		for _, provider := range data.Get("providers").Array() {
			if provider.Get("id").String() != "minimax" {
				continue
			}
			provider.Get("config.models").ForEach(func(key, value gjson.Result) bool {
				out = append(out, suggestedModel{ID: key.String(), Name: value.Get("name").String(), ContextLength: int(value.Get("context_length").Int())})
				return true
			})
		}
		return out
	}
	for _, item := range items.Array() {
		id := item.Get("id").String()
		name := item.Get("name").String()
		if name == "" {
			name = id
		}
		if id == "" {
			continue
		}
		m := suggestedModel{ID: id, Name: name, ContextLength: int(item.Get("context_length").Int())}
		switch filter {
		case "openrouter-free":
			free := item.Get("pricing.prompt").String() == "0" && item.Get("pricing.completion").String() == "0"
			if !free && item.Get("pricing").Exists() {
				continue
			}
			if m.ContextLength < 200000 {
				continue
			}
		case "opencode-free":
			if !strings.HasSuffix(id, "-free") && id != "big-pickle" || id == "deepseek-v4-flash-free" {
				continue
			}
		case "opencode-go":
		case "airforce-free":
			// Kilo's own answer marks its free rows.
			if kilo {
				if !item.Get("isFree").Bool() {
					continue
				}
				break
			}
			tier := strings.ToLower(item.Get("tier").String())
			if tier != "free" && !strings.HasSuffix(id, ":free") {
				continue
			}
		default:
			continue
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
