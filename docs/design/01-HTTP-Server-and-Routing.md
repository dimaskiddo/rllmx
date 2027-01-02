# Design 01: HTTP Server & Routing (`internal/server/`)

**Status:** done

One listener on `APP_HOST` (default `127.0.0.1`; the container sets `0.0.0.0`) and `APP_PORT` (`20128`), through a provider runner around `Route`.

| Part | Lives in |
|---|---|
| Route tables and gin handlers | `internal/server/handler` (`Register`, `handler.Chat`, `handler.Keys`, …) |
| Guard, URL rewrite, locality check, trusted-proxy view, server runner, request id | `internal/server` |
| The global middleware stack | `internal/server/middleware` |
| Client API, dashboard JSON and embedded pages | built |

### Stack

| Part | Setting |
|---|---|
| Router | Gin v1.12.0 directly, pinned, built `-tags nomsgpack` (JSON goes through `internal/platform/codec`, which is `encoding/json`). One engine, built in `internal/providers/buildHTTP` in release mode, with the middleware stack installed there and every route declared through `Guard.Handle` |
| Trusted proxies | `SERVER_TRUSTED_PROXIES`, empty meaning loopback only. `internal/server/trust.go` reads it: `ClientAddr` is the caller address for logs and the login limiter, `SecureRequest` decides HSTS and the dashboard cookie's `Secure` flag. `X-Forwarded-For` and `X-Forwarded-Proto` count only from a peer on that list. Gin's `Request.Ip` trusts any `X-Forwarded-For` and is never an access decision |
| Server | A runner (`rllmx:http`) owns a stdlib `http.Server` whose handler wraps the gin engine with the URL rewrite: `ReadHeaderTimeout` (`HTTP_SERVER_READ_HEADER_TIMEOUT`, 10 s), `IdleTimeout` (`HTTP_SERVER_IDLE_TIMEOUT`, 120 s), headers capped at 64 KiB, **no** `ReadTimeout` or `WriteTimeout` (a stream runs for minutes), no timeout middleware (it would buffer and cut a stream). TLS when `SERVER_TLS_CERT_FILE` and `SERVER_TLS_KEY_FILE` are both set; no TLS version is enforced (TLS 1.3 negotiates the hybrid `X25519MLKEM768` group, TLS 1.2 still connects) |
| Unmatched requests | `engine.NoRoute(guard.Fallback())`: an unknown `/api` path is 401 anonymous, 404 authenticated; a known path under another method is 405 with `Allow` built from the guard's own route table, an anonymous caller seeing it only on a public path; an unknown client path is a 404 in the client's format |

### Middleware Order

Outermost first: path check and rewrite, body cap, recover, request id, access log, security headers, CORS, deadlines, body limit, cross-site guard, access guard (design doc 2), handler.

- The rewrite wraps the engine, because gin matches the path before any of its own middleware.
- The body cap sits in the net/http stage as well as `BodyLimit`, so a read past the cap fails at the socket.
- The rest are installed by `middleware.Stack(engine, ...)` in `internal/providers/buildHTTP`. The framework's timeout and CORS middleware are replaced by ours.

| Middleware | Behavior |
|---|---|
| `SecurityHeaders` | `X-Content-Type-Options: nosniff` everywhere; `Cache-Control: no-store` on `/api`; a page gets `Content-Security-Policy: default-src 'self'; base-uri 'none'; form-action 'self'; object-src 'none'; frame-ancestors 'none'` and `Referrer-Policy: no-referrer`; a page and `/api` get `Permissions-Policy` (every capability the dashboard does not use), `Cross-Origin-Opener-Policy: same-origin`, `Cross-Origin-Resource-Policy: same-origin` and `X-Frame-Options: DENY`. The client API gets none of the isolation headers (its CORS is open). HSTS once TLS reached this process or a trusted proxy said it did |
| `CORS` | Fixed policy, no config block: `/v1` and `/v1beta` get `*` origin and the expose list (see CORS), `/api` gets nothing, credentials are never allowed |
| `Deadlines` | Through `http.NewResponseController(stream.WriterOf(ctx))`, the only way past the driver's `*gin.BodyWriter`; set once at request start. `/api` read 30 s and write 60 s, except the latency feed, `providers/test-batch` and `providers/{id}/test-models` (no write deadline, they bound their own work). Client API: 10 min read deadline when the request has a body, no write deadline. The read deadline is lifted when the body ends (D440): a deadline still armed while the handler runs cancels the request's context. A handler never sets a read deadline after reading the body. A writer that cannot take a deadline is tolerated |
| `BodyLimit` | `SERVER_MAX_BODY_MB` for the client API (128; media uploads need it), 16 MiB elsewhere (covers an imported settings file). A declared length over the cap is refused 413 in the path's error format and before the handler runs; a body with no declared length stops at the cap on the first oversized read; a read timeout is 408. The cap is already on the body when it reaches the router, so this stage only answers the declared length early |
| `SameOrigin` | See Cross-Site Guard; every route is declared through `Guard.Handle` |

### Request Bodies and Validation

The cap is applied in `Server.handler`, before the router, because the driver's request accessor reads a JSON body whole when the first middleware touches it. Both stages ask one function, `BodyCap`.

The server sets the request's `ContentLength` to zero before the router, so the driver reads and parses nothing (it would otherwise read a JSON body once per middleware and handler, nine times on the client API); `BodyLimit` takes the announced length from the `Content-Length` header. Every body is left for its handler. For multipart, `parseUpload` streams the parts under `MaxAudioBytes` and its own field caps (the driver's parse would consume the body and spill to the system temp dir).

A dashboard write body is checked with the rules in `internal/rules`: the handler decodes, then `apphttp.Check` runs a rule table over the decoded value through go-playground/validator and answers 400 with the message the dashboard has always used, naming the field as the form does. Rules cover shape only: required, byte length (`max_bytes`), numeric range, enum membership, control characters (`printable`). A check that needs another package or a decision (a known provider, an existing owner, an address's structure, a quota's shape, a password's strength) stays where it is. `PATCH /api/settings` keeps its own per-key engine, whose keys include installed skills.

A rule string or body shape the engine cannot read is a handler defect: `Check` answers 500 and a test runs every rule table through the engine. A raw-JSON body field is cleared on the copy the rules read (the engine would box each byte). The rules and the validator are built once in `internal/rules`, not through the application builder, because a handler test runs a driver route without an application; the validator's embedded English messages are the fallback when no translator is bound.

### Routes

| Path | Purpose |
|---|---|
| `POST /v1/chat/completions` | OpenAI Chat. A body with `input[]` is still OpenAI |
| `POST /v1/messages`, `/v1/messages/count_tokens` | Anthropic Messages; the count is a local estimate |
| `POST /v1/responses`, `/v1/responses/compact` | OpenAI Responses and its compaction variant |
| `POST /v1beta/models/{model}:generateContent`, `:streamGenerateContent` | Gemini. `{model}` is one or two `/`-separated segments, each matching `^[A-Za-z0-9_.-]+$` and free of `..`, split at the last `:`. Any other action is 404 (D224) |
| `GET /v1/models`, `/v1/models/info?id=`, `/v1/models/{provider}/{model}`, `GET /v1beta/models` | The models the caller can call: connections, custom models and alias targets, minus disabled ones; a restricted key sees its own list. `/v1/models/*path` is a catch-all because the id holds a slash (D225, D226) |
| `POST /v1/api/chat` | Ollama chat |
| `POST /v1/embeddings`, `/v1/images/generations`, `/v1/audio/*`, `/v1/videos/*`, `/v1/search`, `/v1/web/fetch` | Media (design doc 13) |
| `POST /v1/systemone` | Smart router entry; not routed yet, as nace and v1m are deferred (design doc 8). The `/systemone` rewrite is in place |
| `/api/*` | Dashboard JSON API (design doc 18) |
| `GET /api/health` | Unauthenticated liveness |
| `GET /health` | Unauthenticated liveness for a probe outside the API prefix: `{"ok":true,"version","commit"}`, or `{"ok":true}` when `HTTP_HEALTH_BUILD_INFO` is off |
| `GET /api/init` | `{"initialized":true,"needsSetup":<no connection configured>}`. An unreadable count answers `needsSetup:false`, so a broken store never becomes a setup prompt |
| `GET /api/version` | `{"currentVersion","commit","latestVersion":null,"hasUpdate":false}`. No registry lookup: the updater is out (design doc 22) |
| `GET /metrics` | OpenMetrics text for a scraper, registered only when a `METRICS_*` credential is set; the handler checks it (doc 16, `docs/METRICS.md`) |
| `/`, `/dashboard/*`, `/login`, `/setup` | Static dashboard |

### Path Rules & Rewrites

Gin matches `URL.Path` without cleaning it, so the first stage refuses a non-canonical path with a 400 in the endpoint's error format: dot segments, `//`, a trailing slash, a backslash, control characters, and an encoded `/`, `.`, `\` or NUL in the raw form. A rewrite matches whole segments (`/codexfoo` is not `/codex`), runs once and clears `RawPath`, so the guard and the router read the same path.

| Rewrite | Why |
|---|---|
| `/v1/v1/*` to `/v1/*` | SDKs append `/v1/...` to a base URL that already ends in `/v1` |
| `/codex/*`, `/responses` to `/v1/responses` | Codex client paths |
| `/systemone` to `/v1/systemone` | Short alias |

Gin cannot express `{model}:generateContent`, so `POST /v1beta/models/*path` is a catch-all in `handler/routes.go` split at the last `:`. The five chat routes share `handler.Chat.Serve`; the format comes from the path alone (D190). `count_tokens` is answered by `handler.Chat.CountTokens` with no pipeline.

### Limits & Deadlines

Client bodies use `http.MaxBytesReader`; upstream error bodies are read up to 1 MiB. Deadlines go through `http.ResponseController` over `stream.WriterOf`. The SSE and NDJSON writers arm a 60 s deadline before each write and clear it after: a client that stopped reading is cut, a stream waiting on the model is not. The values are in the `Deadlines` and `BodyLimit` rows above.

### Streams

`internal/llm/stream/sse.go` and `internal/llm/stream/ndjson.go` are the only stream writers: `NewSSE` for every client, `NewNDJSON` for an Ollama client (divergence 219). They share one core (`sink`).
- It builds its `ResponseController` on the innermost writer. The framework's `ctx.Response.Writer` is a `*gin.BodyWriter` with no `Unwrap`, which hides Gin's flush error and copies every written byte into an in-memory buffer; `StreamWriter` wraps the same writer. A controller built on either never reports a departed client, and the buffer grows with the stream (a test fails when the unwrapping is removed). Stream handlers take the Gin context from `Context.Instance` (the Route has no `Instance`), write to `BodyWriter.ResponseWriter` (Gin's own writer, which has `Unwrap`), and never call `ctx.Response.Stream(...)`.
- Each event is flushed. The first error is remembered and fails every later call, so a caller stops spending upstream tokens.
- A panic after the response started re-panics `http.ErrAbortHandler`, so the client sees a broken stream.

### CORS

`/v1` and `/v1beta` send `Access-Control-Allow-Origin: *` and `Access-Control-Expose-Headers: X-Request-Id, Retry-After, X-Rllm-Cache, X-Rllm-Connection-Id, x-9router-connection-id, X-Usage-Prompt-Tokens, X-Usage-Completion-Tokens, X-Usage-Total-Tokens`, also on errors. `/api/*` sends no CORS headers.

| Item | Behavior |
|---|---|
| Preflight | An `OPTIONS` that names `Access-Control-Request-Method` is answered 204 **before** the guard (browsers send no credentials with it). Any other `OPTIONS` goes through the guard |
| Allow-Headers | Echoes the requested names after a character check (`*` does not cover `Authorization`); a list with any other character is replaced by the fixed default list |
| Max-Age | 86400. Credentials are never allowed |

### Cross-Site Guard

A `POST`/`PUT`/`PATCH`/`DELETE` under `/api` is refused 403 unless the origin matches.

- Accepted: `Sec-Fetch-Site` of `same-origin` or `none`, or no `Sec-Fetch-Site` with `Origin` equal to `Host`, or no headers at all (a script, not a browser).
- Refused: `same-site` (another port of this machine is same-site), and repeated headers are never trusted.
- The client API is not covered (a browser app calls it cross-origin by design).
- The exemption list is exact paths and holds only `/api/auth/saml/acs` (design doc 2).

### Shutdown

```mermaid
sequenceDiagram
    participant OS as Signal
    participant App as bootstrap.App
    participant Srv as http.Server
    participant Bg as scheduler
    participant W as Usage writer
    participant DB as Stores, cache, lock, log

    OS->>App: SIGINT or SIGTERM (application context cancelled)
    App->>Srv: http.Server.Shutdown, stop accepting, grace HTTP_SERVER_SHUTDOWN_GRACE (30s)
    App->>Srv: Close remaining, wait up to 5s for handlers
    App->>Bg: stop the scheduler and the background passes
    App->>W: close, flush queued rows
    App->>DB: close analytics, main, cache, release lock, close log
    Note over App: Shutdown returns only after the last runner (reverse start order: listener first, data last)
```

A second signal exits at once with code 1. Runners shut down in reverse start order; the shared cache's connections are released after everything that reads it. A background runner's shutdown waits for its own run to return (5 s at most), and the scheduler waits for a job still running (10 s at most), so the stores are not closed under work that is writing. Divergence 30 lists what the reference does instead.

### No Remote Stop

There is no `/api/shutdown` and no update route. Anonymous callers get 401 for any unknown `/api` path, so the absence is not an oracle.

### Framework Choices

None of this changes behavior toward a client, so none is a divergence (`DIVERGENCES.md` compares behavior only).

| Area | Choice | Cost or risk |
|---|---|---|
| HTTP server | A stdlib `http.Server` owned by the `rllmx:http` runner: header and idle timeouts, TLS when both certificate files are set, a bounded drain, and a second signal that exits at once | The process owns listen, TLS and shutdown; the stream writer bounds each write |
| Router | gin v1.12.0 directly, built with `-tags nomsgpack`, one engine in `internal/providers`, trailing-slash and fixed-path redirects off | A redirect cannot skip the request id, the security headers or the guard |
| Scheduler | `robfig/cron/v3` with `SkipIfStillRunning` wrapping `Recover`, a redacting logger, and a stop that waits for a running job | A panicking job is logged and the schedule continues |
| Database | `database/sql` with `sqlx` scanning, `modernc.org/sqlite` and `jackc/pgx`; no ORM and no query builder | Every statement, the dialect rebinding and each additive migration are ours to write and test |
| Configuration | The environment through `internal/platform/settings`, `.env` through `godotenv`, the default stated at the read | A new variable needs its read, its example entry and its operator row in the same change |
| Cache | `go-redis/v9` for the shared store and an in-process store behind `internal/platform/cache`, failing open | The two stores must keep the same semantics, which tests pin |
| Logging | `log/slog` through the redacting channel, with the in-memory logbook the dashboard reads and streams | The file channels have no size-based rotation or compression |
| CLI | `spf13/cobra` and `pflag`, one file per command, the logic in `internal/command` | A command that does not need the server must avoid building it |
| Dashboard | Static HTML, ES modules and the vendored libraries embedded in the binary, with no bundler, build step or runtime CDN | The page policy forbids inline and evaluated code, so Alpine runs as its CSP build |

## Parity: Server, Guard and Routes

| Item | Package | Status |
|---|---|---|
| Request guard (ref `src/dashboardGuard.js`: public, protected, always protected, local only) | `internal/server` (policy, locality, fallback), `internal/server/middleware`, `internal/server/handler` (route table) | done |
| Graceful shutdown, server timeouts, SSE writer, start (`rllmx`), `rllmx health` (ref `custom-server.js`) | `internal/server` (server runner), `internal/providers`, `internal/llm/stream`, `internal/command` | partial (the store-closing runners are `internal/store/data`'s, which are built, but the sequence is only proven once the server is exercised live; D30, D48) |
| `/api/health` | `internal/server/handler` | unverified |
| `/api/init`, `/api/version` | `internal/server/handler` | done. `version` answers the build and never contacts a package registry |
| `/api/version/update`, `/api/version/shutdown`, `/api/shutdown` | none | out (no route; signal stop) |

---

## Remaining work

None. The guard, server, middleware stack, routes (`/v1`, `/v1beta`, `/api/*`) and data-runner shutdown order are built; the dashboard pages are `design doc 18`.

---

## Divergences

Numbers are stable and cited from other docs.

| # | What we do differently | Why it is better |
|---|---|---|
| 30 | Header and idle timeouts (`HTTP_SERVER_READ_HEADER_TIMEOUT`, `HTTP_SERVER_IDLE_TIMEOUT`), no write timeout on streams, bounded graceful drain (`HTTP_SERVER_SHUTDOWN_GRACE`) (reference: `server.js`) | Slow clients, exits stop hurting |
| 196 | Retired: scheduling uses the `Schedule` facade, a framework choice, not client behavior | Recorded so the number stays citable (framework choice) |
| 197 | Retired: the HTTP server, its timeouts and the Gin options come from the framework | Recorded so the number stays citable (framework choice) |
| 46, 47 | Rewrite first, non-canonical paths refused; preflight echoes requested names after character check | One path for guard and router; browsers can send `Authorization` |
| 224 | The Gemini model is one or two plain segments (`gemini-2.5-pro` or `provider/model`) split at the last colon; `countTokens`, `embedContent` and any other action are 404; the whole Gemini body is read, not only text parts. The reference runs every action as generate with the suffix left in the model name and keeps text parts only | A crafted segment cannot change the upstream path, and a wrong action fails loudly. Tools, images and function calls survive |
| 203 | Security headers on every response: `nosniff` everywhere, `no-store` on `/api`, CSP and `Referrer-Policy` on pages, HSTS once TLS reached this process or a trusted proxy said it did | The reference sets none; a dashboard behind a reverse proxy or on a LAN address would be framable and cacheable (the rest are 328) |
| 204 | `Access-Control-Expose-Headers: X-Request-Id, Retry-After, X-Rllm-Cache` and `Max-Age: 86400` | A browser client can read the request id, the backoff delay and whether the response cache answered; a preflight is not repeated on every call. Reference exposes nothing and caches no preflight |
| 205 | One body cap before the handler, 413 in the endpoint's error format, and a streaming stop for a body with no declared length | Reference bounds only the Next rewrite buffer, so a direct route has no cap at all |
| 206 | `/api/version` answers the build and never contacts a package registry | The reference's public route calls npm on every cold start |
| 327 | An answer worth it leaves compressed with gzip or Brotli, as the client's weights ask: JSON, XML, text, JavaScript, SVG, 1 KiB or larger, never a stream, audio, video or a raster image, never on a response that already carries an encoding, and never on `/api/oauth/*`, `/api/auth/*` or `/api/providers/*`. On equal weights Brotli wins. `HTTP_COMPRESSION` turns it off. The reference sends every answer uncompressed | A model list, a JSON completion and a base64 image are a quarter to a tenth of their size on the wire; an encoded answer is left alone, so a compressing proxy is unharmed |
| 328 | The headers 203 lists beyond CSP and `nosniff`: `Permissions-Policy`, cross-origin isolation on a page and `/api`, `X-Frame-Options` and a tighter page policy. The reference sets none | A dashboard behind a reverse proxy is reachable from another origin, and no part of it wants a camera, a frame or a foreign form target |
| 329 | `HTTP_H2C` lets the plain listener speak HTTP/2; `HTTP_SERVER_IDLE_TIMEOUT` and the header cap are the ones 30 names. HTTP/2 over TLS is Go's own default, and the floor stays TLS 1.2 so an older peer connects, with TLS 1.3 and its hybrid key exchange used whenever both sides offer it | A proxy can multiplex streams; the floor does not depend on a future Go default |
| 351 | The Console Log is a second reader behind the redactor: 200 scrubbed, level-tagged entries, bounded per line, served only to a dashboard session, and streamed by polling the ring rather than by attaching a listener **(built)** | The reference intercepts stdout and serves raw, unredacted lines to anyone while `requireLogin` is off, then leaks a listener per stream and copies the buffer out by reference |
| 440 | A request that carries no body gets no read deadline, and one that does has it lifted when its body ends. The reference has no read deadline at all. **(built)** | A read deadline still armed while a handler runs fails Go's hangup watch and cancels the request's context (a poll that outlived it had its database read cancelled, with the upstream call it fed) |

---

## Findings

| Finding | Decision |
|---|---|
| A package named `http` collided with `net/http` (aliases `nethttp`, `apphttp`, a third package for the route table). | The guard and the runner are `internal/server`; handlers and route table `internal/server/handler`; middleware `internal/server/middleware`. |
| Middleware structs with a `Signature` only a test read and a `Handle` method, installed through an interface. | Each is a constructor returning `gin.HandlerFunc`; a test counts the nine the stack installs. |
| Imports in four or five blocks, in no fixed order. | Three groups (standard library, module, our own); a test fails a file that breaks the order or aliases an import that needs no alias. |
| The framework log driver read and decoded every JSON body once per middleware and handler. | Bodies are left for their handler and the gin engine is built directly; the driver is gone. |
| gin's `HandleMethodNotAllowed` sets `Allow` before any middleware runs, so a caller the guard refuses would read it. | It stays off; `Fallback` answers 405 from the guard's route table, split once when each route is declared. |
| The driver's `http.Server` sets no header or idle timeout. | A runner owns the server. |
| `ctx.Response.Writer` is the driver's `*gin.BodyWriter`, which has no `Unwrap`. | `http.NewResponseController` silently sets nothing; every deadline goes through `stream.Writer`. |
| Only `SERVER_MAX_BODY_MB` is configurable, and it describes the client API. | The `/api` body cap is a constant of 16 MiB. |
| The CORS policy is fixed, so six knobs were read by nothing. | `config/cors.go` was deleted. |
| A stream's sink flushes through the innermost writer, which steps past the compression wrapper, so net/http sent the status line twice and held each small frame until 1 KiB. | The status is decided and sent at header time for an answer that can never be encoded, and a flush switches to pass-through with no length. |
| The framework query logger writes the statement with every bound value inlined. | A message with the query logger's prefix (`[n ms] [rows:…]`, `[SLOW]` included) has every single-quoted literal replaced before any sink; table and column names, timing and error text stay. |
| The driver's request accessor reads a JSON body whole (`io.ReadAll`), so `BodyLimit`, `Deadlines` and the guard ran after the memory was spent. | The cap is on the body in `Server.handler`; `BodyLimit` keeps the declared-length 413. |
| The same accessor calls `ParseMultipartForm`, consuming the body and spilling to the system temp dir, so `parseUpload`'s `MultipartReader` failed with 400. | A multipart body's `ContentLength` is zeroed before the router; the handler streams the parts under its own caps. |
| A malformed JSON body was logged in full by the driver (`decode json [%v] error`). | Every logged message is cut at 4096 bytes before any sink. |
| The driver's `FormRequest` binding and validation facade do not fit a controller test that builds a driver route. | Dashboard bodies are checked with rules over the decoded value, through an engine built in `internal/rules`. |
| A client that left mid-upload logged nine `retrieve json error` lines. | `ContentLength` is zeroed for every body before the router; a truncated read (`io.ErrUnexpectedEOF`) is filed as 499. |
| A caller that hung up failed its key lookup on the dead context, was answered 401 and counted toward the key lock. | The guard answers nothing and counts nothing for a request whose context has ended. |
| The struct-to-map step boxes every byte of a `json.RawMessage` (a 4 MiB raw field cost 543 MB). | The rules read a copy of the body with raw fields cleared; a test pins the allocation. |
| A rule string the engine cannot read would answer every request 400 and log nothing. | `Check` answers 500, and a test runs every rule table through the engine. |
| The listener had a TLS branch no variable could reach. | `SERVER_TLS_CERT_FILE` and `SERVER_TLS_KEY_FILE`, set together or not at all; a test drives a handshake through it. |
| Whether a TLS 1.3 peer gets the hybrid post-quantum exchange was unstated. | Go 1.26 negotiates `X25519MLKEM768` under TLS 1.3 by default and the listener keeps it; a test pins the hybrid group for a capable client and that a client capped at TLS 1.2 still connects. Which classical group a TLS 1.2 client gets is Go's choice (P-384 first since 1.26.12), so the test does not pin it. |
| Runners decided start and stop order through `Signature`, `ShouldRun` and a priority number. | `Runner` is `Run`, `Shutdown` is optional; `Run` starts in slice order and shuts down in reverse; `bootstrap.Build` puts the listener last and the data runner first; a test pins that order. |
| Gin's trailing-slash and fixed-path redirects run before any middleware (`/static/` and a mistyped API path got a 301 with no request id, headers or guard); sign-in took whatever decoder the `Content-Type` named, so a `form` body could carry a username in the query string; a standard user's cookie narrowed a client route its API key had opened; a background runner's shutdown did not wait. | Both redirects are off. Sign-in, logout, password change and skills sync read JSON only through `bindJSON`. The role gate skips `ClassLLM`, which the key decides. A runner's `Shutdown` cancels and waits up to 5 s for its `Run`, the scheduler up to 10 s for a job, and the shared cache closes last. The log line for a failed `c.JSON` names the cause. |
| A probe outside the API prefix had only `/api/health`, which cannot name the build, and an operator may need to hide the build. | `GET /health` answers `{"ok":true,"version","commit"}`; `HTTP_HEALTH_BUILD_INFO=false` answers `{"ok":true}` only; `/api/health` and `/api/version` keep their contracts. |
| The `integer` rule accepted only Go integer kinds, but a connection update is decoded into `any`, where every JSON number is a `float64`. Any priority or global priority sent to `PUT /api/providers/{id}` was refused with "must be an integer", so no connection could be edited or moved. The test that covered the route sent only bad values and checked only the status. | `integer` also accepts a float with no fractional part; `1.5`, `"3"` and `true` are still refused. The route's tests send a whole-number priority, check the move and the stored global priority, and check each refusal's message. |
