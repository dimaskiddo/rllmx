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
| Router | Gin v1.12.0 directly, pinned, built `-tags nomsgpack` (drops MessagePack; JSON goes through `internal/platform/codec`, which is `encoding/json`). One engine, built in `internal/providers/buildHTTP` in release mode, with the middleware stack installed there and every route declared through `Guard.Handle` |
| Trusted proxies | `SERVER_TRUSTED_PROXIES`, empty meaning loopback only. `internal/server/trust.go` reads it: `ClientAddr` is the caller address for logs and the login limiter, `SecureRequest` decides HSTS and the dashboard cookie's `Secure` flag. `X-Forwarded-For` and `X-Forwarded-Proto` count only from a peer on that list. Gin's `Request.Ip` trusts any `X-Forwarded-For` and is never an access decision |
| Server | A runner (`rllmx:http`) owns a stdlib `http.Server` whose handler wraps the gin engine with the URL rewrite: `ReadHeaderTimeout` (`HTTP_SERVER_READ_HEADER_TIMEOUT`, 10 s), `IdleTimeout` (`HTTP_SERVER_IDLE_TIMEOUT`, 120 s), headers capped at 64 KiB, **no** `ReadTimeout` or `WriteTimeout`, because a stream runs for minutes. `APP_HOST`/`APP_PORT`; TLS when `SERVER_TLS_CERT_FILE` and `SERVER_TLS_KEY_FILE` are both set. The listener enforces no TLS version: a peer that can do TLS 1.3 negotiates the hybrid `X25519MLKEM768` group, and a TLS 1.2 peer still connects. No timeout middleware: it would buffer and cut a stream. The SSE writer arms a 60 s deadline around each write and clears it after, so a client that stopped reading is cut while a stream waiting on the model is not |
| Unmatched requests | `engine.NoRoute(guard.Fallback(engine.Routes))` answers all of them: an unknown `/api` path is 401 anonymous, 404 authenticated; a known path under another method is 405 (no `Allow` anonymous); an unknown client path is a 404 in the client's format |

### Middleware Order

Outermost first: path check and rewrite, body cap, recover, request id, access log, security headers, CORS, deadlines, body limit, cross-site guard, access guard (design doc 2), handler.

- The rewrite wraps the engine, because gin matches the path before any of its own middleware.
- The body cap sits in the net/http stage as well as `BodyLimit`, so a read past the cap fails at the socket. Every body is left for its handler: gin reads nothing itself.
- The rest are installed by `middleware.Stack(engine, ...)` in `internal/providers/buildHTTP`.
- The framework's timeout and CORS middleware are replaced by ours.

| Middleware | Behavior |
|---|---|
| `SecurityHeaders` | `X-Content-Type-Options: nosniff` everywhere; `Cache-Control: no-store` on `/api`; a page gets `Content-Security-Policy: default-src 'self'; base-uri 'none'; form-action 'self'; object-src 'none'; frame-ancestors 'none'` and `Referrer-Policy: no-referrer`; a page and `/api` get `Permissions-Policy` (every capability the dashboard does not use), `Cross-Origin-Opener-Policy: same-origin`, `Cross-Origin-Resource-Policy: same-origin` and `X-Frame-Options: DENY`. The client API gets none of the isolation headers, because its CORS is open on purpose. HSTS once TLS reached this process or a trusted proxy said it did |
| `CORS` | Fixed policy, no config block: `/v1` and `/v1beta` get `*` origin and the expose list, `/api` gets nothing, credentials are never allowed. An `OPTIONS` naming `Access-Control-Request-Method` is answered 204 here; any other `OPTIONS` goes on to the guard |
| `Deadlines` | Through `http.NewResponseController(stream.WriterOf(ctx))`, which is the only way past the driver's `*gin.BodyWriter`. `/api` read 30 s and write 60 s; the client API a 10 min read deadline when it carries a body, no write deadline. A read deadline is set only for a request that has a body and is lifted when the body ends (D440): Go's server watches the socket for a hangup while a handler runs, and a deadline still armed there cancels the request's context. A writer that cannot take one is tolerated |
| `BodyLimit` | `SERVER_MAX_BODY_MB` for the client API, 16 MiB elsewhere. A declared length over the cap is refused 413 in the path's error format; a body with no declared length stops at the cap on the first oversized read. The same cap is already on the body when it reaches the router (see below), so this stage answers the declared length early and nothing more |
| `SameOrigin` | A `POST`/`PUT`/`PATCH`/`DELETE` under `/api` needs `Sec-Fetch-Site` `same-origin` or `none`, or `Origin` equal to `Host`, or neither header. `same-site` is refused. One exact exemption, the SAML ACS (design doc 2) |

### Request Bodies and Validation

The cap is applied in `Server.handler`, before the router, because the driver's request accessor reads a JSON body whole when the first middleware touches the request, before `BodyLimit`, before `Deadlines`, and before the guard. Both stages ask one function, `BodyCap`, so they cannot disagree.

Every body is left for its handler. The server sets the request's `ContentLength` to zero before the router, so the driver reads and parses nothing (it would otherwise read a JSON body once per middleware and handler, nine times on the client API); `BodyLimit` takes the announced length from the `Content-Length` header. Nothing in this build reads the driver's parsed map. For multipart, `parseUpload` streams the parts under `MaxAudioBytes` and its own field caps. The driver's parse would consume the body and spill to the system temp dir.

A dashboard write body is checked with the rules in `internal/rules`. The handler decodes as before, then `apphttp.Check` runs a rule table over the decoded value through go-playground/validator and answers 400 with the message the dashboard has always used, naming the field as the form does. Rules cover shape only: required, byte length (`max_bytes`, because the caps here are bytes), numeric range, enum membership, and control characters (`printable`). A check that needs another package or a decision (a provider the registry knows, an owner that exists, an address's structure, a quota's shape, a password's strength) stays where it is. `PATCH /api/settings` keeps its own per-key engine, whose keys include skills this build has installed.

A rule string or a body shape the engine cannot read is a defect in the handler, so `Check` answers 500 for it and a test runs every rule table through the engine. A body field that carries raw JSON is cleared on the copy the rules read, because the rules engine would turn each of its bytes into a boxed value. The rules and the validator are built once in `internal/rules`. The engine is constructed there rather than registered through the application builder, because a handler test runs a driver route without an application; the validator's embedded English messages are the fallback when no translator is bound.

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
| `GET /health` | Unauthenticated liveness with the build: `{"ok":true,"version","commit"}`, or `{"ok":true}` when `HTTP_HEALTH_BUILD_INFO` is off. For a probe outside the API prefix |
| `GET /api/init` | `{"initialized":true,"needsSetup":<no connection configured>}`. An unreadable count answers `needsSetup:false`, so a broken store never becomes a setup prompt |
| `GET /api/version` | `{"currentVersion","commit","latestVersion":null,"hasUpdate":false}`. No registry lookup: the updater is out (design doc 22) |
| `GET /metrics` | OpenMetrics text for a scraper, registered only when a `METRICS_*` credential is set; the handler checks it (doc 16, `docs/METRICS.md`) |
| `/`, `/dashboard/*`, `/login`, `/setup` | Static dashboard |

### Path Rules & Rewrites

Gin matches `URL.Path` without cleaning it, so the first stage refuses a non-canonical path with a 400 in the endpoint's error format.

- Refused: dot segments, `//`, a trailing slash, a backslash, control characters, and an encoded `/`, `.`, `\` or NUL in the raw form.
- A rewrite matches whole segments (`/codexfoo` is not `/codex`), runs once and clears `RawPath`.
- The guard and the router therefore read the same path.

| Rewrite | Why |
|---|---|
| `/v1/v1/*` to `/v1/*` | SDKs append `/v1/...` to a base URL that already ends in `/v1` |
| `/codex/*`, `/responses` to `/v1/responses` | Codex client paths |
| `/systemone` to `/v1/systemone` | Short alias |

Gin cannot express `{model}:generateContent`, so `POST /v1beta/models/*path` is a catch-all route in `handler/routes.go` split at the last `:`. The five chat routes share `handler.Chat.Serve`; the format comes from the path alone (D190). `count_tokens` is answered by `handler.Chat.CountTokens` with no pipeline.

### Limits & Deadlines

| Item | Behavior |
|---|---|
| Client body | `http.MaxBytesReader`, `SERVER_MAX_BODY_MB` (128; media uploads need it). `/api` bodies: 16 MiB |
| Oversize | Declared length over the cap is refused before the handler runs; a chunked body stops at the cap. 413, a read timeout is 408, both in the endpoint's error format |
| Upstream error body | Read up to 1 MiB |
| `/api` deadlines | Read 30 s, write 60 s, except the long calls: the latency feed, `providers/test-batch` and `providers/{id}/test-models` get no write deadline and bound their own work |
| Client API deadlines | Read 10 minutes, no server write deadline |
| Stream write | The SSE and NDJSON writers set their own deadline before each write: a client that stopped reading is cut after 60 s, a quiet stream is untouched |

Deadlines are set once, at the start of the request, through `http.ResponseController` over `stream.WriterOf`, which is the only writer that carries one. A handler never sets a read deadline after reading the body: net/http's background read would fail and cancel the request context and the upstream call with it.

### Streams

`internal/llm/stream/sse.go` and `internal/llm/stream/ndjson.go` are the only stream writers: `NewSSE` for every client, `NewNDJSON` for an Ollama client (divergence 219). They share one core (`sink`), so the rules below hold for both.
- It builds its `ResponseController` on the innermost writer. The framework's `ctx.Response.Writer` is a `*gin.BodyWriter` that has no `Unwrap`, hides Gin's flush error and copies every written byte into an in-memory buffer; `StreamWriter` wraps the same writer. A controller built on either never reports a departed client, and the buffer grows with the stream (a test fails when the unwrapping is removed). Stream handlers take the Gin context from `Context.Instance` (the Route has no `Instance`), write to `BodyWriter.ResponseWriter` (Gin's own writer, which has `Unwrap`), and never call `ctx.Response.Stream(...)`.
- Each event is flushed. The first error is remembered and fails every later call, so a caller stops spending upstream tokens.
- A panic after the response started re-panics `http.ErrAbortHandler`, so the client sees a broken stream, not a complete-looking one.

### CORS

`/v1` and `/v1beta` send `Access-Control-Allow-Origin: *` and `Access-Control-Expose-Headers: X-Request-Id, Retry-After, X-Rllm-Cache, X-Rllm-Connection-Id, x-9router-connection-id, X-Usage-Prompt-Tokens, X-Usage-Completion-Tokens, X-Usage-Total-Tokens`, also on errors. `/api/*` sends no CORS headers.

| Item | Behavior |
|---|---|
| Preflight | An `OPTIONS` that names `Access-Control-Request-Method` is answered 204 **before** the guard (browsers send no credentials with it). Any other `OPTIONS` goes through the guard |
| Allow-Headers | Echoes the requested names after a character check (`*` does not cover `Authorization`); a list with any other character is replaced by the fixed default list |
| Max-Age | 86400. Credentials are never allowed |

### Cross-Site Guard

A state-changing method under `/api` is refused 403 unless the origin matches.

- Accepted: `Sec-Fetch-Site` of `same-origin` or `none`, or no `Sec-Fetch-Site` with `Origin` equal to `Host`, or no headers at all (a script, not a browser).
- Refused: `same-site`, because another port of this machine is same-site but not same-origin, and repeated headers are never trusted.
- The client API is not covered: a browser app calls it cross-origin by design.
- The exemption list is exact paths, and holds only `/api/auth/saml/acs` (design doc 2).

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

A second signal exits at once with code 1. Runners shut down in reverse start order, so the listener drains first, the scheduler and the background passes stop next, and the data runner closes the writer, stores, lock and log last, with the shared cache's connections released after everything that reads it. A background runner's shutdown waits for its own run to return (5 s at most), and the scheduler waits for a job still running (10 s at most), so the stores are not closed under work that is writing. Divergence 30 lists what the reference does instead.

### No Remote Stop

There is no `/api/shutdown` and no update route. Anonymous callers get 401 for any unknown `/api` path, so the absence is not an oracle.

### Framework Choices

How the program is built. None of this changes behavior toward a client, so none is a divergence (`DIVERGENCES.md` compares behavior only). Each row names its cost.

| Area | Choice | Cost or risk |
|---|---|---|
| HTTP server | A stdlib `http.Server` owned by the `rllmx:http` runner: header and idle timeouts, TLS when both certificate files are set, a bounded drain, and a second signal that exits at once | The process owns listen, TLS and shutdown. There is no server write timeout because a stream runs for minutes; the stream writer bounds each write instead |
| Router | gin v1.12.0 directly, built with `-tags nomsgpack`, one engine in `internal/providers`, trailing-slash and fixed-path redirects off | A redirect cannot skip the request id, the security headers or the guard; the middleware, guard and streams are ours |
| Scheduler | `robfig/cron/v3` with `SkipIfStillRunning` wrapping `Recover`, a redacting logger, and a stop that waits for a running job | A panicking job is logged and the schedule continues; shutdown does not close the stores under work that is still writing |
| Database | `database/sql` with `sqlx` scanning, `modernc.org/sqlite` and `jackc/pgx`; no ORM and no query builder | Every statement, the rebinding between the two dialects and each additive migration are ours to write and test |
| Configuration | The environment through `internal/platform/settings`, `.env` through `godotenv`, the default stated at the read | One source of truth; a new variable needs its read, its example entry and its operator row in the same change |
| Cache | `go-redis/v9` for the shared store and an in-process store behind `internal/platform/cache`, failing open | A cache outage cannot fail a request, but the two stores must keep the same semantics, which tests pin |
| Logging | `log/slog` through the redacting channel, with the in-memory logbook the dashboard reads and streams | Secrets are filtered in one place; the file channels have no size-based rotation or compression |
| CLI | `spf13/cobra` and `pflag`, one file per command, the logic in `internal/command` | Every command shares one flag and help path; a command that does not need the server must avoid building it |
| Dashboard | Static HTML, ES modules and the vendored libraries embedded in the binary, with no bundler, build step or runtime CDN | No build step and no fetch at run time; the page policy forbids inline and evaluated code, so Alpine runs as its CSP build |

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

The guard, the server and the middleware stack are built. Every item below is done; the one that is not is doc 18's work:

- [x] The request guard runs on a real authenticator, with sessions, API keys, OIDC and SAML
- [x] The data runner closes the stores, the writer and the cache in reverse start order
- [x] `/v1`, `/v1beta` and `/api/*` client and dashboard routes
- [x] The dashboard pages (`design doc 18`)

Nothing in the listener, the middleware order, the path rules, CORS, the body cap, the deadlines or the base routes is outstanding.

---

## Divergences

Deliberate differences from the references in this area. Numbers are stable and cited from other docs.

| # | What we do differently | Why it is better |
|---|---|---|
| 30 | Header and idle timeouts (`HTTP_SERVER_READ_HEADER_TIMEOUT`, `HTTP_SERVER_IDLE_TIMEOUT`), no write timeout on streams, bounded graceful drain (`HTTP_SERVER_SHUTDOWN_GRACE`) (reference: `server.js`) | Slow clients, exits stop hurting |
| 196 | Retired: scheduling uses the `Schedule` facade, a framework choice, not client behavior | Recorded so the number stays citable (framework choice) |
| 197 | Retired: the HTTP server, its timeouts and the Gin options come from the framework | Recorded so the number stays citable (framework choice) |
| 46, 47 | Rewrite first, non-canonical paths refused; preflight echoes requested names after character check | One path for guard and router; browsers can send `Authorization` |
| 224 | The Gemini model is one or two plain segments (`gemini-2.5-pro` or `provider/model`) split at the last colon; `countTokens`, `embedContent` and any other action are 404; the whole Gemini body is read, not only text parts. The reference runs every action as generate with the suffix left in the model name and keeps text parts only | A crafted segment cannot change the upstream path, and a wrong action fails loudly. Tools, images and function calls survive |
| 203 | Security headers on every response: `nosniff` everywhere, `no-store` on `/api`, CSP and `Referrer-Policy` on pages, HSTS once TLS reached this process or a trusted proxy said it did | The reference sets none; a dashboard behind a reverse proxy, or loaded over a LAN address, would otherwise be framable and cacheable (the rest are 328) |
| 204 | `Access-Control-Expose-Headers: X-Request-Id, Retry-After, X-Rllm-Cache` and `Max-Age: 86400` | A browser client can read the request id, the backoff delay and whether the response cache answered; a preflight is not repeated on every call. Reference exposes nothing and caches no preflight |
| 205 | One body cap before the handler, 413 in the endpoint's error format, and a streaming stop for a body with no declared length | Reference bounds only the Next rewrite buffer, so a direct route has no cap at all |
| 206 | `/api/version` answers the build and never contacts a package registry | The reference's public route calls npm on every cold start and needs an outbound request to describe itself |
| 327 | An answer worth it leaves compressed with gzip or Brotli, as the client's weights ask: JSON, XML, text, JavaScript, SVG, 1 KiB or larger, never a stream, audio, video or a raster image, never on a response that already carries an encoding, and never on `/api/oauth/*`, `/api/auth/*` or `/api/providers/*`. On equal weights Brotli wins. `HTTP_COMPRESSION` turns it off. The reference sends every answer uncompressed | A model list, a JSON completion and a base64 image are a quarter to a tenth of their size on the wire; a proxy that compresses already is unharmed because an encoded answer is left alone |
| 328 | The headers 203 lists beyond CSP and `nosniff`: `Permissions-Policy`, cross-origin isolation on a page and `/api`, `X-Frame-Options` and a tighter page policy. The reference sets none | A dashboard behind a reverse proxy is reachable from another origin, and no part of it wants a camera, a frame or a foreign form target |
| 329 | `HTTP_H2C` lets the plain listener speak HTTP/2; `HTTP_SERVER_IDLE_TIMEOUT` and the header cap are the ones 30 names. HTTP/2 over TLS is Go's own default, and the floor stays TLS 1.2 so an older peer connects, with TLS 1.3 and its hybrid key exchange used whenever both sides offer it | A proxy can multiplex streams; the floor does not depend on a future Go default |
| 351 | The Console Log is a second reader behind the redactor: 200 scrubbed, level-tagged entries, bounded per line, served only to a dashboard session, and streamed by polling the ring rather than by attaching a listener **(built)** | The reference intercepts stdout and serves raw, unredacted lines to anyone while `requireLogin` is off, then leaks a listener per stream and copies the buffer out by reference |
| 440 | A request that carries no body gets no read deadline, and one that does has it lifted when its body ends. The reference has no read deadline at all. **(built)** | Go's server watches the socket for a hangup while a handler runs, and a read deadline still armed there fails that watch and cancels the request's context. A poll that outlived the deadline had its database read cancelled and logged as a fault, with the upstream call it fed |

---

## Findings

One row per lesson; the decision is what the code does because of it.

| Finding | Decision |
|---|---|
| 4.139: the package was named `http`, so 60 files that also use `net/http` carried a `nethttp` alias, the controllers forced `apphttp`, and the route table lived in a third package that existed only to hold it. | The guard and the runner are `internal/server`; the handlers and the route table are `internal/server/handler`; the middleware is `internal/server/middleware`. The package names no longer collide with the standard library. |
| 4.139: each middleware was a struct with a `Signature` only a test read and a `Handle` method installed through an interface. | Each is a constructor returning `gin.HandlerFunc`, and a test counts the nine the stack installs, so a stage cannot be dropped silently. |
| 4.139: 158 files grouped imports in four or five blocks, in no fixed order. | Imports are three groups (standard library, module, our own), and a test fails a file that breaks the order or aliases an import that needs no alias. |
| The framework log driver read and decoded every JSON body once per middleware and handler, nine times on a client call, for a value nothing reads. | Bodies are left for their handler, and the gin engine is built directly; the driver is gone. |
| The driver's engine is private in v1.18.0, so `HandleMethodNotAllowed` cannot be turned on and Gin has no 405. | The `Fallback` handler answers it. |
| The driver's `http.Server` sets no header or idle timeout and no config key sets one. | A runner owns the server instead. |
| `ctx.Response.Writer` is the driver's `*gin.BodyWriter`, which embeds an interface and so has no `Unwrap`. | `http.NewResponseController` silently sets nothing; every deadline goes through `stream.Writer`. |
| Only `SERVER_MAX_BODY_MB` is configurable, and it describes the client API. | The `/api` body cap is a constant of 16 MiB, which covers an imported settings file. |
| The CORS policy is fixed (`*`, never credentials), so six knobs were read by nothing. | `config/cors.go` was deleted rather than promising configuration the product does not have. |
| A stream's sink flushes through the innermost writer, which steps past this wrapper, so net/http sent the status line and a later write here sent it again; the same buffering held each small frame until 1 KiB. | The status is decided and sent at header time for an answer that can never be encoded, and a flush switches to pass-through with no length. |
| 4.41: the framework query logger writes the statement with every bound value inlined (a failed or slow write shows the whole connection document), and the redactor only knew shaped secrets. | A message that carries the query logger's prefix (`[n ms] [rows:…]`, `[SLOW]` included) has every single-quoted literal replaced before any sink sees it; table and column names, the timing and the error text stay. |
| 4.132: the driver's request accessor reads a JSON body whole (`io.ReadAll`) when the first middleware touches the request, so `BodyLimit`, `Deadlines` and the guard all ran after the memory was spent. An anonymous body of any size was buffered. | The cap is on the body in `Server.handler`, before the router; `BodyLimit` keeps the declared-length 413. |
| 4.132: the same accessor calls `ParseMultipartForm`, which consumes the body and spills to the system temp dir. `parseUpload`'s `MultipartReader` then failed, so an authenticated transcription upload answered 400. | A multipart body's `ContentLength` is zeroed before the router, so the driver skips it and the handler streams the parts under its own caps. |
| 4.132: a malformed JSON body was logged in full by the driver (`decode json [%v] error`), and the redactor keeps text that is not a shaped secret. | Every logged message is cut at 4096 bytes before any sink, the file and the console ring alike. |
| 4.132: the driver's `FormRequest` binding maps by `form` tag only, and its validation facade does not exist outside the application, so neither fits a controller test that builds a driver route. | Dashboard bodies are checked with rules over the decoded value, through an engine built in `internal/rules`. |
| 4.136: the driver read and decoded a JSON body once for every middleware and handler that touched the request (nine times), and a client that left mid-upload logged nine `retrieve json error` lines. | `ContentLength` is zeroed for every body before the router; a truncated read (`io.ErrUnexpectedEOF`) is filed as 499. |
| 4.136: a caller that hung up failed its key lookup on the dead context, was answered 401 and counted toward the key lock. | The guard answers nothing and counts nothing for a request whose context has ended. |
| 4.135: the framework's struct-to-map step boxes every byte of a `json.RawMessage`, so a 4 MiB raw field cost 543 MB while the rules ran, reachable by a standard user through a key update. | The rules read a copy of the body with its raw fields cleared; `Check` says so, and a test pins the allocation. |
| 4.135: a rule string the engine cannot read would have answered every request 400 and logged nothing. | `Check` answers 500 for it, and a test runs every rule table through the engine. |
| 4.140: the listener had a TLS branch that no variable could reach, because the configuration table hard-coded the certificate and key to empty. | The branch is wired: `SERVER_TLS_CERT_FILE` and `SERVER_TLS_KEY_FILE`, set together or not at all, and a test drives a handshake through it. |
| 4.141: the listener allowed TLS 1.2 and nothing said whether a capable peer gets the hybrid post-quantum exchange. | Go 1.26 negotiates `X25519MLKEM768` under TLS 1.3 by default, and the listener keeps that default: a test pins TLS 1.3 with the hybrid group for a capable client and a working TLS 1.2 fallback for one that is not. |
| 4.140: the runners decided whether to start and in what order to stop through `Signature`, `ShouldRun` and a priority number, so a test could only read the signature string. | `Runner` is `Run`, `Shutdown` is optional, and `Run` starts in slice order and shuts down in reverse; `bootstrap.Build` puts the listener last and the data runner first, and a test pins that shutdown order. |
| 4.144: the engine kept gin's trailing-slash and fixed-path redirects, which are decided before any middleware runs, so `/static/` and a mistyped API path got a 301 with no request id, no security headers and no guard; sign-in took whatever body decoder the `Content-Type` named, so a form body could carry a username in the query string on an unauthenticated route; a signed-in standard user's cookie narrowed a client route its API key had opened; and a background runner's shutdown cancelled without waiting, so the data runner could checkpoint under a probe still writing. | Both redirects are off, so every request reaches the stack. Sign-in, logout, password change and skills sync read JSON only through `bindJSON`. The role gate skips `ClassLLM`, which the key decides. A runner's `Shutdown` cancels and waits up to 5 s for its `Run`, the scheduler waits up to 10 s for a job, and the shared cache closes last. The log line for a failed `c.JSON` now names the cause. |
| 4.145: a probe outside the API prefix had only `/api/health`, which cannot name the build, and the build is something an operator may need to hide. | `GET /health` answers `{"ok":true,"version","commit"}` by default; `HTTP_HEALTH_BUILD_INFO=false` answers `{"ok":true}` only, and `/api/health` and `/api/version` keep their contracts. |
