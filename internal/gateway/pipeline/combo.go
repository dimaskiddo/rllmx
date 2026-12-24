package pipeline

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/dimaskiddo/rllmx/internal/gateway/combo"
	"github.com/dimaskiddo/rllmx/internal/gateway/conversation"
	"github.com/dimaskiddo/rllmx/internal/gateway/plan"
	"github.com/dimaskiddo/rllmx/internal/llm/routing"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"

	"github.com/dimaskiddo/rllmx/internal/platform/text"
	"github.com/dimaskiddo/rllmx/internal/store/document"
)

// settleCooldown is the longest reset a combo waits out before it moves on; a
// longer one ends the search and is returned.
const settleCooldown = 5 * time.Second

// comboRun tries a combo's members in order and answers with the first that
// serves content. `c` is the client's request: access and the budget were
// already checked on the combo's name, and it owns the one usage row.
func (c *call) comboRun(ctx context.Context, name string) (Output, *accountFail) {
	policy, order, out, ok := c.comboOrder(ctx, name)
	if !ok {
		// A combo that cannot be run is a failure whatever the reason: a nested
		// run's caller moves on instead of serving the refusal as an answer.
		return out, &accountFail{status: out.Status, class: c.errClass, text: "The combo is not usable"}
	}
	c.row.ComboName = name
	if policy.Strategy == combo.StrategyFusion {
		return c.fusion(ctx, policy, order)
	}
	return c.walkCombo(ctx, policy, order, c.stickyChoice(name, policy))
}

// stickyChoice is the member a smart combo's session chose for this request, so
// a failure can forget it.
type stickyChoice struct {
	combo, session, model string
}

// stickyChoice reads the session's choice after the order was built, because a
// smart combo records the choice it just made.
func (c *call) stickyChoice(name string, policy combo.Policy) stickyChoice {
	if policy.Strategy != combo.StrategySmart || c.p.d.Sticky == nil {
		return stickyChoice{}
	}
	session := c.comboSession()
	model := c.p.d.Sticky.Get(name, session, c.p.d.Now())
	if model == "" {
		return stickyChoice{}
	}
	return stickyChoice{combo: name, session: session, model: model}
}

// comboOrder resolves a combo's members and the order this request tries them
// in. ok is false when the request is already answered, in out.
func (c *call) comboOrder(ctx context.Context, name string) (policy combo.Policy, order []routing.Member, out Output, ok bool) {
	// A nested combo arrives from the type assertion below; the resolver is the
	// one place that knows the members.
	members, err := c.expand(ctx, name)
	if err != nil {
		return policy, nil, c.comboRefused(ctx, err), false
	}
	policy, err = c.comboPolicy(ctx, name)
	if err != nil {
		return policy, nil, c.internal(ctx, err), false
	}
	var smart *combo.Smart
	if policy.Strategy == combo.StrategySmart {
		smart = &combo.Smart{
			Router:  smartRouter{call: c},
			Sticky:  c.p.d.Sticky,
			Session: c.comboSession(),
			State:   c.comboState(),
			Now:     c.p.d.Now,
		}
	}
	// Fusion asks every member, so the breaker does not reorder its panel; a
	// search moves an open provider to the end instead.
	var open func(provider, model string) bool
	if policy.Strategy != combo.StrategyFusion {
		open = c.modelOpen
	}
	needs := translate.DetectNeeds(c.req)
	if policy.Strategy == combo.StrategyFusion {
		// The panel is the declared members, in the order the operator wrote
		// them: no adapter pool and no capability reorder.
		return policy, members, Output{}, true
	}
	if extra, adapters, ok := c.adapterOrder(ctx, members, needs); ok {
		members, c.adapters = extra, adapters
	}
	order, found := combo.Order(ctx, policy, members, c.comboCapFunc(ctx, members, needs), open, needs, c.p.d.Rotation, smart)
	if !found {
		return policy, nil, c.fail(http.StatusBadRequest, "invalid_request", "The combo names no model"), false
	}
	order = c.skipGraced(name, order)
	return policy, order, Output{}, true
}

// walkCombo tries the members in order and answers with the first that serves.
// When none does, the answer is the first refusal that blamed the request, else
// the last failure.
func (c *call) walkCombo(ctx context.Context, policy combo.Policy, order []routing.Member, chosen stickyChoice) (Output, *accountFail) {
	var firstSkipped, last *comboFailure
	needs := translate.DetectNeeds(c.req)
	// A nested combo's members that cannot read this turn run after the outer
	// combo's capable ones: one model answers, so a member unable to serve the
	// turn is a last resort.
	if c.deferRest != nil && needs.Any() {
		split := len(order)
		caps := c.comboCapFunc(ctx, order, needs)
		for i, m := range order {
			if !needs.Met(caps(m)) {
				split = i
				break
			}
		}
		if split < len(order) {
			c.deferRest(order[split:])
			order = order[:split]
		}
	}
	var deferred []routing.Member
	var i int
	// drain queues what the nested combos set aside once the declared members
	// are spent.
	drain := func() {
		if i == len(order)-1 && len(deferred) > 0 {
			order = append(order, deferred...)
			deferred = nil
		}
	}
walk:
	for i = 0; i < len(order); i++ {
		m := order[i]
		more := i < len(order)-1 || len(deferred) > 0
		if i > 0 && last != nil {
			c.logComboSkip(order[i-1], last.fail, m)
		}
		// Each member counts its own account attempts, so the log's number does
		// not read as another member's retry.
		c.attempt = 0
		// A later member can still answer, so the client's stream stays closed
		// until this one writes.
		c.mayFailover = more || c.outerFailover
		// The row names the member being tried, so a failure before an answer
		// still says which model the request reached.
		c.row.Provider, c.row.Model = m.Provider, m.Model
		if m.Combo != "" {
			// A nested combo names itself in the row until one of its own
			// members answers.
			c.row.Provider, c.row.Model = "", m.Combo
		}
		mctx, msp := c.span(ctx, "combo.member", Attr{attrProvider, m.Provider}, Attr{attrModel, memberName(m)})
		mctx, disarm := c.armFirstToken(mctx, policy, m, more)
		var out Output
		var fail *accountFail
		if m.Combo != "" && needs.Any() {
			prev := c.deferRest
			c.deferRest = func(rest []routing.Member) { deferred = append(deferred, rest...) }
			out, fail = c.member(mctx, m, c.memberShape(m))
			c.deferRest = prev
		} else {
			out, fail = c.member(mctx, m, c.memberShape(m))
		}
		if disarm(ctx, out, fail) {
			out, fail = c.firstTokenTimedOut()
			if policy.GraceMS > 0 {
				c.p.d.Grace.Hold(policy.Name, graceMember(m), c.p.d.Now().Add(time.Duration(policy.GraceMS)*time.Millisecond))
			}
		}
		if fail != nil {
			msp.Fail(attemptClass(fail))
			if chosen.model != "" && combo.MemberKey(m) == chosen.model && !fail.refused {
				// The session's choice failed, so it must not lead the next turn.
				c.p.d.Sticky.Forget(chosen.combo, chosen.session)
			}
		}
		msp.End()
		if fail == nil {
			return out, nil
		}
		if ctx.Err() != nil {
			return c.stopped(ctx), nil
		}
		if out.Status == 0 {
			out = c.upstreamFail(fail)
		}
		last = &comboFailure{out: out, class: c.errClass, connect: c.row.ConnectionID, member: m, fail: fail}
		if fail.expired || fail.gated || fail.firstToken {
			drain()
			continue
		}
		if fail.empty && more {
			// No content on a member that is not the last: move on. The last
			// member's empty answer is returned, below, as it stands.
			drain()
			continue
		}
		switch classifyMember(fail) {
		case memberRefused:
			// The upstream declined this prompt, and a second model would be sent
			// the same one. Nothing was locked, so the member stays first in line
			// for the next request.
			return c.settle(last), fail
		case memberSkip:
			if firstSkipped == nil {
				firstSkipped = last
			}
		case memberRetry:
			end, stop := c.settleRetry(ctx, fail, out, !more)
			if !stop {
				drain()
				continue
			}
			if ctx.Err() != nil {
				return end, nil
			}
			// The search ends here, but a refusal that blames the request is
			// still the better answer, as it is at the end of the walk.
			break walk
		}
		drain()
	}
	if firstSkipped != nil {
		return c.settle(firstSkipped), firstSkipped.fail
	}
	if last != nil {
		return c.settle(last), last.fail
	}
	return c.fail(http.StatusServiceUnavailable, "no_account", "No combo model is available"),
		&accountFail{status: http.StatusServiceUnavailable, class: "no_account", text: "No combo model is available"}
}

// logComboSkip says why the walk left a member, so a request answered by a
// later one does not read as if the first had served.
func (c *call) logComboSkip(prev routing.Member, fail *accountFail, next routing.Member) {
	if c.p.d.Log == nil || fail == nil {
		return
	}
	c.p.d.Log.Warnf("combo %q: %s/%s skipped (%s), next %s/%s",
		logName(c.row.ComboName), logName(prev.Provider), logName(memberName(prev)), attemptClass(fail),
		logName(next.Provider), logName(memberName(next)))
}

// memberName is what a log or a span calls a member: its model, or the combo it
// names.
func memberName(m routing.Member) string {
	if m.Combo != "" {
		return m.Combo
	}
	return m.Model
}

// member runs one entry of a combo: a model, or a combo that runs on its own.
func (c *call) member(ctx context.Context, m routing.Member, shape func(*translate.Request)) (Output, *accountFail) {
	if m.Combo != "" {
		return c.nestedCombo(ctx, m, shape)
	}
	return c.comboMember(ctx, m, shape)
}

// nestedCombo runs a combo named as a member. The inner run keeps its own
// strategy and failover, while the outer request keeps its name, its failover
// window and its one row.
func (c *call) nestedCombo(ctx context.Context, m routing.Member, shape func(*translate.Request)) (Output, *accountFail) {
	if slices.Contains(c.comboPath, m.Combo) || len(c.comboPath) >= routing.MaxComboDepth {
		return Output{}, &accountFail{status: http.StatusBadRequest, class: "invalid_request", text: "The combo nests itself"}
	}
	c.comboPath = append(c.comboPath, m.Combo)
	defer func() { c.comboPath = c.comboPath[:len(c.comboPath)-1] }()

	outer := c.row.ComboName
	mayFailover, outerFailover, adapters, inherited := c.mayFailover, c.outerFailover, c.adapters, c.shape
	c.outerFailover, c.shape = outerFailover || mayFailover, shape
	prompt, completion, cost := c.row.PromptTokens, c.row.CompletionTokens, c.row.Cost
	out, fail := c.comboRun(ctx, m.Combo)
	c.outerFailover, c.mayFailover, c.adapters, c.shape = outerFailover, mayFailover, adapters, inherited
	c.row.ComboName = outer
	if fail != nil {
		// What the inner run reported before it failed still belongs to the
		// request; the outer walk's next member sets its own counts.
		c.spent.add(c.row.PromptTokens-prompt, c.row.CompletionTokens-completion, c.row.Cost-cost)
		c.row.PromptTokens, c.row.CompletionTokens, c.row.Cost = prompt, completion, cost
	}
	return out, fail
}

// settleRetry decides what a 502, 503 or 504 does to the walk. A short cooldown
// is waited out; a long one ends the search, because it is the answer a
// single-model request would have got; the last member's failure ends it at
// once. stop is false when the walk goes on to the next member.
func (c *call) settleRetry(ctx context.Context, fail *accountFail, out Output, lastMember bool) (Output, bool) {
	if lastMember {
		return out, true
	}
	if fail.resetAt.After(c.p.d.Now()) {
		wait := fail.resetAt.Sub(c.p.d.Now())
		if wait > settleCooldown {
			return out, true
		}
		if !sleep(ctx, wait) {
			return c.stopped(ctx), true
		}
	}
	return out, false
}

// comboFailure is a member's answer, the error class its row would carry and
// the account that answer reached.
type comboFailure struct {
	out     Output
	class   string
	connect string
	member  routing.Member
	fail    *accountFail
}

// settle answers with a failure and gives the row its class, the member whose
// failure it is and that member's account, not what a member tried after it
// left behind.
func (c *call) settle(f *comboFailure) Output {
	c.errClass = f.class
	c.row.Provider, c.row.Model = f.member.Provider, f.member.Model
	c.row.ConnectionID = f.connect
	return f.out
}

// comboMember runs one member to its answer, with its own request, its own
// translate context and its own destination. An empty answer counts as a failure
// for the caller to move past.
func (c *call) comboMember(ctx context.Context, m routing.Member, shape func(*translate.Request)) (Output, *accountFail) {
	// What an earlier member left in the row's status fields and account is not
	// this one's.
	c.errClass, c.rowStatus, c.row.ConnectionID = "", 0, ""
	t, err := c.p.d.Resolver.Resolve(ctx, m.Provider+"/"+m.Model)
	if err != nil {
		return Output{}, &accountFail{status: http.StatusBadGateway, text: "The combo member cannot be resolved"}
	}
	if t.Combo != "" {
		return Output{}, &accountFail{status: http.StatusBadGateway, text: "The combo member is a combo"}
	}
	if c.emptyDest(t) {
		return Output{}, &accountFail{status: http.StatusNotFound, class: "not_found", text: "Model not found"}
	}
	dest, out, ok := c.destinationOf(ctx, t)
	if !ok {
		return out, &accountFail{status: out.Status, class: "invalid_request", text: "The combo member cannot be used"}
	}
	c.dest = dest
	// A fresh translate context first: the request is read into it, and the
	// context is filled from the request afterwards.
	c.tctx = translate.NewCtx(c.format, dest.format)
	// The client's request is re-read for this member: building a member's body
	// edits the request in place, so a member never starts from the last one's.
	codec, ok := translate.Lookup(c.format)
	if !ok {
		return Output{}, &accountFail{status: http.StatusInternalServerError, text: "no codec"}
	}
	req, err := codec.ReadRequest(c.in.Body, c.tctx)
	if err != nil {
		return Output{}, &accountFail{status: http.StatusBadRequest, class: "invalid_request", text: "Invalid request body"}
	}
	req.Stream = c.clientStream
	if shape != nil {
		shape(req)
	}
	c.req, c.shaped = req, shape != nil
	if c.planTurn != "" {
		plan.Inject(c.req, c.planTurn)
	}
	c.applyLoopNote()
	c.requested = m.Provider + "/" + m.Model
	c.comboContext(ctx, dest, t)

	// The key hashes the client's own body, so a request a shape rewrote
	// neither reads nor stores an entry.
	if shape == nil {
		if out, hit := c.cached(ctx); hit {
			return out, nil
		}
	}
	if out, ok := c.build(ctx, dest); !ok {
		return out, &accountFail{status: out.Status, class: "invalid_request", text: "The combo member cannot be built"}
	}
	out, fail := c.serveFail(ctx)
	if fail != nil {
		return out, fail
	}
	return out, nil
}

// comboContext fills the member's translate context from the request that was
// just read into it; the context itself is created before the read.
func (c *call) comboContext(ctx context.Context, dest destination, t routing.Target) {
	caps := c.p.d.Caps.For(dest.provider, dest.model)
	c.tctx.Provider, c.tctx.Model, c.tctx.Caps, c.tctx.Entry = dest.provider, dest.model, caps, dest.entry
	c.tctx.Official = c.officialBase(dest)
	c.tctx.BudgetOf = c.p.d.Caps.Budget
	c.tctx.Levels = c.servedLevels(dest)
	c.tctx.Placeholders = c.p.d.Caps.Placeholders()
	if store := newSignatureStore(c.replays(ctx), c.in.Caller.ID, dest.model); store != nil {
		c.tctx.Calls = store
	}
	c.tctx.Thinking = c.resolveThinking(ctx, dest, t.Thinking, caps, c.tctx.Levels)
	c.bindThinking(ctx, dest)
	c.upStream = c.clientStream || dest.entry.ForceStream
}

// comboRefused answers a combo the resolver refused.
func (c *call) comboRefused(ctx context.Context, err error) Output {
	switch {
	case errors.Is(err, routing.ErrComboCycle):
		return c.fail(http.StatusBadRequest, "invalid_request", "The combo names itself")
	case errors.Is(err, routing.ErrComboDepth):
		return c.fail(http.StatusBadRequest, "invalid_request", "The combo is nested too deeply")
	case errors.Is(err, routing.ErrComboEmpty):
		return c.fail(http.StatusBadRequest, "invalid_request", "The combo names no model")
	}
	return c.internal(ctx, err)
}

// comboSession is the conversation this request belongs to, without an account:
// a smart choice sticks to the session, whichever account answers.
func (c *call) comboSession() string {
	if c.p.d.Sessions == nil {
		return ""
	}
	return c.p.d.Sessions.Resolve(conversation.Input{Header: c.in.Header, Body: c.in.Body})
}

// comboState is the latest user text the router is asked about, capped at
// smartStateChars.
func (c *call) comboState() string {
	return text.CutRunes(c.req.LastUserText(), smartStateChars)
}

// smartStateChars caps the state text the router reads.
const smartStateChars = 2000

// comboCaps is one member's capability row, for the capability order.
func (c *call) comboCaps(m routing.Member) (cap upstream.Capability) {
	return c.p.d.Caps.For(m.Provider, m.Model)
}

// comboCapFunc answers the capability order for every member. A combo named as a
// member counts by what one of its own models can read.
func (c *call) comboCapFunc(ctx context.Context, members []routing.Member, needs translate.Needs) combo.Caps {
	if !slices.ContainsFunc(members, func(m routing.Member) bool { return m.Combo != "" }) {
		return c.comboCaps
	}
	inner := map[string]upstream.Capability{}
	return func(m routing.Member) upstream.Capability {
		if m.Combo == "" {
			return c.comboCaps(m)
		}
		if row, ok := inner[m.Combo]; ok {
			return row
		}
		row := c.nestedCaps(ctx, m.Combo, needs)
		inner[m.Combo] = row
		return row
	}
}

// nestedCaps is the row of the first model under a combo that meets every need,
// else a row that reads nothing. One model serves a request, so what two members
// read between them does not count.
func (c *call) nestedCaps(ctx context.Context, name string, needs translate.Needs) upstream.Capability {
	inner, err := c.expand(ctx, name)
	if err == nil {
		for _, m := range inner {
			var row upstream.Capability
			if m.Combo != "" {
				row = c.nestedCaps(ctx, m.Combo, needs)
			} else {
				row = c.comboCaps(m)
			}
			if needs.Met(row) {
				return row
			}
		}
	}
	return upstream.Capability{VisionSet: true}
}

// modelOpen reports a model whose breaker is open, so the member order can try
// it last. The provider's other models are not affected.
func (c *call) modelOpen(provider, model string) bool {
	return c.p.d.Health != nil && c.p.d.Health.Open(provider, model)
}

// comboPolicy reads one combo's strategy from the settings row, cached for the
// same few seconds the rest of the settings are.
func (c *call) comboPolicy(ctx context.Context, name string) (combo.Policy, error) {
	if c.p.d.Settings == nil {
		return combo.Read(document.Doc{}, name), nil
	}
	doc, err := c.p.d.Settings.Effective(ctx)
	if err != nil {
		return combo.Policy{}, err
	}
	return combo.Read(doc, name), nil
}

// expand resolves a combo's members. The resolver owns the expansion; the
// pipeline's interface exposes it through a small assertion so a fake resolver in
// a test can still serve a plain model.
func (c *call) expand(ctx context.Context, name string) ([]routing.Member, error) {
	if e, ok := c.p.d.Resolver.(interface {
		ExpandNested(context.Context, string) ([]routing.Member, error)
	}); ok {
		return e.ExpandNested(ctx, name)
	}
	if e, ok := c.p.d.Resolver.(interface {
		Expand(context.Context, string) ([]routing.Member, error)
	}); ok {
		return e.Expand(ctx, name)
	}
	return nil, routing.ErrComboEmpty
}

// adapterOrder puts the configured fallback models in front when no declared
// member can read what the turn carries. The answer is the whole order to try,
// adapters first; ok is false when the declared order already meets every need.
func (c *call) adapterOrder(ctx context.Context, declared []routing.Member, needs translate.Needs) ([]routing.Member, map[routing.Member]bool, bool) {
	if c.p == nil || c.p.d.Settings == nil || c.p.d.Resolver == nil || !needs.Any() {
		return nil, nil, false
	}
	capable := 0
	caps := c.comboCapFunc(ctx, declared, needs)
	for _, m := range declared {
		if needs.Met(caps(m)) {
			capable++
		}
	}
	if capable > 0 {
		return nil, nil, false
	}
	doc, err := c.p.d.Settings.Effective(ctx)
	if err != nil {
		return nil, nil, false
	}
	pools := combo.AdaptersFor(doc)
	if len(pools) == 0 {
		return nil, nil, false
	}
	var allow routing.Allow
	restricted := c.in.Caller.Restricted
	if restricted {
		if allow, err = routing.NewAllow(ctx, c.p.d.Resolver, c.in.Caller.Allow); err != nil {
			return nil, nil, false
		}
	}
	var out []routing.Member
	for _, kind := range combo.AdapterKinds(needs) {
		pool, ok := pools[kind]
		if !ok {
			continue
		}
		var got []routing.Member
		for _, id := range pool.Models {
			t, err := c.p.d.Resolver.Resolve(ctx, id)
			if err != nil || t.Combo != "" || c.emptyDest(t) {
				continue
			}
			if restricted && !allow.Target(t) {
				continue
			}
			m := routing.Member{Provider: t.Provider, Model: t.Model}
			if !combo.KindMet(kind, c.comboCaps(m)) || slices.Contains(got, m) || slices.Contains(declared, m) {
				continue
			}
			got = append(got, m)
		}
		if pool.RoundRobin && len(got) > 1 && c.p.d.Rotation != nil {
			got = c.p.d.Rotation.Rotate("adapter:"+kind, got, 1)
		}
		out = append(out, got...)
	}
	if len(out) == 0 {
		return nil, nil, false
	}
	adapters := make(map[routing.Member]bool, len(out))
	for _, m := range out {
		adapters[m] = true
	}
	return append(out, declared...), adapters, true
}

// memberShape is the rewrite a member's request gets: the shape its enclosing
// run set, then, for an adapter member, a history trimmed to the window the
// declared members could not meet. A request nobody rewrites keeps the cache.
func (c *call) memberShape(m routing.Member) func(*translate.Request) {
	if !c.adapters[m] {
		return c.shape
	}
	budget := int(c.comboCaps(m).ContextWindow * 8 / 10)
	inherited := c.shape
	return func(req *translate.Request) {
		if inherited != nil {
			inherited(req)
		}
		translate.TrimHistory(req, budget)
	}
}

// emptyDest reports a target that is a media model, which a chat combo may not
// carry.
func (c *call) emptyDest(t routing.Target) bool {
	m, ok := c.p.d.Registry.Model(t.Provider, t.Model)
	return ok && m.Kind != "" && m.Kind != upstream.KindLLM
}

// memberClass is how a combo treats one member's failure.
type memberClass int

const (
	memberFallback memberClass = iota
	memberSkip
	memberRetry
	memberRefused
)

// modelFit are the words an upstream uses to say the prompt does not suit this
// model: too long for its window, or needing a capability it lacks. Another
// member may take what this one cannot, so these are not a refusal.
var modelFit = []string{
	"prompt is too long", "maximum context length", "context_length_exceeded",
	"context length", "context window", "exceeds the maximum number of tokens",
	"too many tokens", "does not support image", "does not support vision",
	"image input is not supported", "does not support tools",
	"tool use is not supported", "does not support function",
}

func fitsAnotherModel(text string) bool {
	text = strings.ToLower(text)
	for _, w := range modelFit {
		if strings.Contains(text, w) {
			return true
		}
	}
	return false
}

// refusable reports the statuses a refusal may arrive under. A 404 and a 413
// are about the model, and a 401, 402 or 429 is about the account's credential,
// credit or pace, even when a Claude login judged one request-scoped.
func refusable(status int) bool {
	switch status {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusNotFound,
		http.StatusRequestEntityTooLarge, http.StatusTooManyRequests:
		return false
	}
	return true
}

// classifyMember sorts one failure: an upstream's refusal of the request ends
// the walk and is the client's answer; another request-scoped 4xx moves on and
// is kept as the answer if everything fails; a 502, 503 or 504 with a short
// reset is waited out, a longer one ends the search; any other failure moves on
// to the next member.
func classifyMember(f *accountFail) memberClass {
	switch {
	case f.refused && refusable(f.status) && !fitsAnotherModel(f.text):
		return memberRefused
	case f.status == http.StatusNotFound:
		// A member that found no account is not an answer, and the reference
		// treats a 404 as a fallback rather than a refusal of the request.
		return memberFallback
	case f.status >= 400 && f.status <= 499 && f.status != http.StatusUnauthorized &&
		f.status != http.StatusPaymentRequired && f.status != http.StatusForbidden && f.status != http.StatusTooManyRequests:
		return memberSkip
	case f.status == http.StatusBadGateway || f.status == http.StatusServiceUnavailable || f.status == http.StatusGatewayTimeout:
		return memberRetry
	}
	return memberFallback
}

// sleep waits d or until the request ends; false means the request ended.
func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
