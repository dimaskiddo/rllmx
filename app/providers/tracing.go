package providers

import (
	"context"
	"net/http"

	"github.com/goravel/framework/contracts/foundation"

	"rllmx/app/gateway/pipeline"
	"rllmx/app/platform/network"
	"rllmx/app/platform/settings"
	"rllmx/app/platform/trace"
)

// pipelineTracer adapts the SDK-side tracer to the interface the pipeline owns,
// so the pipeline never imports OpenTelemetry.
type pipelineTracer struct{ t *trace.Tracer }

func (p pipelineTracer) Start(ctx context.Context, name string, attrs ...pipeline.Attr) (context.Context, pipeline.Span) {
	out := make([]trace.Attr, len(attrs))
	for i, a := range attrs {
		out[i] = trace.Attr{Key: a.Key, Value: a.Value}
	}
	ctx, sp := p.t.Start(ctx, name, out...)
	return ctx, pipelineSpan{sp}
}

func (p pipelineTracer) Extract(ctx context.Context, h http.Header) context.Context {
	return p.t.Extract(ctx, h)
}

func (p pipelineTracer) Inject(ctx context.Context, h http.Header) { p.t.Inject(ctx, h) }

type pipelineSpan struct{ s *trace.Span }

func (p pipelineSpan) Set(attrs ...pipeline.Attr) {
	out := make([]trace.Attr, len(attrs))
	for i, a := range attrs {
		out[i] = trace.Attr{Key: a.Key, Value: a.Value}
	}
	p.s.Set(out...)
}
func (p pipelineSpan) Fail(class string) { p.s.Fail(class) }
func (p pipelineSpan) End()              { p.s.End() }

// newTracer builds the tracer the settings ask for, or nil when tracing is off.
// The export goes through the same guarded client as every other outbound call,
// so a collector on a private network needs an UPSTREAM_ALLOW_PRIVATE entry.
func newTracer(t *settings.Trace, up *settings.Upstream) (*trace.Tracer, error) {
	if t == nil || !t.Enabled {
		return nil, nil
	}
	return trace.New(trace.Options{
		Endpoint: t.Endpoint, Headers: t.Headers, SampleRatio: t.SampleRatio, ServiceName: t.ServiceName,
		Allowed: pipeline.AttrKeys(),
		Client: network.NewClient(network.Options{
			ConnectTimeout: up.ConnectTimeout, MaxRedirects: 0, Allow: up.Allow, BodyCap: -1, Curves: up.Curves,
		}),
	})
}

// traceRunner owns the tracer's lifetime: shutdown flushes what is queued, and
// is bounded, so a collector that stopped answering cannot hold the exit.
type traceRunner struct{ t *trace.Tracer }

func newTraceRunner(_ foundation.Application, t *trace.Tracer) *traceRunner {
	return &traceRunner{t: t}
}

func (r *traceRunner) Signature() string { return "rllmx.trace" }
func (r *traceRunner) ShouldRun() bool   { return r.t != nil }
func (r *traceRunner) Run() error        { return nil }
func (r *traceRunner) Shutdown() error   { return r.t.Shutdown(context.Background()) }
