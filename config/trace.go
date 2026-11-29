package config

import (
	"rllmx/app/facades"
)

func init() {
	config := facades.Config()
	config.Add("trace", map[string]any{
		// Tracing is off until this is true. Nothing is exported while it is off,
		// and no span is built.
		"enabled": config.Env("TRACE_ENABLED", false),
		// The OTLP/HTTP address of the collector, for example
		// https://collector.example.com:4318. A plain http address is accepted
		// only for this machine.
		"endpoint": config.Env("TRACE_ENDPOINT", ""),
		// Extra headers on every export, "name=value" pairs separated by commas,
		// for a collector that wants a token. The value is a secret.
		"headers": config.Env("TRACE_HEADERS", ""),
		// The share of requests that are traced, 0 to 1.
		"sample_ratio": config.Env("TRACE_SAMPLE_RATIO", 0.1),
		"service_name": config.Env("TRACE_SERVICE_NAME", "rllmx"),
		// Send the trace context to the upstream too. Off: an upstream is a third
		// party.
		"propagate_upstream": config.Env("TRACE_PROPAGATE_UPSTREAM", false),
	})
}
