package providers

import (
	"context"
	"net/http"

	"github.com/dimaskiddo/rllmx/internal/gateway/pipeline"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/internal/platform/trace"
)

// pipelineTracer adapts the SDK-side tracer to the interface the pipeline owns,
// so the pipeline never imports OpenTelemetry.
type pipelineTracer struct{ t *trace.Tracer }

func (p pipelineTracer) Start(ctx context.Context, name string, attrs ...pipeline.Attr) (context.Context, pipeline.Span) {
	ctx, sp := p.t.Start(ctx, name, toTrace(attrs)...)
	return ctx, pipelineSpan{sp}
}

func (p pipelineTracer) Extract(ctx context.Context, h http.Header) context.Context {
	return p.t.Extract(ctx, h)
}

func (p pipelineTracer) Inject(ctx context.Context, h http.Header) { p.t.Inject(ctx, h) }

type pipelineSpan struct{ s *trace.Span }

func toTrace(attrs []pipeline.Attr) []trace.Attr {
	out := make([]trace.Attr, len(attrs))
	for i, a := range attrs {
		out[i] = trace.Attr{Key: a.Key, Value: a.Value}
	}
	return out
}

func (p pipelineSpan) Set(attrs ...pipeline.Attr) {
	p.s.Set(toTrace(attrs)...)
}
func (p pipelineSpan) Fail(class string) { p.s.Fail(class) }
func (p pipelineSpan) End()              { p.s.End() }

// newTracer builds the tracer the settings ask for, or nil when tracing is off.
// The export goes through the same guarded client as every other outbound call,
// so a collector on a private network needs an UPSTREAM_ALLOW_PRIVATE entry.
func newTracer(t *settings.Trace, up *settings.Upstream, log redactor.Log) (*trace.Tracer, error) {
	if t == nil || !t.Enabled {
		return nil, nil
	}
	o := trace.Options{
		Endpoint: t.Endpoint, Headers: t.Headers, SampleRatio: t.SampleRatio, ServiceName: t.ServiceName,
		Allowed: pipeline.AttrKeys(),
		Client:  controlClient(up, -1),
	}
	if log != nil {
		o.Log = func(err error) { log.Warnf("trace: %v", err) }
	}
	return trace.New(o)
}

// traceRunner owns the tracer's lifetime: shutdown flushes what is queued, and
// is bounded, so a collector that stopped answering cannot hold the exit.
type traceRunner struct{ t *trace.Tracer }

func newTraceRunner(_ *App, t *trace.Tracer) *traceRunner {
	return &traceRunner{t: t}
}

func (r *traceRunner) Run() error      { return nil }
func (r *traceRunner) Shutdown() error { return r.t.Shutdown(context.Background()) }
