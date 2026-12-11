# Router-LLM - Roadmap

What Router-LLM does today and what is planned. One line per area; design detail lives in [`docs/design/`](docs/design/).

Status: **built** (implemented and tested; a design doc marked `unverified` is built with its live check still owed), **partial** (some behavior missing), **planned** (not started). These summarise each design document's `Status` line, which is the source; [`docs/PARITY.md`](docs/PARITY.md) defines the vocabulary.

## Server and access

| Area | Status |
|---|---|
| HTTP server, routing, guard, CORS, deadlines, body limits; Brotli and gzip, security headers, HTTP/2 on the plain listener | built |
| Gin, `database/sql` (sqlx, modernc SQLite, pgx), go-redis, a `log/slog` handler with our redactor, cobra, godotenv, robfig/cron and go-playground/validator; no application framework; one typed `settings.Config` from the environment; one cobra file per command in `cmd/rllmx` over `internal/command` | built |
| Configuration, redacting logs, scheduled upkeep (one nightly statistics pass per store, a vacuum only when free pages are worth it, agent CLI versions and the Edge user agent refreshed) and timestamps stored in the server's zone | built |
| Password login, dashboard sessions, API keys, CAPTCHA (Turnstile or reCAPTCHA, remote callers only), OIDC and SAML SSO, key management, per-key model allow-lists and request/token/cost budgets | built |
| Stalled tool-loop detection on the canonical request (same call three times, or two calls trading places): off by default, `nudge` adds one fixed sentence to the system prompt, `block` refuses with a 400 before anything is sent upstream | built |
| Outbound guardrails: secrets and personal data (keys, tokens, private keys, JWTs, DSNs, emails, phone numbers, cards with Luhn, IBANs, Indonesian NIK and NPWP, US SSN, UK NINO) found on the canonical request and redacted, masked and restored in the answer (streamed too), or refused; custom RE2 and keyword rules; checked for every destination except those the operator names in the environment; detect only until an admin picks a stricter mode, and a custom mode for an action per detector; a dashboard page with a dry run | built |
| Health, a per-model circuit breaker with a background trial and an admin reset, shown on the provider page, and model probes. `GET /api/health` is bare; `GET /health` adds version and commit unless `HTTP_HEALTH_BUILD_INFO` is off | built |
| Post-quantum transport: TLS 1.3 with the hybrid `X25519MLKEM768` group wherever a peer supports it, opt-in outbound with `UPSTREAM_TLS_CURVE=pq` | built |
| Speed: one JSON codec behind `internal/platform/codec` (`encoding/json` as the one entry point), warm idle pools, one transport per provider header bound, `DB_MAX_OPEN_CONNS`, connection rows cached for a second, one budget read per request, outbound pacing per connection | built |
| Browser TLS handshake for web-session lanes: a provider's data declares `tlsProfile` (`chrome_auto`, `edge_auto`), `UPSTREAM_TLS_FINGERPRINT=off` turns it off; HTTP/2 frame order and settings stay x/net's | built |
| Claude Code's own handshake and header order for Claude's login on `api.anthropic.com` (`tlsProfile: claude_code`), the same switch turns it off; the live Anthropic check is still owed | built |
| Release builds target `GOAMD64=v1` (no SIGILL on CPUs without AVX2) and read a committed profile-guided optimization profile; `make pgo` refreshes it | built |
| Redis over TLS: a verified server certificate and name, a private CA, a client certificate pair, an ACL user | built |
| Post-quantum release signing (ML-DSA); the standard library does not ship it, so it needs an approved module | planned |

## Storage and usage

| Area | Status |
|---|---|
| SQLite storage, migration and credential sealing; PostgreSQL storage | built |
| Import from an existing 9router database (config and usage history) | built |
| Usage rows, pricing and cost; dashboard routes (stats, chart, history, logs, providers, live feed), per-connection quota readings with refill routes, and the client connection list | built |
| OpenMetrics `GET /metrics` behind a bearer token or Basic pair, with a Prometheus/Grafana guide and a starter dashboard | built |
| OpenTelemetry tracing over OTLP/HTTP (`TRACE_*`), off by default: span names and timings only, never a key, prompt or body | built |

## Requests

| Area | Status |
|---|---|
| Pipeline and the five client formats (OpenAI, Claude, Gemini, Responses, Ollama) | built |
| Model resolution, aliases and provider prefixes | built |
| Account selection (fill-first, round-robin, or least-busy by the requests an account is serving now), per-model locks, cooldown and backoff | built |
| Format translation, streaming, usage and finish reasons; what a destination cannot carry is named in the route log, and strict mode refuses it with a 400 | built |
| Executors for the shipped providers | built |
| Combos and strategies (fallback, round-robin, smart, fusion), with capability badges; a member that fails before content moves the walk on, but an upstream's refusal of the request (a safeguard block, a bad body) ends it and goes to the client; a nested combo runs its own strategy; the smart router asks the provider's choice endpoint; a failed attempt's tokens reach the usage row; a member that is not the last can be given a first-token timeout and is skipped for a grace period after missing it | built |
| Vision and audio adapter: a per-capability fallback pool tried when no target model can read the turn | built |
| Uptime heartbeat: a push-monitor ping on a timer while the instance's store and its own listener answer, with the monitor's URL kept out of every log (`UPTIME_HEARTBEAT_URL`, off by default) | built |
| Response cache, with per-route/model rules (off, exact or similar), an unreadable list that serves nothing, and counters | built |
| Token savers (tool-output compaction, Headroom sidecar, built-in and custom prompts, watermark remover) | built |
| Skills registry, local and catalog routers, catalog sync and one master switch; Skills Studio, rule hooks, the session cache, cleanup of a removed skill's settings at start and on delete, and the manifest default for a built-in a release adds | built |
| Auto plan: the heuristic and smart classifier, the planning combo, the plan turn and the code-combo switch | built |

## Accounts

| Area | Status |
|---|---|
| OAuth logins (device and code flows), token refresh in place (Reconnect) and bulk import | built |
| Provider checks and probes; custom models declare vision, reasoning and audio; a custom endpoint's models take an alias | built |
| Live model catalog per account; models.dev catalog sync and the capability overlay (`CATALOG_SYNC`), list prices included; an Azure account may serve a deployment pool | built |

## Media

| Area | Status |
|---|---|
| Embeddings, image generation, speech, transcription and voice lists, video generation, web search and page fetch; xAI speech and transcription, Gemini Live transcription, Desearch and Codex image usage | built |
| Upstream connections: HTTP/2 health pings, TLS session resumption, a stated TCP keepalive, and HTTP/3 with HTTP/2 fallback for hosts that advertise it | built |
| Web image and video providers | built |

## Dashboard

| Area | Status |
|---|---|
| Login and callback page; dashboard shell, router, theme and locale switch (English and Indonesian), and a sidebar that is a drawer on a phone and a remembered rail on a desktop | built |
| Endpoint and API keys page (base URL, key guard, keys, access list, budgets with their spend, response cache); a key is shown masked and revealed on request; the session lifetime is `AUTH_SESSION_TTL` | built |
| Dashboard roles: an admin (`AUTH_ADMIN_USERNAME`, default `admin`), and standard users who see only their assigned keys and those keys' usage; the Users page and key owner select; SSO roles (`AUTH_SSO_ADMIN`, `AUTH_MAX_USERS`) | built |
| Per-key rate limits (requests and tokens a minute, concurrency) with a first-in-first-out queue, and a per-address ceiling across keys; in memory per instance | built |
| Dashboard pages: combos with auto-suggest, vision/audio adapters, usage with charts, a live topology and a custom date range of up to 90 days, quota, console log, settings and single sign-on, pricing, skills Studio, auto plan, token savers | built |
| About page: version and commit, an on-demand release check, a verified self-update (`rllmx upgrade` or the admin action), credits to 9Router, 9Router-Extended and RTK, and the MIT license | built |
| Provider pages (list, detail, every login flow, custom endpoints, models, aliases, header overrides); provider and model catalog sync with 9router 0.5.131 | built |
| Usage and quota pages: period-bounded, newest-first keyset log, breakdown by API key, provider names in the chart and topology | built |
| Skills cards are kill switches; the catalog router has its own switch; REA Allow is a built-in skill, off by default behind a warning; OpenCode Free needs no credential | built |
| Quota readers for MiniMax Code, Xiaomi MiMo, Qoder and Codex; reset credits with their grant and auto-ping; cookie and deepseek-web probes; four importers; suggested-model and Kilo free-model routes | built |
| OpenDesign Go, DeepRelay and QwenCloud providers; Synthetic, DeepRelay and OpenDesign Go usage readers; per-lane thinking shape and per-provider thinking level; a Model Auto-Switcher that moves a task to a second model after its request limit | built |
| Every request logs its route, savers, skills and close; the console log is a live terminal with level colour, filter, copy and tail | built |
| Web stack (Alpine.js, Tabler CSS, Lucide, Chart.js, Sortable.js: vendored, pinned and hash-checked) and the `/static` route | built |
| Container image: one non-root user (uid 1000) owning only the data directory, the binary root-owned, and `make test-docker` on a bind mount | built |
| Several instances on one PostgreSQL: account locks and rotation shared through the database, the login lock and SAML replay claim shared through Redis; every other piece of state is per instance | partial |

---

Status is updated with each release. Design detail lives in [`docs/design/`](docs/design/); the pinned reference version is in [`docs/PARITY.md`](docs/PARITY.md).
