# RLLMx - Roadmap

What RLLMx does today and what is planned. Design detail is in [`docs/design/`](docs/design/).

Status: **built** (implemented and tested), **partial** (some behavior missing), **planned** (not started). Each row summarises a design document's `Status` line; [`docs/PARITY.md`](docs/PARITY.md) defines the vocabulary.

## Server and access

| Area | Status |
|---|---|
| HTTP server, routing, CORS, body limits, Brotli and gzip, HTTP/2 | built |
| Configuration from the environment, redacting logs, scheduled upkeep | built |
| Password login, sessions, API keys, CAPTCHA, OIDC and SAML sign-in | built |
| Per-key model allow-lists and request, token and cost budgets | built |
| Per-key expiry (7, 30, 60 or 90 days, or none), shared with 9Router's `expiresAt` column | built |
| Per-key rate limits with a queue, and a per-address ceiling (in memory per instance) | built |
| Outbound guardrails: secrets and personal data redacted, masked or refused, with custom rules and a dry run | built |
| Stalled tool-loop detection: refuses by default, `off` or `nudge` | built |
| Health checks, a per-model circuit breaker and model probes | built |
| Post-quantum TLS: hybrid `X25519MLKEM768` wherever a peer supports it | built |
| Browser handshake for web-session providers, and Claude Code's own for Claude's login (live Anthropic check owed) | built |
| Release builds for `GOAMD64=v1` with a profile-guided optimization profile | built |
| Redis over TLS, with a private CA and client certificates | built |
| Post-quantum release signing (ML-DSA), which needs an approved module | planned |

## Storage and usage

| Area | Status |
|---|---|
| SQLite and PostgreSQL storage, migration and credential sealing | built |
| Import from an existing 9router database (config and usage history) | built |
| Usage rows, pricing and cost, with stats, charts, history and logs | built |
| Prometheus `GET /metrics`, with a Grafana dashboard and a Datadog setup and dashboard (`docs/metrics/`) | built |
| OpenTelemetry tracing over OTLP/HTTP, off by default, never a key or body | built |

## Requests

| Area | Status |
|---|---|
| Pipeline and the five client formats (OpenAI, Claude, Gemini, Responses, Ollama) | built |
| Model resolution, aliases and provider prefixes | built |
| Account selection (fill-first, round-robin, least-busy), per-model locks, cooldown and backoff | built |
| Format translation and streaming, with strict mode refusing what a destination cannot carry | built |
| Reasoning replay: signed thinking blocks and signatures survive a restart, sealed in the store | built |
| Executors for the shipped providers | built |
| Combos: fallback, round-robin, smart and fusion, with first-token timeouts and nesting | built |
| Vision and audio adapter for a model that cannot read the turn | built |
| Response cache, exact or similar, with per-route rules | built |
| Token savers: tool-output compaction (git, package managers, builds, test runners, compilers, containers, infrastructure), prompt styles, Headroom sidecar, watermark remover | built |
| Custom prompt presets with example pairs, and a model for Claude Code compaction requests (`x-rllmx-compact-model`) | built |
| Claude Code gateway pass-through: a Claude client's body, `anthropic-*` headers, beta list, answer and error reach an Anthropic endpoint as sent, and `display_name` joins the model list | built |
| Skills registry, Skills Studio and catalog sync | built |
| Auto plan: a classifier, a planning combo and a code-combo switch | built |
| Uptime heartbeat for a push monitor (`UPTIME_HEARTBEAT_URL`, off by default) | built |

## Accounts and providers

| Area | Status |
|---|---|
| OAuth logins (device and code flows), token refresh and bulk import | built |
| Provider checks, custom endpoints and models, aliases, header overrides | built |
| Live model catalog per account and a models.dev catalog sync | built |
| Quota readers with reset credits and auto-ping | built |
| Provider and model catalog in sync with 9router 0.6.13 | built |
| ChatGPT plan and OpenDesign Go sign-ins, and Cursor session renewal (not tried against a live account) | built |
| Scheduled model-list sync per provider, merged with the built-in models | built |
| Google AI Ultra plan, OpenCode console sign-in and MiniMax live model lists (not tried against a live account) | built |
| Model Auto-Switcher: moves a task to a second model after its request limit | built |

## Media

| Area | Status |
|---|---|
| Embeddings, images, speech, transcription, voices, video, web search and page fetch | built |
| Web image and video providers | built |
| HTTP/3 with an HTTP/2 fallback, health pings and TLS session resumption | built |

## Dashboard

| Area | Status |
|---|---|
| Shell, English and Indonesian, light and dark theme, responsive sidebar | built |
| Endpoint and keys, users and roles, usage, quota, pricing, console log, settings and About | built |
| Combos, adapters, skills, token savers, guardrails and auto plan | built |
| About page with a verified self-update (`rllmx upgrade` or the admin action) | built |
| Vendored web stack (Alpine.js, Tabler CSS, Lucide, Chart.js, Sortable.js), pinned and hash-checked | built |
| Container image: non-root uid 1000, a root-owned binary, `make test-docker` | built |
| Several instances on one PostgreSQL: account locks and rotation shared, other state per instance | partial |

---

Status is updated with each release. The pinned reference version is in [`docs/PARITY.md`](docs/PARITY.md).
