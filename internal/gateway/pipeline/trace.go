package pipeline

import (
	"context"
	"net/http"
	"strconv"
)

// Tracer opens spans for the stages of a request. The pipeline sees only this
// interface; the OpenTelemetry SDK lives in internal/platform/trace. A nil Tracer
// opens nothing and costs a nil check.
type Tracer interface {
	// Start opens a span named for a stage. The returned context carries it, so
	// a stage started under it is its child.
	Start(ctx context.Context, name string, attrs ...Attr) (context.Context, Span)
	// Extract parents the next span on a trace context the client sent.
	Extract(ctx context.Context, h http.Header) context.Context
	// Inject writes the current span's context into an outbound request's
	// headers, when the operator asked for upstream propagation.
	Inject(ctx context.Context, h http.Header)
}

// Span is one open stage.
type Span interface {
	// Set adds attributes. Only the names this package defines reach a span.
	Set(attrs ...Attr)
	// Fail marks the span as an error with a class and never a message, because
	// an upstream's own text can quote the prompt.
	Fail(class string)
	End()
}

// Attr is one span attribute. The key is one of the constants below, so a stage
// cannot put anything else on a span.
type Attr struct {
	Key   string
	Value any
}

// The only attribute keys a span may carry: names and counts that describe the
// route, never a key, a token, a prompt or a body.
const (
	attrProvider     = "rllmx.provider"
	attrModel        = "rllmx.model"
	attrCombo        = "rllmx.combo"
	attrAttempt      = "rllmx.attempt"
	attrStatusClass  = "rllmx.status_class"
	attrClientFormat = "rllmx.client_format"
	attrUpstreamFmt  = "rllmx.upstream_format"
	attrStream       = "rllmx.stream"
	attrCached       = "rllmx.cached"
	attrSwitched     = "rllmx.switched"
	attrDropped      = "rllmx.dropped"
	attrLatencyMs    = "rllmx.latency_ms"
	attrGuardrail    = "rllmx.guardrail"
)

// AttrKeys lists every key a span may carry, for the test that scans a span for
// anything else.
func AttrKeys() []string {
	return []string{attrProvider, attrModel, attrCombo, attrAttempt, attrStatusClass, attrClientFormat,
		attrUpstreamFmt, attrStream, attrCached, attrSwitched, attrDropped, attrLatencyMs, attrGuardrail}
}

// noSpan is what a stage holds when tracing is off.
type noSpan struct{}

func (noSpan) Set(...Attr) {}
func (noSpan) Fail(string) {}
func (noSpan) End()        {}

// span opens a stage, or a span that does nothing when tracing is off.
func (c *call) span(ctx context.Context, name string, attrs ...Attr) (context.Context, Span) {
	if c.p == nil || c.p.d.Tracer == nil {
		return ctx, noSpan{}
	}
	return c.p.d.Tracer.Start(ctx, name, attrs...)
}

// statusClass is "2xx", "4xx" and so on, which says enough to chart an error
// rate without a status code per span.
func statusClass(status int) string {
	if status < 100 || status > 599 {
		return "none"
	}
	return strconv.Itoa(status/100) + "xx"
}

// rootSpan opens the span that covers one client request, parented on a trace
// context the client sent when there is one.
func (c *call) rootSpan(ctx context.Context) (context.Context, Span) {
	if c.p == nil || c.p.d.Tracer == nil || c.in.Internal {
		return ctx, noSpan{}
	}
	return c.p.d.Tracer.Start(c.p.d.Tracer.Extract(ctx, c.in.Header), "rllmx.request")
}

// endRoot closes the request span with what the request turned out to be.
func (c *call) endRoot(sp Span, out Output) {
	status := out.Status
	if c.rowStatus != 0 {
		status = c.rowStatus
	}
	sp.Set(
		Attr{attrProvider, c.row.Provider}, Attr{attrModel, c.row.Model}, Attr{attrCombo, c.row.ComboName},
		Attr{attrAttempt, c.attempt}, Attr{attrStatusClass, statusClass(status)}, Attr{attrClientFormat, c.format},
		Attr{attrUpstreamFmt, c.dest.format}, Attr{attrStream, c.clientStream}, Attr{attrCached, c.row.Cached},
		Attr{attrSwitched, c.switchedTo != ""}, Attr{attrLatencyMs, c.row.LatencyMs}, Attr{attrGuardrail, c.guard.rewrote},
	)
	if status >= 500 || status == 0 {
		sp.Fail(c.row.ErrorClass)
	}
	sp.End()
}
