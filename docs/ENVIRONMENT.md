# Router-LLM - Environment Variables

Every variable this program reads, in the order [`.env.example`](../.env.example) lists them. The process environment overrides `.env`; `.env` overrides the default stated in `internal/platform/settings/`. Only `DB_ENCRYPTION_SECRET` and a dashboard password must be set; `APP_KEY` is accepted and unused.

A value that contains a dollar sign must be wrapped in single quotes, because `$NAME` in an unquoted or double-quoted value is expanded. Never commit `.env`.

---

## Application

| Variable | Default | Detail |
|---|---|---|
| `APP_ENV` | `production` | `local`, `staging` or `production`. The name is written in front of every log line. |

## Network

| Variable | Default | Detail |
|---|---|---|
| `APP_HOST` | `127.0.0.1` | The address the server listens on. `127.0.0.1` accepts this machine only. Use `0.0.0.0` in a container, or to accept other machines, and put an API key in front of every client. |
| `APP_PORT` | `20128` | The port. It is the port 9router uses, so clients keep their base URL. |
| `APP_URL` | empty | The address people reach the gateway at, for example `https://gw.example.com`. Set it when you sign in through OIDC or SAML from another machine; it also builds the SAML entity id. |
| `HTTP_SERVER_READ_HEADER_TIMEOUT` | `10s` | How long a client may take to send its request headers. 1s to 5m. |
| `HTTP_SERVER_IDLE_TIMEOUT` | `120s` | How long an idle keep-alive connection is kept. 1s to 1h. |
| `HTTP_SERVER_SHUTDOWN_GRACE` | `30s` | How long a shutdown lets running requests finish; a second signal exits at once. 1s to 10m. There is no whole-request timeout, because a stream runs for minutes. The usage writer then drains for up to 30 s more, so give a container runtime a stop timeout longer than both. |
| `HTTP_COMPRESSION` | `true` | Compresses an answer worth it with Brotli or gzip, as the client asks. A stream, audio, video and an image are never compressed, and a response that already carries an encoding is left alone, so a proxy that compresses is fine. |
| `HTTP_H2C` | `false` | `true` lets the plain, non-TLS listener speak HTTP/2, for a reverse proxy that multiplexes streams to the router. With TLS configured HTTP/2 is already on. |
| `HTTP_HEALTH_BUILD_INFO` | `true` | `true` names the version and commit in `GET /health`. `false` answers only `{"ok":true}`, so a probe cannot fingerprint the deployment. `/api/version` keeps its own contract. |
| `SERVER_MAX_BODY_MB` | `128` | The largest client API request body. |
| `SERVER_TRUST_LOOPBACK` | `true` | `true` treats a request from this machine as local. Set `false` behind a tunnel or reverse proxy on this same machine (cloudflared, ngrok, `tailscale serve`, nginx), because its traffic arrives from 127.0.0.1. |
| `SERVER_TRUSTED_PROXIES` | empty (loopback only) | Addresses or CIDR ranges, comma separated, whose `X-Forwarded-For` and `X-Forwarded-Proto` are believed. |
| `SERVER_TLS_CERT_FILE` | empty | The PEM certificate the listener serves. Set it with the key, or leave both empty. TLS normally ends at a reverse proxy. |
| `SERVER_TLS_KEY_FILE` | empty | The PEM private key that goes with the certificate. |

## Auth

| Variable | Default | Detail |
|---|---|---|
| `AUTH_ADMIN_USERNAME` | `admin` | The username the administrator signs in with. Any other name is a standard user. |
| `AUTH_INITIAL_PASSWORD` | empty | The dashboard password accepted while none is stored. Empty uses the built-in default, which is public: a remote login on it is refused until you change it. |
| `AUTH_API_KEY_SECRET` | empty | The checksum secret of an API key. Copy the 9router `API_KEY_SECRET` value, or keys migrated from it stop reading as "ok" in `keys:list`. |
| `AUTH_MACHINE_ID_SALT` | empty | Salt of the machine id inside every new key. Same rule as `AUTH_API_KEY_SECRET`. |
| `AUTH_COOKIE_SECURE` | `false` | `true` forces the Secure flag on the dashboard cookie. Leave it `false` when TLS ends at this process or at a proxy listed in `SERVER_TRUSTED_PROXIES`. |
| `AUTH_REFUSE_DEFAULT_PASSWORD` | `false` | `true` refuses to start while the dashboard password is still a public default. |
| `AUTH_SESSION_TTL` | `24h` | How long a dashboard session lasts before the next sign-in, as a duration such as `12h` or `90m`. 5m to 720h. A shorter value applies to new sessions. |
| `AUTH_CAPTCHA_PROVIDER` | empty (off) | The challenge a remote password sign-in must pass: `turnstile` (Cloudflare) or `recaptcha` (Google v2 checkbox). Empty asks none. A local caller is never asked. The `/login` page is then allowed to load the provider's script and frame; no other page is. |
| `AUTH_CAPTCHA_SITE_KEY` | empty | The public site key. Required with a provider, at most 256 printable characters. |
| `AUTH_CAPTCHA_SECRET` | empty | The secret that verifies the answer. Required with a provider. Never logged. |

## Auth: single sign-on

| Variable | Default | Detail |
|---|---|---|
| `AUTH_SSO_ADMIN` | empty | Who signs in as the administrator through the configured identity provider: exact email addresses or `@domain`, comma separated, no wildcards. **Every other account the provider authenticates is admitted as a standard user**, so on a public provider the dashboard is as open as that provider's own registration. Empty gives nobody admin through SSO. An OIDC token without an `email` claim may fall back to `preferred_username`; such an address must already belong to a user, because the claim is editable. |
| `AUTH_IP_RATE_LIMIT_RPM` | `600` | The most client API requests one address may make a minute, across every API key it presents, so rotating keys does not buy a fresh allowance. `0` is off. The default is a baseline for one person running an agent, or a small team behind one address; raise it for a larger group behind a shared address such as a company gateway. The address is the socket peer, or the right-most `X-Forwarded-For` hop that is not a trusted proxy (`SERVER_TRUSTED_PROXIES`); an IPv6 address counts as its /64. This machine's own address is exempt. In memory per instance. |
| `AUTH_IP_CONCURRENCY` | `32` | The most client API requests one address may have running at once, across every key. `0` is off. A request over it is refused at once, never queued. Same address rules as above. |
| `AUTH_MAX_USERS` | `200` | The most standard users the list may hold, whether an admin created them or single sign-on provisioned them. 1 to 100000. |

Both modes are built, and password login keeps working unless SSO-only mode is chosen **and** that SSO is fully set up.

- **OIDC:** issuer URL, client id and client secret in the settings row; register `https://<your address>/api/auth/oidc/callback` at the provider and set `APP_URL`.
- **SAML:** sign-on URL, the IdP's signing certificate and the issuer from its responses; register `https://<your address>/api/auth/saml/acs`, and offer `https://<your address>/api/auth/saml/metadata` as its metadata. Its entity id is that same address unless `samlIssuer` overrides it; a 9router import carries `urn:9router:sp` for you.
- **Sessions:** a password change, a narrowed allow list or switching the mode off ends a provider session at the next request.

## Outbound network

| Variable | Default | Detail |
|---|---|---|
| `UPSTREAM_CONNECT_TIMEOUT` | `60s` | How long one outbound connection may take to establish and to start answering. 1s to 10m. |
| `UPSTREAM_ALLOW_PRIVATE` | empty (public only) | Addresses, CIDR ranges or host names this program may reach when they are not public: loopback, the private ranges, carrier-grade NAT. Needed for a provider or identity provider on your own network, for example `10.0.0.0/8,idp.internal`. Link-local and the cloud metadata addresses are refused even when listed here. A Headroom address stored in the dashboard is used but its host is not added automatically: name it here too. |
| `UPSTREAM_TLS_CURVE` | `x25519` | The TLS key-exchange groups outbound calls offer. `x25519` offers that group first, then P-256 and P-384: the ClientHello differs from the standard offer a reseting network refuses, and a server without `x25519` still answers; `pq` puts the hybrid `X25519MLKEM768` group first and keeps `x25519` behind it, for a peer that supports it; `default` offers the standard list. TLS 1.3 is used whenever the peer supports it. The free OpenCode lane keeps `x25519` whatever this says. An unreadable value keeps `x25519` and is reported once at start. |
| `UPSTREAM_TLS_FINGERPRINT` | `auto` | Whether a provider presents another client's ClientHello. `auto` uses the profile the provider's data declares (`chrome_auto` for `chatgpt-web`, `deepseek-web`, `gemini-web` and `grok-web`, so a WAF that rejects Go's handshake sees a Chrome one; `claude_code` for Claude's own login on `api.anthropic.com`, which also writes its request head in Claude Code's header order); `off` sends every lane with the standard library's handshake. A profiled lane keeps the SSRF guard, verifies the certificate chain and host name against the system roots, never uses HTTP/3, and offers HTTP/2 and HTTP/1.1, except the Claude Code lane, which offers HTTP/1.1 only. `UPSTREAM_TLS_CURVE` does not apply to it: the browser profile fixes its own key-exchange groups. An unreadable value keeps `auto` and is reported once at start. |
| `UPSTREAM_HTTP3` | `true` | Use HTTP/3 (QUIC) for an upstream host that advertised it in `Alt-Svc`, and fall back to HTTP/2 when the attempt fails before the request is written. A host that has not advertised it, any HTTP/1.1 or HTTP/2-only provider and every plain-HTTP upstream stay on TCP. `false` forces HTTP/2. |
| `UPSTREAM_RATE_LIMIT_RPM` | `60` | Outbound calls a minute one connection may make. Requests beyond this queue until a slot frees; it is per connection, so a second account of the same provider adds its own allowance. `0` turns pacing off. |
| `UPSTREAM_RATE_LIMIT_BURST` | `10` | Calls that may leave at once before the rate applies. At least 1. |
| `UPSTREAM_RATE_LIMIT_MAX_WAIT` | `30s` | How long one call may queue before it is refused with a 503 instead. `0` waits without a bound. |
| `UPSTREAM_CLAUDE_CLI_VERSION` | empty | The `claude-cli/x.y.z` version the Claude fingerprint advertises. Empty reads the latest published `@anthropic-ai/claude-code` from npm every six hours, never below this build's floor; a value pins it and turns the lookup off. |
| `UPSTREAM_KIRO_CREATE_RESPONSE` | `auto` | When a Kiro request goes to Kiro's Responses transport. `auto` tries it only after the rate-limit answer the IDE transport gives accounts enrolled in it; `always` uses it for every request; `off` never does. |
| `UPSTREAM_ANTIGRAVITY_MAX_429` | `2` | How many upstream 429 answers one request to Antigravity may spend in all its attempts, the first call included (1 to 12). A request the provider refused with no reason and no quota detail is also remembered by a hash of its content, and an identical re-send is answered here as a request-scoped 400, without reaching the provider, for the delay the provider stated or for 2 minutes, doubling up to 30. |
| `UPSTREAM_MINIMAX_SIGN_SECRET` | empty | The key MiniMax Code signs its account calls with. It is configuration, never a literal; empty leaves that quota reading unavailable. |

The permission check runs at connect time on the address actually used, redirects included. A `http://localhost:11434/v1` node or a LAN host needs an entry (`localhost`, `192.168.1.0/24`), as does `ollama-local` on its default port. A search instance and the Headroom sidecar are permitted for their own calls, so a local one needs no entry.

## Media

| Variable | Default | Detail |
|---|---|---|
| `MEDIA_VIDEO_TIMEOUT` | `120s` | How long one video create or poll may take to answer. It bounds the HTTP round trip, not the job's own rendering time. 5s to 10m. |
| `MEDIA_SEARXNG_URL` | empty | The SearXNG instance `/v1/search` sends to, for example `http://localhost:8888/search`. Empty serves no SearXNG. Its host is permitted for these calls only, so an instance on this machine or your own network needs no `UPSTREAM_ALLOW_PRIVATE` entry. |

## Token savers

| Variable | Default | Detail |
|---|---|---|
| `SAVER_HEADROOM_URL` | empty | The Headroom compression sidecar the router calls when the headroom saver is on, for example `http://localhost:8787`. It is only a default: the settings row's `headroomUrl` wins. Its host is permitted for these calls only, so a sidecar on this machine or your own network needs no `UPSTREAM_ALLOW_PRIVATE` entry. An address stored from the dashboard is not added automatically. The router never installs or starts it. |

## Outbound guardrails

The guardrails check every request for secrets and personal data, a provider on this machine included. What they look for and what they do is set on the Guardrails page. These variables name the only places a request goes unchecked. All three are empty by default, which exempts nothing, and an entry the router cannot read stops the start instead of being skipped.

| Variable | Default | Detail |
|---|---|---|
| `GUARDRAIL_ALLOW_PROVIDERS` | empty | Provider ids, comma separated, for example `ollama-local`. A request routed to one of them is sent as it is. |
| `GUARDRAIL_ALLOW_MODELS` | empty | `provider/model` or a bare model name, comma separated. |
| `GUARDRAIL_ALLOW_HOSTS` | empty | Upstream host names, addresses or CIDR ranges, comma separated, for example `localhost,10.0.0.0/8`. A host name is compared as written and never resolved, so a name that later points elsewhere is not exempt by its address. |

## OAuth logins

| Variable | Default | Detail |
|---|---|---|
| `OAUTH_BACKGROUND_REFRESH` | `true` | Renews Claude and Codex tokens in the background (a first pass 10s after start, then every 5 minutes), so a token is fresh before a request needs it. A request still renews a token that is due, and renews and retries once after the provider refuses one. |
| `OAUTH_REFRESH_DELAY` | `1500ms` | The pause between two accounts in a background pass. 0s to 1m. |
| `OAUTH_REFRESH_GOOGLE_DELAY` | `12s` | The longer pause after an account of a provider Google rate-limits renewals for (Gemini CLI, Antigravity), plus up to 4s of jitter. 0s to 1m. |

## Model catalog

| Variable | Default | Detail |
|---|---|---|
| `CATALOG_SYNC` | `false` | Refreshes the model catalog from models.dev (a first run a minute after start, then every 24 hours; a failed run retries in 30 minutes). It only adds capabilities and corrects a model's window where the gateway's published number differs from the built-in tables. `false` stops the timer; a catalog already synced into `DATA_DIR` is still loaded. `POST /api/models/catalog-sync` syncs on demand either way. |

## Metrics

| Variable | Default | Detail |
|---|---|---|
| `METRICS_TOKEN` | empty | A bearer token of at least 32 characters that `GET /metrics` accepts. Empty, with no username, serves no endpoint (404). `docs/METRICS.md` covers the export. |
| `METRICS_USERNAME` | empty | An HTTP Basic user. Set with `METRICS_PASSWORD`, or neither. No colon. |
| `METRICS_PASSWORD` | empty | At least 16 characters. Refused attempts count against the per-address limiter, so it cannot be guessed at line rate. |

## Tracing

Off by default; every row below is read only when `TRACE_ENABLED` is `true`. `docs/TRACING.md` covers what a span holds and how to connect a collector.

| Variable | Default | Detail |
|---|---|---|
| `TRACE_ENABLED` | `false` | `true` traces each request and exports it. Neither `true` nor `false` stops the start. |
| `TRACE_ENDPOINT` | empty | The collector's base address, `https://host:4318` (the `/v1/traces` path is added). Required when tracing is on. A plain `http` address is accepted for this machine only, because a trace must not cross a network in clear text. The address goes through the same guard as every other outbound call, so a collector on a private network needs an `UPSTREAM_ALLOW_PRIVATE` entry. |
| `TRACE_HEADERS` | empty | `name=value` pairs separated by commas, sent with every export, for a collector that wants a token. Treated as a secret: it is never logged or put in an error. |
| `TRACE_SAMPLE_RATIO` | `0.1` | The share of requests traced, 0 to 1. A request whose own `traceparent` is already sampled stays sampled. An unreadable value uses the default and says so at start. |
| `TRACE_SERVICE_NAME` | `rllmx` | The service name in a trace. One printable word. |
| `TRACE_PROPAGATE_UPSTREAM` | `false` | `true` sends `traceparent` and `tracestate` to the upstream too. Off by default, because an upstream is a third party and a request shaped to look like another client's own never carries them. |

## Uptime heartbeat

Off by default; the two tuning rows are read only when `UPTIME_HEARTBEAT_URL` is set. Each ping goes out only while this instance's store answers and its own `GET /api/health` answers, so a monitor that stops hearing from it means the instance, not the network, is the problem.

| Variable | Default | Detail |
|---|---|---|
| `UPTIME_HEARTBEAT_URL` | empty | The push monitor's address (Uptime Kuma, Healthchecks, Better Stack). Empty registers no runner and makes no request. Treated as a secret, because the monitor's token is in the path or query: it is never logged, shown in the dashboard or put in an error. `https` only, except `http` for this machine or a host listed in `UPSTREAM_ALLOW_PRIVATE`. The monitor's own host is permitted for the ping and for nothing else, so a monitor on this machine or a private network needs no entry to be reached; link-local and cloud metadata addresses are refused regardless. A value that does not meet this stops the start. |
| `UPTIME_HEARTBEAT_INTERVAL` | `60s` | The time between pings, 10s to 24h. An unreadable or out-of-range value uses the default and says so at start. |
| `UPTIME_HEARTBEAT_TIMEOUT` | `10s` | How long one ping may take, 1s to 60s, with the same fallback. |

## OAuth logins: client applications

| Variable | Default | Detail |
|---|---|---|
| `OAUTH_CALLBACK_HOST` | `127.0.0.1` | The address the Codex login listener (port 1455) binds to. `127.0.0.1` accepts this machine only; use `0.0.0.0` in a container. |
| `OAUTH_CLIENT_ID_CLAUDE`, `OAUTH_CLIENT_ID_CODEX` | the tools' published values | Client ids of the Claude Code command line tool and Codex, which their logins use. Both are public ids; empty switches that login off. A login only works on the redirect the tool registered, so replace an id only with an app of your own and register the redirect the dashboard shows. |
| `OAUTH_CLIENT_ID_GITHUB` | the plugin's published value | Client id of the GitHub Copilot editor plugin, for the GitHub device login. A public id; empty switches the login off. |
| `OAUTH_CLIENT_ID_KIMI`, `OAUTH_CLIENT_ID_MUSE`, `OAUTH_CLIENT_ID_NOUS`, `OAUTH_CLIENT_ID_XAI` | the tools' published values | Client ids of the Kimi, Meta Muse, Nous and xAI command line tools, for their device logins. All are public ids; empty switches that login off. The xAI id also serves the Grok CLI login. |
| `OAUTH_CLIENT_ID_OPENCODE` | the tool's published value | Client id of the OpenCode command line tool, for the console sign-in that OpenCode Go and OpenCode Zen share. A public id; empty switches that login off. |
| `OAUTH_CLIENT_ID_MINIMAX_CODE` | the tool's published value | Client id of MiniMax Code, for both its sites (China and global). A public id. |
| `OAUTH_CLIENT_ID_GOOGLE`, `OAUTH_CLIENT_SECRET_GOOGLE`, `OAUTH_CLIENT_ID_ANTIGRAVITY`, `OAUTH_CLIENT_SECRET_ANTIGRAVITY` | the tools' published installed-app values | Id and secret of the Gemini CLI client and of the Antigravity client. Both are public installed-app values these tools publish, so the secret protects nothing; empty switches that login off. |
| `OAUTH_CLIENT_ID_GOOGLE_AI_PLAN`, `OAUTH_CLIENT_SECRET_GOOGLE_AI_PLAN` | the OpenCode client's published installed-app values | Id and secret of the Google client the Google AI Ultra login signs in through. Public like the others; empty switches that login off. |

The values in `.env.example` are the vendors' published installed-app values, not this project's secrets. They are public by design and appear in every release. Replace any of them with your own app when you register one.

## Streams

| Variable | Default | Detail |
|---|---|---|
| `STREAM_FIRST_CHUNK_TIMEOUT` | `200s` | How long to wait for the first event of a streamed answer, which is the time a model needs to read a long prompt. 5s to 1h. |
| `STREAM_STALL_TIMEOUT` | `360s` | How long a stream may stay silent before it is cut and the client gets an error. 5s to 1h. |
| `STREAM_USAGE_WAIT` | `3s` | How long a finished turn waits for the usage report some upstreams send after it. 100ms to 30s. |
| `STREAM_KEEPALIVE` | `15s` | How long an open event stream may stay silent before a comment line is sent, so a client or proxy that times out on silence keeps the connection while the upstream is thinking. 0 turns it off; Ollama's NDJSON answer never gets one. 0 to 5m. |
| `STREAM_EMPTY_PEEK_DEADLINE` | `45s` | How long a combo member's answer may be held before it carries content, so a failure before that point can still be answered by the next member. 1s to 10m. |
| `STREAM_RESPONSES_JSON_IDLE` | `120s` | How long a Responses stream may stay silent while it is collected into one JSON answer, so a client that did not ask for a stream hears of a stalled upstream sooner than `STREAM_STALL_TIMEOUT` allows and a combo can move on. 5s to 1h. |

## Data

| Variable | Default | Detail |
|---|---|---|
| `DATA_DIR` | `storage/app` | The folder for everything the router keeps: the databases (`db/`), backups, the dashboard signing secret (`jwt-secret`), the machine id (`machine-id`) and skills (`skills/`). Created with mode 0700, files 0600. Keep it inside `storage/`, because the logs are in `storage/logs` and the container mounts `storage/` as its one volume. Use an absolute path if you set it. |
| `JWT_SECRET` | generated into `DATA_DIR/jwt-secret` | Signs the dashboard login cookie. This is the name 9router uses: copy its value to keep existing sessions valid. Empty means a random one is created once and stored in `DATA_DIR/jwt-secret`. |

## Logs

All logging goes through the framework's log channel, and an entry is cleaned of secrets before it is written. Nothing is written to a system temp folder.

| Variable | Default | Detail |
|---|---|---|
| `LOG_OUTPUT` | `both` (`.env.example` ships `stdout`) | Where an entry goes. `file`: the log file only. `stdout`: the console only, for a terminal or a container's log collector, and no file is opened. `both`: both. |
| `LOG_LEVEL` | `info` | The least important entry written: `debug`, `info`, `warning` (or `warn`) or `error`; any other value is reported at start and `info` is used. `debug` can show request details, so do not leave it on in production. |

## Database

Two data sets are kept: the configuration tables (the 9router layout) and the usage rows (analytics, this build's own layout).

| Variable | Default | Detail |
|---|---|---|
| `DB_CONNECTION` | `sqlite` | `sqlite`: the same SQLite file format 9router uses, so an existing 9router database opens as it is; nothing else needs setting. `postgres`: a PostgreSQL server; needs `DB_HOST`, `DB_USERNAME` and `DB_PASSWORD`. |
| `DB_ENCRYPTION_SECRET` | none, **required** | Seals every stored credential (client keys, provider tokens, the SSO secret) with AES-256-GCM. Exactly 64 hex characters, made with `openssl rand -hex 32`. Required to start the server and to run any `db:` command that reads a credential; `version` and `health` work without it. Keep a copy: a lost secret cannot be recovered. The first start on a plain 9router database makes a full backup before it seals anything. |
| `ANALYTICS_RETENTION_DAYS` | `90` | How long per-request usage rows are kept (1 to 36500). The daily totals are kept for good. |
| `DB_DATABASE` | empty | The configuration database. SQLite: path of the file; empty means `DATA_DIR/db/data.sqlite`. Point it at a 9router `data.sqlite` to reuse that install, and never open the same file with 9router and Router-LLM at once. PostgreSQL: the database name. |
| `DB_DATABASE_ANALYTICS` | empty | The usage database. SQLite: path of the file; empty means `DATA_DIR/db/analytics.sqlite`. PostgreSQL: the database name; empty means the same database as `DB_DATABASE`, in the schema `rllmx_analytics`. |
| `DB_MAX_OPEN_CONNS` | `8` on SQLite, `32` on PostgreSQL | The size of each database pool (1 to 256). A chat request makes more than one read, so this bounds how many streams are served at once. An unreadable value uses the default and is reported once at start. |
| `DB_HOST`, `DB_PORT`, `DB_USERNAME`, `DB_PASSWORD` | empty, `5432`, empty, empty | PostgreSQL only, ignored with SQLite. |
| `DB_SCHEMA` | `public` | Schema of the configuration tables: letters, digits or underscore, not starting with a digit; a bad value stops the start. The usage tables always use `rllmx_analytics`. |
| `DB_SSLMODE` | `prefer` | `disable`, `allow`, `prefer`, `require`, `verify-ca` or `verify-full`. `prefer` uses TLS when the server offers it and does not check the certificate chain; it falls back to plain text when the server offers none, so a network attacker can downgrade it. Use `verify-full` with a CA on any network you do not control. |

## Scheduler

The server's own upkeep runs in the server process and stops with it: optimize and checkpoint both store files, refresh statistics, return free pages, prune old usage rows, and refresh the agent CLI versions the router advertises. Cron times are the server's local time; set `TZ` to name a zone. Stored timestamps are written in that same zone with its offset, and an existing database is converted at the next start, after a backup; a `CRON_TZ=` prefix on one expression overrides the zone for that job.

| Variable | Default | Detail |
|---|---|---|
| `SCHEDULED_ENABLED` | `true` | `false` registers no periodic job. The start-up pass still runs once, so a second instance of a shared database does no repeat upkeep. The agent version lookup still runs: each instance keeps its own copy in memory. |
| `SCHEDULED_CRON_HOUSEKEEPING` | `0 2 * * *` | When the statistics pass runs (02:00 daily) on both SQLite files, together with the vacuum of the main file when more than 5% of its pages are free. A restart runs the statistics pass only; the vacuum waits for this window. PostgreSQL keeps its own statistics through autovacuum and has nothing to do here. |
| `SCHEDULED_CRON_ANALYTICS_RETENTION` | `0 3 * * *` | When old usage rows are pruned (03:00 daily), a separate window from housekeeping. |
| `SCHEDULED_AGENT_VERSIONS` | `true` | `false` registers no lookup and leaves every fingerprint and the Edge user agent at their build values, for a host with no way out. |
| `SCHEDULED_CRON_AGENT_VERSION` | `0 */6 * * *` | When every agent CLI version the router imitates is read from the npm registry (Claude Code, Codex, Gemini CLI, OpenCode, Qoder, CodeBuddy, Command Code), and when the Edge user agent is read from Microsoft's Stable release feed. A published value never drops below the build's own, and an unreachable host keeps the last one. The refreshed version replaces the one in every header a request carries, an operator's saved overrides included. The Edge agent goes on everything that is not an LLM provider call: the npm registry, the models.dev catalog, a GitHub release or tarball. |

A value that is not a cron expression falls back to its default and is reported at start. The server logs one `schedule started` line and each job's next run, or `schedule disabled`.

## Cache

The default store is the in-process memory store: nothing to set, nothing to run, and nothing shared between instances. Cached values are lost on restart. It is the right choice for one instance. With several instances set `REDIS_HOST` so the shared groups are shared, and read design doc 24 for what stays per instance.

| Variable | Default | Detail |
|---|---|---|
| `REDIS_HOST` | empty | Empty means memory only. Otherwise the host name or address, and the groups that may be shared (settings, key lookups, model state, response cache, tool call signatures) also use Redis or Valkey. Credentials, login sessions and refreshed tokens always stay in memory, whatever is set here. A Redis that is down is a cache miss, never a failed request. |
| `REDIS_PORT` | `6379` | The Redis or Valkey port. |
| `REDIS_USERNAME` | empty | The ACL user. Empty uses the default user. |
| `REDIS_PASSWORD` | empty | Empty when the server needs none. |
| `REDIS_TLS` | `false` | `true` connects over TLS 1.2 or newer. The server's certificate and its name are always verified, against the system roots or `REDIS_TLS_CA_FILE`; nothing turns that off. A value that is neither `true` nor `false` stops the start, so a typo cannot send the password in clear text. |
| `REDIS_TLS_CA_FILE` | empty | A PEM file of the CA that signed the server's certificate, for a private CA. Only with `REDIS_TLS=true`. |
| `REDIS_TLS_SERVER_NAME` | empty | The name the certificate was issued for, when it differs from `REDIS_HOST`. |
| `REDIS_TLS_CERT_FILE`, `REDIS_TLS_KEY_FILE` | empty | A PEM client certificate and its key, when the server requires one. Both or neither. |
| `REDIS_DB` | `0` | Database number. Not used by Valkey clusters. |
| `CACHE_RESPONSE_MAX_ENTRIES` | `1000` | Where the in-process response cache stops storing (1 to 100000). With `REDIS_HOST` set, the server's own memory limit applies instead and this is ignored. |
| `CACHE_RESPONSE_MAX_MB` | `64` | The in-process response cache's size cap (1 to 4096), under the same rule. |

The response cache and its semantic layer are runtime settings, switched in the dashboard; these two limits only bound the store. Routing strategies and token savers are runtime settings as well.
