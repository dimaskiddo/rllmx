# RLLMx - Tracing

RLLMx can send each request to an OpenTelemetry collector as a **trace**: a tree of timed stages showing where the time went and which route a request took. **Off by default.** With `TRACE_ENABLED` unset nothing is built or exported and no setting below is read.

Tracing is separate from [`/metrics`](METRICS.md): metrics count what happened in total, a trace follows one request.

## Turn it on

```bash
TRACE_ENABLED=true
TRACE_ENDPOINT=https://collector.example.com:4318
TRACE_SAMPLE_RATIO=0.1
```

| Variable | Default | |
|---|---|---|
| `TRACE_ENABLED` | `false` | `true` traces. Anything other than `true` or `false` stops the start. |
| `TRACE_ENDPOINT` | empty | The collector's base address (OTLP/HTTP, port 4318 by default); `/v1/traces` is added. `https` unless the collector is on this machine. No credentials, query or path in the address. |
| `TRACE_HEADERS` | empty | `name=value` pairs, comma separated, sent with every export, for a collector that wants a token. A secret: never logged, never in an error. |
| `TRACE_SAMPLE_RATIO` | `0.1` | The share of requests traced, 0 to 1. A request that arrives with a `traceparent` already marked sampled stays sampled, so a trace a client started is whole. |
| `TRACE_SERVICE_NAME` | `rllmx` | The `service.name` of the trace. |
| `TRACE_PROPAGATE_UPSTREAM` | `false` | Send `traceparent` and `tracestate` to the upstream provider too. See below. |

The export uses the same guarded client as every outbound call: TLS verified, no proxy, and a private-network address (including `localhost`) refused unless listed in `UPSTREAM_ALLOW_PRIVATE`. A collector beside the router needs `UPSTREAM_ALLOW_PRIVATE=127.0.0.1`. The export's address, headers and encoding come from the `TRACE_*` settings alone; the OpenTelemetry `OTEL_EXPORTER_OTLP_*` variables do not apply.

## What a trace holds

One request is one trace, rooted at `rllmx.request`:

```
rllmx.request
├─ rules
├─ auto_plan
├─ auto_switch
├─ resolve
│  └─ combo.member          one per member tried, when the model is a combo
│     ├─ translate
│     └─ attempt            one per account tried
│        └─ upstream        the call to the provider, until its headers arrive
├─ translate                for a single model
└─ attempt
   └─ upstream
```

Each span carries only these attributes; a test fails on any other:

| Attribute | Meaning |
|---|---|
| `rllmx.provider`, `rllmx.model` | The provider and model that answered or were tried |
| `rllmx.combo` | The combo's name, when the request named one |
| `rllmx.attempt` | The attempt number on this model |
| `rllmx.client_format`, `rllmx.upstream_format` | The wire formats before and after translation |
| `rllmx.status_class` | `2xx`, `4xx`, `5xx`: the class, not the code |
| `rllmx.stream`, `rllmx.cached`, `rllmx.switched` | Whether it streamed, came from the cache, or was moved by the Model Auto-Switcher |
| `rllmx.dropped` | How many kinds of content the destination could not carry |
| `rllmx.latency_ms` | The request's total time, on the root |

A failed span carries only an error **class** (`upstream_5xx`, `network`, `expired`), never an upstream's own message, which can quote the prompt.

**Never recorded:** an API key, a key's name or id, an OAuth token, a cookie, a prompt, a response, a request path or an upstream address. The router's own internal calls (the plan, a health probe, a smart-combo question) are not traced.

## Trace context

- **In.** A request with a W3C `traceparent` (and `tracestate`) becomes a child of that trace. A malformed one is ignored.
- **Out, to the upstream.** Off by default, since an upstream is a third party. With `TRACE_PROPAGATE_UPSTREAM=true` the headers go to the provider, **except** on a request shaped to look like another client's own (a Claude login's request carries exactly that client's headers, and an extra one would change that shape). An operator's header override cannot set or replace `traceparent` or `tracestate`.

## Failure

Tracing never fails a request. The exporter queues at most 2048 spans, sends them in batches every five seconds, drops a batch the collector refuses (no retry, so a down collector cannot grow a queue), and flushes on shutdown within five seconds.

## Connect a collector

**OpenTelemetry Collector** (the router sends to it; it forwards anywhere):

```yaml
receivers:
  otlp:
    protocols:
      http:
        endpoint: 0.0.0.0:4318
exporters:
  otlp/tempo:
    endpoint: tempo:4317
    tls: { insecure: true }
service:
  pipelines:
    traces: { receivers: [otlp], exporters: [otlp/tempo] }
```

**Jaeger** (all-in-one, accepts OTLP directly):

```bash
docker run --rm -p 16686:16686 -p 4318:4318 jaegertracing/all-in-one:1.62
# TRACE_ENDPOINT=http://localhost:4318  and  UPSTREAM_ALLOW_PRIVATE=127.0.0.1
# open http://localhost:16686
```

**Grafana Tempo** takes OTLP/HTTP on 4318 with `distributor.receivers.otlp.protocols.http` enabled; point `TRACE_ENDPOINT` at it and set `TRACE_HEADERS` if it sits behind a token.

## Sampling

`0.1` keeps one request in ten. Raise it while chasing a problem and lower it under load: each traced request costs a few spans and one export share. A request already carrying a sampled `traceparent` is always kept.
