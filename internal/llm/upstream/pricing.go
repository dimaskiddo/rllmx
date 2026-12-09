package upstream

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/dimaskiddo/rllmx/internal/platform/codec"
)

//go:embed data/pricing/prices.json
var embeddedPrices []byte

// maxPriceName is the longest model name that gets a price.
const maxPriceName = 256

// Rates are dollars per million tokens. Cached and CacheCreation fall back to
// Input and Reasoning to Output when the data leaves them out. CacheCreation is
// the five-minute write rate; CacheCreation1h falls back to twice Input, which is
// what a one-hour write costs.
type Rates struct {
	Input           float64
	Output          float64
	Cached          float64
	Reasoning       float64
	CacheCreation   float64
	CacheCreation1h float64
	// LongContext replaces every rate above when a request's whole prompt, the
	// cached and written tokens included, is longer than its threshold.
	LongContext *LongContext
}

// LongContext is the price of a long prompt: the threshold in tokens and the
// rates that apply once a prompt is longer than it. A rate it leaves out keeps
// the base value.
type LongContext struct {
	Threshold       int64
	Input           float64
	Output          float64
	Cached          float64
	Reasoning       float64
	CacheCreation   float64
	CacheCreation1h float64
}

// Usage is the token counts of one request. Prompt includes the cached and
// cache-creation tokens, Completion includes the reasoning tokens.
// CacheCreation1h is the part of CacheCreation that was written for an hour.
type Usage struct {
	Prompt          int64
	Completion      int64
	Cached          int64
	CacheCreation   int64
	CacheCreation1h int64
	Reasoning       int64
}

// Cost is the price of u in dollars. A share larger than the total it belongs
// to is cut back to it, and a negative count is zero. A prompt longer than the
// long-context threshold (exactly the threshold is still the base price) is
// priced at the tier's rates throughout.
func (r Rates) Cost(u Usage) float64 {
	prompt := max(u.Prompt, 0)
	cached := min(max(u.Cached, 0), prompt)
	creation := min(max(u.CacheCreation, 0), prompt-cached)
	hour := min(max(u.CacheCreation1h, 0), creation)
	completion := max(u.Completion, 0)
	reasoning := min(max(u.Reasoning, 0), completion)
	if lc := r.LongContext; lc != nil && prompt > lc.Threshold {
		r = r.at(lc)
	}
	total := float64(prompt-cached-creation)*r.Input +
		float64(cached)*r.Cached +
		float64(creation-hour)*r.CacheCreation +
		float64(hour)*r.CacheCreation1h +
		float64(completion-reasoning)*r.Output +
		float64(reasoning)*r.Reasoning
	return total / 1e6
}

// at is r with the tier's rates laid over it.
func (r Rates) at(lc *LongContext) Rates {
	r.Input, r.Output, r.Cached = lc.Input, lc.Output, lc.Cached
	r.Reasoning, r.CacheCreation, r.CacheCreation1h = lc.Reasoning, lc.CacheCreation, lc.CacheCreation1h
	r.LongContext = nil
	return r
}

type rawRates struct {
	Input         *float64 `json:"input"`
	Output        *float64 `json:"output"`
	Cached        *float64 `json:"cached"`
	Reasoning     *float64 `json:"reasoning"`
	CacheCreation *float64 `json:"cacheCreation"`
	// CacheCreationStored is the spelling an existing database uses. It loses to
	// the camelCase one when a row carries both.
	CacheCreationStored   *float64 `json:"cache_creation"`
	CacheCreation1h       *float64 `json:"cacheCreation1h"`
	CacheCreation1hStored *float64 `json:"cache_creation_1h"`
	// LongContext is the tier a long prompt is priced at, under either spelling.
	LongContext       *rawLongContext `json:"longContext"`
	LongContextStored *rawLongContext `json:"long_context"`
}

type rawLongContext struct {
	Threshold           *int64   `json:"threshold"`
	Input               *float64 `json:"input"`
	Output              *float64 `json:"output"`
	Cached              *float64 `json:"cached"`
	Reasoning           *float64 `json:"reasoning"`
	CacheCreation       *float64 `json:"cacheCreation"`
	CacheCreationStored *float64 `json:"cache_creation"`
	CacheCreation1h     *float64 `json:"cacheCreation1h"`
	CacheCreation1hSnk  *float64 `json:"cache_creation_1h"`
}

func (w rawRates) rates() (Rates, error) {
	val := func(p *float64) (float64, error) {
		if p == nil {
			return 0, nil
		}
		if *p < 0 || math.IsNaN(*p) || math.IsInf(*p, 0) {
			return 0, errors.New("a rate is negative or not finite")
		}
		return *p, nil
	}
	in, err := val(w.Input)
	if err != nil {
		return Rates{}, err
	}
	out, err := val(w.Output)
	if err != nil {
		return Rates{}, err
	}
	r := Rates{Input: in, Output: out, Cached: in, Reasoning: out, CacheCreation: in}
	for _, f := range []struct {
		src *float64
		dst *float64
	}{{w.Cached, &r.Cached}, {w.Reasoning, &r.Reasoning}, {w.CacheCreationStored, &r.CacheCreation}, {w.CacheCreation, &r.CacheCreation}} {
		if f.src == nil {
			continue
		}
		if *f.dst, err = val(f.src); err != nil {
			return Rates{}, err
		}
	}
	r.CacheCreation1h = 2 * in
	explicit1h := false
	for _, src := range []*float64{w.CacheCreation1hStored, w.CacheCreation1h} {
		if src == nil {
			continue
		}
		if r.CacheCreation1h, err = val(src); err != nil {
			return Rates{}, err
		}
		explicit1h = true
	}
	lc := w.LongContext
	if lc == nil {
		lc = w.LongContextStored
	}
	if lc != nil {
		if r.LongContext, err = lc.tier(r, explicit1h, val); err != nil {
			return Rates{}, err
		}
	}
	return r, nil
}

// tier reads a long-context block over the base rates it belongs to: a rate the
// block leaves out keeps the base value, except the one-hour write rate when the
// base never named one: that is twice the input, so it follows the tier's input.
// A threshold is required and positive.
func (l *rawLongContext) tier(base Rates, explicit1h bool, val func(*float64) (float64, error)) (*LongContext, error) {
	if l.Threshold == nil || *l.Threshold <= 0 {
		return nil, errors.New("a long-context tier needs a positive threshold")
	}
	out := &LongContext{Threshold: *l.Threshold, Input: base.Input, Output: base.Output, Cached: base.Cached,
		Reasoning: base.Reasoning, CacheCreation: base.CacheCreation, CacheCreation1h: base.CacheCreation1h}
	if l.Input != nil {
		v, err := val(l.Input)
		if err != nil {
			return nil, err
		}
		out.Input = v
		if !explicit1h {
			out.CacheCreation1h = 2 * v
		}
	}
	if l.Output != nil {
		v, err := val(l.Output)
		if err != nil {
			return nil, err
		}
		out.Output, out.Reasoning = v, v
	}
	for _, f := range []struct {
		src *float64
		dst *float64
	}{{l.Cached, &out.Cached}, {l.Reasoning, &out.Reasoning}, {l.CacheCreationStored, &out.CacheCreation}, {l.CacheCreation, &out.CacheCreation},
		{l.CacheCreation1hSnk, &out.CacheCreation1h}, {l.CacheCreation1h, &out.CacheCreation1h}} {
		if f.src == nil {
			continue
		}
		v, err := val(f.src)
		if err != nil {
			return nil, err
		}
		*f.dst = v
	}
	return out, nil
}

type pricesFile struct {
	Free      []string                       `json:"free"`
	Models    map[string]rawRates            `json:"models"`
	Providers map[string]map[string]rawRates `json:"providers"`
	Patterns  []struct {
		Pattern string   `json:"pattern"`
		Rates   rawRates `json:"rates"`
	} `json:"patterns"`
}

type pattern struct {
	re    *regexp.Regexp
	rates Rates
}

// Overrides are the administrator's rate cards, keyed by provider then model.
type Overrides map[string]map[string]Rates

// MarshalJSON writes a card under the field names a stored row uses, so this
// build and the reference read each other's rows.
func (r Rates) MarshalJSON() ([]byte, error) {
	type tier struct {
		Threshold       int64   `json:"threshold"`
		Input           float64 `json:"input"`
		Output          float64 `json:"output"`
		Cached          float64 `json:"cached"`
		Reasoning       float64 `json:"reasoning"`
		CacheCreation   float64 `json:"cache_creation"`
		CacheCreation1h float64 `json:"cache_creation_1h"`
	}
	out := struct {
		Input           float64 `json:"input"`
		Output          float64 `json:"output"`
		Cached          float64 `json:"cached"`
		Reasoning       float64 `json:"reasoning"`
		CacheCreation   float64 `json:"cache_creation"`
		CacheCreation1h float64 `json:"cache_creation_1h"`
		LongContext     *tier   `json:"long_context,omitempty"`
	}{Input: r.Input, Output: r.Output, Cached: r.Cached, Reasoning: r.Reasoning, CacheCreation: r.CacheCreation, CacheCreation1h: r.CacheCreation1h}
	if lc := r.LongContext; lc != nil {
		out.LongContext = &tier{lc.Threshold, lc.Input, lc.Output, lc.Cached, lc.Reasoning, lc.CacheCreation, lc.CacheCreation1h}
	}
	return codec.Marshal(out)
}

// UnmarshalJSON reads a card the way a stored one is read, so a rate card inside
// a file this program wrote comes back as it went out.
func (r *Rates) UnmarshalJSON(body []byte) error {
	card, err := ParseCard(body)
	if err != nil {
		return err
	}
	*r = card
	return nil
}

// ParseCard reads one rate card with the rule the stored rows get: an unknown
// field is refused, and either cache-field spelling is accepted.
func ParseCard(body []byte) (Rates, error) {
	dec := codec.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var w rawRates
	if err := dec.Decode(&w); err != nil {
		return Rates{}, fmt.Errorf("rate card: %s", decodeReason(err))
	}
	return w.rates()
}

// ParseOverrides reads the values of the kv scope "pricing": a provider name
// to a JSON object of model to rate card. A malformed entry is skipped with a
// warning that names the provider and model and never a value.
func ParseOverrides(raw map[string]string, warn func(format string, args ...any)) Overrides {
	out := Overrides{}
	for provider, text := range raw {
		var models map[string]codec.RawMessage
		if err := codec.Unmarshal([]byte(text), &models); err != nil {
			warn("pricing override for %q skipped: not a JSON object", provider)
			continue
		}
		cards := map[string]Rates{}
		for model, body := range models {
			r, err := ParseCard(body)
			if err != nil {
				warn("pricing override for %q model %q skipped: %v", provider, model, err)
				continue
			}
			cards[model] = r
		}
		out[provider] = cards
	}
	return out
}

// Table looks up what a model costs. It is read-only; WithOverrides returns a
// copy that shares the baseline.
type Table struct {
	free      []string
	models    map[string]Rates
	providers map[string]map[string]Rates
	patterns  []pattern
	overrides Overrides
	registry  *Registry
	// synced is the list price a catalog sync published; nil reads none.
	synced func() *Overlay
}

// DefaultTable is the embedded baseline. The registry, which may be nil, lets
// a provider be tried under its id and its alias.
func DefaultTable(reg *Registry) (*Table, error) { return NewTable(embeddedPrices, reg) }

// NewTable builds a table from a prices file.
func NewTable(data []byte, reg *Registry) (*Table, error) {
	dec := codec.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f pricesFile
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("upstream: prices: %s", decodeReason(err))
	}
	t := &Table{models: map[string]Rates{}, providers: map[string]map[string]Rates{}, registry: reg}
	for _, ns := range f.Free {
		t.free = append(t.free, strings.ToLower(ns))
	}
	for model, w := range f.Models {
		r, err := w.rates()
		if err != nil {
			return nil, fmt.Errorf("upstream: prices: model %q: %w", model, err)
		}
		t.models[model] = r
	}
	for provider, models := range f.Providers {
		cards := map[string]Rates{}
		for model, w := range models {
			r, err := w.rates()
			if err != nil {
				return nil, fmt.Errorf("upstream: prices: provider %q model %q: %w", provider, model, err)
			}
			cards[model] = r
		}
		t.providers[provider] = cards
	}
	for _, p := range f.Patterns {
		r, err := p.Rates.rates()
		if err != nil {
			return nil, fmt.Errorf("upstream: prices: pattern %q: %w", p.Pattern, err)
		}
		t.patterns = append(t.patterns, pattern{re: compileGlob(p.Pattern), rates: r})
	}
	return t, nil
}

// compileGlob turns a pattern where only "*" is special into a case-insensitive
// regular expression. Patterns come from the embedded file, never from a user.
func compileGlob(glob string) *regexp.Regexp {
	parts := strings.Split(glob, "*")
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(p)
	}
	return regexp.MustCompile("(?i)^" + strings.Join(parts, ".*") + "$")
}

// WithSynced returns a table that prices from the catalog a sync installed, as
// read at each lookup, after the operator's overrides and the provider's own
// embedded price and before the static model prices. A free model is never
// priced from it.
func (t *Table) WithSynced(overlay func() *Overlay) *Table {
	c := *t
	c.synced = overlay
	return &c
}

// WithOverrides returns a table that checks o before anything embedded.
func (t *Table) WithOverrides(o Overrides) *Table {
	c := *t
	c.overrides = o
	return &c
}

// Cards is every provider rate this table knows, with the overrides laid over
// the embedded rows. Lookup still decides a price; this is the dashboard's view
// and a write's answer.
func (t *Table) Cards() map[string]map[string]Rates {
	out := make(map[string]map[string]Rates, len(t.providers)+len(t.overrides))
	for provider, cards := range t.providers {
		m := make(map[string]Rates, len(cards))
		maps.Copy(m, cards)
		out[provider] = m
	}
	for provider, cards := range t.overrides {
		m, ok := out[provider]
		if !ok {
			m = map[string]Rates{}
			out[provider] = m
		}
		maps.Copy(m, cards)
	}
	return out
}

// Lookup finds the rates for a model as a provider serves it. The order is the
// administrator override, the embedded price of that provider, the free
// namespaces, the price a catalog sync published for that provider, the
// canonical model price and the glob patterns. A name over 256 bytes, or an
// empty one, has no price.
func (t *Table) Lookup(provider, model string) (Rates, bool) {
	if model == "" || len(model) > maxPriceName {
		return Rates{}, false
	}
	names := []string{model}
	if i := strings.LastIndex(model, "/"); i >= 0 && i < len(model)-1 {
		names = append(names, model[i+1:])
	}
	owners := t.owners(provider)

	for _, o := range owners {
		for _, n := range names {
			if r, ok := t.overrides[o][n]; ok {
				return r, true
			}
		}
	}
	for _, o := range owners {
		for _, n := range names {
			if r, ok := t.providers[o][n]; ok {
				return r, true
			}
		}
	}
	lower := strings.ToLower(model)
	for _, ns := range t.free {
		if strings.HasPrefix(lower, ns) {
			return Rates{}, true
		}
	}
	// The catalog and the wildcards name a model without its `:free` tag, so a
	// free variant would take its paid sibling's price.
	tagged := strings.HasSuffix(lower, ":free")
	if t.synced != nil && !tagged {
		if o := t.synced(); o != nil {
			for _, own := range owners {
				if r, ok := o.Price(own, model); ok {
					return r, true
				}
			}
		}
	}
	for _, n := range names {
		if r, ok := t.models[n]; ok {
			return r, true
		}
	}
	if tagged {
		return Rates{}, false
	}
	for _, p := range t.patterns {
		if slices.ContainsFunc(names, p.re.MatchString) {
			return p.rates, true
		}
	}
	return Rates{}, false
}

// owners lists the names a provider is known by: as given, its id and its alias.
func (t *Table) owners(provider string) []string {
	if provider == "" {
		return nil
	}
	out := []string{provider}
	if t.registry == nil {
		return out
	}
	id, ok := t.registry.Resolve(provider)
	if !ok {
		return out
	}
	add := func(s string) {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	add(id)
	if e, ok := t.registry.ByID(id); ok && e.Alias != "" {
		add(e.Alias)
	}
	return out
}

// Cost prices a request. known is false when the model has no rates, which is
// different from a free model: the caller must not report an unknown cost as 0.
func (t *Table) Cost(provider, model string, u Usage) (cost float64, known bool) {
	r, ok := t.Lookup(provider, model)
	if !ok {
		return 0, false
	}
	return r.Cost(u), true
}
