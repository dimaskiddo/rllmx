// Package trace records one request as a tree of spans and exports it over
// OTLP/HTTP. It is the only package that imports OpenTelemetry; the pipeline
// sees the small interface in its own package.
//
// A span carries only the attribute keys the pipeline names, with a string, a
// number or a boolean for a value. A key outside that set is dropped here, so a
// stage cannot attach a prompt or a credential by accident.
package trace

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

const (
	exportTimeout   = 10 * time.Second
	shutdownTimeout = 5 * time.Second
	maxQueue        = 2048
	maxBatch        = 256
	batchDelay      = 5 * time.Second
	// maxValueLen bounds a string attribute: route names are short, and a long
	// one is not a route name.
	maxValueLen = 128
)

// Options builds a Tracer.
type Options struct {
	// Endpoint is the collector's base address, with a scheme.
	Endpoint string
	// Headers are the extra headers each export carries.
	Headers map[string]string
	// Client is the HTTP client the export goes through: the guarded one, so the
	// collector address obeys the outbound rules like every other target.
	Client *http.Client
	// SampleRatio is the share of requests traced.
	SampleRatio float64
	// ServiceName identifies this program in a trace.
	ServiceName string
	// Allowed is the set of attribute keys a span may carry.
	Allowed []string
	// Exporter replaces the OTLP exporter, for a test.
	Exporter sdktrace.SpanExporter
	// Log receives what the SDK reports about a failed export. The SDK's own
	// default writes to standard error, outside the redacting logger. nil
	// leaves that default.
	Log func(err error)
}

// Tracer is the pipeline's tracer over the OpenTelemetry SDK.
type Tracer struct {
	provider *sdktrace.TracerProvider
	tracer   trace.Tracer
	prop     propagation.TextMapPropagator
	allowed  map[string]bool
}

// New builds a Tracer and starts its exporter. It makes no network call: the
// first export is made when a batch is ready.
func New(o Options) (*Tracer, error) {
	exp := o.Exporter
	if exp == nil {
		var err error
		if exp, err = newExporter(o); err != nil {
			return nil, err
		}
	}
	if o.Log != nil {
		otel.SetErrorHandler(otel.ErrorHandlerFunc(o.Log))
	}
	res := resource.NewSchemaless(attribute.String("service.name", o.ServiceName))
	// A parent that was sampled stays sampled, so a trace a client started is
	// whole; a request with no parent is sampled at the configured ratio.
	sampler := sdktrace.ParentBased(sdktrace.TraceIDRatioBased(o.SampleRatio))
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sampler),
		sdktrace.WithResource(res),
		sdktrace.WithBatcher(exp,
			sdktrace.WithMaxQueueSize(maxQueue), sdktrace.WithMaxExportBatchSize(maxBatch),
			sdktrace.WithBatchTimeout(batchDelay), sdktrace.WithExportTimeout(exportTimeout)),
	)
	allowed := make(map[string]bool, len(o.Allowed))
	for _, k := range o.Allowed {
		allowed[k] = true
	}
	return &Tracer{
		provider: tp,
		tracer:   tp.Tracer("rllmx"),
		prop:     propagation.TraceContext{},
		allowed:  allowed,
	}, nil
}

func newExporter(o Options) (sdktrace.SpanExporter, error) {
	u, err := url.Parse(o.Endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("trace: the endpoint is not an address")
	}
	// The library would fall back to its own unguarded client, which reaches
	// past the outbound guard, so an unwired client is a refusal.
	if o.Client == nil {
		return nil, errors.New("trace: the export has no guarded client")
	}
	// Every setting the library also reads from an OTEL_EXPORTER_* variable is
	// set here, so the environment cannot downgrade an https collector, redirect
	// the export, add headers or change the encoding. A nil header map replaces
	// the environment's too. The export's time bound is the batch processor's.
	opts := []otlptracehttp.Option{
		otlptracehttp.WithEndpointURL(u.Scheme + "://" + u.Host + "/v1/traces"),
		otlptracehttp.WithHTTPClient(o.Client),
		otlptracehttp.WithHeaders(o.Headers),
		otlptracehttp.WithCompression(otlptracehttp.NoCompression),
		otlptracehttp.WithEncoding(otlptracehttp.EncodingProtobuf),
		// A failed export is dropped, never retried into a growing queue.
		otlptracehttp.WithRetry(otlptracehttp.RetryConfig{Enabled: false}),
	}
	return otlptracehttp.New(context.Background(), opts...)
}

// Shutdown flushes what is queued and stops the exporter. It is bounded, so a
// collector that has stopped answering cannot hold the process open.
func (t *Tracer) Shutdown(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, shutdownTimeout)
	defer cancel()
	return t.provider.Shutdown(ctx)
}

// Allow reports whether a key may be set on a span.
func (t *Tracer) Allow(key string) bool { return t.allowed[key] }

// Attr is one attribute handed to a span.
type Attr struct {
	Key   string
	Value any
}

// Span is one open stage.
type Span struct {
	t    *Tracer
	span trace.Span
}

// Start opens a span under the one the context carries.
func (t *Tracer) Start(ctx context.Context, name string, attrs ...Attr) (context.Context, *Span) {
	ctx, sp := t.tracer.Start(ctx, name)
	s := &Span{t: t, span: sp}
	s.Set(attrs...)
	return ctx, s
}

// Set adds the attributes whose keys are allowed. A value of a type that is not
// a string, a number or a boolean is dropped, and a string is bounded.
func (s *Span) Set(attrs ...Attr) {
	if !s.span.IsRecording() {
		return
	}
	for _, a := range attrs {
		if !s.t.allowed[a.Key] {
			continue
		}
		if kv, ok := keyValue(a); ok {
			s.span.SetAttributes(kv)
		}
	}
}

func keyValue(a Attr) (attribute.KeyValue, bool) {
	switch v := a.Value.(type) {
	case string:
		if v == "" {
			return attribute.KeyValue{}, false
		}
		return attribute.String(a.Key, clean(v)), true
	case bool:
		return attribute.Bool(a.Key, v), true
	case int:
		return attribute.Int(a.Key, v), true
	case int64:
		return attribute.Int64(a.Key, v), true
	}
	return attribute.KeyValue{}, false
}

// clean bounds a string and removes control characters.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, text.CutBytes(s, maxValueLen))
}

// Fail marks the span as an error with a class. The description is the class
// alone: an upstream's own text can quote the prompt.
func (s *Span) Fail(class string) {
	if class == "" {
		class = "error"
	}
	s.span.SetStatus(codes.Error, clean(class))
}

// End closes the span.
func (s *Span) End() { s.span.End() }

// Extract parents the next span on the trace context a client sent.
func (t *Tracer) Extract(ctx context.Context, h http.Header) context.Context {
	if h == nil {
		return ctx
	}
	return t.prop.Extract(ctx, propagation.HeaderCarrier(h))
}

// Inject writes the current span's trace context into h.
func (t *Tracer) Inject(ctx context.Context, h http.Header) {
	if h == nil {
		return
	}
	t.prop.Inject(ctx, propagation.HeaderCarrier(h))
}
