// Package pipeline carries one client request through to one answered request
// and one usage row: parse, resolve, translate, walk the provider's accounts,
// answer. It has no HTTP types, so a handler turns a request into an Input
// and an Output into a response, and tests drive it with a fake upstream.
package pipeline

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/gateway/conversation"
	"github.com/dimaskiddo/rllmx/internal/gateway/saver"
	"github.com/dimaskiddo/rllmx/internal/gateway/skill"
	"github.com/dimaskiddo/rllmx/internal/llm/routing"
	"github.com/dimaskiddo/rllmx/internal/llm/stream"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	// Each of these registers its codec in init(); a binary that runs requests
	// needs them all, and the pipeline is what runs them.
	_ "github.com/dimaskiddo/rllmx/internal/llm/translate/claude"
	_ "github.com/dimaskiddo/rllmx/internal/llm/translate/commandcode"
	_ "github.com/dimaskiddo/rllmx/internal/llm/translate/cursor"
	_ "github.com/dimaskiddo/rllmx/internal/llm/translate/gemini"
	_ "github.com/dimaskiddo/rllmx/internal/llm/translate/kiro"
	_ "github.com/dimaskiddo/rllmx/internal/llm/translate/ollama"
	_ "github.com/dimaskiddo/rllmx/internal/llm/translate/openai"
	_ "github.com/dimaskiddo/rllmx/internal/llm/translate/responses"
	"github.com/dimaskiddo/rllmx/internal/platform/failure"
	"github.com/dimaskiddo/rllmx/internal/store/analytics"
)

var (
	errNoOpener = errors.New("pipeline: no way to open a stream")
	errNoCodec  = errors.New("pipeline: no codec for the client format")
)

// errIncomplete means Deps lacks a collaborator the pipeline cannot run without.
var errIncomplete = errors.New("pipeline: a required dependency is missing")

const defaultBodyTimeout = 10 * time.Minute

// Input is one client request, already bounded by the body limit.
type Input struct {
	Path      string
	Body      []byte
	Caller    identity.Caller
	RequestID string
	UserAgent string
	// Header holds the request headers the pipeline reads (see PickHeaders),
	// never the whole set.
	Header http.Header
	// AcceptJSON is set when the client asked for JSON and not for an event
	// stream. It turns off a default stream, never an explicit one.
	AcceptJSON bool
	// Cache is the client's X-Rllm-Cache wish: "use", "bypass" or empty.
	Cache string
	// Settle, when set, is told the tokens the request used once it is answered,
	// so the admission that reserved an estimate can settle against the truth.
	// A request that never reached an upstream reports 0.
	Settle func(tokens int64)
	// Connection pins the request to one connection. Only an internal model
	// probe sets it: the pinned connection is tried once and no other account
	// answers in its place.
	Connection string
	// NoRules skips the skill rule hooks. The smart router sets it on its own
	// question, so a rule cannot rewrite or decorate that internal call.
	NoRules bool
	// Internal marks a call this router makes for itself, such as a smart
	// router's question or an auto plan request: no auto plan runs on it.
	Internal bool
}

// Output is the answer. A streamed answer has already been written through the
// Opener and carries only Streamed; anything else is written by the caller from
// Status, Header and Body.
type Output struct {
	Status   int
	Header   http.Header
	Body     []byte
	Streamed bool
}

// Opener starts the client's event stream. The pipeline calls it when the first
// frame is ready, not before, so an upstream that fails before sending anything
// is still answered with a plain error and the next account can be tried.
type Opener func(http.Header) (stream.Client, error)

// Pipeline is safe for concurrent use.
type Pipeline struct {
	d Deps
	// warned holds the signature prefixes already named in the log.
	warnMu sync.Mutex
	warned map[string]struct{}
}

// New checks the dependencies and returns a Pipeline.
func New(d Deps) (*Pipeline, error) {
	if d.Resolver == nil || d.Selector == nil || d.Reporter == nil || d.Executor == nil ||
		d.Registry == nil || d.Caps == nil || d.Usage == nil {
		return nil, errIncomplete
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.BodyTimeout <= 0 {
		d.BodyTimeout = defaultBodyTimeout
	}
	if d.MaxAnswer <= 0 {
		d.MaxAnswer = maxAnswer
	}
	if d.Sessions == nil {
		d.Sessions = conversation.NewStore(d.Now)
	}
	return &Pipeline{d: d}, nil
}

// Handle answers one request and enqueues its usage row exactly once, whatever
// the outcome. open is called only for a streamed answer.
func (p *Pipeline) Handle(ctx context.Context, in Input, open Opener) Output {
	c := &call{p: p, in: in, open: open, start: p.d.Now()}
	c.row = analytics.Record{
		Time: c.start, RequestID: in.RequestID, APIKeyID: in.Caller.ID, APIKeyName: in.Caller.Name,
		Endpoint: in.Path,
	}
	ctx, root := c.rootSpan(ctx)
	out := c.run(ctx)
	c.finish(out)
	c.guardDone()
	if in.Settle != nil {
		in.Settle(c.row.PromptTokens + c.row.CompletionTokens)
	}
	c.endRoot(root, out)
	return out
}

// Allows reports whether the caller may use the model string it names, without
// spending anything: it is how a route that names a model but calls no provider
// is checked. It fails closed: a name that does not resolve, or a store that
// cannot answer, is not allowed.
func (p *Pipeline) Allows(ctx context.Context, caller identity.Caller, model string) bool {
	if !caller.Restricted {
		return true
	}
	t, err := p.d.Resolver.Resolve(ctx, model)
	if err != nil {
		return false
	}
	allow, err := routing.NewAllow(ctx, p.d.Resolver, caller.Allow)
	if err != nil {
		return false
	}
	return allow.Target(t)
}

// call is the state of one request.
type call struct {
	p     *Pipeline
	in    Input
	open  Opener
	start time.Time
	row   analytics.Record

	format       string
	clientStream bool
	req          *translate.Request
	tctx         *translate.Ctx
	// thinking and heard hold the signed thinking of this destination: the
	// store, and the blocks heard in the answer so far.
	thinking *thinkingStore
	heard    []translate.ThinkingBlock
	segments []translate.ThinkingSegment
	dest     destination
	body     []byte
	upStream bool
	// mayFailover is true while a later combo member can still answer, so the
	// client's stream stays closed until this one writes.
	mayFailover bool
	// moreAccounts is true while another account of the provider can still
	// answer this attempt's failure.
	moreAccounts bool
	// firstToken is the timer of the combo member now running, or nil.
	firstToken *firstTokenGuard
	// spent is what an attempt reported before it failed, added to the one row
	// the request writes.
	spent attemptSpend
	// compactModel is the model a Claude Code compaction request runs on, named
	// by its header; the request is key-checked on both models.
	compactModel string
	// native is true when the client's Claude Messages body goes to an
	// Anthropic-format endpoint unchanged apart from its model, so the beta
	// pairs, cache markers and system blocks arrive as Claude Code sent them.
	native bool
	// shaped is true while the request is a combo member's that a fusion panel or
	// the capacity adapter rewrote, so the client's own body no longer describes it.
	shaped bool
	// deferRest is set by the enclosing combo's walk while it runs a nested
	// combo, so the nested members unable to read this turn are tried after the
	// outer combo's capable members.
	deferRest func([]routing.Member)
	// comboPath is the combos this request is inside, so a nested combo cannot
	// name itself.
	comboPath []string
	// outerFailover is true while an outer combo still has a member to answer,
	// so a nested combo's last member keeps the client's stream closed.
	outerFailover bool
	// adapters are the members the capacity adapter added, whose request is
	// trimmed to fit the window the declared members could not meet.
	adapters map[routing.Member]bool
	// shape is the rewrite a fusion panel gives every member of a combo it names.
	shape func(*translate.Request)
	// budgetPassed records a budget check the key passed, so the planner's check
	// and the target's are one read.
	budgetPassed bool

	// The semantic layer's bucket and the request's vector, kept for remember.
	cacheVec    []float32
	cacheBucket string

	// cacheKey is set when the response cache was consulted for this request;
	// the answer is stored under it and carries the miss header.
	cacheKey  string
	cacheOpts cacheSettings
	// cachePolicy is the rule that covered this request, or -1; cacheResult is
	// what the cache did for it (hit, miss, bypass) and cacheLayer the layer.
	cachePolicy int
	cacheResult string
	cacheLayer  string

	requested string
	// asked is the model name the client sent, kept for the log: a combo or a
	// rule replaces requested as the request is routed.
	asked  string
	client string
	// cloakedNames maps the tools the last attempt renamed back to the client's
	// names; the passthrough stream restores them from it.
	cloakedNames map[string]string
	attempt      int
	attemptStart time.Time
	errClass     string
	saverStats   saver.Stats
	skillStats   skill.Stats

	// rowStatus replaces the response status in the row when they differ: a
	// stream that broke after its 200 was sent.
	rowStatus int
	// rules is what this request's declarative hooks matched.
	rules skill.Actions
	// planInjected marks that an auto plan was written into the request, which
	// the response cache must not answer for or store.
	planInjected bool
	// dropped is what the chosen destination cannot carry from the request, as
	// measured before it was written.
	dropped []translate.Loss
	// switchedTo names the target the auto-switcher moved this request to; empty
	// when it did not.
	switchedTo string
	// planTurn is the plan text to put back into a body re-read for a combo
	// member, because a member never reuses the previous one's request.
	planTurn string
	// loopNudged marks that the tool-loop note was written into the request,
	// which the response cache must not answer for or store; loopNote is the
	// route line's word for what the check did.
	loopNudged bool
	loopNote   string
	// guard is what the outbound guardrails decided for this request.
	guard guardState
	// The conversation's skill state, resolved once per call.
	sessionLoaded bool
	sessionKey    string
	sessionPrior  map[string]bool
	sessionNotice bool
	// sessionPending is what this call's attempts injected in full, recorded
	// once the call is answered.
	sessionPending []string
}

func (c *call) run(ctx context.Context) Output {
	if out, ok := c.parse(); !ok {
		return out
	}
	stage := func(name string, f func(context.Context)) {
		sctx, sp := c.span(ctx, name)
		defer sp.End()
		f(sctx)
	}
	stage("rules", c.evaluateRules)
	if out, ok := c.bypass(ctx); ok {
		return out
	}
	sctx, sp := c.span(ctx, "tool_loop")
	out, clear := c.toolLoop(sctx)
	sp.End()
	if !clear {
		return out
	}
	sctx, sp = c.span(ctx, "guardrail")
	out, clear = c.guardrails(sctx)
	sp.End()
	if !clear {
		return out
	}
	sctx, sp = c.span(ctx, "auto_plan")
	out, planned := c.autoPlan(sctx)
	sp.End()
	if planned {
		return out
	}
	stage("auto_switch", c.autoSwitch)
	sctx, sp = c.span(ctx, "resolve")
	out, ok := c.resolve(sctx)
	sp.End()
	if !ok {
		return out
	}
	return c.serve(ctx)
}

func (c *call) failureFormat() failure.Format { return failure.ForPath(c.in.Path) }
