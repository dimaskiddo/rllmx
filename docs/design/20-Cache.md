# Design 20: Cache (`internal/platform/cache/`)

**Status:** done

Every item is built. The breaker skips a down store: three consecutive failures leave it alone for 30 seconds, then one call tries it again. Measuring a stopped Redis's delay is an operator run, described under Measurement.

`Cache` is the cache. `internal/platform/cache` owns the wrapper and the two stores: grouped, generational keys (`<group>:<generation>:<key>`, so a group can be purged), credential groups pinned to memory, a read-through `Load` that runs the loader once per key, and fail-open. The memory store is in process; the shared store is go-redis, and a store that fails is treated as a miss.

| Store | Selected by | Notes |
|---|---|---|
| Memory | `default`: `memory` in `config/cache.go` | A `sync.Map` where each `Put` starts an expiry timer. No entry or byte cap, and `Get` returns the stored value, not a copy, so every key gets a TTL, values stay small and read-only, and unbounded groups (`limiter`, `response`) are bounded by key design |
| Redis | go-redis, used by shared groups only when `REDIS_HOST` is set; otherwise the cache is built `WithoutShared`. `REDIS_HOST`, `REDIS_PORT`, `REDIS_USERNAME`, `REDIS_PASSWORD`, `REDIS_DB` and the `REDIS_TLS*` group; with `REDIS_TLS=true` the client gets a `*tls.Config`, otherwise it opens a plain host:port and pings once at start | Also Valkey (never run against a real server). `rediss://` is not a spelling this program reads; other timeouts and retries are go-redis defaults |

### Fail Open

- `Put` returns an error and `Get` returns the default on a failure. Our wrapper in `internal/platform/cache` turns every error into a miss and every failed write into a no-op, so a request never fails because of the cache.
- A shared store that does not answer the start-up ping is not installed: every group stays in process memory, the failure is reported once, and a later failure is a miss. The wrapper also recovers a panic from the store and treats it as a miss.
- The first failure of the process is logged once, with no value and no panic text; later ones are silent. A breaker per store skips one that keeps failing: after three consecutive failures (a panic or a missing store) it is left alone for 30 seconds, then one call may try it, and a success closes it.

### Measurement

With `REDIS_HOST` pointing at a server, start the app, stop the server, and time a dashboard call that reads a shared group: the first read pays one failed dial and answers from its loader, later reads answer at once because the breaker is open. The breaker test in `internal/platform/cache` proves the fail-open path and the 30-second window with a fake clock; the number of milliseconds a stopped Redis adds is the operator's own observation, not a build item.

### Loading & Purge

| Item | Behavior |
|---|---|
| Load | `internal/platform/cache`'s `Load(ctx, group, key, ttl, fn)` is the read-through load, built on `golang.org/x/sync/singleflight` so concurrent callers of one key share a single load. The load runs on a context detached from the callers, so one that leaves does not fail the rest |
| Purge | A group's keys carry a generation number (`<group>:<generation>:<key>`) read from a counter key; a purge calls `Increment` on the counter, so older keys are never read again and expire by TTL. `Flush` clears a whole store and is not used for this |

### What Is Cached

Built: the node model list, the response-cache switch and the per-key flag, and the naming-filter flag.

| Value | Namespace and key | TTL | Dropped by |
|---|---|---|---|
| Naming-filter flag (`ccFilterNaming`), read from the effective settings the pipeline shares, which a settings write drops | `providers.cachedSettings` | 5 s | any settings write |
| Response-cache switch and limits (Built: `{enabled, ttl, maxKb}` with defaults filled in) | `settings` / `response` | 30 s | any settings write |
| Provider overrides (header values may be credentials) | `overrides` (memory only) / `all` | 30 s | any settings write |
| Per-key response-cache flag | `apikeys` / `rc:<key id>` | 10 s | `KeyStore.Changed`, which the key API calls when it writes the flag (`responseCache` on `PUT /api/keys/{id}`) |
| A user node's own model list. Key: SHA-256 of node id and base URL, so an edited address misses by itself; the value is the model list and never a credential. The assembled catalog is not cached: it is a few small reads per request | `models` / `node:<hash>` | 30 s | expiry only |
| Key lookups | `apikeys` / SHA-256 of the key | 10 s | `KeyStore.Changed` |

- A settings write calls `Store.OnSettingsChange` after commit: the app purges `settings`, `overrides` and `response`, and resets the selector's settings copy and the auth snapshot. Both hooks exist as of 2.6a, so a `requireLogin` change is seen by the next request. A write from another process (`rllmx password:reset`) is not announced, so it shows only after the TTL.
- The selector reads connections live, because locks and sticky counters change per request. `Selector.settingsDoc`, `auth.Snapshot` and `routing.Snapshot` are small typed copies held in process. The refresh-result cache (10 s, memory only, collapses concurrent renewals of one refresh token) is Built.
- One `routing.Snapshot` is shared by the pipeline, the catalog and the dashboard writes, which call `Invalidate` after an alias, combo or node write. A combo write also resets its `combo.Rotation` position and its `combo.Sticky` choice. The price table is read through its source on every request, and a pricing write resets and warms it, so no cache here waits out a TTL after a dashboard write.

### Namespaces

Only `settings`, `apikeys`, `models`, `limiter`, `response` and `toolcalls` may use the configured store. **Every other group, including one nobody listed yet, is read and written through `Cache.Store("memory")` only**, so a new credential-bearing group is safe by default. The allow-list lives in one unexported function in `internal/platform/cache`, which picks the store itself; product code names a group and never a store.

| Namespace | Holds | Backend |
|---|---|---|
| `settings` | Secret-free settings projections | Configured driver |
| `apikeys` | Key lookups, keyed by SHA-256 of the key | Configured driver |
| `models` | Model catalog state and live-catalog lists | Configured driver |
| `overrides` | Provider override headers | Memory only (not on the Redis list) |
| `limiter` | Login failure counters | The memory store always applies (the in-process floor), plus the configured store when it is Redis. Counters are small and expire by TTL, so the store's missing size cap does not matter |
| `response` | Cached completions | Configured driver |
| `toolcalls` | Gemini thought signatures by tool call, so a client that drops one does not break the next turn, owned by the Gemini codec in `internal/llm/translate`. Key: SHA-256 of the API key id and the call id, never the bare id; value: model family and signature; 1 hour; a signature is never offered to a model of another family | Configured driver |
| `thinking` | The signed thinking blocks Anthropic issued, kept for a client that cannot send them back, and the signatures it issued (`D521`, `D522`, design doc 07). Key: SHA-256 of the API key id, provider and tool call id, or of the key, provider, model and the signature; value: the blocks as JSON, bound to model and account, or one byte; 1 hour for a turn, 12 hours for a signature; 1,000 turns and 64 MiB, 50,000 signatures | Memory only: it holds the model's reasoning text and a signature tied to the account |
| `quota` | Per-connection quota readings and the Codex refill list (`<connection>/credits`), five minutes; a spend drops both entries. Holds no credential. The auto-ping runner reads through it, so a just-reset window can be warmed up to five minutes late (D369, D463) | Memory only |
| `connections` | The Copilot token a GitHub account's requests carry, for 10 s after it is minted so concurrent requests share one mint (`oauth.Minter`); the account's own copy lives sealed in its provider data | Memory only |
| `refresh` | Refreshed credentials (10 s result cache) | Memory only |
| `oauth` | Login sessions with PKCE verifiers or private keys (reserved: the store is an in-process map, because `Begin` has to be one atomic step) | Memory only |
| `discovery` | One identity provider's OpenID metadata and signing keys, 1 h, dropped when the settings row is written | Memory only: it holds no credential, but a sign-in must finish on the instance that started it, so sharing it buys nothing |
| SSO stores (not a group) | Pending sign-ins (`internal/access/sso`, 10,000, ten minutes) and the SAML assertion replay set (`internal/access/saml`, 100,000, until the assertion's own expiry, a day at most) | Dedicated in-process maps with their own caps, never Redis: a sign-in must finish on the instance that started it, and a shared replay set would put a lock on the request path for nothing |

- `internal/providers` builds the go-redis client from `REDIS_HOST`, `REDIS_PORT`, `REDIS_USERNAME`, `REDIS_PASSWORD` and `REDIS_DB`. A non-loopback `REDIS_HOST` with TLS off is reported once at start: the connection is not encrypted (the notice comes from the configuration gate, design doc 17).
- `REDIS_TLS=true` connects over TLS 1.2 or newer. `settings.LoadCache` builds the `*tls.Config`: the server certificate and its name are always verified (`InsecureSkipVerify` is never set, and no variable can set it), against the system roots or the PEM CA in `REDIS_TLS_CA_FILE`; the name checked is `REDIS_HOST`, or `REDIS_TLS_SERVER_NAME` when the certificate was issued for another. `REDIS_TLS_CERT_FILE` with `REDIS_TLS_KEY_FILE` supply a client certificate (both or neither). Each file is read bounded to 1 MiB. A value that is neither `true` nor `false` for `REDIS_TLS`, a missing or empty file, a half-set client pair or a TLS file option with TLS off stops the start with the variable's name and never its value or path, so a typo cannot send the password in clear text. `config.Load` then stores the result where the driver reads it. `REDIS_USERNAME` selects an ACL user.
- The driver prints its first failed connection through its own channel, not ours, so a wrong `REDIS_HOST` can appear in that one line; the configured password, certificate paths and file contents never do.
- Someone who can write to Redis can lock people out of the dashboard but cannot lift a lock, because the in-process floor holds.
- Several instances: see design doc 24 for the supported topologies, the per-instance state and the sticky-routing requirement. The `limiter` group carries the login lock copy and the SAML assertion claims, written with `Cache.Add` (an atomic set-if-absent that never refuses what it could not check).

### Response Cache

Off by default. Built: `internal/gateway/pipeline/response_cache.go` (switches, key, lookup, store), `internal/gateway/pipeline/canonical.go` (the canonical body), `cache.Budget` (the in-process bound) and `repository.KVRepo.ResponseCacheEnabled`. No reference has a response cache, so there is no reference behavior to follow or diverge from.

| Item | Behavior |
|---|---|
| Switches | Setting `responseCache` `{enabled, ttlSeconds, maxEntryKb}` **and**, per API key, kv scope `rllmResponseCache` (key = key id, value `{"enabled":true}`; no row, a malformed row or a value other than a JSON `true` is off). Both must be on; a failed read of either is off. `ttlSeconds` defaults to 3600 and must be 1 to 604800, `maxEntryKb` to 512 and 1 to 4096; a missing or out-of-range value takes the default, because `Effective` merges defaults only at the top level. The setting is read through the `settings` group (30 s) and the flag through `apikeys` (10 s) |
| Applies to | A non-stream request from a real API key (not the anonymous local caller) that sends `X-Rllm-Cache: use` or an explicit `temperature` of exactly 0 (`temperature`, `generationConfig.temperature`, `options.temperature`; an absent, `null` or string value does not count). `X-Rllm-Cache: bypass` wins over a zero temperature. A request body over 4 MiB, or one whose JSON repeats a key at any depth, is not cached: the codecs read the first of two equal keys and `encoding/json` the last, so such a body has no single meaning to key on |
| Key | SHA-256 over length-prefixed parts: API key id (first), client format, provider, resolved model, effective thinking (mode, level, budget), and the canonical body (the JSON without the top-level `stream`, keys sorted at every depth, numbers kept as written). Two keys never share an entry. The context marker (`[1m]`) is not a separate part: it is stripped from the model name before the body is read, changes nothing upstream, and so shares the plain request's entry. **The client tool joins the key **, after the provider, because the Claude request shape (D216) makes the upstream body depend on it; the thinking display joins it too. The saver fingerprint joins it: the enabled switches, both levels, both activation modes, the user-message flag and a hash of the custom prompt and sidecar address, so an answer produced with one configuration is never served for another (`design doc 10`). The skill fingerprint joins it last: the installed-set signature, the stored switch, mode and every `config_schema` value of each installed skill, the matched rule ids, and the catalog router's switch and bounds (`design doc 11`). A request whose auto plan was written into it is not cached at all, because the key hashes the client's body before the plan exists (`design doc 11`, divergence 415) |
| Never cached | Non-200 answers, answers that contain tool calls (in the message or the finish reason), entries over `maxEntryKb` or 4 MiB, streams |
| Hit | The lookup runs after the model is resolved and before the image prefetch, the translation and any account selection. The stored client-format body is written as one 200 `application/json` response with `X-Rllm-Cache: hit`. No account is selected, no lock or counter is touched, no upstream call. The usage row has `cached` set, status 200, the resolved provider and model, no connection, attempt 0, cost 0, and replays the first call's prompt, completion, cached and reasoning counts (`CacheWrite` is 0). The stored body already carries the client buffer (D218) |
| Headers | `X-Rllm-Cache: hit` or `miss` on a delivered 200 when the cache was consulted; a miss is reported whether or not the answer was then stored. An error answer carries none. `bypass` skips lookup and store and adds no header. The header is on the CORS expose and allow lists |
| Invalidation | Any settings write through the store purges the `settings` and `response` groups, so a switched-off cache stops answering at once. A write from another process (`rllmx password:reset`) shows after the 30 s projection TTL, and cached answers last at most their TTL. Node and connection edits do not purge |
| Redis | Cached completions leave the process when `REDIS_HOST` is set; use `REDIS_TLS=true` unless Redis is on this machine or a trusted network. A Redis with persistence on writes answers to its own disk, which is the operator's choice. This program writes an answer to no file and no log, and an entry holds no request text and no credential |
| Limits | The memory store has no size cap, so `cache.Budget` bounds the response group in process: it stops storing at `CACHE_RESPONSE_MAX_ENTRIES` (1000) or `CACHE_RESPONSE_MAX_MB` (64), whichever comes first, counting sizes and expiry times only. With `REDIS_HOST` set there is no budget; the server's own limit applies. Quota step counts a hit like any usage row unless decided there. Two identical requests that miss together both call the upstream and both store the same key |

**Semantic layer.** On by default under an enabled cache. With `semantic.embeddingModel` set to a provider/model, an embedding is taken for the last user turn of a cacheable request (one user turn, at most three messages, no tools) and compared with the vectors already stored for the same request shape (same identity, format, provider, model, thinking, savers, skills, and a body whose last user text is blanked). A score at or above `semantic.threshold` (0.80-0.99, default 0.92) reads the exact entry that vector names. The answer itself never leaves the response group, so TTL, budget and purge apply unchanged; the index holds unit-length vectors and exact keys only, 256 per bucket and 10,000 in total, oldest evicted, per process. A hit answers with `X-Rllm-Cache: hit` and `X-Rllm-Cache-Similarity`; a stale exact entry is a miss and is dropped. The embedding call goes through the media pipeline with a usage row, so its tokens and cost are recorded. With no embedding model, or an embedding failure, the cache stays exact-only.

### Cache Policies

The `responseCache` setting may hold `policies`, a list of at most 32 rules written on the Settings page's Response cache card. Each rule is `{route, model, mode, threshold, ttlSeconds, exclude}`. **The first rule that covers a request decides** (list the specific before the general); a request no rule covers uses the global settings exactly as before.

| Field | Meaning |
|---|---|
| `route` | The client API: `chat`, `messages`, `responses`, `gemini` or `ollama`. Empty covers every route |
| `model` | A glob (`gpt-*`) over the model name the client sent, the name it was routed to, or `provider/model`. Empty covers every model. A glob that does not parse covers nothing |
| `mode` | `off` (the request never touches the cache), `exact` (exact answers only, the similarity layer is off for it) or `semantic` (exact, then similar). A rule never lifts a global limit: `semantic` still needs the global embedding model, and an enabled cache |
| `threshold` | Replaces the global similarity threshold for this rule, 0.80 to 0.99 |
| `ttlSeconds` | Replaces the entry lifetime for this rule, up to 7 days |
| `exclude` | Request kinds this rule never serves: `tools`, `nonzero-temperature`, `attachments`, `tool-results`, `thinking`. They are read from the request the client sent, before a saver or a skill changes it |

**An unreadable rule list closes the cache.** A rule list that cannot be read (not a list, an unknown field, an unknown mode, route or exclusion, a bad type, more than 32) makes the whole list unreadable, and an unreadable list serves **nothing** from the cache until it is fixed: dropping one bad rule would turn a cache an operator narrowed into one that is wide open. The save refuses such a list with a 400 through the same check (`pipeline.ValidCachePolicy`), so the dashboard cannot write one.

**Context in the similarity match.** The bucket a similar request is looked up in already holds the key id, the client format, the provider and model, the tool, the thinking decision, the saver and skill fingerprints and the whole body with only the last user text blanked, so a different system prompt, earlier turn or setting is a different bucket. Two further guards were added with the rules: a conversation that holds a **tool result, a tool call or an attachment** never takes the similarity layer at all, because the sentence it ends on is not where its meaning is; and the existing limits stay (at most three messages, no tools).

**Isolation.** Every key and every bucket starts with the calling API key's id, and the anonymous local caller never reaches the cache, so one key, user or tenant never reads another's answer; a test pins this for the exact and the similar layer.

**Bypass.** `X-Rllm-Cache: bypass` still wins over every rule and skips lookup and store; a rule `off` does the same for the requests it covers. A response from a request a rule covered carries `X-Rllm-Cache-Policy: <position>` (the rule's place in the list, never its text) beside `X-Rllm-Cache: hit|miss`.

**Metrics.** `rllmx_cache_lookups_total{layer,result}` counts each decision of a request that asked for the cache (`layer` exact or semantic, `result` hit, miss or bypass), written at zero for every combination so a rate has a series; `rllmx_cache_similarity` is a histogram of the score of each semantic hit (`docs/METRICS.md`). The older `cached` label on `rllmx_requests_total` stays.

### False positives and thresholds

Similarity is weaker than equivalence. Two requests can be 0.99 alike and ask for different things: "why does this fail" with two different stack traces behind it, a code question with two different files open, the same words in two different conversations. The cosine of an embedding measures wording and topic, not intent, context or what the answer will be used for.

| Use | Setting |
|---|---|
| Coding agents, debugging, anything with tools | A rule `exact` (or `off`) with `exclude` `tools` and `tool-results`. The built-in guards already keep a conversation with a tool result or an attachment out of the similarity layer, but a plain-text debugging question is not caught by them |
| Chat and question answering over fixed knowledge | `semantic` at 0.95 or higher; 0.92 (the default) accepts paraphrases and will sometimes accept a different question |
| Anything where a wrong answer costs more than a repeated call | `off`, and the header `X-Rllm-Cache: bypass` on the one call that needs a fresh answer |
| Non-deterministic work (creative writing, sampling above 0) | `exclude` `nonzero-temperature`: a cached sample is one draw, replayed |

Watch the histogram: a score crowding the 0.80 to 0.90 buckets says the threshold is lower than the use can bear, and a hit ratio near zero at 0.99 says the layer is not earning its embedding call.

Non-hit pricing is unchanged: provider-reported cached tokens at the cached rate (the input rate when none is set), cache writes at the write rate. This is the shape OpenRouter and OpenCode Zen price with.

---

## Divergences

Deliberate differences from the references in this area. Numbers are stable and cited from other docs.

| # | What we do differently | Why it is better |
|---|---|---|
| 189 | Store is shared cache (memory, Redis, Valkey) under `toolcalls` namespace; key is hash of API key id + call id only; 1 hour; one signature per entry (16 KiB); no disk tier; signature read back only by a model of the family that issued it | Bare id would let one API key guess another's entry; lost signature costs one re-ask |
| 461 | The semantic layer is in process: a linear scan over unit vectors, 256 per request shape and 10,000 in total, no vector store, non-streaming chat only, threshold 0.92 and no partition header | Bifrost requires Redis/Weaviate/Qdrant/Pinecone and a mandatory cache key; this build has no vector store and no dependency budget for a vector store, so it trades cross-instance sharing for none added |
| 475 | Redis can be reached over TLS: `REDIS_TLS`, `REDIS_TLS_CA_FILE`, `REDIS_TLS_SERVER_NAME`, `REDIS_TLS_CERT_FILE` with `REDIS_TLS_KEY_FILE`, and `REDIS_USERNAME`; the reference has no Redis at all **(new feature)** | A cache that holds completions and a password can leave the machine, so the connection can be encrypted and its server verified, with no way to turn the verification off |
| 477 | The response cache can be narrowed per route and model by an ordered rule list, a rule can switch it off, keep similar answers out, replace the threshold or the lifetime, or refuse a request kind, an unreadable list serves nothing, and a conversation with a tool result or an attachment never takes the similarity layer; the reference has no response cache at all **(new feature)** | A coding agent's debugging request and a chat question need different safety from one cache; the operator states which, and a mistake in stating it closes the cache instead of opening it |
| 23 | TTL cache (memory or Redis), singleflight loading: key lookups, secret-free settings projection, provider overrides (memory only), model catalog state. Connection lists live; refresh-result cache Built. Credential namespaces memory-only; any failure a miss; settings or catalog write drops entries | Lower latency; one node fetch per window instead of per call |
| 24, 148 | Optional, off by default, on only when setting and API key's own flag both on; key starts with API key id; no streams, errors, tool-call answers. Hit recorded `cached` at zero cost, replays first call's token counts (reference has no cache, so no rule to follow) | **New feature** |
| 199 | Retired: the cache is `internal/platform/cache` with its own stores | Recorded so the number stays citable (architecture choice) |

---

## Remaining work

Built and tested: `internal/platform/cache` (groups, generational purge, the memory-only credential groups, `Load` with singleflight, fail-open, `Budget`), the node model list in the `models` group and the response cache.

- [x] The response cache: switches, key, lookup, store, header, budget, the kv reader, the purge on a settings write
- [x] The first readers of the cache: the node model list, the response-cache projection and the per-key flag
- [x] Writing the per-key flag (`responseCache` on `PUT /api/keys/{id}`), calling `KeyStore.Changed`, and removing the kv row when a key is deleted: the key API
- [x] Writing the `responseCache` setting: `PATCH /api/settings`
- [x] Client tool in the key

---

## Findings

One row per lesson; the decision is what the code does because of it.

| Finding | Decision |
|---|---|
| The Redis `GetInt64` returned 1 for a missing counter, so a group's first purge raised it from 1 to 1 and did nothing. | Both stores answer 0 for a missing counter. |
| A filtered answer could be cached and replayed. | `storable` refuses an answer whose finish is `content_filter`. |
| A plain read-through would run the loader once per waiter. | `internal/platform/cache.Load` adds singleflight. |
| The framework's memory store has no size cap and arms one timer per `Put`. | `cache.Budget` bounds entries and bytes in process. |
| Two JSON readers disagree about which of two equal body keys wins. | The cache keys a canonical body and refuses a repeated top-level key. |
| 4.97: Redis was reachable only in clear text, with a start-up warning when it was not on this machine. | `REDIS_TLS` and its CA, server-name and client-certificate options build a verified `*tls.Config` that `config.Load` hands the driver; the warning now points at `REDIS_TLS`. |
| 4.99: the cache could only be switched on or off for everyone, and its similarity layer matched a sentence with no regard for the tool result or attachment behind it. | Per route and model rules (mode, threshold, lifetime, exclusions), an unreadable list that serves nothing, a conversation with a tool result or an attachment kept out of the similarity layer, `X-Rllm-Cache-Policy`, and `rllmx_cache_lookups` and `rllmx_cache_similarity` (this doc, `docs/METRICS.md`). |
| 4.144: the in-memory counter ignored an expired entry and dropped its TTL, so it disagreed with Redis, and the shared store's client was never closed and used the library's default logger and retry budget. | An expired counter reads as zero and the raised one keeps its expiry. The client's lines go through the redacting logger, one dial/read/write second and no retries bound a failing server, and the pool closes at shutdown. |

**A TLS Redis to try it against** (the maintainer's check; the unit tests use a generated CA and a local TLS listener):

```bash
# a server certificate for the name you will connect to, signed by your own CA
docker run --rm -p 6380:6380 -v "$PWD/tls:/tls:ro" redis:7 \
  redis-server --port 0 --tls-port 6380 \
  --tls-cert-file /tls/server.crt --tls-key-file /tls/server.key --tls-ca-cert-file /tls/ca.crt \
  --tls-auth-clients no

REDIS_HOST=localhost REDIS_PORT=6380 REDIS_TLS=true REDIS_TLS_CA_FILE=./tls/ca.crt rllmx
```

Use `REDIS_TLS_SERVER_NAME` when the certificate is not issued for `REDIS_HOST`, and `REDIS_TLS_CERT_FILE` with `REDIS_TLS_KEY_FILE` when the server runs with `--tls-auth-clients yes`.
