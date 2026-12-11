# Router-LLM - Architecture

Router-LLM is an LLM gateway in Go, built directly on gin, `database/sql` and a handful of the libraries listed below. A client sends a request in the OpenAI, Anthropic (Claude), Gemini, Responses or Ollama format. The router picks an account for the model, translates the request to the provider's format, streams the answer back in the client's format and records usage.

It is one static binary. The only process it ever starts is `git`, for the skill sync. Configuration defaults live in `.env.example`; never guess a value. The operator reference for every variable is `docs/ENVIRONMENT.md`.

This file holds what cuts across every area:

- the module map
- the decisions behind the whole design
- the approved modules
- the Go conventions and terminal commands

Per-area design and status live in `docs/design/`. `AGENTS.md` holds scope, build and security constraints and the compatibility contract. `ROADMAP.md` says what is built.

---

```mermaid
graph LR
    subgraph cmd["cmd/rllmx (main)"]
        Main["*_command.go: db:*, keys:*, auth:mode, password:reset, skills:sync, upgrade, health, version, each calling internal/command"]
    end

    subgraph internal["internal/"]
        App["providers"]
        GW["gateway/ pipeline account catalog combo conversation health media metrics plan prefetch probe saver skill switcher"]
        LLM["llm/ upstream routing translate executor oauth stream media quota zed catalog qoder"]
        ACC["access/ auth identity oidc saml sso captcha quota"]
        ST["store/ repository data importer analytics sealer dialect document lock"]
        PLAT["platform/ cache conf network settings file text relevance ttl redactor logx logbook failure ratelimit trace upgrade codec"]
        API["http, routes/"]
        BOOT["bootstrap, config, web"]
    end

    subgraph pkg["pkg/"]
        PROT["sigv4 eventstream cosy keccak websocket"]
    end

    Main --> App
    App --> API
    App --> PLAT
    App --> ST
    API --> ACC
    API --> GW
    GW --> LLM
    LLM --> ST
    LLM --> PROT
    LLM --> PLAT
    ACC --> ST
    ST --> PROT
    ST --> PLAT
    PROT --> PLAT
```

## Module Map

The status of a feature is not kept here: each design document's `Status` line is the one source, `ROADMAP.md` summarises it, and `docs/PARITY.md` defines the words. This table says what each package holds and who calls it, and a test (`tests/docs_test.go`) fails when a package under `internal/` is missing from it.

| Package | Holds | Called by |
|---|---|---|
| `cmd/rllmx` | `main`: the version and commit, the root command, one file per command, `bootstrap.Relaunch` and the timezone data | the operating system |
| `providers` | The wiring (`providers.App`), the lazy sources and the runners | `internal/bootstrap` |
| `server` | The guard, the URL rewrite, the server runner and the request id; `handler` holds the route table and the gin handlers, `middleware` the global stack | `providers`, `bootstrap` |
| `command` | The command runtime, with `db`, `account`, `skills` and `system` as its families, over the local store | `cmd/rllmx` |
| `gateway/pipeline` | Parse, resolve, translate, the account loop, the answer and the usage row | `providers` (lazy) |
| `gateway/catalog` | The models a caller may call, for `/v1/models` and its relatives | the models handler (lazy) |
| `gateway/conversation` | The session a request belongs to | `pipeline` |
| `gateway/prefetch` | Remote image URLs turned into inline data, on a guarded client | `pipeline` |
| `gateway/account` | Account selection, error rules, backoff and locks | `pipeline` |
| `gateway/combo` | A combo's member order: the strategies, rotation, the smart router's sticky choice and the capability and breaker ordering | `pipeline` |
| `gateway/health` | The per-provider health table, the per-model circuit breaker and the in-flight counts | `pipeline`, `providers`, `http` |
| `gateway/probe` | The model probe, its cache, its background runner and the suggested-model ranking | `providers`, `http` |
| `gateway/saver` | The token savers: RTK, Headroom, Caveman, Ponytail and the custom prompt | `pipeline` |
| `gateway/skill` | The skill registry, the two routers, rule hooks and the Studio's validation | `pipeline`, `http` |
| `gateway/plan` | Auto Plan: the complexity classifier and the plan request | `pipeline` |
| `gateway/switcher` | The Model Auto-Switcher's rules and the per-task count | `pipeline`, `http` |
| `gateway/toolloop` | Finds an agent repeating a tool call or trading two calls, from hashes of the latest turns | `pipeline` |
| `gateway/guardrail` | Finds secrets and personal data in a request, and redacts, masks or refuses it; restores masked values in the answer | `pipeline`, `providers`, `http` |
| `gateway/media` | The embeddings, image, speech, video and search endpoints | `http` |
| `gateway/metrics` | The counters behind `GET /metrics` | `providers`, `http` |
| `llm/upstream` | The provider registry, the price table, the capability tables and the synced catalog overlay | the router |
| `llm/routing` | A model name turned into a provider, model or combo | `pipeline` |
| `llm/translate` | The typed hub and the format codecs, one package per client format | `pipeline` |
| `llm/executor` | One request to one account; the answer is returned unread | `pipeline` |
| `llm/oauth` | Account logins and token renewal, one package per provider | the OAuth handler, `pipeline` |
| `llm/stream` | The SSE and NDJSON writers, the upstream readers, the pump and its timers | `pipeline` |
| `llm/catalog` | The live model list a provider reports for its own account, and the guard that checks a model against it | `pipeline`, `http` |
| `llm/quota` | The quota reader, its cache, the gate and the parse helpers; `llm/quota/mux` is the one provider table | `http`, `providers` |
| `llm/qoder` | Qoder's session and signing, which its executor and quota reader share | `llm/executor`, `llm/quota` |
| `llm/zed` | Zed's hosted-model client and token store | `llm/oauth`, `llm/executor` |
| `llm/media` | The media adapters, one package per family | `gateway/media` |
| `access/*` | `auth` (sessions, password rules, the login limiter, the authenticator), `identity` (the key format and the machine id), `oidc`, `saml` and `sso` (single sign-on), `captcha` (the sign-in challenge) and `quota` (an API key's budgets) | `http` |
| `store/*` | `sqldb` (the connection, its transaction, row scanning and the catalog questions), `repository` (the tables), `data` (the store's runner and maintenance), `analytics` (usage rows and rollups), `importer` (the 9router import), `sealer` (credential sealing), `dialect` and `document` (the stored value and JSON formats) and `lock` (the data-directory lock) | `llm`, `gateway` |
| `pkg/*` | `sigv4`, `eventstream`, `cosy`, `keccak`, `websocket`: wire code that imports nothing of the program | `llm`, `store` |
| `platform/*` | `cache`, `conf` (the settings interface), `logx` (the process logger), `network`, `settings`, `file`, `text`, `relevance`, `ttl`, `redactor`, `logbook`, `failure`, `ratelimit` (upstream pacing), `trace` (the only OpenTelemetry importer), `upgrade` (the release check and self-update) and `codec` (the one JSON codec) | every domain |
| `internal/web/` | The embedded dashboard files: the callback page, our CSS and scripts, and the vendored libraries in `static/lib/` | `http` |

| Source | Why it is built lazily |
|---|---|
| `providers.PipelineSource` | The stores open in a runner after the routes are declared |
| `providers.CatalogSource` | Same reason: it reads the stores |
| the media source | Same reason |
| the registry and capability tables | Read once at start, before any request |

| Test package | Holds |
|---|---|
| `tests` | Connections, the fake upstream, route, config, log and cache doubles, `Settings`, `Box` |
| `tests/store` | A migrated `repository.Store` |
| `tests/usage` | A sink that collects usage rows |
| `tests/login` | The OAuth fakes and rigs |

The root `tests` package may import only packages whose own tests do not import it back, and `tests/imports_test.go` fails when it does. A helper that needs `repository` or `analytics` lives in a sub-package.

`internal/git` is the one deny-by-default gate for `os/exec`.

---

## Key Design Decisions

1. **Pure Go, no CGO.** Static binary, simple cross-compile, Windows included.
2. **Behavioral parity, independent code.** The references define behavior; the code is written fresh and tracked in `docs/PARITY.md`.
3. **Drop-in database.** Same schema and stored formats for the configuration tables; additive changes only; unknown JSON fields preserved.
4. **OpenAI hub translation.** One shape to translate through; every codec goes to or from the hub only, never direct.
5. **Registry-driven providers.** A provider is a data file; code exists only for real protocol differences.
6. **Classification is data.** Error rules are a table that locks, backoff and combo advancement all read.
7. **Locks are JSON fields in the shared row**, as in the reference, so a migrated database keeps its cooldowns.
8. **Single-flight token refresh.** One in-flight refresh per provider and token protects rotating tokens.
9. **Fail open for enhancements, fail closed for access.** Savers, skills and plan injection never fail a request; key checks, SSRF guards and local-only routes always do.
10. **Declarative skill logic.** Rules instead of scripts: no code execution, bounded regex, header denylist, access re-checked.
11. **The socket peer decides, and the dialer proves the address.** Inbound, forwarding headers count only from a trusted proxy peer. `internal/server/trust.go` is the one reader of `SERVER_TRUSTED_PROXIES`, and it decides HSTS, the limiter key and the cookie's `Secure` flag. Outbound, the guard resolves a name, classifies the addresses and dials the one it checked, so a check and a dial cannot disagree. Link-local and metadata addresses are always refused.
12. **Read only what was verified.** The SAML verifier returns the assertion it proved, and every claim is read from that value rather than from the document it arrived in. The same rule guards the signature-wrapping attack that XML-DSig is famous for.
13. **Embedded dashboard on vendored libraries.** Static files in the binary, the reference's API contract, and five pinned libraries (`Approved Web Assets`). No bundler, build step or runtime CDN, and a page policy with no inline or evaluated code, so Alpine runs as its CSP build. One exception: the sign-in page loads the CAPTCHA provider's script while `AUTH_CAPTCHA_PROVIDER` is set, under a `/login`-only policy that adds that provider's hosts and nothing else (`design doc 2`).
14. **Env-only configuration.** Process environment and `.env`; runtime behavior in the settings row.
15. **SQLite and PostgreSQL** through `database/sql` and one small layer of ours, `internal/store/sqldb` (sqlx for scanning, modernc's driver for SQLite, pgx for PostgreSQL), one test suite on both. `dialect.Rebind` is the only dialect gap; the schema is applied by the store's idempotent plan, with no migration runner.
16. **`os/exec` behind one filter gate.** `internal/git` is deny-by-default and the only code that builds an `exec.Cmd`: `git`, only as `clone`, with a fixed flag set, a validated ref, an `https` URL from the admin's list that passes the guard, a directory inside the data area, a minimal environment, a 60 s timeout and size caps. A test fails if any other file imports `os/exec`. Any other spawned process is out.
17. **Usage is metadata only.** One structured row per request in a separate store; no prompt, body or header is ever persisted.
18. **The cache never breaks a request.** Every cache failure is a miss; credentials stay in process memory.
19. **The server decides OAuth redirects.** The browser never supplies a `redirect_uri`, and every login has a single-use server-side session.
20. **The circuit breaker is used.** A provider that failed five times in a row is tried last by a combo, instead of only appearing in the UI (`design doc 12`).

---

## Approved Modules

Every module here is CGO-free, on the approved-module list above and named at the site that uses it. Anything not listed is not approved.

| Module | Why it exists, and why not our code |
|---|---|
| `tidwall/gjson`, `tidwall/sjson` | Edit a JSON `data` column in place. A map round trip reorders keys, reformats numbers and drops unknown fields, which breaks the byte-for-byte round trip the compatibility contract requires. `design doc 15` |
| `gofrs/flock` | The data-directory lock. It is released when the process dies and works on Windows, which an advisory `flock` syscall does not. `design doc 15` |
| `joho/godotenv` | Read the `.env` file. Its parser refuses a malformed line instead of ignoring it, so `settings.CheckEnvFile` can still reject a misspelled variable, a BOM or an oversized file, and the file's values never reach an error message. Maintainer's choice over gotenv. `design doc 17` |
| `github.com/cespare/xxhash/v2` | The Claude CLI's body checksum (`cch` in the billing line) is an xxHash64 with a fixed seed over the exact bytes sent, and the standard library has no xxHash. Only `internal/llm/translate` imports it. Approved by the maintainer for step 4.146. `design doc 8` |
| `github.com/robfig/cron/v3` | The scheduler and its parser, in `internal/store/data` and `internal/platform/settings` to refuse a bad `SCHEDULED_CRON_*` before it is registered, and to print each job's next run at start. Re-implementing cron syntax would drift from what actually runs. `design doc 15`, `design doc 17` |
| `go-jose/go-jose/v4` | Parse an OIDC ID token and select its key from the provider's JWKS by `kid`, algorithm and use. JWS verification itself is unambiguous (the signed bytes are the raw string), but key selection is where a lenient check accepts a token signed by the provider's **encryption** key, and that is the piece worth a reviewed implementation. Every claim rule stays ours. `design doc 2` |
| `russellhaering/goxmldsig` | Verify a SAML signature. Canonical XML has namespace-propagation and attribute-ordering rules that a hand-written implementation gets wrong in the *accepting* direction, which is a signature bypass rather than a rejection. The parsing, the claim checks and the reuse defence stay ours. `design doc 2` |
| `golang.org/x/sync`, `golang.org/x/term` | Used directly: `singleflight` for one cache load, and the hidden terminal prompt. |
| `golang.org/x/net` (`html`, `html/charset`, `http2` for the browser-handshake lanes), `golang.org/x/text` (`unicode/norm`) | The built-in web fetch reads a page and a client's search query: `html.Parse` is an HTML5 tree builder, where a hand-written parser accepts markup a browser rejects and feeds the converter something the page never meant; `charset` turns a declared encoding into UTF-8, and `norm.NFKC` folds a query the way the reference does. The markdown writer stays ours, in `internal/llm/media/fetch`. `design doc 13` |
| `google.golang.org/protobuf` | Record and read the fields of Cursor's agent protocol, which is protobuf on the wire. Only its `encoding/protowire` field reader and writer are used: the messages, their numbers and their meaning stay ours, in `internal/llm/executor/cursor`. A generated binding would need the vendor's `.proto` files, which the reference does not ship |
| `andybalholm/brotli` | Encode an answer with Brotli, which no standard-library package does. It is pure Go and CGO-free, so the static binary and every cross-build are unchanged. Its encoder is used in `internal/server/compress.go` and its decoder in that package's tests; gzip stays the standard library's, and the negotiation, the type and size rules and the wrapper are ours. `design doc 1` |
| `klauspost/compress` (`zstd`) | Decode a `zstd` answer on the Claude Code lane, which advertises it because the client it presents does, and no standard-library package decodes it. Pure Go and CGO-free, so the static binary and every cross-build are unchanged. Use v1.20.2 or later: v1.17.6 panics on a two-block frame (`govulncheck`, GO-2026-6865), and the decoder runs on an upstream's answer. The window is capped at 8 MiB (the library's default is 512 MiB) and the decoder is closed with the body. Only `internal/platform/network` imports it (`tests/imports_test.go`); `utls` already required the module. Approved by the maintainer. `design doc 14` |
| `google/uuid` | Version 4 ids for connections, nodes and rows (`internal/store/dialect.NewID`, the node id in the nodes handler). The stored id format is the 9router one, a lower-case v4 UUID. |
| `go.opentelemetry.io/otel`, `otel/trace`, `otel/sdk`, `otel/propagation`, `otel/exporters/otlp/otlptrace/otlptracehttp`; `otel/sdk/trace/tracetest` in tests only | Optional request tracing (`TRACE_ENABLED`, off by default). The W3C trace-context format, the sampler, the batching span processor and the OTLP/HTTP protobuf encoding are a specification and a wire format, and a hand-written copy of either drifts from the collector it must talk to. Only the exporter's HTTP client is ours, built through the SSRF guard. Only `internal/platform/trace` imports them, and the pipeline sees a small interface. Approved by the maintainer for step 4.98. `design doc 22`, `docs/TRACING.md` |
| `quic-go/quic-go` (`http3`) | Carry a chat upstream call over HTTP/3, for a host that advertised it, with an HTTP/2 fallback. The standard library has no QUIC client, and a hand-written one is a TLS 1.3 and flow-control implementation, not a transport wrapper. It is pure Go and CGO-free, and every QUIC dial still passes the guard (`internal/platform/network/quic.go`). `design doc 14` |
| `refraction-networking/utls` | Present a browser's TLS ClientHello on the calls of a web-session provider whose data declares one. The standard library's `crypto/tls` fixes the extension set and order and has no GREASE, so a WAF that scores the handshake rejects it, and a hand-copied browser layout drifts with every Chrome release. v1.8.2 is pure Go, so the static binary and every cross-build are unchanged; it needs `klauspost/compress` (its own row) and the rest are modules already required. Only `internal/platform/network` imports it (`tests/imports_test.go`); every socket is still dialed by the SSRF guard and the library only wraps the checked connection. HTTP/2 stays `golang.org/x/net/http2`, because `net/http` runs h2 only over a `*tls.Conn`. Not `bogdanfinn/utls` with `fhttp`: two single-maintainer forks for HTTP/2 frame parity no lane needs yet. Approved by the maintainer. `design doc 14` |
| `gin-gonic/gin` | The router and the handler context. It was already the engine under the framework this build replaced, at the same version (v1.12.0, built with `-tags nomsgpack`); the middleware, the guard and the streams stay ours. |
| `jmoiron/sqlx` | Row scanning: a struct field carries a `db:"camelCase"` tag, and the store scans nullable columns, embedded structs and slices of scalars. It sits on `database/sql` and adds no query builder; every statement is ours. |
| `modernc.org/sqlite` | SQLite without CGO. The DSN pragmas (`journal_mode`, `synchronous`, `busy_timeout`, `secure_delete`, `query_only`) are the driver's own, so the stored file stays the one the reference writes. Maintainer's choice over ncruces. |
| `jackc/pgx/v5` (`stdlib`) | PostgreSQL over `database/sql`. Arguments travel in the extended protocol as separate bound values, never pasted into the statement text, so a value cannot change the query; the default statement cache reuses a prepared statement on each pooled connection. Only `internal/store/sqldb` imports it, and only its `database/sql` adapter: no `pgxpool`, no native API. Maintainer's choice over lib/pq. `design doc 15` |
| `redis/go-redis/v9` | The Redis cache and the shared locks, over TLS with a private CA and a client certificate pair. A hand-written RESP client would be a protocol implementation, not a wrapper. |
| `spf13/cobra`, `spf13/pflag` | The command line: one command per file, subcommands, flags and help. `pflag` is cobra's own flag set, read directly by `internal/command` (`Console.Option`), so a command's body and its help cannot disagree. Maintainer's choice. |
| `go-playground/validator/v10` | The dashboard's request-body rules, with `max_bytes` and `printable` registered as our own tags. It was already in the module graph through gin, at the same version. |
| `golang.org/x/crypto` (`bcrypt`) | The password hash, at cost 10, which is the format a migrated database carries. |

The session cookie's HS256 is our own `crypto/hmac`, not a JWT module.

Everything under the direct requires in `go.mod` is transitive and comes from an approved module above: `gin`'s `binding` pulls the YAML, TOML and BSON codecs, `sqlx` pulls `go-sql-driver/mysql` for its own tests, `quic-go` and `redis` pull their protocol helpers. `go mod tidy` changes nothing on that set; it drops `spf13/cast`, which nothing reads now that the configuration table is gone, and promotes `spf13/pflag` to a direct require, because `internal/command` reads it; `bytedance/sonic` becomes an indirect requirement of `gin`, linked by no build because it does not compile on 32-bit targets. `go mod tidy -diff` is how to re-check the set.

---

## Cryptography

What has to survive a quantum computer, and what is fixed by a format or a peer.

| Primitive | Where | Status |
|---|---|---|
| TLS key exchange | `internal/server/http.go` for the listener, `internal/platform/network` for every outbound call | Go 1.26 negotiates the hybrid `X25519MLKEM768` under TLS 1.3 whenever the peer supports it. TLS 1.2 stays available so an older peer connects. Outbound calls opt in to the hybrid group with `UPSTREAM_TLS_CURVE=pq`; the default `x25519` is the DPI workaround, and the fixed-fingerprint OpenCode lane keeps it |
| Sealed values (`enc:v1:`) | `internal/store/sealer` | AES-256-GCM with an HKDF-SHA256 key and a random nonce, so it keeps about 128-bit strength under Grover. The format is the 9router one |
| Dashboard session | `internal/access/auth` | HMAC-SHA256, hand-written, fixed `alg`. Symmetric, so quantum-adequate. Format fixed |
| API key checksum, machine id | `internal/access/identity` | HMAC-SHA256 and SHA-256. Symmetric, quantum-adequate, format fixed |
| Password hash | `internal/access/auth`, `golang.org/x/crypto/bcrypt` | Bcrypt cost 10, the hash a migrated database carries |
| OIDC ID token | `internal/access/oidc`, `go-jose` | RS256 or ES256 only, RSA keys at least 2048 bits. Peer-dictated: no post-quantum JOSE algorithm is deployed |
| SAML assertion | `internal/access/saml`, `goxmldsig` | XML-DSig against one pinned certificate, RSA-SHA256 or ECDSA-*; SHA-1 methods and digests are refused before the library reads them. Peer-dictated |
| Vendor signatures | Vertex service accounts, Zed, Qoder | RSA as the vendor protocol requires |
| Release checksum | `internal/platform/upgrade` | SHA-256 against `checksums.txt` from the same release. It proves the download was not corrupted, not who published it |

Two items stay open. Release signing needs a post-quantum signature scheme (ML-DSA), which the Go standard library does not ship, so it would be a new approved module; it is planned. The rest of the asymmetric use is dictated by an identity provider or a vendor protocol, and the symmetric use is already adequate.

Nothing in the build turns the hybrid key exchange off: `tests/pqc_test.go` fails on a `GODEBUG`, a `//go:debug` directive or a build file that names `tlsmlkem` or `tlssecpmlkem`.

---

## Approved Web Assets

Files under `web/static/lib/`, taken unchanged from the registry tarball except that a trailing source-map comment is removed. `VERSIONS.json` records each file's sha256 and the tarball's integrity string, and `tests/web_test.go` fails on any drift. The page policy is `default-src 'self'; img-src 'self' data:`, so a library must run with no inline script, no inline style attribute and no `eval`.

| Library | Version | Licence | Loaded as | Policy finding |
|---|---|---|---|---|
| `@alpinejs/csp` | 3.17.5 | MIT | ES module `alpine.csp.js` | The standard build compiles expressions with `Function`, which the policy blocks, so only the CSP build runs. It has no arrow functions, template literals, spread or globals in expressions, and no `x-html`; logic lives in `Alpine.data` |
| `@tabler/core` | 1.7.3, CSS only | MIT | `tabler.min.css` | 25 inline SVG `data:` images, hence `img-src data:`. No fonts, no external URL. Its JavaScript (Bootstrap, Popper) is not shipped |
| `lucide` | 1.70.0, `createElement` and a subset of icons | ISC | ES modules in `lucide/` | Builds SVG with `createElementNS`, no `innerHTML`. The 4,000-icon bundle is not shipped; an icon is added by copying its file |
| `chart.js` | 4.6.1 | MIT | `chart.umd.min.js`, a classic script in the shell | Its ES build imports the bare name `@kurkle/color`, which needs an import map that the policy blocks, so the UMD file is the one to use. It builds no markup and holds no `eval` |
| `sortablejs` | 1.15.7 | MIT | `sortablejs/sortable.core.esm.js`, imported by the combos page only | One export, no imports, no `innerHTML`, no `eval` |

Refresh by hand: download the new tarball into an empty scratch folder, compare its integrity string with the registry's, copy the same files, regenerate `VERSIONS.json`, and read the library's changelog for policy-relevant changes. A pin at least two weeks old is preferred, which is why Tabler is 1.7.3.

---

## Go Conventions

`AGENTS.md` states each rule in one line. This section holds the reason and the shape, so a rule is written once.

| Topic | Rule and reason |
|---|---|
| Context | Pass `ctx` first. A request path derives from the request context, so a client that leaves cancels the work it started. `context.Background()` is for start-up and shutdown only. A runner may keep its lifetime context in a field; a handler never does. |
| Goroutines | One owner starts it, one `ctx` stops it, and a test proves it exits. Bounded fan-out uses `errgroup` with `SetLimit`. The two on the hot path are the stream reader and the Codex peek; each ends when its body closes or the context ends. |
| Timers | `time.After` lives until it fires, so a loop uses `time.NewTimer` and `Stop`. A single bounded wait may use `time.After`. |
| Locks | Hold one around memory only, never around a network call, a channel send or a callback. Read-mostly state is built whole and swapped with `atomic.Pointer`. `platform/ttl` is that pattern for a cached read: no lock to serve, one shared load, no failed load kept. |
| Memory | The cheapest allocation is the one not made. Stream rather than buffer. Bound anything that grows from input. Preallocate when the size is known. Reuse a hot buffer with `sync.Pool`, and never pool a secret. |
| Bodies | Read and patch with `gjson`/`sjson`: a map round trip copies, reorders and loses precision. Read an outside body with `file.ReadCapped`. Compile a regexp once, and always drain and close a response body. |
| JSON | Encode and decode through `internal/platform/codec`, never `encoding/json` directly. The four holdout files keep it because the decoder's own types are load-bearing: token order, its own error types, and the aliases the codec re-exports. A test fails a new import. |
| Security | Validate at a trust boundary: client input, an upstream answer, a data file. Size, count, depth and charset are checked there and nowhere deeper. Randomness is `crypto/rand`, comparison is constant time, and nothing secret reaches a log. |
| Errors | Wrap with `%w` and a lower-case message naming the operation. A sentinel belongs to a package's contract and is tested with `errors.Is`. `panic` is for a start-up mistake, never for input. |
| Interfaces | Define one where it is used, with the methods that caller needs. Never for a single implementation, except a fake for a facade. |
| Build | amd64 builds target `GOAMD64=v1` in the Makefile, the Dockerfile and `.goreleaser.yml`: a newer level makes the compiler emit AVX2 instructions that kill the process with SIGILL on a CPU without them (small VPS nodes, Celeron and Pentium N-series). The dependencies' own SIMD code picks its path at run time, so v1 costs nothing there. `386` and `arm64` ignore the variable. `cmd/rllmx/default.pgo` is a CPU profile of the chat hot path (`BenchmarkChatHotPath`), read by `go build` on its own; after the hot path changes, `make pgo` writes a new one and the maintainer commits it. `tests/build_test.go` fails a build file that names another level or an ignore rule that hides the profile. |
| Commands | A new command is a file in `cmd/rllmx` that calls `internal/command`; the dispatcher runs only the commands it declares. A destructive command is one of those files and nothing else (`design doc 15`, `design doc 23`). |

### Package Layout

`internal/` holds five domain folders. Imports run down only, and a test fails an upward edge.

| Folder | Holds |
|---|---|
| `platform` | Infrastructure every other domain uses |
| `pkg/` | Wire-protocol code with an outside consumer, importing nothing of the program |
| `store` | Persistence and its formats |
| `access` | Who may call in |
| `llm` | Talking to a model provider |
| `gateway` | Request handling that joins them |

A package that outgrows about 25 files into a shared framework plus independent provider families splits into sub-packages. A sub-package imports its parent's framework and never a sibling. One wiring package per domain (`executor/mux`, `oauth/dialects`, `media/mux`) builds the provider table by explicit construction.

| Split | Shape |
|---|---|
| `translate` | One package per client format; the root holds the hub and the concerns |
| `executor` | One package per provider family |
| `media` | One package per family (openai, google, github, ollama, selfhosted, imaging, codex, antigravity, tts, stt, video) |
| `oauth` | One package per provider, with its table in `oauth/dialects` |
| `quota` | One package per provider, with its table in `quota/mux` |

`internal/server`, `internal/command` (the runtime and its `db`, `account`, `skills` and `system` families), `internal/providers`, `internal/rules`, `internal/bootstrap`, `internal/config`, `internal/web`, `internal/git`, `cmd/rllmx`, `tests` and `storage` sit at the top of the tree. None is reused for another purpose.

A package in `pkg/` imports no `internal/` package, takes no product type in its API and has an outside consumer. A package that encodes a persisted or wire format documents it beside the code, and a change to it is breaking.

### Wiring

`internal/bootstrap` builds the program: it loads the configuration, opens the logger, builds the typed wiring, constructs the gin server and returns the runners it starts, shutting them down in reverse start order. `internal/providers` holds the typed wiring each runner needs (the cache, the data pieces and the server), built in `New` and `NewHTTP`; `internal/config` loads the env file once into `settings.Config`, and `internal/platform/settings` owns every group, its default and its checks.

A product package never constructs one of these. It takes an interface defined where it is used (the logger, the store, the cache, the clock), so a test passes a fake. The three imports a handler always has are `gin`, `internal/platform/failure` and, for a body, `internal/rules`.

---

## Terminal Commands

Each command is a file in `cmd/rllmx` that declares its cobra command and flags and calls its logic in `internal/command` (or one of its families), which runs against the local store as `rllmx <name>`.

| Built | `db:backup`, `db:check`, `db:migrate`, `db:vacuum`, `db:import-config`, `db:import-analytics`, `db:export-plain`, `auth:mode`, `keys:create`, `keys:list`, `keys:revoke`, `password:reset`, `skills:sync`, `upgrade`, `health`, `version`. `tests/docs_test.go` fails when this row and the `Use` strings disagree |
|---|---|
| Tracked in | `design doc 23` |

| Rule | Detail |
|---|---|
| Store | The read-only connection (`sqlite_ro`, `mode=ro`; `sqlite_backup` for `db:backup`) for the command, or the writer connection for the three that change data (`db:vacuum`, `db:import-config`, `db:migrate`). `db:migrate` runs the server's own additive plan; every other command refuses a database whose schema is behind or missing. `db:migrate` may open the empty file a start-up leaves behind; a path with no file at all is refused by every command, so a mistyped `DB_DATABASE` makes no database. `db:import-analytics` refuses up front: `Store.Verify` fails with `ErrNeedsMigration` when the plan is not empty or plain secrets are still unsealed, so the import never runs against a database no process has opened yet. `db:import-config` refuses a missing or empty file and a destination whose schema plan is not empty, in the dry run as well and before it copies skills, instead of writing into a missing table. `db:check` reports the same plan problems instead of refusing. `db:backup` and `db:vacuum` look at no schema at all. A command can still leave an empty `data.sqlite` under `DATA_DIR` behind, because `config.Load` creates it when the database is inside `DATA_DIR` (`design doc 1`, Framework Choices) |
| Terminal | Refuse without one. Passwords come from the console context's `Secret` prompt only, never flags or environment, never echoed or logged |
| Verification | Dashboard password against the bcrypt hash, or `AUTH_INITIAL_PASSWORD` while no hash exists. Three attempts per run, 2 s pause after a wrong one, an empty answer never passes |
| `keys:create [--name]` | Prints the key once (name up to 64 characters, no control characters). Needs the `machine-id` file the server wrote |
| `keys:list` | Id, name, masked key, checksum class (`ok`, `mismatch`, `legacy`), `active` or `revoked` |
| `keys:revoke <id>` | Deactivates; a running server stops accepting it within 10 s |
| `password:reset` | Current password, then the new one twice, same rules as the dashboard. Stores the hash and bumps the epoch |
| `db:backup\|check\|vacuum\|import-analytics\|import-config` | Ask no password (they never reveal or change credentials). Confirmations: `docs/WORKFLOWS.md` |
| `db:export-plain` | Asks the dashboard password, then y/N unless `--yes`, then writes the copy under the backups folder. SQLite only |

The dashboard limiter lives in server memory and is not shared with the terminal. Anyone who can run a command can already read the files.

---
