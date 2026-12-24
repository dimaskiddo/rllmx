# Design 03: Request Pipeline (`internal/gateway/pipeline/`)

**Status:** done

A library reached by `POST /v1/chat/completions`; `internal/gateway/pipeline` has no HTTP types.

- `Pipeline.Handle(ctx, Input, Opener) Output` parses the body through the client codec, resolves the model, translates once, walks the provider's accounts, answers and enqueues exactly one usage row on every path.
- An answer is a relayed stream, a forced stream collected into JSON, or a buffered body translated back.
- The handler builds the `Input`, supplies the `Opener` that starts the client's stream and writes an `Output` that is not `Streamed`.
- The stream opens on its first frame, so an upstream that fails before sending anything still gets a plain error and the next account is tried.

```mermaid
flowchart TD
    A[Parse body, session id] --> B[Key check, key access, key quota]
    B --> C{Claude CLI probe?}
    C -- Yes --> D[Answer locally, one usage row]
    C -- No --> T[Tool-loop check]
    T --> E[Skills, Auto Plan]
    E --> F[Capabilities: vision, pdf, audio, video]
    F --> G[Combo expansion or single model]
    G --> H[Account loop]
    H --> I[Core for one account]
    I --> J{Upstream OK?}
    J -- No --> K[Classify, lock, exclude, next account]
    K --> H
    J -- Yes --> L[Stream, SSE to JSON, or translate body]
    L --> M[Enqueue one usage row]
```

| Stage | Behavior |
|---|---|
| 1. Parse | Parse the body; strip the `[1m]` marker from `model`; resolve a session identity (design doc 11) |
| 2. Key checks | `requireApiKey`, key access, key quota (design doc 21) |
| 3. Bypass | A Claude CLI user agent's warmup, `count` probe, title probe, prefill `{`, or (setting `ccFilterNaming`) topic-naming probe is answered locally in the client's format with one fixed text. One usage row, no tokens, no provider |
| 3a. Tool-loop check | Refuses by default, for a row that never stored `toolLoopMode` (`design doc 17`). Reads the canonical request, so every client format is covered once. An assistant turn with its tool calls is one signature: SHA-256 of each call's name, its arguments in canonical form (keys sorted, numbers as sent, empty arguments an empty object) and whether its result was an error (only an OpenAI or Claude client reports that). Looks at the latest 20 messages. The same signature three turns in a row is a **repeat**; two different signatures alternating twice (A, B, A, B) is a **cycle**; a plain assistant or user text turn ends the run. `nudge` appends one fixed sentence to the first system turn (tool calls and results untouched; the turn misses the upstream prompt cache and the request stays out of the response cache). `block` answers 400 `invalid_request` in the client's format before any account, plan, router or embedding call. Arguments that are not one JSON object, repeat a key or run past 16 KiB, and any unreadable message, leave the request unchanged. The router's own calls are never checked. The route line gains `LOOP <mode> <kind>×<n>`, a block writes one `TOOL-LOOP` line, and `rllmx_tool_loop_interventions` counts by mode and kind; no argument, output or prompt text is kept or logged |
| 3b. Guardrails | Off by default (the `guardrails` setting, `design doc 25`). Scans the canonical request once for secrets and personal data. A request an enforcing mode cannot vouch for (over the scan limit, a failed check) is a 400, an unreadable policy with none loaded a 503. The rewrite and any `block` are decided per destination in step 7 of the core, so an exempt combo member can still answer |
| 4. Skills, Auto Plan | May prepend prompts or reroute the model (design doc 11) |
| 5. Capabilities | `translate.DetectNeeds` reads the input kinds the current turn carries (vision, pdf, audio, video); `Needs.Met` compares them with a model's capability row. Older turns never count. The combo handling is the caller; a single model is not rerouted |
| 6. Combo | Expand a combo (design doc 4), or use the single model |
| 7. Account loop | Select an account, refresh its token if due, run the core, classify a failure, lock, exclude, retry with the next account (design doc 5) |
| 8. Core | See below |
| 9. Usage | Enqueued as one metadata-only row when the stream completes |

**Core for one account:**
1. Detect the source format: endpoint first, then body shape.
2. Target format: a model's declared format, a provider's lossless transport for the source format, or the registry default. Custom OpenAI-compatible nodes map to `openai` or `openai-responses`, Anthropic-compatible nodes to `claude`.
3. Apply the provider thinking override and the upstream model id.
4. Streaming: the client's `stream`, unless the provider forces streaming or the model is an image model. `Accept: application/json` (without `text/event-stream`) turns off a stream the format starts by default (Ollama) when the body has no `stream` field; an explicit `stream: true` and a Gemini URL action are never overridden.
5. **Native passthrough** when client and provider speak the same native dialect (Claude Code to Anthropic, Gemini CLI, Antigravity, Codex). The client tool is read from headers only (user agent, `x-app`, `originator`) and never trusted for access. On an Anthropic-format endpoint that the router does not disguise (the API-key `anthropic` entry and Anthropic-typed nodes), a Claude Messages client's body reaches the upstream with only `model` replaced: system blocks, `cache_control`, typed tools (`strict`, `defer_loading`), `context_management`, `safeguards`, mid-conversation `role: "system"` and `output_config` arrive as sent. The decision is taken after every router stage has run, and the request steps back to the translated path when one of them changed it: a saver that compacted something, a skill or rule prompt, a plan, a loop nudge, a guardrail rewrite, a thinking level the operator fixed, or a combo shape (a fusion panel member or a capacity-adapter member). It also steps back for a body that repeats a top-level key, and for a login disguised as Claude Code, whose request is rebuilt for the tool's own wire. The model's parameter rules and the combinations Anthropic refuses are applied to the native body as they are to a translated one. Other Claude-format vendors stay translated.
6. Otherwise strip modalities the model cannot read, prefetch remote images, translate. The body is written once per request; Kiro and CommandCode carry the account-bound conversation id inside it, so their body is written again for each account tried.
7. Apply the guardrails to this destination (redact, mask or refuse; `design doc 25`), de-duplicate tools; run token savers, then the skill routers (fail open, with a bypass header for each).
8. `Executor.Execute`. On 401 or 403, refresh credentials (up to three tries), persist them, run once more.
9. Non-OK upstream: parse the error and return it to the account loop. OK: stream it, convert SSE to JSON, or translate a non-stream body. An OK answer whose type is HTML, or is neither a stream nor JSON on a streaming call, is a 502 in the client's shape with the page title; nothing is locked or cleared.

---

## Parity: Client API

| Endpoint | Package | Status |
|---|---|---|
| `POST /v1/chat/completions` | `internal/server/handler` | done |
| `X-Rllm-Cache` header: request `use`/`bypass`, response `hit`/`miss` | `internal/gateway/pipeline`, `internal/server/handler` | done |
| `POST /v1/messages` | `internal/server/handler` | done |
| `POST /v1/messages/count_tokens` | `internal/server/handler`, `internal/llm/translate` | done |
| `POST /v1/responses`, `/v1/responses/compact` | `internal/server/handler` | done (compact is a plain Responses call for every provider but Codex; a Codex call goes to the upstream `/compact` path and the JSON answer is forwarded as sent, D120) |
| `POST /v1beta/models/{m}:generateContent`, `:streamGenerateContent` | `internal/server/handler` | done |
| `GET /v1/models`, `/v1/models/info`, `/v1/models/{m}`, `GET /v1beta/models` | `internal/server/handler`, `internal/gateway/catalog` | done |
| `POST /v1/api/chat` (Ollama) | `internal/server/handler` | done (NDJSON by default, JSON for `stream:false` or `Accept: application/json`; D136) |
| `POST /v1/embeddings` | `internal/gateway/media` | done |
| `POST /v1/images/generations` | `internal/gateway/media` | done |
| `POST /v1/audio/speech`, `/transcriptions`, `GET /v1/audio/voices` | `internal/gateway/media` | done |
| `POST /v1/videos/*`, `GET /v1/videos/{id}` | `internal/gateway/media` | done (a web video answers the completed job and a poll of it is a 404, D317) |
| `POST /v1/search`, `POST /v1/web/fetch` | `internal/gateway/media` | done |
| `POST /v1/systemone` | `internal/gateway` | deferred (the smart strategy is built, D338; nace and v1m serve this route, design doc 8) |
| URL rewrites (`/codex/*`, `/responses`, `/v1/v1/*`, `/systemone`; ref `next.config.mjs`) | `internal/server` | done (pre-guard; non-canonical paths refused) |

---

## Parity: Pipeline Stages

| Stage | Reference | Package | Status |
|---|---|---|---|
| Guard (key, session, loopback) | `dashboardGuard.js`, `sse/services/auth.js` | `internal/server`, `internal/access/auth` | done |
| Key access restriction | `sse/services/keyAccess.js` | `internal/access` | done (enforced per request; D325 is retired) |
| Session identity | `utils/sessionManager.js` | `internal/gateway/conversation` | done (client-named id by reference priority, else opening assistant text, else per connection, two-hour life; `Bound` keyed hash; the pipeline reads it once an account is chosen: the Claude user id and session header, a keyed hash for Codex's `session_id`, and the same keyed hash for Kiro's `conversationId` and CommandCode's `threadId`, D429; continuity store) |
| Bypass (warmup, title) | `utils/bypassHandler.js` | `internal/gateway/pipeline` | done |
| Capability detection (current-turn needs: vision, pdf, audio, video) | `services/combo.js` (`detectRequiredCapabilities`) | `internal/llm/translate` | done (`DetectNeeds`, `Needs.Met`; the combo order reads them) |
| Capacity adapter (fallback pools per capability) | `services/capacityAdapter.js` | `internal/gateway/combo`, `internal/gateway/pipeline` | done (D337 retired; an adapter model's history is trimmed only when it does not fit its window, D488) |
| Model resolution, aliases, nodes, inference | `services/model.js`, `sse/services/model.js` | `internal/llm/routing` | done (resolver, snapshot; D80-81) |
| Combos: fallback, round-robin, smart (System One), fusion | `services/combo.js`, `services/systemoneRouter.js` | `internal/gateway` | done (D335 to D338) |
| Empty-stream failover | `services/emptyFailover.js` | `internal/llm/stream` | done |
| Request-scoped 4xx combo advance | `services/combo.js` | `internal/gateway` | done |
| Account selection and strategies | `sse/services/auth.js` | `internal/gateway/account` | done |
| Error rules and backoff | `config/errorConfig.js`, `services/accountFallback.js` | `internal/gateway/account` | done |
| Per-model locks (`modelLock_*`) | `sse/services/auth.js` | `internal/gateway/account`, `internal/store/repository` | done (write and clear in `internal/store/repository`, read by the selector) |
| Token refresh: proactive, reactive, background, dedup | `services/tokenRefresh*`, `sse/services/backgroundTokenRefresh.js` | `internal/llm/oauth` | done |
| Format detection, transport, target format | `services/provider.js` | `internal/gateway/pipeline` | done (endpoint decides the client format; a model's `targetFormat`, else the transport format; nodes by type and `apiType`) |
| Native passthrough | `utils/clientDetector.js` | `internal/gateway/pipeline` | done (the stream layer passes through when client and upstream formats are equal, whatever the client tool; client tool detection from an allow-listed header set (`pipeline.PickHeaders`); a Claude Code client keeps its own shape; Claude normalization in `internal/llm/translate`, D142; the Codex and Gemini CLI body shapes). On uncontested Anthropic endpoints a Claude body goes byte-for-byte except `model`, and the client's `anthropic-*` request headers and open `anthropic-beta` list are forwarded; response headers `retry-after`, `x-should-retry` and `anthropic-ratelimit-*` and the upstream error body return unchanged (D544) |
| Claude request preparation (`prepareClaudeRequest`) | `translator/formats/claude.js` | `internal/llm/translate` | done (D118) |
| Tool-name adaptation | `utils/claudeCloaking.js` | `internal/llm/translate`, `internal/gateway/pipeline` | done |
| Executor base, retry, URL fallback | `executors/base.js` | `internal/llm/executor` | done; the `baseUrls` fallback (D291) (in-place retry by status, data overrides, 2 s default delay; a 401 or 403 on a login renews its token and retries once, D222 retired) |
| Streaming: SSE parse and emit, usage, timers | `utils/stream.js`, `streamHandler.js` | `internal/llm/stream` | done |
| Forced SSE to JSON, non-stream translation | `handlers/chatCore/*` | `internal/llm/stream`, `internal/gateway/pipeline` | Built (`Collect` for a stream-only provider; a buffered body through the codecs) |
| Usage save, daily aggregate, cost | `src/lib/db/repos/usageRepo.js` | `internal/store/analytics`, `internal/gateway/pipeline` | done (one row per request on every path with price and error class; the readers and routes serve the dashboard, design doc 16) |
| Response cache (opt-in, per key and global, no streams or tool-call answers), with an optional similarity lookup over an exact miss | none in the references | `internal/gateway/pipeline`, `internal/providers` | done (lookup after resolution and before translation, store in `deliver` after the account accepted; a hit selects no account and its row is `cached` at cost 0; the semantic layer embeds the last user turn once per stored answer; D24, D148, D461) |
| Request details (body dumps) | `src/lib/db/repos/requestDetailsRepo.js` | none | out |
| Live-catalog guards: kiro, codex, cursor, kimchi, qoder (extended) | `handlers/chatCore.js` | `internal/gateway/catalog` | done (`internal/llm/catalog`) |

---

## Remaining work

**What a request logs (D439).** At Info, one route line per attempt after the savers and skills ran (`POST <asked> → <provider>/<model> · FMT a→b · STREAM|JSON · N MSG · [N TOOL] · [THINK level] · [COMBO "name"] · ACC <connection> · try N`), one feature line when anything acted or a saver was on with nothing to act on (`RTK n` or `RTK skipped`, `CAVEMAN level` or `CAVEMAN skipped`, `PONYTAIL level` or `PONYTAIL skipped`, `CUSTOMPROMPT nc`, `HEADROOM`, `SKILL id(how)`), and one closing line (`id=… DONE ms · TTFT ms · IN n (CACHE ↻n) · OUT n · status`). Ids, levels and counts only, never prompt text, an address or a key. The lines in `skills.go`, `savers.go`, `rules.go` and `plan.go` stay at Debug.

The engine, every chat route, the model catalog and the response cache are built.

- [x] Parse, resolve, target format, the account loop, the per-account core, the usage row on every path
- [x] Request-scoped 4xx handling, per-format error bodies, HTML upstream error cleanup (a 2xx HTML page or non-stream type on a streaming call is a 502, D149)
- [x] The `POST /v1/chat/completions` route, the handler, the lazy pipeline source in `internal/providers`, bypass, image prefetch
- [x] `/v1/messages`, `/v1/messages/count_tokens`, `/v1/responses`, `/v1/responses/compact`, `/v1beta/models/*`, `/v1/api/chat`, the `Accept: application/json` rule, the NDJSON opener
- [x] The model catalog routes
- [x] The response cache
- [x] Key checks and combos
- [x] Token savers (`design doc 10`, step 3.1)
- [x] Skill prompts: the local and catalog routers on the hub request, after the savers (`design doc 11`, step 3.2)
- [x] Skills and auto plan (`design doc 11`, steps 3.2 to 3.4)
- [x] Capability detection (vision, pdf, audio, video): `translate.DetectNeeds` and `Needs.Met`, current turn only; the combo order reads it
- **Done when:** every endpoint passes golden and end-to-end tests with `-race`; the same prompt through OpenAI, Anthropic, Responses and Gemini yields consistent usage rows.

---

## Divergences

Deliberate differences from the references in this area. Numbers are stable and cited from other docs.

| # | What we do differently | Why it is better |
|---|---|---|
| 49 | Connection aborted | Truncation visible |
| 192 | Short instruction text of our own writing (reference's is the official prompt, which we do not copy) | Backend refuses a request with no instructions |
| 120 | Never written into the body; the upstream `/compact` path is chosen for Codex only, by the route; any other provider gets a plain Responses call. The compaction answer is forwarded as sent | Strict upstreams reject unknown fields |
| 220 | Locks clear only after the answer is accepted: a non-empty body that parsed, or a stream that delivered an event. A page, an empty body or a broken stream clears nothing and locks nothing (reference clears on the status line) | A 200 with junk does not heal an account |
| 221 | A non-stream upstream body has a total time cap (10 minutes); the reference has none | A server that sends headers and goes quiet cannot hold a request for ever |
| 223 | A bypass reply is a typed response written by the client's own codec, and a prefill `{` matches plain string content too. The reference builds an OpenAI reply by hand and translates it: Claude non-stream came back with empty content and no stop reason, Claude streams ended with `[DONE]`, OpenAI streams carried a stray `data: null`, and a missing `stream` meant a stream | Well formed in every client format; a missing `stream` is false (D191) |
| 439 | Every request leaves a route line (what the client asked for, the provider and model it went to, the formats, stream or JSON, message and tool counts, the thinking level, the combo and the account), a feature line when a saver or a skill acted, or a smart saver did not match its topic and says `skipped` (RTK count, the Caveman and Ponytail levels or their skip, the custom prompt length, each skill and how it was chosen) and a closing line (time, first token, tokens in with the cache read, tokens out, status). No prompt text, address or key is ever in one, and a client's model name is cut and stripped before it is printed. The reference prints its lines for the same facts but has no skill line. **(built)** | The log is the only place an operator sees which combo and skill a request used, and the usage page cannot show a level that is not stored |
| 512 | A stalled tool loop (the same call three times, or two calls trading places) can be refused or nudged; refused by default. Neither reference detects one: the extended build's auto plan only skips planning when a tool message is present | A coding agent stuck on one failing call can spend a whole quota in minutes; one check on the canonical form covers every client format and acts before any upstream cost **(New Feature)** |
| 429 | A Kiro `conversationId` and a CommandCode `threadId` are the client's own session id passed through `Sessions.Bound` with the account, so the id is stable for one conversation on one account and differs on another. The reference sends the client's id as it came (`_clientSessionId`) | A client could pick, or collide with, the thread another account holds upstream; the keyed hash keeps continuity and removes the choice |
| 544 | Claude Code gateway pass-through: an uncontested Anthropic-format endpoint receives the client's Claude body untouched apart from `model` and the parameter rules (a request no router stage rewrote) and forwards the client's `anthropic-*` headers, open `anthropic-beta` list, `retry-after`/`x-should-retry`/`anthropic-ratelimit-*` response headers and raw upstream error body (a JSON object only; a 401 or 403 stays the router's 502, and a page from a proxy gets the router envelope). The native answer carries no client buffer on its prompt count; a disguised Claude login and every other Claude-format vendor stay on the translated path | Anthropic's gateway contract (`llm-gateway-protocol`): beta-paired body fields travel with their header, cache markers and system blocks keep their shape, and Claude Code's capability-rejection retries match the upstream's own wording |
| 543 | A Claude Code compaction request (a Claude client on `/v1/messages`, `X-Claude-Code-Compaction` of `auto`, `manual` or `reactive`, request class absent or `compaction`) runs on the model `X-Rllmx-Compact-Model` names, or `X-9Router-Compact-Model` when that is absent. The value is a plain model name of printable ASCII, no comma, at most 512 characters; it resolves like any model and the API key must be allowed on it as well as on the model the client named. Neither header reaches an upstream | The router's own header name comes first, and the key check on both models keeps a restricted key from reaching a model through a header |

---

## Findings

| Finding | Decision |
|---|---|
| Stores open in a runner after every provider registered, so the route table cannot hold a finished pipeline. | `PipelineSource.Get` builds it on the first request and retries after a failure. |
| A warmup naming a combo or a model with no account still needs an answer; only OpenAI and Claude bodies carry a CLI probe. | The bypass runs before model resolution and never calls upstream. |
| The framework logs a malformed body through a package variable a test never sets. | `tests.NewRoute` sets it. |
| A hit must not pay for an image fetch or a body translation. | The cache lookup sits between resolution and translation, keyed on the client's own bytes. |
| `handler.Chat.Serve` reads the path only to pick the writer (`NewNDJSON` for Ollama, `NewSSE` otherwise). | One handler serves five formats; the fuzz target found `..0`, which the segment check now refuses. |
| A context whose deadline passed in the pacer queue, a combo settle wait, `noAccount` or `internal` wrote a 499 `client_closed`, so the router's own budget read as a client that left. | `call.stopped`: `DeadlineExceeded` is a 504 `timeout`; a cancel is 499, the one thing a client's request context carries when it closes. |
| A final upstream 429 reached the client with no `Retry-After`. | `upstreamFail` sets `Retry-After` on a retryable answer (429, 502, 503, 504) when the upstream gave a reset, in its body or headers. No hint is invented. |
| An Azure deployment pool's deployments and the new GLM, MiniMax and Open JeV rows were not published. | A pool connection's `enabledModels` are added to `/v1/models` beside the static list, and `glm-5.4`, `minimaxai/minimax-m3.1-flash` and `jev-1.14` are in their providers' rows. Tests: `TestAzurePoolDeploymentsArePublishedBesideTheStaticModels`, `TestTheCatalogRowsOfTheSyncAreInPlace`. |
