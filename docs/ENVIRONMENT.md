# RLLMx - Environment Variables

Every variable the program reads, in [`.env.example`](../.env.example) order. Precedence: process environment, then `.env`, then the default stated in `internal/platform/settings/`. Only `DB_ENCRYPTION_SECRET` and a dashboard password must be set; `APP_KEY` is accepted and unused.

Single-quote a value containing a dollar sign (`$NAME` is expanded otherwise). Never commit `.env`.

---

## Application

| Variable | Default | Detail |
|---|---|---|
| `APP_ENV` | `production` | `local`, `staging` or `production`. Prefixes every log line. |

## Network

| Variable | Default | Detail |
|---|---|---|
| `APP_HOST` | `127.0.0.1` | Listen address. `127.0.0.1` is this machine only. Use `0.0.0.0` in a container or for other machines, with an API key in front of every client. |
| `APP_PORT` | `20128` | The port 9router uses, so clients keep their base URL. |
| `APP_URL` | empty | Public address, for example `https://gw.example.com`. Set it for OIDC or SAML sign-in from another machine; it also builds the SAML entity id. |
| `HTTP_SERVER_READ_HEADER_TIMEOUT` | `10s` | Time a client may take to send request headers. 1s to 5m. |
| `HTTP_SERVER_IDLE_TIMEOUT` | `120s` | Idle keep-alive lifetime. 1s to 1h. |
| `HTTP_SERVER_SHUTDOWN_GRACE` | `30s` | Time a shutdown lets running requests finish; a second signal exits at once. 1s to 10m. No whole-request timeout exists (streams run for minutes). The usage writer then drains up to 30 s more: give a container runtime a stop timeout longer than both. |
| `HTTP_COMPRESSION` | `true` | Brotli or gzip, as the client asks. Streams, audio, video, images and already-encoded responses are never compressed. |
| `HTTP_H2C` | `false` | `true` lets the plain listener speak HTTP/2, for a reverse proxy that multiplexes. With TLS, HTTP/2 is already on. |
| `HTTP_HEALTH_BUILD_INFO` | `true` | `true` names version and commit in `GET /health`; `false` answers only `{"ok":true}`. `/api/version` keeps its own contract. |
| `SERVER_MAX_BODY_MB` | `128` | Largest client API request body. |
| `SERVER_TRUST_LOOPBACK` | `true` | `true` treats a request from this machine as local. Set `false` behind a tunnel or reverse proxy on this machine (cloudflared, ngrok, `tailscale serve`, nginx): its traffic arrives from 127.0.0.1. |
| `SERVER_TRUSTED_PROXIES` | empty (loopback only) | Addresses or CIDR ranges, comma separated, whose `X-Forwarded-For` and `X-Forwarded-Proto` are believed. |
| `SERVER_TLS_CERT_FILE` | empty | PEM certificate the listener serves. Set with the key, or leave both empty. TLS normally ends at a reverse proxy. |
| `SERVER_TLS_KEY_FILE` | empty | PEM private key for the certificate. |

## Auth

| Variable | Default | Detail |
|---|---|---|
| `AUTH_ADMIN_USERNAME` | `admin` | The administrator's username. Any other name is a standard user. |
| `AUTH_INITIAL_PASSWORD` | empty | Dashboard password accepted while none is stored. Empty uses the public built-in default; a remote login on it is refused until changed. |
| `AUTH_API_KEY_SECRET` | empty | API key checksum secret. Copy 9router's `API_KEY_SECRET`, or migrated keys stop reading "ok" in `keys:list`. |
| `AUTH_MACHINE_ID_SALT` | empty | Salt of the machine id inside every new key. Same rule. |
| `AUTH_COOKIE_SECURE` | `false` | `true` forces the Secure flag on the dashboard cookie. Leave `false` when TLS ends here or at a proxy in `SERVER_TRUSTED_PROXIES`. |
| `AUTH_REFUSE_DEFAULT_PASSWORD` | `false` | `true` refuses to start while the dashboard password is a public default. |
| `AUTH_SESSION_TTL` | `24h` | Dashboard session lifetime, such as `12h` or `90m`. 5m to 720h. A shorter value applies to new sessions. |
| `AUTH_CAPTCHA_PROVIDER` | empty (off) | Challenge a remote password sign-in must pass: `turnstile` (Cloudflare) or `recaptcha` (Google v2 checkbox). A local caller is never asked. Only `/login` may load the provider's script and frame. |
| `AUTH_CAPTCHA_SITE_KEY` | empty | Public site key. Required with a provider, at most 256 printable characters. |
| `AUTH_CAPTCHA_SECRET` | empty | Secret that verifies the answer. Required with a provider. Never logged. |

## Auth: single sign-on

| Variable | Default | Detail |
|---|---|---|
| `AUTH_SSO_ADMIN` | empty | Who signs in as administrator through the identity provider: exact emails or `@domain`, comma separated, no wildcards. **Every other account the provider authenticates is admitted as a standard user**, so on a public provider the dashboard is as open as its registration. Empty gives nobody admin through SSO. An OIDC token without an `email` claim may fall back to `preferred_username`; that address must already belong to a user (the claim is editable). |
| `AUTH_IP_RATE_LIMIT_RPM` | `600` | Most client API requests one address may make a minute across every key it presents. `0` is off. Sized for one person running an agent or a small team; raise it behind a shared address such as a company gateway. The address is the socket peer, or the right-most `X-Forwarded-For` hop that is not a trusted proxy (`SERVER_TRUSTED_PROXIES`); an IPv6 address counts as its /64. This machine's own address is exempt. In memory per instance. |
| `AUTH_IP_CONCURRENCY` | `32` | Most client API requests one address may have running at once, across every key. `0` is off. Over it: refused at once, never queued. Same address rules. |
| `AUTH_MAX_USERS` | `200` | Most standard users the list may hold, admin-created or SSO-provisioned. 1 to 100000. |

Both modes are built. Password login keeps working unless SSO-only mode is chosen **and** that SSO is fully set up.

- **OIDC:** issuer URL, client id and client secret in the settings row; register `https://<your address>/api/auth/oidc/callback` at the provider and set `APP_URL`.
- **SAML:** sign-on URL, the IdP's signing certificate and the issuer from its responses; register `https://<your address>/api/auth/saml/acs`, and offer `https://<your address>/api/auth/saml/metadata` as its metadata. Entity id is that address unless `samlIssuer` overrides it; a 9router import carries `urn:9router:sp`.
- **Sessions:** a password change, a narrowed allow list or switching the mode off ends a provider session at the next request.

## Outbound network

| Variable | Default | Detail |
|---|---|---|
| `UPSTREAM_CONNECT_TIMEOUT` | `60s` | Time one outbound connection may take to establish and start answering. 1s to 10m. |
| `UPSTREAM_ALLOW_PRIVATE` | empty (public only) | Addresses, CIDR ranges or host names reachable when not public (loopback, private ranges, carrier-grade NAT), for example `10.0.0.0/8,idp.internal`. Link-local and cloud metadata addresses are refused even when listed. A Headroom address stored in the dashboard is used but its host is not added automatically: name it here too. |
| `UPSTREAM_TLS_CURVE` | `x25519` | TLS key-exchange groups outbound calls offer. `x25519`: that group first, then P-256 and P-384 (a ClientHello that differs from the standard offer a resetting network refuses; a server without `x25519` still answers). `pq`: hybrid `X25519MLKEM768` first, `x25519` behind it, for a peer that supports it. `default`: the standard list. TLS 1.3 whenever the peer supports it. The free OpenCode lane keeps `x25519` regardless. An unreadable value keeps `x25519` and is reported once at start. |
| `UPSTREAM_TLS_FINGERPRINT` | `auto` | Whether a provider presents another client's ClientHello. `auto` uses the profile the provider's data declares (`chrome_auto` for `chatgpt-web`, `deepseek-web`, `gemini-web` and `grok-web`; `claude_code` for Claude's own login on `api.anthropic.com`, which also writes its request head in Claude Code's header order). `off` uses the standard library's handshake everywhere. A profiled lane keeps the SSRF guard, verifies the chain and host name against the system roots, never uses HTTP/3, and offers HTTP/2 and HTTP/1.1, except the Claude Code lane (HTTP/1.1 only). `UPSTREAM_TLS_CURVE` does not apply to it: the browser profile fixes its own groups. An unreadable value keeps `auto` and is reported once at start. |
| `UPSTREAM_HTTP3` | `true` | HTTP/3 (QUIC) for an upstream host that advertised it in `Alt-Svc`, falling back to HTTP/2 when the attempt fails before the request is written. Unadvertised hosts, HTTP/1.1 or HTTP/2-only providers and plain-HTTP upstreams stay on TCP. `false` forces HTTP/2. |
| `UPSTREAM_RATE_LIMIT_RPM` | `60` | Outbound calls a minute per connection; beyond it requests queue. A second account of the same provider adds its own allowance. `0` turns pacing off. |
| `UPSTREAM_RATE_LIMIT_BURST` | `10` | Calls that may leave at once before the rate applies. At least 1. |
| `UPSTREAM_RATE_LIMIT_MAX_WAIT` | `30s` | Queue time before a call is refused with a 503. `0` waits without bound. |
| `UPSTREAM_CLAUDE_CLI_VERSION` | empty | The `claude-cli/x.y.z` version the Claude fingerprint advertises. Empty reads the latest `@anthropic-ai/claude-code` from npm every six hours, never below this build's floor; a value pins it and turns the lookup off. |
| `UPSTREAM_KIRO_CREATE_RESPONSE` | `auto` | When a Kiro request goes to Kiro's Responses transport. `auto`: only after the rate-limit answer the IDE transport gives enrolled accounts. `always`: every request. `off`: never. |
| `UPSTREAM_ANTIGRAVITY_MAX_429` | `2` | Upstream 429 answers one Antigravity request may spend across all attempts, the first call included (1 to 12). A request refused with no reason and no quota detail is also remembered by a hash of its content; an identical re-send is answered here as a request-scoped 400, without reaching the provider, for the stated delay or 2 minutes, doubling up to 30. |
| `UPSTREAM_MINIMAX_SIGN_SECRET` | empty | Key MiniMax Code signs its account calls with. Configuration, never a literal; empty leaves that quota reading unavailable. |

The permission check runs at connect time on the address actually used, redirects included. A `http://localhost:11434/v1` node, a LAN host, and `ollama-local` on its default port need an entry (`localhost`, `192.168.1.0/24`). A search instance and the Headroom sidecar are permitted for their own calls without one.

## Media

| Variable | Default | Detail |
|---|---|---|
| `MEDIA_VIDEO_TIMEOUT` | `120s` | Time one video create or poll may take to answer (the HTTP round trip, not the render). 5s to 10m. |
| `MEDIA_SEARXNG_URL` | empty | SearXNG instance `/v1/search` sends to, for example `http://localhost:8888/search`. Empty serves none. Its host is permitted for these calls only, so no `UPSTREAM_ALLOW_PRIVATE` entry is needed. |

## Token savers

| Variable | Default | Detail |
|---|---|---|
| `SAVER_HEADROOM_URL` | empty | Headroom compression sidecar called when the headroom saver is on, for example `http://localhost:8787`. A default only: the settings row's `headroomUrl` wins. Its host is permitted for these calls only; an address stored from the dashboard is not added automatically. The router never installs or starts it. |

## Outbound guardrails

The guardrails check every request for secrets and personal data, a provider on this machine included. The Guardrails page sets what they look for and do. These variables name the only places a request goes unchecked. All three default to empty (nothing exempt); an entry the router cannot read stops the start.

| Variable | Default | Detail |
|---|---|---|
| `GUARDRAIL_ALLOW_PROVIDERS` | empty | Provider ids, comma separated, for example `ollama-local`. A request routed to one is sent as it is. |
| `GUARDRAIL_ALLOW_MODELS` | empty | `provider/model` or a bare model name, comma separated. |
| `GUARDRAIL_ALLOW_HOSTS` | empty | Upstream host names, addresses or CIDR ranges, comma separated, for example `localhost,10.0.0.0/8`. A host name is compared as written, never resolved. |

## OAuth logins

| Variable | Default | Detail |
|---|---|---|
| `OAUTH_BACKGROUND_REFRESH` | `true` | Renews Claude and Codex tokens in the background (first pass 10s after start, then every 5 minutes). A request still renews a due token, and renews and retries once after the provider refuses one. |
| `OAUTH_REFRESH_DELAY` | `1500ms` | Pause between two accounts in a background pass. 0s to 1m. |
| `OAUTH_REFRESH_GOOGLE_DELAY` | `12s` | Longer pause after an account of a provider Google rate-limits renewals for (Gemini CLI, Antigravity), plus up to 4s of jitter. 0s to 1m. |

## Model catalog

| Variable | Default | Detail |
|---|---|---|
| `CATALOG_SYNC` | `false` | Refreshes the model catalog from models.dev (first run a minute after start, then every 24 hours; a failed run retries in 30 minutes). Only adds capabilities and corrects a model's window where the published number differs from the built-in tables. `false` stops the timer; a catalog already synced into `DATA_DIR` still loads. `POST /api/models/catalog-sync` syncs on demand either way. |

## Metrics

| Variable | Default | Detail |
|---|---|---|
| `METRICS_TOKEN` | empty | Bearer token (at least 32 characters) that `GET /metrics` accepts. Empty with no username serves no endpoint (404). `docs/METRICS.md`. |
| `METRICS_USERNAME` | empty | HTTP Basic user. Set with `METRICS_PASSWORD`, or neither. No colon. |
| `METRICS_PASSWORD` | empty | At least 16 characters. Refused attempts count against the per-address limiter. |

## Tracing

Off by default; every row is read only when `TRACE_ENABLED` is `true`. `docs/TRACING.md`.

| Variable | Default | Detail |
|---|---|---|
| `TRACE_ENABLED` | `false` | `true` traces and exports each request. Neither `true` nor `false` stops the start. |
| `TRACE_ENDPOINT` | empty | Collector base address, `https://host:4318` (`/v1/traces` is added). Required when tracing is on. Plain `http` is accepted for this machine only. Goes through the same guard as every outbound call, so a private-network collector needs an `UPSTREAM_ALLOW_PRIVATE` entry. |
| `TRACE_HEADERS` | empty | `name=value` pairs, comma separated, sent with every export, for a collector that wants a token. A secret: never logged or put in an error. |
| `TRACE_SAMPLE_RATIO` | `0.1` | Share of requests traced, 0 to 1. A request whose own `traceparent` is already sampled stays sampled. An unreadable value uses the default and says so at start. |
| `TRACE_SERVICE_NAME` | `rllmx` | Service name in a trace. One printable word. |
| `TRACE_PROPAGATE_UPSTREAM` | `false` | `true` sends `traceparent` and `tracestate` to the upstream too. A request shaped to look like another client's own never carries them. |

## Uptime heartbeat

Off by default; the two tuning rows are read only when `UPTIME_HEARTBEAT_URL` is set. A ping goes out only while this instance's store and its own `GET /api/health` answer, so a silent monitor points at the instance, not the network.

| Variable | Default | Detail |
|---|---|---|
| `UPTIME_HEARTBEAT_URL` | empty | Push monitor address (Uptime Kuma, Healthchecks, Better Stack). Empty registers no runner and makes no request. A secret (the token sits in the path or query): never logged, shown in the dashboard or put in an error. `https` only, except `http` for this machine or a host in `UPSTREAM_ALLOW_PRIVATE`. The monitor's host is permitted for the ping alone; link-local and cloud metadata addresses are refused regardless. An invalid value stops the start. |
| `UPTIME_HEARTBEAT_INTERVAL` | `60s` | Time between pings, 10s to 24h. An unreadable or out-of-range value uses the default and says so at start. |
| `UPTIME_HEARTBEAT_TIMEOUT` | `10s` | Time one ping may take, 1s to 60s, same fallback. |

## OAuth logins: client applications

| Variable | Default | Detail |
|---|---|---|
| `OAUTH_CALLBACK_HOST` | `127.0.0.1` | Address the Codex login listener (port 1455) binds to. Use `0.0.0.0` in a container. |
| `OAUTH_CLIENT_ID_CLAUDE`, `OAUTH_CLIENT_ID_CODEX` | the tools' published values | Client ids of the Claude Code command line tool and Codex. Public; empty switches that login off. A login only works on the redirect the tool registered, so replace an id only with an app of your own and register the redirect the dashboard shows. |
| `OAUTH_CLIENT_ID_CHATGPT` | `dynamic_agent_client` | Placeholder client id the ChatGPT plan login starts from; OpenAI issues the real one on each sign-in. Public; empty switches that login off. |
| `OAUTH_CLIENT_ID_GITHUB` | the plugin's published value | Client id of the GitHub Copilot editor plugin, for the GitHub device login. Public; empty switches the login off. |
| `OAUTH_CLIENT_ID_KIMI`, `OAUTH_CLIENT_ID_MUSE`, `OAUTH_CLIENT_ID_NOUS`, `OAUTH_CLIENT_ID_XAI` | the tools' published values | Client ids of the Kimi, Meta Muse, Nous and xAI command line tools, for their device logins. Public; empty switches that login off. The xAI id also serves the Grok CLI login. |
| `OAUTH_CLIENT_ID_OPENCODE` | the tool's published value | Client id of the OpenCode command line tool, for the console sign-in OpenCode Go and OpenCode Zen share. Public; empty switches that login off. |
| `OAUTH_CLIENT_ID_MINIMAX_CODE` | the tool's published value | Client id of MiniMax Code, for both sites (China and global). Public. |
| `OAUTH_CLIENT_ID_GOOGLE`, `OAUTH_CLIENT_SECRET_GOOGLE`, `OAUTH_CLIENT_ID_ANTIGRAVITY`, `OAUTH_CLIENT_SECRET_ANTIGRAVITY` | the tools' published installed-app values | Id and secret of the Gemini CLI and Antigravity clients. Public installed-app values, so the secret protects nothing; empty switches that login off. |
| `OAUTH_CLIENT_ID_GOOGLE_AI_PLAN`, `OAUTH_CLIENT_SECRET_GOOGLE_AI_PLAN` | the OpenCode client's published installed-app values | Id and secret of the Google client the Google AI Ultra login uses. Public; empty switches that login off. |

The values in `.env.example` are vendors' published installed-app values, public by design. Replace any with your own app when you register one.

## Streams

| Variable | Default | Detail |
|---|---|---|
| `STREAM_FIRST_CHUNK_TIMEOUT` | `200s` | Wait for the first event of a streamed answer (a model reading a long prompt). 5s to 1h. |
| `STREAM_STALL_TIMEOUT` | `360s` | Silence allowed before the stream is cut and the client gets an error. 5s to 1h. |
| `STREAM_USAGE_WAIT` | `3s` | Time a finished turn waits for the usage report some upstreams send after it. 100ms to 30s. |
| `STREAM_KEEPALIVE` | `15s` | Silence on an open event stream before a comment line is sent. 0 turns it off; Ollama's NDJSON answer never gets one. 0 to 5m. |
| `STREAM_EMPTY_PEEK_DEADLINE` | `45s` | Time a combo member's answer may be held before it carries content, so a failure before then can go to the next member. 1s to 10m. |
| `STREAM_RESPONSES_JSON_IDLE` | `120s` | Silence allowed while a Responses stream is collected into one JSON answer, so a client that did not ask for a stream hears of a stalled upstream sooner than `STREAM_STALL_TIMEOUT` allows and a combo can move on. 5s to 1h. |

## Data

| Variable | Default | Detail |
|---|---|---|
| `DATA_DIR` | `storage/app` | Folder for everything the router keeps: databases (`db/`), backups, the dashboard signing secret (`jwt-secret`), the machine id (`machine-id`) and skills (`skills/`). Directories 0700, files 0600. Keep it inside `storage/` (logs are in `storage/logs`; the container mounts `storage/` as its one volume). Use an absolute path if you set it. |
| `JWT_SECRET` | generated into `DATA_DIR/jwt-secret` | Signs the dashboard login cookie. The name 9router uses: copy its value to keep sessions valid. Empty creates a random one, stored once in `DATA_DIR/jwt-secret`. |

## Logs

Every entry is cleaned of secrets before it is written. Nothing goes to a system temp folder.

| Variable | Default | Detail |
|---|---|---|
| `LOG_OUTPUT` | `both` (`.env.example` ships `stdout`) | `file`: log file only. `stdout`: console only, no file opened. `both`: both. |
| `LOG_LEVEL` | `info` | Least important entry written: `debug`, `info`, `warning` (or `warn`) or `error`; anything else is reported at start and `info` is used. `debug` can show request details: not for production. |

## Database

Two data sets: the configuration tables (9router layout) and the usage rows (analytics, this build's own layout).

| Variable | Default | Detail |
|---|---|---|
| `DB_CONNECTION` | `sqlite` | `sqlite`: the file format 9router uses, so an existing 9router database opens as it is. `postgres`: needs `DB_HOST`, `DB_USERNAME` and `DB_PASSWORD`. |
| `DB_ENCRYPTION_SECRET` | none, **required** | Seals every stored credential (client keys, provider tokens, the SSO secret) with AES-256-GCM. Exactly 64 hex characters: `openssl rand -hex 32`. Required to start the server and to run any `db:` command that reads a credential; `version` and `health` work without it. Keep a copy: a lost secret cannot be recovered. The first start on a plain 9router database makes a full backup before sealing anything. |
| `ANALYTICS_RETENTION_DAYS` | `90` | How long per-request usage rows are kept (1 to 36500). Daily totals are kept for good. |
| `DB_DATABASE` | empty | Configuration database. SQLite: file path; empty means `DATA_DIR/db/data.sqlite`. Point it at a 9router `data.sqlite` to reuse that install, and never open the same file with 9router and RLLMx at once. PostgreSQL: the database name. |
| `DB_DATABASE_ANALYTICS` | empty | Usage database. SQLite: file path; empty means `DATA_DIR/db/analytics.sqlite`. PostgreSQL: the database name; empty means the same database as `DB_DATABASE`, schema `rllmx_analytics`. |
| `DB_MAX_OPEN_CONNS` | `8` on SQLite, `32` on PostgreSQL | Size of each database pool (1 to 256). A chat request makes more than one read, so this bounds concurrent streams. An unreadable value uses the default and is reported once at start. |
| `DB_HOST`, `DB_PORT`, `DB_USERNAME`, `DB_PASSWORD` | empty, `5432`, empty, empty | PostgreSQL only, ignored with SQLite. |
| `DB_SCHEMA` | `public` | Schema of the configuration tables: letters, digits or underscore, not starting with a digit; a bad value stops the start. Usage tables always use `rllmx_analytics`. |
| `DB_SSLMODE` | `prefer` | `disable`, `allow`, `prefer`, `require`, `verify-ca` or `verify-full`. `prefer` uses TLS when offered without checking the chain and falls back to plain text, so a network attacker can downgrade it. Use `verify-full` with a CA on any network you do not control. |

## Scheduler

Upkeep runs in the server process and stops with it: optimize and checkpoint both store files, refresh statistics, return free pages, prune old usage rows, refresh the agent CLI versions the router advertises. Cron times are the server's local time; set `TZ` to name a zone. Stored timestamps are written in that zone with its offset; an existing database is converted at the next start, after a backup. A `CRON_TZ=` prefix on one expression overrides the zone for that job.

| Variable | Default | Detail |
|---|---|---|
| `SCHEDULED_ENABLED` | `true` | `false` registers no periodic job. The start-up pass still runs once, so a second instance of a shared database does no repeat upkeep. The agent version lookup still runs (each instance keeps its own copy in memory). |
| `SCHEDULED_CRON_HOUSEKEEPING` | `0 2 * * *` | Statistics pass (02:00 daily) on both SQLite files, with the vacuum of the main file when more than 5% of its pages are free. A restart runs the statistics pass only; the vacuum waits for this window. PostgreSQL uses autovacuum. |
| `SCHEDULED_CRON_ANALYTICS_RETENTION` | `0 3 * * *` | Prune of old usage rows (03:00 daily), separate from housekeeping. |
| `SCHEDULED_AGENT_VERSIONS` | `true` | `false` registers no lookup and leaves every fingerprint and the Edge user agent at their build values, for a host with no way out. |
| `SCHEDULED_CRON_AGENT_VERSION` | `0 */6 * * *` | Reads every agent CLI version the router imitates from the npm registry (Claude Code, Codex, Gemini CLI, OpenCode, Qoder, CodeBuddy, Command Code), and the Edge user agent from Microsoft's Stable release feed. A published value never drops below the build's own; an unreachable host keeps the last one. The refreshed version replaces the one in every header a request carries, saved operator overrides included. The Edge agent goes on everything that is not an LLM provider call: the npm registry, the models.dev catalog, a GitHub release or tarball. |
| `SCHEDULED_PROVIDER_MODELS` | `true` | `false` registers no read of each provider's live model list. The read sends every stored credential to its own provider, so a host with no way out turns it off. |
| `SCHEDULED_CRON_PROVIDER_MODELS` | `0 */6 * * *` | Reads each provider's live model list through one active account and saves it for the model catalog to merge with the static rows (design doc 4). A failed read keeps the last saved list. |

A value that is not a cron expression falls back to its default and is reported at start. The server logs one `schedule started` line and each job's next run, or `schedule disabled`.

## Cache

The default store is in-process memory: nothing to set, nothing shared between instances, values lost on restart. It suits one instance. With several instances set `REDIS_HOST` to share the shared groups; design doc 24 lists what stays per instance.

| Variable | Default | Detail |
|---|---|---|
| `REDIS_HOST` | empty | Empty means memory only. Otherwise the host name or address; the shareable groups (settings, key lookups, model state, response cache, tool call signatures) also use Redis or Valkey. Credentials, login sessions and refreshed tokens always stay in memory. A Redis that is down is a cache miss, never a failed request. |
| `REDIS_PORT` | `6379` | Redis or Valkey port. |
| `REDIS_USERNAME` | empty | ACL user. Empty uses the default user. |
| `REDIS_PASSWORD` | empty | Empty when the server needs none. |
| `REDIS_TLS` | `false` | `true` connects over TLS 1.2 or newer. The certificate and its name are always verified against the system roots or `REDIS_TLS_CA_FILE`. A value that is neither `true` nor `false` stops the start. |
| `REDIS_TLS_CA_FILE` | empty | PEM file of the CA that signed the server's certificate. Only with `REDIS_TLS=true`. |
| `REDIS_TLS_SERVER_NAME` | empty | Name the certificate was issued for, when it differs from `REDIS_HOST`. |
| `REDIS_TLS_CERT_FILE`, `REDIS_TLS_KEY_FILE` | empty | PEM client certificate and key, when the server requires one. Both or neither. |
| `REDIS_DB` | `0` | Database number. Not used by Valkey clusters. |
| `CACHE_RESPONSE_MAX_ENTRIES` | `1000` | Where the in-process response cache stops storing (1 to 100000). Ignored with `REDIS_HOST` set (the server's memory limit applies). |
| `CACHE_RESPONSE_MAX_MB` | `64` | In-process response cache size cap (1 to 4096), same rule. |

The response cache and its semantic layer, routing strategies and token savers are runtime settings, switched in the dashboard; the two limits above only bound the store.
