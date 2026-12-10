package handler

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/gateway/guardrail"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/server"
)

// maxGuardrailTest bounds the sample text a dry run takes.
const maxGuardrailTest = 64 << 10

// Guardrails answers the dashboard's guardrail routes: what the built-in
// detectors are, where the operator exempted destinations, and a dry run that
// checks one sample in memory and stores nothing.
type Guardrails struct {
	// Allow is the environment's exemption list, shown read-only.
	Allow guardrail.Allow
}

var guardrailTestRules = map[string]any{
	"text": "bail|required|string",
}

// Detectors answers GET /api/guardrails: the built-in detector ids with the
// category and default of each, and the destinations the operator exempted.
func (g *Guardrails) Detectors(c *gin.Context) {
	type detector struct {
		ID        string `json:"id"`
		Category  string `json:"category"`
		DefaultOn bool   `json:"defaultOn"`
		OwnAction bool   `json:"ownAction"`
	}
	list := make([]detector, 0, 32)
	for _, d := range guardrail.DetectorIDs() {
		list = append(list, detector{ID: d.ID, Category: d.Category, DefaultOn: d.DefaultOn, OwnAction: d.OwnAction})
	}
	nets := make([]string, 0, len(g.Allow.Nets))
	for _, n := range g.Allow.Nets {
		nets = append(nets, n.String())
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"detectors": list,
		"allow": gin.H{
			"providers": nonNil(g.Allow.Providers), "models": nonNil(g.Allow.Models),
			"hosts": nonNil(g.Allow.Hosts), "nets": nets,
		},
	})
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// Test answers POST /api/guardrails/test: it runs the posted settings, or the
// default ones, over a sample and reports the findings and the sample as the
// mode would send it. The answer can hold a value the caller just posted, so it
// is never cached.
func (g *Guardrails) Test(c *gin.Context) {
	var b struct {
		Text   string           `json:"text"`
		Config codec.RawMessage `json:"config"`
	}
	if err := bindJSONCapped(c, &b, 2*maxGuardrailTest+guardrail.MaxRaw); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &b, guardrailTestRules, nil) {
		return
	}
	if len(b.Text) > maxGuardrailTest {
		flat(c, http.StatusBadRequest, "The sample is too large")
		return
	}
	cfg := b.Config
	if len(cfg) == 0 {
		cfg = codec.RawMessage(`{}`)
	}
	p, err := guardrail.Parse(cfg)
	if err != nil {
		flat(c, http.StatusBadRequest, err.Error())
		return
	}
	out, found, err := guardrail.Text(b.Text, p)
	if err != nil {
		flat(c, http.StatusUnprocessableEntity, "The sample cannot be checked")
		return
	}
	type finding struct {
		Rule     string `json:"rule"`
		Category string `json:"category"`
		Action   string `json:"action"`
		Count    int    `json:"count"`
	}
	list := make([]finding, 0, len(found))
	for _, f := range found {
		list = append(list, finding{f.Rule, f.Category, string(f.Action), f.Count})
	}
	_, blocked := found.Blocking()
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"findings": list, "blocked": blocked, "output": out})
}
