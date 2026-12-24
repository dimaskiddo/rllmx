package pipeline

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/gateway/combo"
	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/llm/routing"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"

	"github.com/dimaskiddo/rllmx/internal/platform/text"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// destination is where a request goes: a registry provider or a user node.
type destination struct {
	provider string
	model    string
	// format is the wire format the upstream speaks.
	format string
	entry  upstream.Entry
	node   *repository.Node
	auth   *upstream.Auth
	// lane is the provider's endpoint for a client's own wire format, when its
	// data names one: the request goes there with no translation.
	lane *upstream.Lane
}

func (c *call) resolve(ctx context.Context) (Output, bool) {
	if c.rules.Reroute != "" {
		if out, ok := c.routeRule(ctx); !ok {
			return out, false
		}
		c.req.Model, c.requested = c.rules.Reroute, c.rules.Reroute
	}
	t, err := c.p.d.Resolver.Resolve(ctx, c.req.Model)
	switch {
	case errors.Is(err, routing.ErrEmpty), errors.Is(err, routing.ErrTooLong), errors.Is(err, routing.ErrBadInput):
		return c.fail(http.StatusBadRequest, "invalid_request", "Invalid model"), false
	case err != nil:
		return c.internal(ctx, err), false
	}
	// The row names what was asked before anything can refuse it, so a refused
	// request still reads as the model it named.
	c.row.Provider, c.row.Model = t.Provider, t.Model
	// The key is checked on the resolved target, before the response cache and
	// before any account: a check after the cache would let a restricted key read
	// an answer cached for a model it may not call.
	if out, ok := c.checkKey(ctx, t); !ok {
		return out, false
	}
	if c.compactModel != "" {
		// A Claude Code compaction request runs on the model its header names,
		// and the key must be allowed on that model too.
		ct, cerr := c.p.d.Resolver.Resolve(ctx, c.compactModel)
		switch {
		case errors.Is(cerr, routing.ErrEmpty), errors.Is(cerr, routing.ErrTooLong), errors.Is(cerr, routing.ErrBadInput):
			return c.fail(http.StatusBadRequest, "invalid_request", "Invalid compaction model"), false
		case cerr != nil:
			return c.internal(ctx, cerr), false
		}
		if out, ok := c.checkKey(ctx, ct); !ok {
			return out, false
		}
		t = ct
		c.req.Model = c.compactModel
		c.row.Provider, c.row.Model = t.Provider, t.Model
	}
	if out, ok := c.budget(ctx); !ok {
		c.nameIntendedAccount(ctx, t)
		return out, false
	}
	// A media model is never a chat model: the two areas share one registry, so
	// the kind decides.
	if m, ok := c.p.d.Registry.Model(t.Provider, t.Model); ok && m.Kind != "" && m.Kind != upstream.KindLLM {
		return c.fail(http.StatusNotFound, "not_found", "Model not found"), false
	}
	if t.Combo != "" {
		if c.in.Connection != "" {
			// A pinned request names one connection, and a combo is not one.
			return c.fail(http.StatusBadRequest, "invalid_request", "A combo cannot be pinned to one connection"), false
		}
		// A combo name is routable: its members are tried in order, and this call
		// keeps the one row.
		out, _ := c.comboRun(ctx, t.Combo)
		return out, false
	}
	// A model that cannot read what the turn carries gets the configured fallback
	// tried first, the way a combo with no capable member does.
	if order, adapters, ok := c.adapterOrder(ctx, []routing.Member{{Provider: t.Provider, Model: t.Model}}, translate.DetectNeeds(c.req)); ok && c.in.Connection == "" {
		c.adapters = adapters
		out, _ := c.walkCombo(ctx, combo.Policy{}, order, stickyChoice{})
		return out, false
	}
	dest, out, ok := c.destinationOf(ctx, t)
	if !ok {
		return out, false
	}
	// A provider whose wire format depends on the model asks about it before the
	// body is built; one that cannot answer is a local error, because a wrong
	// format is refused upstream with nothing a reader can act on.
	if dest.entry.Executor == upstream.ExecutorZed && c.p.d.Targets != nil {
		format, out, ok := c.liveFormat(ctx, dest)
		if !ok {
			return out, false
		}
		dest.format = format
	}
	c.dest = dest

	c.shapeTranslation(ctx, dest, t)

	c.upStream = c.clientStream || dest.entry.ForceStream
	if out, hit := c.cached(ctx); hit {
		return out, false
	}
	return c.build(ctx, dest)
}

// checkKey refuses a restricted key a target outside its allow list.
func (c *call) checkKey(ctx context.Context, t routing.Target) (Output, bool) {
	if !c.in.Caller.Restricted {
		return Output{}, true
	}
	allow, err := routing.NewAllow(ctx, c.p.d.Resolver, c.in.Caller.Allow)
	if err != nil {
		return c.internal(ctx, err), false
	}
	if !allow.Target(t) {
		return c.refuseModel(), false
	}
	return Output{}, true
}

// shapeTranslation fills the translation context for the chosen destination.
func (c *call) shapeTranslation(ctx context.Context, dest destination, t routing.Target) {
	caps := onLane(c.p.d.Caps.For(dest.provider, dest.model), dest.lane)
	tc := c.tctx
	tc.TargetFormat, tc.Provider, tc.Model, tc.Caps, tc.Entry = dest.format, dest.provider, dest.model, caps, dest.entry
	tc.Official = c.officialBase(dest)
	tc.BudgetOf = c.p.d.Caps.Budget
	tc.Levels = c.servedLevels(dest)
	tc.Placeholders = c.p.d.Caps.Placeholders()
	if store := newSignatureStore(c.replays(ctx), c.in.Caller.ID, dest.model); store != nil {
		tc.Calls = store
	}
	tc.Thinking = c.resolveThinking(ctx, dest, t.Thinking, caps, tc.Levels)
	c.bindThinking(ctx, dest)
}

func (c *call) destinationOf(ctx context.Context, t routing.Target) (destination, Output, bool) {
	d := destination{provider: t.Provider, model: t.Model}
	if e, ok := c.p.d.Registry.ByID(t.Provider); ok {
		d.entry, d.format, d.auth = e, e.Transport.Format, e.Auth
		for _, m := range e.Models {
			if m.ID == t.Model && m.TargetFormat != "" {
				d.format = m.TargetFormat
			}
		}
		// A provider whose data names a Claude address sends every Claude-named
		// model there, listed or not: its live catalog gets new Claude models
		// before a data file does.
		if e.Executor == upstream.ExecutorGitHub && claudeNamed(t.Model) {
			d.format = upstream.FormatClaude
		}
		// A client whose own format has a lane is served there untranslated,
		// whatever format the model would otherwise be reached in.
		if l, ok := e.Transport.Lanes[c.format]; ok {
			d.format, d.lane = c.format, &l
			d.auth = laneAuth(l, d.format)
			// The provider's own static headers belong to its default address;
			// a lane carries its own.
			d.entry.Transport.Headers = l.Headers
		}
		// A provider that needs no credential sends none: the default bearer
		// block would make the executor refuse a request with no key.
		if d.auth == nil && !e.NoAuth {
			d.auth = defaultAuth(d.format)
		}
		return d, Output{}, true
	}
	kind := upstream.NodeKind(t.Provider)
	if kind == "" || kind == upstream.NodeTypeEmbedding || c.p.d.Nodes == nil {
		return d, c.fail(http.StatusNotFound, "not_found", "Model not found"), false
	}
	n, found, err := c.p.d.Nodes.Get(ctx, t.Provider)
	if err != nil {
		return d, c.internal(ctx, err), false
	}
	if !found {
		return d, c.fail(http.StatusNotFound, "not_found", "Model not found"), false
	}
	d.node = &n
	d.format = upstream.FormatOpenAI
	if kind == upstream.NodeTypeAnthropic {
		d.format = upstream.FormatClaude
		// The node speaks Anthropic's API, so it implements the context-editing
		// block a Claude client sends.
		d.entry.Transport.Quirks.KeepContextManagement = true
	} else if api, _ := n.Doc().GetString("apiType"); api == "responses" {
		d.format = upstream.FormatResponses
	}
	d.auth = defaultAuth(d.format)
	return d, Output{}, true
}

// onLane applies the thinking shape a lane fixes to a model's capabilities.
func onLane(caps upstream.Capability, l *upstream.Lane) upstream.Capability {
	if l != nil && l.ThinkingFormat != "" {
		caps.ThinkingFormat = l.ThinkingFormat
	}
	return caps
}

// laneAuth is how a key is presented on a lane: the lane's own block, else the
// default for its format.
func laneAuth(l upstream.Lane, format string) *upstream.Auth {
	if l.Auth != nil {
		return l.Auth
	}
	return defaultAuth(format)
}

// claudeNamed reports a model whose name says it is a Claude model.
func claudeNamed(model string) bool {
	return strings.Contains(strings.ToLower(model), "claude")
}

// defaultAuth is how a key is presented when the provider's data names no block.
func defaultAuth(format string) *upstream.Auth {
	switch format {
	case upstream.FormatClaude:
		return &upstream.Auth{Scheme: upstream.SchemeRaw, Header: "x-api-key", Headers: map[string]string{"anthropic-version": upstream.ClaudeVersion}}
	case upstream.FormatGemini:
		return &upstream.Auth{Scheme: upstream.SchemeRaw, Header: "x-goog-api-key"}
	}
	return &upstream.Auth{Scheme: upstream.SchemeBearer, Header: "Authorization"}
}

// servedLevels is the thinking levels the destination model takes: the ones its
// data file lists, else the capability rules'.
func (c *call) servedLevels(dest destination) []string {
	spec, _ := c.p.d.Registry.Model(dest.provider, dest.model)
	return c.p.d.Caps.Levels(dest.provider, dest.model, spec.Levels)
}

// wireModel is the id the provider knows the destination model by, and the
// thinking level a preset row names after it, as in "model-high(high)".
func (c *call) wireModel(d destination) (id, preset string) {
	id = c.p.d.Registry.WireModel(d.provider, d.model)
	if i := strings.LastIndexByte(id, '('); i > 0 && strings.HasSuffix(id, ")") {
		return id[:i], id[i+1 : len(id)-1]
	}
	return id, ""
}

// build translates the request once; every account gets the same body.
func (c *call) build(ctx context.Context, d destination) (Output, bool) {
	_, sp := c.span(ctx, "translate", Attr{attrClientFormat, c.format}, Attr{attrUpstreamFmt, d.format})
	defer sp.End()
	out, ok := c.buildBody(ctx, d)
	if !ok {
		sp.Fail("invalid_request")
	} else if n := len(c.reported()); n > 0 {
		sp.Set(Attr{attrDropped, n})
	}
	return out, ok
}

func (c *call) buildBody(ctx context.Context, d destination) (Output, bool) {
	codec, ok := translate.Lookup(d.format)
	if !ok {
		return c.internal(ctx, errors.New("no codec for "+d.format)), false
	}
	if out, ok := c.checkLosses(ctx, d); !ok {
		return out, false
	}
	wire, _ := c.wireModel(d)
	asked := c.req.Thinking
	c.req.Model, c.req.Stream = wire, c.upStream
	translate.Prepare(c.req, c.tctx)
	if out, ok := c.applyGuardrail(d); !ok {
		return out, false
	}
	if c.p.d.Prefetch != nil && (needsInlineImages(d.format) || d.entry.Transport.Quirks.InlineImages) {
		c.p.d.Prefetch.Inline(ctx, c.req)
	}
	c.applySavers(ctx)
	c.applySkills(ctx)
	c.applyRulePrompts()
	// Decided last and per destination: every stage above has said whether it
	// rewrote the request, and a later combo member must not inherit the native
	// answer path of an earlier one.
	var body []byte
	var err error
	if c.native = c.canPassNative(asked); c.native {
		body, err = c.nativeBody(d, wire)
	} else {
		body, err = c.writeBody(d, codec)
	}
	switch {
	case errors.Is(err, translate.ErrImages):
		return c.fail(http.StatusBadRequest, "invalid_request", "This model does not accept images"), false
	case err != nil:
		// The router could not write this request for the chosen model. The
		// request is the client's, so it is a 400, and it names the model and the
		// format so the client can pick another route; the cause stays out of it.
		return c.fail(http.StatusBadRequest, "invalid_request", "This request cannot be written for "+logName(d.provider+"/"+d.model)+" ("+text.CutBytes(text.StripControl(d.format), 32)+" format)"), false
	}
	c.body = body
	return Output{}, true
}

// writeBody writes the request the destination was built for and applies the
// model's parameter rules. A format whose body carries the account-bound
// conversation id is written again per attempt; the others keep the one body.
func (c *call) writeBody(d destination, codec translate.Codec) ([]byte, error) {
	body, err := codec.WriteRequest(c.req, c.tctx)
	if err != nil {
		return nil, err
	}
	return c.finishBody(d, body), nil
}

// finishBody applies the model's parameter rules to a written body, and the
// combinations Anthropic refuses when the base is its own API. The translated and
// the native body both pass through it, so one rule set covers both.
func (c *call) finishBody(d destination, body []byte) []byte {
	body = translate.Finish(body, c.p.d.Caps.ParamRules(d.provider, d.model))
	if d.format == translate.FormatClaude && c.officialBase(d) {
		body = translate.SanitizeClaude(body, c.p.d.Caps.For(d.provider, d.model))
	}
	return body
}

// nativeBody is the client's own Claude body with its model replaced by the wire
// id, so a beta-paired field travels with its header and the cache markers and
// system blocks keep the shape the client gave them.
func (c *call) nativeBody(d destination, model string) ([]byte, error) {
	body, err := sjson.SetBytes(c.in.Body, "model", model)
	if err != nil {
		return nil, err
	}
	return c.finishBody(d, body), nil
}

// officialBase reports that the destination is the provider's own API, where
// the parameter combinations Anthropic refuses are dropped. A custom gateway
// that only speaks the format keeps what the client sent.
func (c *call) officialBase(d destination) bool {
	base := d.entry.Transport.BaseURL
	if d.node != nil {
		base, _ = d.node.Doc().GetString("baseUrl")
	}
	return c.official(base)
}

// official reports an address on the provider's own API: the configured check
// when there is one, the built-in address test otherwise.
func (c *call) official(address string) bool {
	if c.p.d.Official != nil {
		return c.p.d.Official(address)
	}
	return officialAnthropic(address)
}

// needsInlineImages is true for the upstream formats that take no image URL.
func needsInlineImages(format string) bool {
	return translate.GeminiFamily(format) || format == translate.FormatOllama || format == translate.FormatKiro
}

func (c *call) url() string {
	d := c.dest
	if d.node != nil {
		base, _ := d.node.Doc().GetString("baseUrl")
		api, _ := d.node.Doc().GetString("apiType")
		return executor.NodeURL(d.node.Type, base, api)
	}
	if d.lane != nil {
		return executor.LaneURL(*d.lane)
	}
	return executor.RegistryURL(d.entry, d.format, d.model, c.upStream)
}

// canPassNative reports a Claude Messages client on an Anthropic-format endpoint
// whose request no router stage rewrote: a stage that did (a saver, skill, rule
// prompt, plan, loop nudge, guardrail, a combo's shape or a thinking level the
// operator fixed) changed the hub request only, and the native path does not
// read it back. asked is the thinking the client sent.
func (c *call) canPassNative(asked translate.Thinking) bool {
	if !c.nativeScope() || c.shaped || c.upStream != c.clientStream || !topKeysUnique(c.in.Body) {
		return false
	}
	if len(c.rules.Prompts) > 0 || c.planInjected || c.loopNudged || c.guard.rewrote ||
		c.saverStats.Changed() || c.skillStats.Changed() {
		return false
	}
	return !c.tctx.Thinking.Set() || c.tctx.Thinking == asked
}

// topKeysUnique reports a body whose top-level object names no key twice. The
// router reads the first of two equal keys and a last-wins upstream the second,
// so such a body would be checked, priced and routed as one model and run as
// another; it is written again through the codec instead of passed on.
func topKeysUnique(body []byte) bool {
	root := gjson.ParseBytes(body)
	if !root.IsObject() {
		return false
	}
	seen := map[string]struct{}{}
	unique := true
	root.ForEach(func(k, _ gjson.Result) bool {
		key := k.String()
		if _, dup := seen[key]; dup {
			unique = false
			return false
		}
		seen[key] = struct{}{}
		return true
	})
	return unique
}
