package providers

import (
	"context"
	"crypto/rsa"
	"errors"
	"net/http"

	"github.com/goravel/framework/contracts/foundation"

	"rllmx/app/gateway/account"
	"rllmx/app/gateway/conversation"
	"rllmx/app/gateway/metrics"
	"rllmx/app/gateway/pipeline"
	"rllmx/app/gateway/prefetch"
	"rllmx/app/gateway/saver"
	"rllmx/app/llm/catalog"
	"rllmx/app/llm/executor"
	"rllmx/app/llm/executor/mux"
	"rllmx/app/llm/executor/opencode"
	"rllmx/app/llm/routing"
	"rllmx/app/llm/stream"
	"rllmx/app/llm/upstream"
	"rllmx/app/llm/zed"
	"rllmx/app/platform/cache"
	"rllmx/app/platform/network"
	"rllmx/app/platform/ratelimit"
	"rllmx/app/platform/settings"
	"rllmx/app/protocol/cosy"
	"rllmx/app/store/repository"
)

// ErrStoreNotOpen means a request arrived before the data runner opened the stores.
var ErrStoreNotOpen = errors.New("providers: the stores are not open")

// PipelineSource builds the request pipeline on first use. The stores open in a
// runner after every provider registered, so the pipeline cannot be built when
// the routes are declared. A failed build is not kept; the next request retries.
type PipelineSource struct{ lazy[pipeline.Pipeline] }

// NewPipelineSource returns a source that reads the bound pieces from app.
func NewPipelineSource(app foundation.Application) *PipelineSource {
	return &PipelineSource{lazy[pipeline.Pipeline]{build: func(ctx context.Context) (*pipeline.Pipeline, error) { return buildPipeline(ctx, app) }}}
}

// Get returns the pipeline, building it if no earlier call did.
func (s *PipelineSource) Get() (*pipeline.Pipeline, error) { return s.get() }

func buildPipeline(ctx context.Context, app foundation.Application) (*pipeline.Pipeline, error) {
	h := HTTPOf(app)
	runner := DataOf(app).Runner
	store, writer := runner.Store(), runner.Writer()
	if store == nil || writer == nil {
		return nil, ErrStoreNotOpen
	}
	log := app.MakeLog()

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
	selector := account.NewSelector(account.SelectorOptions{Conns: store.Connections(), Settings: store.Settings(), Log: log})
	// The selector keeps its own settings copy; a dashboard write must reach it
	// on the next pick rather than at its TTL.
	store.OnSettingsChange(selector.Changed)

	client, freeLane := upstreamClients(h.Upstream)
	return pipeline.New(pipeline.Deps{
		Resolver: &routing.Resolver{Registry: h.Registry, Snapshot: snap},
		Selector: selector,
		Reporter: account.NewReporter(store.Connections(), log, nil),
		Declarer: &declaredStore{store: store, reg: h.Registry, caps: h.Capabilities},
		Executor: mux.New(&executor.Default{Client: client, Agents: h.Agents}, mux.Options{
			PeekIdle: h.Stream.Stall, VertexTokens: h.Google.Vertex, MimoCookies: h.Google.Mimo, OpenCodeClient: freeLane,
			ZedTokens: h.Zed, FreebuffSessions: h.Freebuff, QoderKey: qoderKey(h.Registry), Cache: cacheOrNil(app),
			KiroCreateResponse: h.Upstream.KiroCreateResponse,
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
		Overrides:      headerOverrides{settings: settingsRead},
		Settings:       settingsRead,
		Prefetch:       prefetch.New(),
		Pacer:          ratelimit.NewGroup(h.Upstream.RateLimit),
		ResponseCache:  responseCache(app, store),
		Embed:          embedder(NewMediaSource(app)),
		Saver:          saverClient(h),
		SaverURL:       saverURL(h),
		Skills:         h.Skills,
		SkillSessions:  conversation.NewSkillSessions(nil),
		Signatures:     signatureCache(app),
		Replay:         signatureCache(app),
		Refresher:      h.Refresher,
		Minter:         h.Minter,
		Projects:       h.Google.Projects,
		Targets:        zed.Targets{Client: h.Zed},
		Catalog:        CatalogGuard(h, app),
		Quota:          h.Google.Quota,
		Agents:         h.Agents,
		Timers:         stream.Timers{FirstChunk: h.Stream.FirstChunk, Stall: h.Stream.Stall, UsageWait: h.Stream.UsageWait},
		Keepalive:      h.Stream.Keepalive,
		Peek:           h.Stream.Peek,
		Log:            log,
		CacheMeter:     h.Meter,
		Tracer:         tracerFor(h),
		TracePropagate: h.Trace != nil && h.Trace.PropagateUpstream,
	})
}

// upstreamClients builds the client every provider call leaves through and the
// free lane's own. The lane's gate reads the TLS offer itself, so that one goes
// through a client that lists the suites the tool's own client lists.
func upstreamClients(u *settings.Upstream) (client, freeLane *http.Client) {
	client = network.NewClient(network.Options{
		ConnectTimeout: u.ConnectTimeout, MaxRedirects: -1, Allow: u.Allow, BodyCap: -1,
		Curves: u.Curves, HTTP3: u.HTTP3,
	})
	freeLane = network.NewClient(network.Options{
		ConnectTimeout: u.ConnectTimeout, MaxRedirects: -1, Allow: u.Allow, BodyCap: -1,
		CipherSuites: opencode.OpenCodeCipherSuites, Curves: u.Curves,
	})
	return client, freeLane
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

// CatalogGuard builds the one live-catalog guard the request path and the
// dashboard's model list share, so a provider's list is fetched once.
func CatalogGuard(h *HTTP, app foundation.Application) *catalog.Guard {
	client := network.NewClient(network.Options{
		ConnectTimeout: h.Upstream.ConnectTimeout, MaxRedirects: -1, Allow: h.Upstream.Allow, BodyCap: -1,
		Curves: h.Upstream.Curves,
	})
	return &catalog.Guard{Cache: cacheOrNil(app), Fetchers: catalog.Fetchers(h.Registry, client, h.Agents)}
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

// saverClient builds the Headroom compressor. Its client is built per sidecar
// host through the outbound guard, with that host added to the allow list: the
// address is the operator's setting and never a request's.
func saverClient(h *HTTP) *saver.Compressor {
	return &saver.Compressor{Client: func(host string) *http.Client {
		return network.NewClient(network.Options{
			ConnectTimeout: h.Upstream.ConnectTimeout, MaxRedirects: -1,
			Allow: h.Upstream.Allow.With(host), BodyCap: -1, Curves: h.Upstream.Curves,
		})
	}}
}

// saverURL is the sidecar address the configuration names, used when the
// settings row holds none.
func saverURL(h *HTTP) string {
	if h.Saver == nil {
		return ""
	}
	return h.Saver.HeadroomURL
}

// signatureCache is the cache the Gemini signature store reads and writes. A
// cache that was never bound gives nil, and signatures are not restored.
func signatureCache(app foundation.Application) pipeline.Loader {
	if c := cacheOrNil(app); c != nil {
		return c
	}
	return nil
}

// responseCache wires the opt-in answer cache. The in-process store is bounded
// by the configured limits; with a shared store the server's own limit applies,
// so no budget is set. A cache that was never bound leaves the feature off.
func responseCache(app foundation.Application, store *repository.Store) *pipeline.ResponseCache {
	c := cacheOrNil(app)
	if c == nil {
		return nil
	}
	rc := &pipeline.ResponseCache{Cache: c, Flags: store.KV(), Semantic: pipeline.NewSemanticIndex()}
	// The answers are purged by a settings write, so the index of their requests
	// goes with them, and a changed embedding model never meets old vectors.
	store.OnSettingsChange(rc.Semantic.Purge)
	if lim, err := settings.LoadCache(app.MakeConfig()); err == nil && !lim.Shared {
		rc.Budget = &cache.Budget{MaxEntries: lim.ResponseMaxEntries, MaxBytes: lim.ResponseMaxBytes}
		// A settings write purges the answers; the budget must forget them too.
		store.OnSettingsChange(rc.Budget.Reset)
	}
	return rc
}
