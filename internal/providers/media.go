package providers

import (
	"context"
	"time"

	"github.com/dimaskiddo/rllmx/internal/gateway/account"
	"github.com/dimaskiddo/rllmx/internal/gateway/media"
	"github.com/dimaskiddo/rllmx/internal/gateway/metrics"
	llm "github.com/dimaskiddo/rllmx/internal/llm/media"
	"github.com/dimaskiddo/rllmx/internal/llm/media/mux"
	"github.com/dimaskiddo/rllmx/internal/llm/media/voice"
	"github.com/dimaskiddo/rllmx/internal/platform/network"
	"github.com/dimaskiddo/rllmx/internal/store/document"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
)

// mediaAllow is the provider list with the operator's SearXNG host added. The
// host is permitted for these calls and for nothing else, the way the health
// probe permits its own host.
func mediaAllow(h *HTTP) *network.Allow {
	allow := h.Upstream.Allow
	if h.Media != nil && h.Media.SearxngURL != "" {
		allow = allow.With(urlHost(h.Media.SearxngURL))
	}
	return allow
}

// rotatedCredential stores a cookie a web provider rotated during a call. It is
// the one writer the media pipeline needs; every other credential is written by
// its own handler.
type rotatedCredential struct{ conns *repository.ConnectionsRepo }

func (r rotatedCredential) UpdateApiKey(ctx context.Context, connID, key string) error {
	_, err := r.conns.Update(ctx, connID, repository.ConnPatch{
		Fields: map[string]string{"apiKey": document.Encode(key)},
	})
	return err
}

// MediaSource builds the media endpoints' pipeline on first use, for the same
// reason the chat pipeline is lazy: the stores open after the routes are
// declared.
type MediaSource struct{ lazy[media.Pipeline] }

// NewMediaSource returns a source that reads the bound pieces from app.
func NewMediaSource(app *App) *MediaSource {
	return &MediaSource{lazy[media.Pipeline]{build: func(ctx context.Context) (*media.Pipeline, error) {
		return buildMedia(ctx, app)
	}}}
}

// Get returns the pipeline, building it if no earlier call did.
func (s *MediaSource) Get() (*media.Pipeline, error) { return s.get() }

func buildMedia(_ context.Context, app *App) (*media.Pipeline, error) {
	h := app.HTTP()
	runner := app.Data().Runner
	store, writer := runner.Store(), runner.Writer()
	if store == nil || writer == nil {
		return nil, ErrStoreNotOpen
	}
	log := app.Log
	allow := mediaAllow(h)
	client := network.NewClient(network.Options{
		ConnectTimeout: h.Upstream.ConnectTimeout, MaxRedirects: -1, Allow: allow, BodyCap: -1,
		Curves: h.Upstream.Curves,
	})
	// A fetch target is read directly for the built-in converter, so it follows
	// up to five redirects: every hop dials through the guard. A client names the
	// page and gets its text back, so the operator's private list does not apply
	// here: it names providers the operator runs, not pages a caller may read.
	fetchClient := network.NewClient(network.Options{
		ConnectTimeout: h.Upstream.ConnectTimeout, MaxRedirects: 5, BodyCap: -1,
		Curves: h.Upstream.Curves,
	})
	browser := make(map[network.Profile]llm.Client, len(h.Browser))
	for p, b := range h.Browser {
		browser[p] = media.HTTP{Client: b.Client}
	}
	deps := media.Deps{
		Browser:     browser,
		Registry:    h.Registry,
		Adapters:    mux.New(mux.Options{VertexTokens: h.Google.Vertex}),
		Client:      media.HTTP{Client: client},
		FetchClient: media.HTTP{Client: fetchClient, Cap: media.MaxFetchBytes},
		Selector:    account.NewSelector(account.SelectorOptions{Conns: store.Connections(), Settings: store.Settings(), Log: log}),
		Reporter:    account.NewReporter(store.Connections(), log, nil),
		Nodes:       store.Nodes(),
		Connections: store.Connections(),
		Credentials: rotatedCredential{conns: store.Connections()},
		Voices:      voice.List,
		Usage:       metrics.Sink{Next: writer, Reg: h.Meter},
		Budget:      Budget(h.Limits, runner),
		Log:         log,
		Agents:      h.Agents,
		Now:         time.Now,
		Network:     network.Options{ConnectTimeout: h.Upstream.ConnectTimeout, Allow: h.Upstream.Allow, Curves: h.Upstream.Curves},
	}
	if h.Media != nil {
		deps.VideoTimeout = h.Media.VideoTimeout
		deps.SearxngURL = h.Media.SearxngURL
	}
	if h.Refresher != nil {
		deps.Refresher = h.Refresher
	}
	if h.Minter != nil {
		deps.Minter = h.Minter
	}
	return media.New(deps), nil
}
