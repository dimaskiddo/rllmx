# Design 17 — Configuration (`config/`, `app/platform/settings/`)

**Status:** done

The settings and variable tables below are parity data: the keys the store reads and writes back. A key whose *behaviour* belongs to a later step is marked there, and that step's design doc owns it.

Environment variables and an optional `.env` in the working directory, read by the framework's config loader through `config/*.go`. The process environment wins. Every variable has a default in the `config.Env(name, default)` call. The operator-facing list of every variable, with its default and accepted values, is [`docs/ENVIRONMENT.md`](../ENVIRONMENT.md); the rules and the reference mapping stay here.

### Loading

```mermaid
flowchart LR
    A[".env checked by config.Boot (size cap, BOM, unknown names), then read by the framework"] --> B[Process environment layered on top]
    B --> C["config/*.go: config.Env(name, default) per key"]
    C --> D["app/platform/settings builds one typed struct, validation, fixed error text"]
```

| Rule | Detail |
|---|---|
| Empty value | Viper treats set-but-empty as unset, so the default applies — process environment and `.env` alike |
| Errors | Never quote a value: `APP_PORT: invalid value`. Our checks (unknown name, size cap, range) exit non-zero naming the variable. A `.env` syntax error or a missing or short `APP_KEY` is reported by the framework, in its words |
| Start gate | `config.Boot` reads every group through `app/platform/settings`, so no setting is first validated after a provider has started. A value that names **where we connect, whom we trust, or with what secret** — storage, endpoints, ports, dial targets, keys, auth — stops the start with one line and no stack trace. `main` turns any start-up panic into that same one line |
| Fallbacks | A value that tunes **how we behave** — a timeout, a size, a pace, a version pin, a transport mode, log verbosity — that is unreadable or out of range is replaced by its default and reported once at start: `settings: STREAM_STALL_TIMEOUT: must be a duration between 5s and 1h0m0s; using 6m0s`. The notice names the variable and the default, never the configured value. Typed reads go through `settings.duration`, `number` and `switchOf`, which parse the raw text: the framework's own cast turns `soon` into `0`, and `0` is a real value for some of these (`UPSTREAM_RATE_LIMIT_MAX_WAIT` unbounded, `UPSTREAM_RATE_LIMIT_RPM` off) |
| Unknown names | A `.env` entry in an owned group (`SERVER_`, `HTTP_`, `AUTH_`, `DB_`, `ANALYTICS_`, `CACHE_`, `LOG_`, `STREAM_`, `UPSTREAM_`, `OAUTH_`, `MEDIA_`, `SAVER_`, `CATALOG_`, `TRANSLATOR_`, `PROVIDER_`, `TRACE_`, `SCHEDULED_`) that the code does not read fails startup, as does a lower-case spelling of a real name. The process environment is never scanned. `TEST_*` and Windows `=C:` are ignored |
| Data dir | Accepts `~` and a relative path; made absolute |
| Secrets | No secret reaches the `Log` facade; what slips through a URL, header or error text is scrubbed by `app/platform/redactor`, in front of every file channel. A message carrying the database query logger's prefix has every single-quoted literal replaced, because that logger inlines each bound value and a failed or slow write would otherwise carry a whole connection document. There is no `Secret` string type |
| Expansion | `$NAME` and `${NAME}` in unquoted and double-quoted values, from names defined earlier in the same file (unknown becomes empty; the process environment is not consulted). A value with `$` must be single-quoted; single-quoted values are literal |
| `.env.example` | Lists exactly what the code reads. A test checks both directions, that each name matches `^[A-Z]+(_[A-Z0-9]+)+$` and that none collides after case folding. A variable is added by the step that reads it |
| Raw key names | The framework exposes no key list, so `config.Boot` reads `support.EnvFilePath` with `subosito/gotenv`, the parser the loader already uses. It supplies key names, the size cap and the BOM check only |

### Naming

- Goravel-owned names are used as the framework defines them: `APP_NAME`, `APP_ENV`, `APP_KEY`, `APP_DEBUG`, `APP_URL`, `APP_HOST`, `APP_PORT`, `JWT_SECRET`. `APP_KEY` is 32 characters (`./artisan key:generate`), is required by the framework at boot, and is not the database sealing secret.
- Every other variable has the form `<GROUP>_<NAME>`, upper case, with no product prefix. Groups: `SERVER` (guard and limit settings), `HTTP` (the listener's `http.server.*` keys, the same tree as Goravel's `http.*`), `AUTH`, `DB`, `ANALYTICS`, `CACHE`, `LOG`, `STREAM`, `UPSTREAM`, `OAUTH`, `MEDIA`, `SAVER`, `CATALOG`, `TRANSLATOR`, `PROVIDER`, `TRACE`, `SCHEDULED` (the maintenance crons). `DATA_DIR` stands alone.
- Booleans are `true` or `false`, and the name says what `true` does (`OAUTH_BACKGROUND_REFRESH=true`, never `DISABLE_*`).
- Durations are Go durations (`200s`, `5m`), so no unit in the name. Sizes and counts carry the unit (`_MB`, `_DAYS`).
- Secrets and URLs end in `_SECRET`, `_PASSWORD`, `_URL`, so the log redaction handler recognizes them. There is no config printer command; print the names, never the values.
- 9router names that no longer exist are not read. `AUTH_API_KEY_SECRET` and `AUTH_MACHINE_ID_SALT` must hold the values 9router used (`API_KEY_SECRET`, `MACHINE_ID_SALT`) to keep imported keys valid, and `JWT_SECRET` keeps the 9router name and value. The mapping is in `this design doc, Environment Variables`.

### Variables

No code reads rows marked *planned* yet, so setting one in `.env` fails startup with `unknown variable` until it is implemented. Only `.env` entries in these groups are checked; the process environment is never scanned.

| Group | Variables (default) |
|---|---|
| Server | `APP_PORT` (20128), `APP_HOST` (127.0.0.1), `HTTP_SERVER_READ_HEADER_TIMEOUT` (10s, 1s to 5m), `HTTP_SERVER_IDLE_TIMEOUT` (120s, 1s to 1h), `HTTP_SERVER_SHUTDOWN_GRACE` (30s, 1s to 10m; a second signal exits at once), `HTTP_COMPRESSION` (true; Brotli or gzip, D327), `HTTP_H2C` (false; HTTP/2 on the plain listener), `SERVER_MAX_BODY_MB` (128; a value out of range falls back), `SERVER_TRUST_LOOPBACK` (true), `SERVER_TRUSTED_PROXIES` (empty: loopback only; addresses or CIDRs whose `X-Forwarded-For` and `X-Forwarded-Proto` are believed), `APP_URL` (empty; `http(s)://host[:port]`, no userinfo, path or query, http only for loopback; base for OAuth, OIDC and SAML callbacks) |
| Data | `DATA_DIR` (`storage/app`) |
| Auth | `JWT_SECRET` (generated into `jwt-secret`), `AUTH_ADMIN_USERNAME` (`admin`; the name the administrator signs in with, any other name is a standard user), `AUTH_INITIAL_PASSWORD`, `AUTH_API_KEY_SECRET`, `AUTH_MACHINE_ID_SALT`, `AUTH_COOKIE_SECURE` (false), `AUTH_REFUSE_DEFAULT_PASSWORD` (false), `AUTH_SSO_ADMIN` (empty: nobody is admin through SSO; exact addresses or `@domain`), `AUTH_MAX_USERS` (200; the standard-user cap, 1 to 100000, falls back), `AUTH_SESSION_TTL` (24h; how long a dashboard sign-in lasts, 5m to 720h, a Go duration, falls back), `AUTH_CAPTCHA_PROVIDER` (empty: no challenge; `turnstile` or `recaptcha`), `AUTH_CAPTCHA_SITE_KEY` and `AUTH_CAPTCHA_SECRET` (required with a provider, at most 256 printable characters; a provider without both fails the start). `JWT_SECRET` shorter than 32 characters fails the start |
| Database | `DB_CONNECTION` (`sqlite` by default, or `postgres`), `DB_DATABASE` (the SQLite file, empty: `DATA_DIR/db/data.sqlite`; the PostgreSQL database), `DB_HOST`, `DB_PORT`, `DB_USERNAME`, `DB_PASSWORD`, `DB_SCHEMA` (`public`), `DB_SSLMODE` (`require`; PostgreSQL only), `DB_ENCRYPTION_SECRET` (required) |
| Analytics | `DB_DATABASE_ANALYTICS` (empty: `DATA_DIR/db/analytics.sqlite`, or the schema `rllmx_analytics` on PostgreSQL), `ANALYTICS_RETENTION_DAYS` (90, 1 to 36500, falls back) |
| Scheduler | `SCHEDULED_ENABLED` (true; false registers no periodic job, the start-up pass still runs), `SCHEDULED_CRON_HOUSEKEEPING` (`0 2 * * *`; times the statistics pass on both SQLite files and the conditional vacuum, a full vacuum blocking writers while it runs), `SCHEDULED_CRON_ANALYTICS_RETENTION` (`0 3 * * *`), `SCHEDULED_CRON_AGENT_VERSION` (`0 */6 * * *`; the agent CLI versions are read from npm and the Edge user agent from Microsoft's Stable feed), `SCHEDULED_AGENT_VERSIONS` (true; false registers no lookup and leaves every fingerprint and the Edge user agent at their build values). `SCHEDULED_CRON_VACUUM` is retired: it is still accepted so an existing file starts, and reported at start as no longer used. Each cron takes the facade's own parser options, so `@every 2h`, a six-field expression and a `CRON_TZ=` prefix are accepted; anything else falls back to the default with a notice. Times are the server's local zone (`app.timezone` is `carbon.Local`; `TZ` names it), and stored timestamps are written in that zone with its offset |
| Cache | `REDIS_HOST`, `REDIS_PORT`, `REDIS_USERNAME`, `REDIS_PASSWORD`, `REDIS_DB` (empty `REDIS_HOST`: the memory store only); `REDIS_TLS` (false), `REDIS_TLS_CA_FILE`, `REDIS_TLS_SERVER_NAME`, `REDIS_TLS_CERT_FILE` and `REDIS_TLS_KEY_FILE` (design doc 20): an unreadable `REDIS_TLS` or a bad file stops the start, and the message never repeats a value |
| Response cache | `CACHE_RESPONSE_MAX_ENTRIES` (1000, 1 to 100000), `CACHE_RESPONSE_MAX_MB` (64, 1 to 4096), both falling back: the in-process bound; ignored when `REDIS_HOST` is set |
| Logging | `LOG_CHANNEL` (`single`; `daily` or `stack` also), `LOG_OUTPUT` (`both`; also `file` or `stdout`), `LOG_LEVEL` (info). The file, the formatter (`text` or `json`) and the retention days are keys of the channel in `config/logging.go` (`storage/logs/rllmx.log`), not variables. `stdout` writes the same line the file would carry to the standard output, behind the same redactor; an unknown `LOG_OUTPUT` falls back to both, an unknown `LOG_LEVEL` to info (the framework would read it as debug, the loudest setting) |
| Streams | `STREAM_STALL_TIMEOUT` (360s, 5s to 1h), `STREAM_FIRST_CHUNK_TIMEOUT` (200s, 5s to 1h), `STREAM_USAGE_WAIT` (3s, 100ms to 30s; how long a finished turn waits for a late usage report), `STREAM_KEEPALIVE` (15s, 0 to 5m; silence on an open SSE answer before a comment line, 0 off), all read and all falling back; `STREAM_EMPTY_PEEK_DEADLINE` (45s, 1s to 10m; how long a combo member's answer is held before it carries content, so a failure before that point can still be answered elsewhere) |
| Upstream | `UPSTREAM_CONNECT_TIMEOUT` (60s, 1s to 10m), `UPSTREAM_ALLOW_PRIVATE` (empty: public targets only; host names, addresses or CIDRs; link-local and the cloud metadata addresses are refused even when listed), `UPSTREAM_TLS_CURVE` (`x25519` offers only that group, `default` offers the standard list; anything else keeps `x25519`, the stricter set, with a notice), `UPSTREAM_HTTP3` (`true` uses HTTP/3 for a host that advertised it in `Alt-Svc` and answers over HTTP/2 when the attempt fails; `false` forces HTTP/2; anything else keeps `true` with a notice), `UPSTREAM_CLAUDE_CLI_VERSION` (empty: the latest published Claude Code, read from npm every six hours, never below the build's floor; a value is `x.y.z` and turns the lookup off; anything else turns the lookup off with a notice), `UPSTREAM_KIRO_CREATE_RESPONSE` (`auto`: Kiro's Responses transport answers only after the IDE transport's enrolment rate-limit; `always`; `off`; anything else keeps `auto` with a notice), and the outbound pace `UPSTREAM_RATE_LIMIT_RPM` (60; `0` off), `UPSTREAM_RATE_LIMIT_BURST` (10, at least 1) and `UPSTREAM_RATE_LIMIT_MAX_WAIT` (30s, `0` unbounded), built | `UPSTREAM_MINIMAX_SIGN_SECRET` (empty: the key MiniMax Code signs its account calls with) |
| OAuth login | `OAUTH_CALLBACK_HOST` (127.0.0.1): an IP address, the bind address of the fixed-port login listener |
| OAuth refresh | `OAUTH_BACKGROUND_REFRESH` (true) and `OAUTH_REFRESH_DELAY` (1500ms, 0s to 1m, pause between accounts), built. `OAUTH_REFRESH_GOOGLE_DELAY` (12s, 0s to 1m, the pause after an account of a provider that sets `slowRefresh`, plus 0 to 4 s of jitter), built |
| Media | `MEDIA_VIDEO_TIMEOUT` (120s, 5s to 10m; one video create or poll), built. `MEDIA_SEARXNG_URL` (empty; an http or https address with a host), built |
| Token savers | `SAVER_HEADROOM_URL` (empty; the settings row's `headroomUrl` wins, which is empty until set, then this value, then `http://localhost:8787`) |
| Catalog | `CATALOG_SYNC` (false; `true` refreshes every 24 hours, and a file already in `DATA_DIR` is loaded either way), built |
| Tracing | `TRACE_ENABLED` (false; anything but `true` or `false` stops the start), `TRACE_ENDPOINT` (required when on; https, or http for this machine only), `TRACE_HEADERS` (a secret), `TRACE_SAMPLE_RATIO` (0.1, 0 to 1, falling back), `TRACE_SERVICE_NAME` (`rllmx`), `TRACE_PROPAGATE_UPSTREAM` (false); read only when enabled; `docs/TRACING.md` |
| Metrics | `METRICS_TOKEN` (empty; at least 32 characters), `METRICS_USERNAME` and `METRICS_PASSWORD` (empty; both or neither, password at least 16 characters, no colon in the name). With none set the scrape route is not registered; refused attempts count toward the sign-in limiter (`docs/METRICS.md`), built |

| OAuth clients | `OAUTH_CLIENT_ID_<PROVIDER>` for antigravity, claude, codex, github, google, kimi, kimi_coding, minimax_code, muse, nous, trae, windsurf, xai; `OAUTH_CLIENT_SECRET_<PROVIDER>` only for antigravity, google, trae. Default empty, which disables that provider's login; `.env.example` carries working values. `google` serves Gemini and Gemini CLI, `minimax_code` both MiniMax Code regions, `xai` xAI and Grok CLI. Built: `OAUTH_CLIENT_ID_CLAUDE` and `OAUTH_CLIENT_ID_CODEX` (at most 256 characters, no spaces or control characters); adds `OAUTH_CLIENT_ID_GITHUB`; adds `OAUTH_CLIENT_ID_GOOGLE`, `OAUTH_CLIENT_SECRET_GOOGLE` (Gemini CLI), `OAUTH_CLIENT_ID_ANTIGRAVITY` and `OAUTH_CLIENT_SECRET_ANTIGRAVITY`; adds `OAUTH_CLIENT_ID_MINIMAX_CODE` (both MiniMax Code sites; CodeBuddy and GLM need none); adds `OAUTH_CLIENT_ID_KIMI`, `OAUTH_CLIENT_ID_MUSE`, `OAUTH_CLIENT_ID_NOUS` and `OAUTH_CLIENT_ID_XAI` (the Grok CLI login reads the xAI one; Kilo Code needs none). iflow is not built (D279), so it has no variable |
| Provider overrides | `PROVIDER_AZURE_ENDPOINT`, `..._AZURE_DEPLOYMENT`, `..._AZURE_API_VERSION`, `..._AZURE_ORGANIZATION`, `..._MIMO_PLATFORM_URL`, `..._COMMANDCODE_BASE_URL`, deferred: the registry data carries each address today (doc 22) |

### Not Read

- `REQUIRE_API_KEY` appears in the reference's example file but no code reads it. The `requireApiKey` setting is the control.
- `ENABLE_REQUEST_LOGS` and `OBSERVABILITY_*` have no replacement: usage is always recorded and holds metadata only (design doc 16). The scrape's own credentials are `METRICS_*` (`docs/METRICS.md`).
- Dropped with their feature: `NODE_ENV`, `NEXT_*`, cloud URLs, tunnel, MITM, proxy, updater, browser-pool and Devin variables. The `HTTP_PROXY` family is ignored.

### Settings Row

Everything the dashboard edits lives in `settings.data` with the reference's defaults. Keys this version does not use are kept. The defaults list is in `this design doc, Settings Keys`.

Two pages write the same allow list: `/dashboard/endpoint` (key guard, response cache) and, from 4.3, `/dashboard/settings` (login, single sign-on, routing), `/dashboard/token-saver`, `/dashboard/users` (accounts, not settings) and the skills and auto-plan cards. Every write goes through the same `PATCH /api/settings` validation, so no page can store a key another page refuses.

---

## Parity: Settings Keys

Defaults from the reference `DEFAULT_SETTINGS`; every key read and written back. **honored**: acting step built; **stored**: round trip only.

The status column is the v1 target, not the build state: behavior lands later. Until then the store reads and writes the key back; nothing acts on it.

| Keys | Status |
|---|---|
| `requireLogin`, `requireApiKey`, `authMode`, `ssoType`, `oidc*`, `saml*`, `password` | honored |
| `stickyRoundRobinLimit`, `providerStrategies`, `fallbackStrategy` | honored: each `providerStrategies[name]` is the bare strategy word or an object holding `fallbackStrategy` and `stickyRoundRobinLimit` (1-100); the word is `fill-first` or `round-robin`; an entry's other keys are kept as written |
| `routingEnabled` | honored: the master switch for the global strategies, default true. Off, `fallbackStrategy`, `stickyRoundRobinLimit`, `comboStrategy` and `comboStickyRoundRobinLimit` are ignored while `providerStrategies` and `comboStrategies` still act; a provider with no entry runs fill-first and a combo with no entry runs fallback. The write of one of those four keys is refused with a 409 while the switch is off (D490) |
| `comboStrategy`, `comboStickyRoundRobinLimit`, `comboStrategies` | honored: the combo routing reads them through the same 5 s settings cache (`design doc 4`). A `comboStrategies[name]` entry carries `fallbackStrategy`, and for a smart or fusion combo `smartPolicy`, `sessionSticky`, `confidenceThreshold`, `routerModel`, `judgeModel` and `fusionTuning` (`minPanel`, `stragglerGraceMs`, `panelHardTimeoutMs`); none of those has a top-level form |
| `capacityAdapter` | honored: a pool per capability (`vision`, `audioInput`, plus `pdf` and `videoInput`), with its enabled and round-robin switches and its ordered models, prepended when no declared member meets the need (`design doc 3`) |
| `providerThinking` | honored: `{<provider>: {mode}}` with `mode` one of `none minimal low medium high xhigh max`, read by the pipeline for each destination (design doc 7, D472); written only by `PUT /api/providers/{id}/thinking`, so the generic settings write refuses it |
| `strictTranslationEnabled` | honored: refuse a request whose content the destination cannot carry instead of dropping it (design doc 07, Fidelity); default false; the importer copies it by its `Enabled` suffix |
| `autoSwitchEnabled`, `autoSwitchRules` | honored: the Model Auto-Switcher, rules of `{model, target, limit}` (design doc 11, D473); not in the reference, so never imported |
| `quotaVisibility` | stored; the quota page reads it (`design doc 18`) |
| `providerOverrides` | honored: read and written by the override routes; applied to an upstream call by the executors |
| `rtkEnabled`, `headroomEnabled`, `headroomUrl`, `headroomCompressUserMessages`, `headroomTimeoutMs`, `cavemanEnabled`, `cavemanLevel`, `cavemanRoutingMode`, `ponytailEnabled`, `ponytailLevel`, `ponytailRoutingMode`, `customPromptEnabled`, `customPrompt` | honored |
| `claudeAutoPing`, `codexAutoPing` | honored: the auto-ping runner reads them each minute and warms one short window per reset (`design doc 16`) |
| `responseCache` | honored (`{enabled, ttlSeconds, maxEntryKb, semantic: {enabled, embeddingModel, threshold}}`, default off with the semantic layer on when it is on; D24, D148, D461); written by the settings API |
| `ccFilterNaming` | honored (answers the Claude CLI topic-naming probe locally; absent = off; dashboard toggle with the settings API) |
| `autoPlanEnabled`, `autoPlanMode` (`auto`/`manual`), `autoPlanComboId`, `autoCodeComboId` (128 bytes), `autoPlanComplexityThreshold` (1-10), `autoPlanSmartClassify`, `autoPlanMaxTokens` (200-4000), `autoPlanTimeoutMs` (1000-60000), `autoPlanShowInResponse` (extended) | honored: the auto plan hook reads them (design doc 11); PATCH validates each against its bound, and an unknown combo id falls back to the automatic pick rather than a 400 |
| `<skillId>Enabled`, `<skillId>RoutingMode`, `ecc_auto_skill_router*` (extended) | honored; the per-skill keys are accepted for the manifest's id alphabet by the settings API |
| `skillSources` | honored: the https allowlist a `skills:sync` clone or `/api/skills/sync` may use; empty refuses every clone, and the official catalog the dashboard's button names is always allowed |
| `globalSkillsEnabled` | honored: false stops every skill and every rule hook, and leaves the response-cache key empty (`design doc 11`, D433) |
| `<skillId>_<field>`, or the field's `legacy_key` | a skill's `config_schema` value; PATCH checks it against that field's type, options and range (design doc 11) |
| `enableObservability`, `observabilityMaxRecords`, `observabilityBatchSize`, `observabilityFlushIntervalMs`, `observabilityMaxJsonSize` | stored (usage always recorded, metadata only) |
| `outboundProxyEnabled`, `outboundProxyUrl`, `outboundNoProxy` | out (no default, never read; a value in an imported row is kept as stored and skipped by `db:import-config`) |
| `headroomAutoStart`, `headroomCodeAware`, `headroomKompress`, `hermesServiceAutoStart` (extended), `pxpipe*` | stored |
| `tunnelEnabled`, `tunnelUrl`, `tunnelProvider`, `tailscaleEnabled`, `tailscaleUrl`, `tunnelDashboardAccess`, `mitmEnabled`, `mitmRouterBaseUrl`, `dnsToolEnabled`, `cloudEnabled` | stored |
| `tokenSaverEnabled`, `tokenSaverBudget` (extended) | stored and imported, no behavior (trim dropped, D9) |

---

## Parity: Environment Variables
### 1. Renamed

| 9router variable | Router-LLM variable | Note |
|---|---|---|
| `PORT` | `APP_PORT` | Goravel name |
| `HOSTNAME` | `APP_HOST` | Goravel name |
| `DATA_DIR` | `DATA_DIR` | as is; default `storage/app`, not `~/.9router` |
| `JWT_SECRET` | `JWT_SECRET` | as is (also the Goravel name); same value keeps existing sessions valid |
| `INITIAL_PASSWORD` | `AUTH_INITIAL_PASSWORD` | |
| `API_KEY_SECRET` | `AUTH_API_KEY_SECRET` | must equal the 9router value for existing keys to validate |
| `MACHINE_ID_SALT` | `AUTH_MACHINE_ID_SALT` | must equal the 9router value |
| `AUTH_COOKIE_SECURE` | `AUTH_COOKIE_SECURE` | as is |
| `STRICT_PRODUCTION_GUARD` (extended) | `AUTH_REFUSE_DEFAULT_PASSWORD` | name says what `true` does |
| `LOG_LEVEL` | `LOG_LEVEL` | as is |

| `STREAM_STALL_TIMEOUT_MS` | `STREAM_STALL_TIMEOUT` | Go duration (`360s`), not milliseconds |
| `STREAM_FIRST_CHUNK_TIMEOUT_MS` | `STREAM_FIRST_CHUNK_TIMEOUT` | duration |
| `EMPTY_PEEK_DEADLINE_MS` | `STREAM_EMPTY_PEEK_DEADLINE` | built |
| `FETCH_CONNECT_TIMEOUT_MS` | `UPSTREAM_CONNECT_TIMEOUT` | duration |
| `NINEROUTER_KIRO_CREATE_RESPONSE`, `KIRO_CREATE_RESPONSE` | `UPSTREAM_KIRO_CREATE_RESPONSE` | same three values; the group names the outbound transport it changes, and a bad value keeps `auto` with a notice (D444) |
| `NINEROUTER_TLS_ECDH_CURVE` | `UPSTREAM_TLS_CURVE` | same intent; this program's own name and only two values |
| `CLAUDE_CLI_VERSION` | `UPSTREAM_CLAUDE_CLI_VERSION` | same intent; the group names the outbound identity it changes |
| `FETCH_KEEPALIVE_TIMEOUT_MS` | — | not read: the Go pool's idle timeout is fixed and a dropped socket costs one replay |
| `FETCH_FRESH_RETRY` | — | not read: the replay has no kill switch |
| `VIDEO_FETCH_TIMEOUT_MS` | `MEDIA_VIDEO_TIMEOUT` | duration; built |
| `DISABLE_BACKGROUND_TOKEN_REFRESH` | `OAUTH_BACKGROUND_REFRESH` | polarity inverted: `true` enables, default `true` |
| `BG_REFRESH_DELAY_MS` | `OAUTH_REFRESH_DELAY` | duration; pause between two accounts in a background pass (not a start delay; the first pass always waits 10 s) |
| `BG_REFRESH_GOOGLE_DELAY_MS` | `OAUTH_REFRESH_GOOGLE_DELAY` | duration |
| (browser-built redirect) | `OAUTH_CALLBACK_HOST` | new: fixed-port login listener bind address (default `127.0.0.1`; `0.0.0.0` in a container) |
| `SEARXNG_URL` | `MEDIA_SEARXNG_URL` | built |
| `HEADROOM_URL` | `SAVER_HEADROOM_URL` | done |
| `MODEL_CATALOG_SYNC` (`off` disables) | `CATALOG_SYNC` | boolean: our default is `false`; `true` starts the timer; built |
| `AZURE_ENDPOINT`, `AZURE_DEPLOYMENT`, `AZURE_API_VERSION`, `AZURE_ORGANIZATION` | `PROVIDER_AZURE_*` | deferred (doc 22) |
| `KIMI_OAUTH_CLIENT_ID`, `KIMI_CODING_OAUTH_CLIENT_ID` | `OAUTH_CLIENT_ID_KIMI`, `OAUTH_CLIENT_ID_KIMI_CODING` | |
| `MIMO_PLATFORM_URL`, `COMMAND_CODE_API_BASE_URL` | `PROVIDER_MIMO_PLATFORM_URL`, `PROVIDER_COMMANDCODE_BASE_URL` | deferred (doc 22) |
| OAuth client ids and secrets hardcoded in `open-sse/providers/registry/*.js`, `shared.js`, `services/nous.js` | `OAUTH_CLIENT_ID_<PROVIDER>` and `OAUTH_CLIENT_SECRET_<PROVIDER>` (16 variables read, listed in `.env.example`) | diverged: configuration, not code |

---
### 2. Not Read

| 9router variable | Status |
|---|---|
| `ENABLE_REQUEST_LOGS`, `OBSERVABILITY_*` | out (usage always recorded, metadata only) |
| `HTTP_PROXY`, `HTTPS_PROXY`, `ALL_PROXY`, `NO_PROXY` (and lowercase) | deferred (transports built with no proxy) |
| `NINE_ROUTER_PASSWORD`, `NINE_ROUTER_API_KEY` | out (no remote CLI mode) |
| `STRICT_SSL` | out (TLS always verified) |
| `REQUIRE_API_KEY` | out (the reference never reads it) |
| `NODE_ENV`, `NEXT_*`, `BASE_URL`, `CLOUD_URL`, `INSTANCE_NAME` | out |
| `TUNNEL_*`, `CLOUDFLARED_PROTOCOL`, `MITM_*`, `DEBUG_MITM`, `UPDATER_*`, `TRAY_MODE`, `NINEROUTER_*`, `NINE_ROUTER_PROXY_*` internals, `DEVIN_*`, `CLI_DEVIN_*`, `OBSCURA_*`, `NINEROUTER_BROWSER_POOL`, `MINIMAX_DESKTOP_DATA_DIR`, `APP_BUILD_MD5` | out |

---
### 3. New Variables

No reference counterpart: `HTTP_SERVER_READ_HEADER_TIMEOUT`, `HTTP_SERVER_IDLE_TIMEOUT`, `HTTP_SERVER_SHUTDOWN_GRACE`, `SERVER_MAX_BODY_MB`, `SERVER_TRUST_LOOPBACK`, `SERVER_TRUSTED_PROXIES`, `AUTH_ADMIN_USERNAME`, `AUTH_SSO_ADMIN`, `AUTH_MAX_USERS`, `AUTH_SESSION_TTL`, `AUTH_CAPTCHA_PROVIDER`, `AUTH_CAPTCHA_SITE_KEY`, `AUTH_CAPTCHA_SECRET`, `METRICS_TOKEN`, `METRICS_USERNAME`, `METRICS_PASSWORD`, `UPSTREAM_ALLOW_PRIVATE`, `DB_CONNECTION`, `DB_DATABASE`, `DB_HOST`, `DB_PORT`, `DB_USERNAME`, `DB_PASSWORD`, `DB_SCHEMA`, `DB_ENCRYPTION_SECRET`, `LOG_CHANNEL`, `LOG_OUTPUT`, `REDIS_HOST`, `REDIS_PORT`, `REDIS_PASSWORD`, `REDIS_DB`, `DB_DATABASE_ANALYTICS`, `DB_SSLMODE`, `ANALYTICS_RETENTION_DAYS`. Framework-owned `APP_KEY` (32 characters) and `APP_URL` (public gateway address, for OIDC and SAML) as Goravel defines them; `APP_NAME`, `APP_ENV`, `APP_DEBUG` too, no product meaning.

---

## Divergences

Deliberate differences from the references in this area. Numbers are stable and cited from other docs.

| # | What we do differently | Why it is better |
|---|---|---|
| 26 | Goravel config loader via `config/*.go`; `config.Boot` checks size cap, BOM, unknown names first; never quotes a value; `$` needs single quotes | Predictable format |
| 194 | Goravel-owned names as framework defines them (`APP_*`, `JWT_SECRET`); every other variable `<GROUP>_<NAME>`, no prefix (`AUTH_API_KEY_SECRET`, `AUTH_MACHINE_ID_SALT`, `HTTP_SERVER_*`). `JWT_SECRET` keeps its name; values of `API_KEY_SECRET`, `MACHINE_ID_SALT` copy over unchanged | One naming contract, group-owned unknown-name check, framework names. Risk: shared host may carry another program's `DB_*`/`LOG_*`, so only `.env` entries scanned |
| 201 | Retired: logging is the `Log` facade with its redacting channel | Recorded so the number stays citable (framework choice) |
| 6, 10, 105 | Not read, implemented, adopted; settings keys kept and imported | Dead or unsafe (scope cut) |
| 28 | All log output through one redactor, and the Console Log is a second reader behind it, so the ring only ever holds scrubbed text **(built)** | Errors, headers can carry tokens |
| 33 | All `<GROUP>_<NAME>`, Go durations; old names not read | One contract; operators rename (design doc 17) (trade-off) |

---

## Findings

One row per lesson; the decision is what the code does because of it.

| Finding | Decision |
|---|---|
| Viper treats a set-but-empty value as unset, so a default applies where an operator may expect an empty string. | Documented behavior; operators set an explicit value. |
| The framework exposes no key list for `.env`. | `config.Boot` reads the file with `subosito/gotenv` for names, the size cap and the BOM check. |
| 4.42: a typo in `AUTH_CAPTCHA_PROVIDER` ended in `panic: providers: rllmx.http is not bound: settings: AUTH_CAPTCHA_PROVIDER: must be one of turnstile, recaptcha` and a stack trace, because the gate checked only the server, cache, logging, secret, upstream and connection groups: the rest were validated inside the providers that build them, after the framework had started. | `check` reads every group, so a bad value stops the start with the settings error alone, before any provider. `main` recovers a start-up panic and prints it in one line, keeping the stack only for a value that is not an error. |
| 4.42: `cfg.GetDuration`/`GetInt` turn a typo into `0`. For a range whose floor is `0` that is a legitimate value: `UPSTREAM_RATE_LIMIT_MAX_WAIT=soon` read as "wait forever", `UPSTREAM_RATE_LIMIT_RPM=abc` as "pacing off", and neither stopped the start. | The typed readers parse the raw text and tell "not set" from "unreadable", so a typo falls to the default and is reported. |
| 4.74: `CheckLogging` read the channel's already-cleaned level, so a `LOG_LEVEL` typo ran at info with no notice. | `config/logging.go` also keeps the value as written under `logging.level`, which `CheckLogging` reads. |
