package pipeline

import (
	"context"
	"time"

	"github.com/dimaskiddo/rllmx/internal/gateway/account"
	"github.com/dimaskiddo/rllmx/internal/gateway/combo"
	"github.com/dimaskiddo/rllmx/internal/gateway/conversation"
	"github.com/dimaskiddo/rllmx/internal/gateway/saver"
	"github.com/dimaskiddo/rllmx/internal/gateway/skill"
	"github.com/dimaskiddo/rllmx/internal/llm/catalog"
	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/llm/routing"
	"github.com/dimaskiddo/rllmx/internal/llm/stream"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/cache"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/store/analytics"
	"github.com/dimaskiddo/rllmx/internal/store/document"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// Resolver turns the model name a client sent into a provider and model.
type Resolver interface {
	Resolve(ctx context.Context, input string) (routing.Target, error)
}

// Selector picks the next usable account of a provider.
type Selector interface {
	Select(ctx context.Context, req account.Request) (account.Selection, error)
	// Peek makes the same pick without recording a use, for a request that
	// never reaches an account.
	Peek(ctx context.Context, req account.Request) (account.Selection, error)
}

// Reporter records how an account did.
type Reporter interface {
	Fail(ctx context.Context, in account.FailInput) (account.Outcome, error)
	Succeed(ctx context.Context, connID, model string, started time.Time) error
}

// Declarer records a capability a request proved about a model, so the next one
// orders it as one. Only a custom model has a row to record into; the answer
// says whether there was one.
type Declarer interface {
	Remember(ctx context.Context, provider, model string, d upstream.Declared) (bool, error)
}

// Projects finds an account's Cloud Code project with its access token.
type Projects interface {
	Project(ctx context.Context, conn repository.Connection, access string) (string, error)
}

// Recoverer clears a lock the provider has already released, before a request
// gives up on every account. It answers whether it cleared anything. Hint asks
// the same question without holding the request, for the locked accounts beside
// one that serves: it never blocks and reports nothing.
type Recoverer interface {
	Recover(ctx context.Context, provider, model string, locked []repository.Connection) bool
	Hint(ctx context.Context, provider, model string, locked []repository.Connection)
}

// ClaudeAccounts answers the uuid the provider reports for a Claude login, or ""
// when it has not said.
type ClaudeAccounts interface {
	ClaudeAccountUUID(ctx context.Context, connID, email, token string) string
}

// Quota is the Antigravity quota gate. Skip reads memory only; Refused is asked
// after a quota refusal and may fetch the account's live limits.
type Quota interface {
	Skip(account, model string) (time.Time, bool)
	Refused(ctx context.Context, account, access, model string) (time.Time, bool)
	Succeeded(account, model string)
}

// Health tracks how each provider and model is doing. Record takes one finished
// attempt; Open says the model's breaker is currently turned away.
type Health interface {
	Record(provider, model string, ok bool, latency time.Duration)
	Open(provider, model string) bool
}

// Nodes reads a user-defined provider node.
type Nodes interface {
	Get(ctx context.Context, id string) (repository.Node, bool, error)
}

// Prices prices a request. known is false for a model with no rates.
type Prices interface {
	Cost(provider, model string, u upstream.Usage) (cost float64, known bool)
}

// Usage takes the one row a request leaves behind.
type Usage interface {
	Enqueue(r analytics.Record) bool
}

// Inflight counts the requests running now. The release is idempotent and says
// whether the attempt failed.
type Inflight interface {
	Start(provider, model, connID string) (release func(failed bool))
}

// Overrides gives the operator's extra headers for a provider.
type Overrides interface {
	Headers(ctx context.Context, provider string) map[string]string
}

// LoopMeter counts the times the tool-loop check acted, by mode (nudge, block)
// and kind (repeat, cycle).
type LoopMeter interface {
	ToolLoop(mode, kind string)
}

// CacheMeter counts cache lookups by layer (exact, semantic) and result (hit,
// miss, bypass), and records the similarity of each semantic hit.
type CacheMeter interface {
	Lookup(layer, result string)
	Similarity(score float64)
}

// Prefetch turns remote image URLs in a request into inline data.
type Prefetch interface {
	Inline(ctx context.Context, req *translate.Request) int
}

// Settings reads the stored settings document.
type Settings interface {
	Effective(ctx context.Context) (document.Doc, error)
}

// Targets learns a model's wire format from the provider, for a provider whose
// catalog decides it. A format it cannot name ends the request locally.
type Targets interface {
	// Format returns the format a model is reached in, or ErrUnknownTarget.
	Format(ctx context.Context, conn repository.Connection, model string) (string, error)
}

// Catalog tells whether the chosen account's provider lists a model, so a
// request for an id no account serves is refused before anything is sent.
type Catalog interface {
	Known(ctx context.Context, provider string, conn repository.Connection, model string) catalog.Verdict
}

// Pacer waits for one connection's outbound allowance before a call leaves.
type Pacer interface {
	Wait(ctx context.Context, connID string) error
}

// Deps is everything a Pipeline needs. Overrides, Settings, Prefetch, Log and Now are optional.
type Deps struct {
	Resolver Resolver
	Selector Selector
	Reporter Reporter
	// Declarer records a capability a custom model proved; nil learns nothing.
	Declarer Declarer
	Executor executor.Executor
	Nodes    Nodes
	Registry *upstream.Registry
	Caps     *upstream.Capabilities
	Prices   Prices
	Usage    Usage
	Budget   Budget
	// Rotation is the per-combo round-robin position; nil starts every combo at
	// its first member.
	Rotation *combo.Rotation
	// Sticky remembers a smart combo's last choice per session; nil keeps only
	// the declared order.
	Sticky *combo.Sticky
	// Grace skips a combo member that timed out before its first token; nil
	// skips none.
	Grace     *combo.Grace
	Overrides Overrides
	Settings  Settings
	Prefetch  Prefetch
	// Pacer queues a call until its connection may send; nil sends at once.
	Pacer Pacer
	// ResponseCache is the opt-in answer cache; nil is off.
	ResponseCache *ResponseCache
	// Embed turns text into a vector for the semantic cache; nil leaves the
	// cache exact-only.
	Embed func(ctx context.Context, model, text string) ([]float32, error)
	// CacheMeter counts what the response cache did for a request; nil counts
	// nothing.
	CacheMeter CacheMeter
	// LoopMeter counts tool-loop interventions; nil counts nothing.
	LoopMeter LoopMeter
	// Guard is the outbound guardrail; nil sends every request as it is.
	Guard *Guardrail
	// Tracer opens spans for the stages of a request; nil traces nothing.
	Tracer Tracer
	// TracePropagate sends the trace context to the upstream. Off by default:
	// an upstream is a third party, and a correlation id is the operator's to
	// give it.
	TracePropagate bool
	// Saver is the Headroom client; nil leaves the sidecar saver off.
	Saver *saver.Compressor
	// SaverURL is the sidecar address when the settings row holds none.
	SaverURL string
	// Skills is the installed skill registry; nil leaves every skill off.
	Skills *skill.Registry
	// SkillSessions remembers what each conversation already carries. Nil keeps
	// no state, so a repeat turn gets the full prompt again.
	SkillSessions *conversation.SkillSessions
	// Signatures keeps provider thought signatures between turns; nil means a
	// signature the client drops is not restored.
	Signatures Loader
	// ReplayTable saves the signed and reasoned turns Signatures holds, so a
	// restart does not lose them; nil keeps them in memory only.
	ReplayTable ReplayTable
	// Replay keeps a conversation's opening turn for an upstream that caches a
	// prompt from it; nil rebuilds that turn on every request.
	Replay Loader
	// Thinking bounds the signed thinking blocks kept in memory. The blocks live
	// in Signatures' cache, so a nil Signatures keeps none.
	Thinking ThinkingBudgets
	// Refresher renews OAuth tokens; nil leaves them as stored.
	Refresher Refresher
	// Official says an address is the provider's own API, which decides whether
	// the request carries the tool's billing fingerprint; nil means the real
	// Anthropic host. A test sets it to reach the fingerprint on a local server.
	Official func(rawURL string) bool
	// Recovery asks the provider whether a lock it left is still real before a
	// request reports every account as limited; nil never asks.
	Recovery Recoverer
	// Accounts names the account behind a Claude login; nil leaves the stable
	// stand-in derived from the connection.
	Accounts ClaudeAccounts
	// Minter makes the credential of a provider whose login is traded for one;
	// nil sends the stored token.
	Minter Minter
	// Projects finds the Cloud Code project of a Google account that has none
	// stored; nil leaves such an account to fail.
	Projects Projects
	// Quota passes over an Antigravity account whose model is spent; nil leaves
	// that to the common lock rules.
	Quota Quota
	// Health feeds the per-provider breaker and orders combo members; nil
	// neither records nor skips.
	Health Health
	// Inflight feeds the dashboard's live request list; nil tracks nothing.
	Inflight Inflight
	// Targets names the wire format of a provider whose catalog decides it.
	Targets Targets
	// Catalog reads the provider's own model list before a send; nil leaves
	// every model to the provider.
	Catalog Catalog
	// Sessions names the conversation a request belongs to; nil makes one.
	Sessions *conversation.Store
	Timers   stream.Timers
	// ResponsesIdle shortens both stream waits while a Responses stream is
	// collected into one JSON answer. Zero leaves the shared bounds.
	ResponsesIdle time.Duration
	// BodyTimeout bounds reading a whole non-stream answer; zero means ten minutes.
	BodyTimeout time.Duration
	// Keepalive writes a comment line after that much silence on an open SSE
	// answer, so a client that times out on silence keeps the stream. Zero sends
	// none.
	Keepalive time.Duration
	// Peek bounds how long a combo member's answer is held before content
	// arrives, so a failure before that point can still be answered elsewhere.
	Peek time.Duration
	// MaxAnswer bounds a buffered upstream answer in bytes; zero means 64 MiB.
	MaxAnswer int64
	Log       redactor.Log
	Now       func() time.Time
	// Agents carries the agent CLI fingerprints; nil names the build's floors.
	Agents *upstream.Agents
}

// ThinkingBudgets bound what the thinking store keeps: the turns waiting for
// their tool results, and the signatures the upstream issued. A nil budget
// leaves its entries bounded by their time to live alone.
type ThinkingBudgets struct {
	Turns, Issued *cache.Budget
}
