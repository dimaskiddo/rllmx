package providers

import (
	"context"
	"crypto/rsa"
	"errors"
	"net/http"
	"net/url"

	"github.com/dimaskiddo/rllmx/internal/gateway/account"
	"github.com/dimaskiddo/rllmx/internal/gateway/conversation"
	"github.com/dimaskiddo/rllmx/internal/gateway/guardrail"
	"github.com/dimaskiddo/rllmx/internal/gateway/metrics"
	"github.com/dimaskiddo/rllmx/internal/gateway/pipeline"
	"github.com/dimaskiddo/rllmx/internal/gateway/prefetch"
	"github.com/dimaskiddo/rllmx/internal/gateway/saver"
	"github.com/dimaskiddo/rllmx/internal/gateway/saver/headroom"
	"github.com/dimaskiddo/rllmx/internal/llm/catalog"
	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/llm/executor/mux"
	"github.com/dimaskiddo/rllmx/internal/llm/executor/opencode"
	"github.com/dimaskiddo/rllmx/internal/llm/routing"
	"github.com/dimaskiddo/rllmx/internal/llm/stream"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/llm/zed"
	"github.com/dimaskiddo/rllmx/internal/platform/cache"
	"github.com/dimaskiddo/rllmx/internal/platform/network"
	"github.com/dimaskiddo/rllmx/internal/platform/ratelimit"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/pkg/cosy"
)

// ErrStoreNotOpen means a request arrived before the data runner opened the stores.
var ErrStoreNotOpen = errors.New("providers: the stores are not open")

// PipelineSource builds the request pipeline on first use. The stores open in a
// runner after every provider registered, so the pipeline cannot be built when
// the routes are declared. A failed build is not kept; the next request retries.
type PipelineSource struct{ lazy[pipeline.Pipeline] }

// NewPipelineSource returns a source that reads the bound pieces from app.
func NewPipelineSource(app *App) *PipelineSource {
	return &PipelineSource{lazy[pipeline.Pipeline]{build: func(ctx context.Context) (*pipeline.Pipeline, error) { return buildPipeline(ctx, app) }}}
}

// Get returns the pipeline, building it if no earlier call did.
func (s *PipelineSource) Get() (*pipeline.Pipeline, error) { return s.get() }

func buildPipeline(ctx context.Context, app *App) (*pipeline.Pipeline, error) {
	h := app.HTTP()
	runner := app.Data().Runner
	store, writer := runner.Store(), runner.Writer()
	if store == nil || writer == nil {
		return nil, ErrStoreNotOpen
	}
	log := app.Log

	// A failed build here means the embedded table is broken, so the pipeline
	// refuses to start rather than price every request at zero.
	if _, err := h.Prices.Get(); err != nil && !errors.Is(err, ErrPricingOverrides) {
		return nil, err
	}
	snap, err := h.Snapshot.Get()
	if err != nil {
		return nil, err
	}

	settingsRead := settingsFor(store)
	selector := account.NewSelector(account.SelectorOptions{Conns: store.Connections(), Settings: store.Settings(), Load: h.Inflight, Log: log})
	// The selector keeps its own settings copy; a dashboard write must reach it
	// on the next pick rather than at its TTL.
	store.OnSettingsChange(selector.Changed)

	client, freeLane := upstreamClients(h.Upstream)
	return pipeline.New(pipeline.Deps{
		Resolver: &routing.Resolver{Registry: h.Registry, Snapshot: snap},
		Selector: selector,
		Reporter: account.NewReporter(store.Connections(), log, nil),
		Declarer: &declaredStore{store: store, reg: h.Registry, caps: h.Capabilities},
		Executor: mux.New(&executor.Default{Client: client, Fresh: freshClient(h.Upstream), Browser: h.Browser, Agents: h.Agents}, mux.Options{
			PeekIdle: h.Stream.Stall, JSONIdle: h.Stream.ResponsesJSONIdle, VertexTokens: h.Google.Vertex, MimoCookies: h.Google.Mimo, OpenCodeClient: freeLane,
			ZedTokens: h.Zed, FreebuffSessions: h.Freebuff, QoderKey: qoderKey(h.Registry), Cache: app.Cache(),
			KiroCreateResponse: h.Upstream.KiroCreateResponse, Antigravity429: h.Upstream.AntigravityMax429, FirstEvent: h.Stream.FirstChunk,
			Placeholders: h.Capabilities.Placeholders(),
		}),
		Nodes:          store.Nodes(),
		Registry:       h.Registry,
		Caps:           h.Capabilities,
		Prices:         priceReader{src: h.Prices},
		Health:         h.Health,
		Inflight:       h.Inflight,
		Usage:          metrics.Sink{Next: writer, Reg: h.Meter},
		Budget:         Budget(h.Limits, runner),
		Rotation:       h.Rotation,
		Sticky:         h.Sticky,
		Grace:          h.Grace,
		Overrides:      headerOverrides{settings: settingsRead},
		Settings:       settingsRead,
		Prefetch:       prefetch.New(),
		Pacer:          ratelimit.NewGroup(h.Upstream.RateLimit),
		ResponseCache:  responseCache(app, store),
		Embed:          embedder(NewMediaSource(app)),
		Saver:          saverClient(h),
		SaverURL:       SaverURL(h),
		Skills:         h.Skills,
		SkillSessions:  conversation.NewSkillSessions(nil),
		Signatures:     signatureCache(app),
		ReplayTable:    replayTable(runner.Replay()),
		Replay:         signatureCache(app),
		Thinking:       thinkingBudgets(),
		Refresher:      h.Refresher,
		Minter:         h.Minter,
		Accounts:       h.Quota,
		Recovery:       lockRecoverer(app.Context(), store.Connections(), h.Quota, log),
		Projects:       h.Google.Projects,
		Targets:        zed.Targets{Client: h.Zed},
		Catalog:        CatalogGuard(h, app),
		Quota:          h.Google.Quota,
		Agents:         h.Agents,
		Timers:         stream.Timers{FirstChunk: h.Stream.FirstChunk, Stall: h.Stream.Stall, UsageWait: h.Stream.UsageWait},
		ResponsesIdle:  h.Stream.ResponsesJSONIdle,
		Keepalive:      h.Stream.Keepalive,
		Peek:           h.Stream.Peek,
		Log:            log,
		CacheMeter:     h.Meter,
		LoopMeter:      h.Meter,
		Guard:          guardFor(h),
		Tracer:         tracerFor(h),
		TracePropagate: h.Trace != nil && h.Trace.PropagateUpstream,
	})
}

// upstreamClients builds the client every provider call leaves through and the
// free lane's own. The lane's gate reads the TLS offer itself, so that one goes
// through a client that lists the suites and the key-exchange group the tool's
// own client offers.
func upstreamClients(u *settings.Upstream) (client, freeLane *http.Client) {
	client = network.NewClient(network.Options{
		ConnectTimeout: u.ConnectTimeout, MaxRedirects: -1, Allow: u.Allow, BodyCap: -1,
		Curves: u.Curves, HTTP3: u.HTTP3,
	})
	freeLane = network.NewClient(network.Options{
		ConnectTimeout: u.ConnectTimeout, MaxRedirects: -1, Allow: u.Allow, BodyCap: -1,
		CipherSuites: opencode.OpenCodeCipherSuites, Curves: u.PinnedCurves,
	})
	return client, freeLane
}

// browserProfiles are the handshakes a provider's data may declare. Claude Code's
// own is among them but is a transport of its own: it writes the request head
// itself, because the handshake alone does not fix the header order.
var browserProfiles = []network.Profile{network.ProfileChromeAuto, network.ProfileEdgeAuto, network.ProfileClaudeCode}

// browserClients builds, for each browser profile, the client a declaring lane
// goes through and the one its replay uses. The operator's switch turns every
// lane back to the standard handshake by leaving the table empty. The key-exchange
// setting does not apply: the profile fixes its own groups.
func browserClients(u *settings.Upstream) map[network.Profile]executor.Browser {
	if u.TLSFingerprint == settings.FingerprintOff {
		return nil
	}
	out := make(map[network.Profile]executor.Browser, len(browserProfiles))
	for _, p := range browserProfiles {
		out[p] = executor.Browser{
			Client: network.NewProfiled(network.Options{ConnectTimeout: u.ConnectTimeout, MaxRedirects: -1, Allow: u.Allow, BodyCap: -1}, p),
			Fresh:  network.NewProfiled(network.Options{ConnectTimeout: u.ConnectTimeout, MaxRedirects: -1, Allow: u.Allow, BodyCap: -1, DisableKeepAlives: true}, p),
		}
	}
	return out
}

// freshClient builds the client a replay goes through. It keeps no connection,
// so clearing idle connections after a 502 costs no other provider its pool.
func freshClient(u *settings.Upstream) *http.Client {
	return network.NewClient(network.Options{
		ConnectTimeout: u.ConnectTimeout, MaxRedirects: -1, Allow: u.Allow, BodyCap: -1,
		Curves: u.Curves, DisableKeepAlives: true,
	})
}

// controlClient is the client a control-plane call leaves through: guarded, and
// one that follows no redirect, because these calls carry a credential in a
// header or a body that no other address may be handed.
func controlClient(u *settings.Upstream, bodyCap int64) *http.Client {
	return network.NewClient(network.Options{
		ConnectTimeout: u.ConnectTimeout, MaxRedirects: -1, Allow: u.Allow, BodyCap: bodyCap, Curves: u.Curves,
	})
}

// tracerFor is the pipeline's tracer, or nil, which is not the same as a
// non-nil interface holding a nil tracer.
func tracerFor(h *HTTP) pipeline.Tracer {
	if h.Tracer == nil {
		return nil
	}
	return pipelineTracer{h.Tracer}
}

// CatalogGuard is the one live-catalog guard the request path, the model list
// and the dashboard share, so a provider's list is fetched once and read over one
// transport.
func CatalogGuard(h *HTTP, app *App) *catalog.Guard {
	h.guardOnce.Do(func() { h.guard = newCatalogGuard(h, app) })
	return h.guard
}

func newCatalogGuard(h *HTTP, app *App) *catalog.Guard {
	client := network.NewClient(network.Options{
		ConnectTimeout: h.Upstream.ConnectTimeout, MaxRedirects: -1, Allow: h.Upstream.Allow, BodyCap: -1,
		Curves: h.Upstream.Curves,
	})
	return &catalog.Guard{Cache: app.Cache(), Fetchers: catalog.Fetchers(h.Registry, client, h.Agents), Lists: catalog.Lists(h.Registry, client)}
}

// qoderKey reads the signing key the gateway's providers carry. It is public
// data, and a file whose key does not parse failed the load already.
func qoderKey(reg *upstream.Registry) *rsa.PublicKey {
	for _, id := range []string{"qoder", "qoder-cn"} {
		e, ok := reg.ByID(id)
		if !ok || e.Transport.SigningKey == "" {
			continue
		}
		if key, err := cosy.ParseKey(e.Transport.SigningKey); err == nil {
			return key
		}
	}
	return nil
}

// headerOverrides gives the operator's extra headers for a provider, read from
// the settings on each call so a dashboard change applies to the next request.
type headerOverrides struct{ settings settingsReader }

func (o headerOverrides) Headers(ctx context.Context, provider string) map[string]string {
	doc, err := o.settings.Effective(ctx)
	if err != nil {
		return nil
	}
	raw, ok := doc.GetRaw("providerOverrides")
	if !ok {
		return nil
	}
	return upstream.HeaderOverrides(raw, provider)
}

// saverClient builds the Headroom compressor over the guarded client.
func saverClient(h *HTTP) *saver.Compressor {
	return &saver.Compressor{Client: HeadroomClient(h)}
}

// HeadroomClient builds the guarded client for one sidecar host. Only the host
// of the configured address or of the built-in default is added to the allow
// list, so an address a dashboard session sets on a private network still needs
// an UPSTREAM_ALLOW_PRIVATE entry.
func HeadroomClient(h *HTTP) func(string) *http.Client {
	trusted := map[string]bool{}
	if h.Saver != nil {
		if host := urlHost(h.Saver.HeadroomURL); host != "" {
			trusted[host] = true
		}
	}
	if host := urlHost(headroom.DefaultURL); host != "" {
		trusted[host] = true
	}
	return func(host string) *http.Client {
		allow := h.Upstream.Allow
		if trusted[host] {
			allow = allow.With(host)
		}
		return network.NewClient(network.Options{
			ConnectTimeout: h.Upstream.ConnectTimeout, MaxRedirects: -1,
			Allow: allow, BodyCap: -1, Curves: h.Upstream.Curves,
		})
	}
}

// urlHost is the host name of an operator-set address; the settings checked it,
// so an unparsable value yields nothing to permit.
func urlHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// SaverURL is the sidecar address the configuration names, used when the
// settings row holds none.
func SaverURL(h *HTTP) string {
	if h.Saver == nil {
		return ""
	}
	return h.Saver.HeadroomURL
}

// signatureCache is the cache the Gemini signature store reads and writes. A
// cache that was never bound gives nil, and signatures are not restored.
func signatureCache(app *App) pipeline.Loader {
	if c := app.Cache(); c != nil {
		return c
	}
	return nil
}

// replayTable is the saved copy of the replay turns. A nil writer gives a nil
// interface, so the pipeline keeps them in memory only.
func replayTable(w *repository.ReplayWriter) pipeline.ReplayTable {
	if w == nil {
		return nil
	}
	return w
}

// thinkingBudgets bound the signed thinking blocks kept in memory: the turns
// that wait for their tool results, and the signatures the upstream issued. The
// group never reaches a shared store, so the process always applies them.
func thinkingBudgets() pipeline.ThinkingBudgets {
	return pipeline.ThinkingBudgets{
		Turns:  &cache.Budget{MaxEntries: 1000, MaxBytes: 64 << 20},
		Issued: &cache.Budget{MaxEntries: 50_000, MaxBytes: 64 << 20},
	}
}

// responseCache wires the opt-in answer cache. The in-process store is bounded
// by the configured limits; with a shared store the server's own limit applies,
// so no budget is set. A cache that was never bound leaves the feature off.
func responseCache(app *App, store *repository.Store) *pipeline.ResponseCache {
	c := app.Cache()
	if c == nil {
		return nil
	}
	rc := &pipeline.ResponseCache{Cache: c, Flags: store.KV(), Semantic: pipeline.NewSemanticIndex()}
	// The answers are purged by a settings write, so the index of their requests
	// goes with them, and a changed embedding model never meets old vectors.
	store.OnSettingsChange(rc.Semantic.Purge)
	if lim := app.Config.Cache; !lim.Shared {
		rc.Budget = &cache.Budget{MaxEntries: lim.ResponseMaxEntries, MaxBytes: lim.ResponseMaxBytes}
		// A settings write purges the answers; the budget must forget them too.
		store.OnSettingsChange(rc.Budget.Reset)
	}
	return rc
}

// guardFor builds the pipeline's guardrail from the checked configuration. With
// no GUARDRAIL_* lists nothing is exempt.
func guardFor(h *HTTP) *pipeline.Guardrail {
	h.Meter.GuardrailRules(guardrailIDs())
	return &pipeline.Guardrail{Engine: h.Guardrails, Meter: h.Meter, Allow: h.GuardAllow()}
}

// GuardAllow is where a request may go unchecked, as the operator set it.
func (h *HTTP) GuardAllow() guardrail.Allow {
	if h.Unchecked == nil {
		return guardrail.Allow{}
	}
	u := h.Unchecked
	return guardrail.Allow{Providers: u.Providers, Models: u.Models, Hosts: u.Hosts, Nets: u.Nets}
}

func guardrailIDs() []string {
	var ids []string
	for _, d := range guardrail.DetectorIDs() {
		ids = append(ids, d.ID)
	}
	return ids
}
