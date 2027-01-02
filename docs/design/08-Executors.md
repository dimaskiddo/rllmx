# Design 08: Executors (`internal/llm/executor/`)

**Status:** done

`internal/llm/executor` is built: the `Executor` interface (`Execute(ctx, Request) (Response, error)`), the default executor, the URL builders, the retry table and the upstream error parser.

- It returns the response unread; the pipeline decides stream or buffer.
- The credential is read from the connection at the last moment and is never stored, logged or put in an error.

```go
type Executor interface {
    Execute(ctx context.Context, req Request) (Result, error)
}
```

The base behavior covers per-status retry (a rule without a delay waits 2 s), header merge and the connect timeout.

| Topic | Behavior |
|---|---|
| A claude-format transport with no `auth` block | Sends the key raw in `x-api-key` with `anthropic-version` |
| A Claude-format login that holds its own API key | Sends that key raw in `x-api-key`; the client's own key never leaves the router |
| An undisguised Anthropic endpoint | Forwards the client's `anthropic-*` headers (at most 16, each value 2 KiB, plain text, names sorted so the same flood keeps the same headers) and its open `anthropic-beta` list; returns `retry-after`, `x-should-retry` and `anthropic-ratelimit-*` from the upstream (D544) |
| The URL | Chosen by the pipeline and handed over in `Request.URL` |
| `baseUrls` fallback | Loaded, validated and tried by the default executor when the first address fails (D102, D291) |
| Credential refresh | Lives in `internal/llm/oauth` |
| Shared helpers | `cloneHeaders`, `jsonResult`, and `responses_body.go` for Responses backends |
| A failed 2xx body | Counts as a failed attempt, so the account rotates |

| Item | Behavior |
|---|---|
| In-place retries | 502 x3 after 3 s, 503 x3 after 2 s, 504 x2 after 3 s, 429 x0; a provider's registry entry may override. A network error follows the 502 rule |
| Connect timeout | `UPSTREAM_CONNECT_TIMEOUT` (60 s) aborts when response headers do not arrive |
| Header overrides | Merged last, within the header denylist. Settings key `providerOverrides`, `{providerId: {headers}}`, edited at `PUT /api/providers/{id}/overrides`: at most 20 headers, a value up to 8192 bytes, names `[A-Za-z0-9-]+`, no `host`, `content-length`, `content-type`, `connection`, `transfer-encoding`, `authorization` or `cookie`, no control character in a value. The write merges one provider's entry in a single transaction |

**Key check.** A registry file may carry an `auth` block, which says how a key is checked. The executors add how it is sent.

| Field | Meaning |
|---|---|
| `scheme` | `bearer`, `raw` or `query` |
| `header` | The header name, or the query parameter |
| `validateUrl` | Defaults to `/models` beside the chat address, always on the provider's own host |
| `headers` | Static headers; never a credential or framing header |
| `badKey` | The statuses that mean a wrong key (default 401, 403) |

`upstream.Load` refuses anything else. One generic prober reads the block, and the providers with one carry it (vertex, ollama-local, opencode-go, qoder); a provider with no probe answers `test not supported`.

**Default executor.** Used by any provider without a dedicated one. Everything comes from the registry entry: base URL(s), format, URL suffix, auth descriptor (bearer, raw `x-api-key`, or split apiKey/oauth), static headers, quirks, retry table, forced streaming, refresh grant. It strips parameters a provider rejects, and injects reasoning content where required. A provider may also name a `systemoneConfig` (`baseUrl`, `headers`): the smart router's choice call, sent through the default transport and the same guard as a chat call, so a provider's own executor never rewrites it as a chat request (doc 4, D489).

### Specialized Executors

Registered by provider id; aliases in parentheses.

| Executor | What it adds |
|---|---|
| antigravity | `v1internal:streamGenerateContent`, function-name sanitizing, thought-signature handling, reset-time parsing |
| gemini-cli | Cloud Code envelope `{project, model, request}`, client headers |
| google-ai-plan | The Gemini body becomes a stateless, always-streamed Interactions body; the event stream is folded back into Gemini chunks, the signed thoughts riding in each call's signature (`gaip1:<thought>,<thought>:<own>`); only the plan's bearer is sent; 429, 403 and 400 answers are sorted into what the account's owner can act on, and so is an error event that comes before any output (the stream's head is read once, line by line, as the bytes arrive); the inner keys of the Gemini body are read in camelCase or snake_case (D535) |
| chatgpt | Responses body for the plan endpoint: refused fields dropped, always streamed and unstored, client tools moved into an `additional_tools` input item, hosted search kept, other tool types dropped, a forced `tool_choice` naming a removed tool dropped (D540) |
| codex | Body shaped to the Codex backend (allowlisted fields, `system` to `developer`, stored item ids removed, tools flattened and every schema constraint the backend's validator refuses stripped (a `pattern` holding a Unicode-property escape and every `uniqueItems`, never a name under `properties`, `$defs` or `definitions`, and never a `default` or an `enum`), effort among the model's levels, Lite prefix); workspace and session headers, the account header read from the stored fields by `upstream.AccountHeader.Value` (the quota reader reads it the same way); `/compact` chosen by the route (`Request.Compact` from the path, never executor state), answered with JSON and forwarded to a Responses client as sent; remote images inlined through the `inlineImages` quirk (16 images, 20 MB per request); the first 256 KiB of the stream are read for `server_is_overloaded` and `service_unavailable_error` (same account, the 503 rule), `model_at_capacity` (503 at once so another account serves), and replayed byte for byte when clean. The look ends at the first output delta, at 256 KiB, or when no byte arrives for `STREAM_STALL_TIMEOUT` (D228). An error after real output is never retried. Its image-generation models (`gpt-image-2.6-flare`, `gpt-image-2.6-sunburst`), `imageConfig`, the native generation path and the native edit path are built (`design doc 13`); the Codex CLI identity `0.167.1` is advertised. `prompt_cache_key` is always the keyed session (D227), instructions are our own text (D192), the effort comes from the model's `levels` and has no hyphen suffix (D229) |
| github | The pipeline picks the wire format from the model data (`targetFormat` for Claude and Codex models) and the executor picks the address of that format; the GitHub token is exchanged for a Copilot token (one mint per account for any number of requests, kept in the memory-only `connections` cache group and sealed with the account, replaced 5 minutes before expiry, replaced once on a 401, a refused token never sent again); a chat body is fitted to Copilot (text and image parts, `max_completion_tokens`, no `reasoning_effort: none`). The executor sends the minted token, one `x-request-id` per request and the data's fixed identity headers (`copilot-integration-id`, `editor-version`, `editor-plugin-version`, `user-agent`, `openai-intent`, `x-github-api-version`, `x-vscode-user-agent-library-version`, `X-Initiator: user`, `anthropic-version`) on all three endpoints; the chat body fit applies only to `/chat/completions`. The parameter rules (`max_tokens` to `max_completion_tokens` for `gpt-5*` and `o1`, `o3` and `o4`, no `temperature` on `gpt-5.4*`) are data in `params.json` |
| grok-cli | Responses body shaped to the proxy's allowlist, native item ids only, tool outputs without a call dropped; identity and session headers from the account and the derived session; `prompt_cache_key` is always the derived session, never the client's; a bounded per-account turn counter; the agent id is the stored one or derived from the connection, never from the machine |
| kiro | AWS headers, host ordering, the integrity gate (`executor/kiro.go`), `translate/kiro*.go`. Host regionalisation covers only the service/region pairs the provider serves (`q` and `runtime`: `us-east-1`, `eu-central-1`; `codewhisperer`: `us-east-1`); the gate is always on (D288). After a rate-limit answer that names `USER_REQUEST_RATE_EXCEEDED`, or always, or never, per `UPSTREAM_KIRO_CREATE_RESPONSE` (D444), the conversation goes to the Responses transport on the runtime host: `buildCreateResponse` turns the repaired Kiro body into input items, tools and reasoning, and `adaptResponses` turns its events back into the ones the codec reads. The provider declares `forceStream`, so a JSON client gets the stream collected |
| cursor (`cu`) | Connect protobuf over HTTP/2 to the agent service: a fresh session per turn, the current turn and its history, the offered tools, the requested model with its effort, the service's own requests acknowledged on the open stream, and the answer as chat chunks. The picker's `default`/`auto` resolved through the account's model list (five minutes in the memory-only cache), one empty-turn retry with the conversation's tail (D280), the machine id required (D267), and an image refused with the client's 400 (D273) |
| bedrock (`br`), bedrock-xai (`brx`) | SigV4 (`pkg/sigv4`), region validation, event-stream framing (`pkg/eventstream`) |
| vertex, vertex-partner | Project-scoped URLs, service-account JWT minting |
| azure | Deployment URL, `api-key` header |
| iflow | Not built (D279) |
| freebuff | The backend envelope (`codebuff_metadata` at the top level, a run opened and closed, the assistant marker, the closing tool), a session claimed once per account and model, and a login status poll (`internal/llm/oauth/freebuff`) |
| zed | `internal/llm/zed`: the token exchange (one mint per account, 50 minutes, replaced once on a 401), the live catalog with a one-hour cache, the provider envelope, and the native sign-in (`internal/llm/oauth/zed`). The hosted answer's `{"event": …}` and `{"status": …}` lines are unwrapped into the server-sent events the codec reads (only for an event-stream or NDJSON answer; a page or a JSON body passes unchanged), a read failure ends the answer as an error rather than a clean finish, and a failed status becomes an error event (`executor/zed/envelope.go`) |
| commandcode | The agent wrapper (`codec` `commandcode`), the API SDK stream read as events, and an error the upstream carries inside a 200 turned back into its status. The upstream sends one JSON event per line under an event-stream header, so the executor labels the answer NDJSON and the provider declares `forceStream`: a client that asked for JSON gets the stream collected. The CLI 1.88.5 body: a 64,000-token default, `memory`/`taste`/`skills` null and `permissionMode: standard`, argument JSON that cannot vanish, a tool result named from its own call and marked `error-text`, reasoning only when it is real, and `params.reasoning_effort`, the first level it serves when its capability row requires one, `low` for `deepseek-v4.1-flash` (D480) |
| qoder, qoder-cn | `pkg/cosy`: the encoded body, the wrapped key and the digest; the account's live model list (one hour), the payload built from its own block, the `{statusCodeValue, body}` envelope read from its first frame, the queue wait (ten minutes, clamped to the interval the queue clears in), and `forceStream` so a JSON client gets the stream collected |
| windsurf | gRPC-web protobuf |
| trae | Two-step session and event stream |
| opencode, opencode-go, opencode-zen | OpenCode 2.7.0 free lanes: its own five fingerprint tool definitions (Claude `input_schema` shape on the Messages lane), the environment marker, the session id's shape, a TLS offer of its own; the keyed lanes' Responses fit; Zen's stub tools and the free identity for a `-free` id. A free-lane 429 whose body says `overloaded` is retried in place up to eight times, waiting 0.8 s, 1.6 s, … capped at 4 s with up to 250 ms of jitter, and stops with the caller; any other 429 or a 403 retires the conversation's session id for the next turn. The session id comes from the clock on the free and Zen lanes, held in a bounded memo, and is the reference's derived `ses_`+32-hex form on Go; every lane keys it by the conversation the pipeline binds to the account. A stream asks for `text/event-stream`. Go's addresses are `https://opencode.ai/inference/go/…`, its Claude lane asks for adaptive thinking, and a tool named for a terminal goes out as `run_command` with the caller's name restored, on an OpenAI stream too. The Go lane names no client user agent of its own, so the provider's declared runtime identity fills it (`Bun/1.4.4`) |
| xiaomi-tokenplan | The cluster picks the host (`sgp`, `cn`, `ams`); the model's own target format picks `/anthropic/v1/messages` or `/v1/chat/completions` |
| xiaomi-mimo | Two routes: the cloud API with the account's key, and the account service for `mimo-v2.6-*` when the account holds a pass token, authorized by a session cookie (`internal/llm/oauth/xiaomi`) and with the effort moved to `output_config` |
| ollama-local | The daemon address is the account's `baseUrl` (default `http://localhost:11434`), validated and joined with `/api/chat`; a keyless daemon gets no bearer at all |
| minimax-code, kimchi, codebuddy-cn/intl | Small quirks: forced streaming, credit-error remapping, header sets. The international gateway keeps the client's own system/developer text (agent identities scrubbed) instead of replacing it |
| cookie web providers (chatgpt-web, deepseek-web, gemini-web, grok-web, perplexity-web, muse-web, uc-web) | Pasted-cookie auth over a plain HTTP client. A provider that needs a browser is Deferred (design doc 22); one that needs a browser handshake declares `tlsProfile` (D510, design doc 14) |

### Model Thinking Settings

A model entry may carry two settings, in the grammar of a name suffix (`none`, `auto`, a level or a token budget):

| Setting | Rule |
|---|---|
| `upstreamId` preset, `model(level)` | The id sent upstream drops the part in parentheses; the level is the model's default and applies only when the model name, the provider override and the client's own field name none |
| `levels` | The efforts the model accepts when it is stricter than the shared tables. A level not listed moves to the nearest one |

### Codecs

| Codec | Source |
|---|---|
| AWS event streams | `pkg/eventstream`: the frame prelude and message CRC both checked, every header value type read, bounds and duplicate names refused, `stream.NewFrames` lifts a frame into an `Event`. No AWS SDK: `aws-sdk-go-v2` is not approved or in `go.mod` (divergence 261) |
| AWS request signing | `pkg/sigv4`: both of the reference's pinned vectors reproduced byte for byte, a query string refused rather than signed, the session token sent and signed. No AWS SDK |
| Cloud credentials | `internal/llm/upstream/cloud_key.go`: one `CloudKey` for every provider that hands out a structured credential (an account, a project or tenant, and the parts a token is minted from). `ValidProject`, `ValidLocation` and `ValidRegion` live beside it, because each one lands in a request path or a hostname |
| Connect framing | `internal/llm/executor/cursor/wire.go`: the flags byte and length, a payload limit, gzip then zlib then raw deflate, and the end-stream trailer. The reference's `cursorProtobuf.js` is a hand-written encoder over a decoded message map; here the fields are `protowire` calls in `agent.go` |
| NDJSON | `bufio.Scanner` with a 1 MiB cap |
| Protobuf fields | `google.golang.org/protobuf/encoding/protowire` |

### Kiro Event Stream

Frames are parsed and bounds-checked, then mapped:

| Event | Becomes |
|---|---|
| `assistantResponseEvent` | content (thinking tags removed) |
| `reasoningContentEvent` | `reasoning_content` |
| `codeEvent` | content |
| `toolUseEvent` | buffered and validated tool calls |
| `messageStopEvent`, `metadataEvent` | finish reason |
| `metricsEvent` | usage |
| `meteringEvent` | credits |
| `contextUsageEvent` | context percentage |

### Freebuff

```mermaid
sequenceDiagram
    participant R as Request
    participant E as freebuff executor
    participant U as Upstream

    R->>E: chat for model M
    E->>U: claim session bound to M (cached per token and model, in-flight calls shared)
    E->>U: start agent run
    E->>U: chat with run metadata, allow_fallbacks false
    E->>U: finish run
    Note over E: session-gate error: re-claim once
    Note over E: model lock: cool the token for M for 10 min
    Note over E: IP limit: lock M on the connection for 5 min (nothing else to mark unfit)
```

---

## Parity: Executors

| Executor | Status |
|---|---|
| default (registry-driven) | done |
| azure | done |
| codex (peek, Lite, `/compact`, reset time, images), grok-cli | done |
| grok-cli login and renewal (device flow on the xAI client, profile hook) | done |
| kimi, muse, nous, kilocode (logins, headers, renewal where the provider has one) | done |
| github (Copilot token, chat, messages and Responses addresses) | done |
| codebuddy-cn and codebuddy-intl (stream forced, system prompt scrub or rebuild, request ids, rate-limit remap), minimax-code and minimax-code-global (zone and session headers, balance remap) | done |
| antigravity, gemini-cli (Cloud Code envelope fill, request ids, retry delays, reset hints; a refused Antigravity prompt is sent once more with the system text in the first turn, D443) | done |
| Gemini long decode (`executor.Continue`: the same request again on a continuation token, joined into one answer, D447) | done |
| commandcode | done |
| opencode, opencode-go, opencode-zen | done |
| zed | done |
| qoder, qoder-cn | done |
| cursor | done |
| iflow (hidden in the reference, free tier ended; D279) | out |
| kiro | done |
| windsurf, trae (reference loads neither, D158) | out |
| vertex and vertex-partner (three key kinds, project and location, token from a service account or user credentials) | done |
| bedrock and bedrock-xai | done |
| freebuff (extended) | done |
| kimchi | done |
| cookie web providers (paste only) | done |
| devin-cli (spawns a process) | out |
| web providers needing a TLS-fingerprint client (checked per provider) | handshake built (D510); `grok-web` chat stays deferred with its executor |

---

## Parity: Provider Registry

Every provider the references ship, with executor kind, status and the work that delivers it.

- **Built:** the loader, the executor framework and every data file the registry ships (146 files, one per id).
- No row is `todo`: each is `done`, `out` or `deferred`.
- A test in `internal/llm/upstream` reads this table: a `done` or `partial` id needs a data file, and no id appears twice.

| Marker | Meaning |
|---|---|
| done | Data file, executor, tests complete |
| partial | Some of the provider is done; the note says which part |
| todo | Registry entry and executor in the table, code not yet written |
| todo | Media provider (embeddings, image, audio, video, search, fetch) in the table, code not yet written |
| deferred | Needs something outside v1; reason below |
| out | Not built; reason below |

## API Key Providers (`apikey`)

| Executor | Status | Providers |
|---|---|---|
| default | done | alicode, alicode-intl, alims-intl, alitp-intl, atria, bai, baidu, blackbox, bluesminds, cerebras, chutes, cohere, dahl, deeprelay, featherless, fireworks, glm-cn, hyperbolic, llm7, minimax, minimax-cn, mistral, morph, nebius, opendesign-go, perplexity, perplexity-agent, qwencloud, runcrate, sambanova, sensenova, siliconflow, tencent, upstage, together, tokenharbor, venice, vercel-ai-gateway, volcengine-ark |
| default | done | tokenrouter |
| default | done | anthropic, deepseek, groq, openai |
| default | done | black-forest-labs, comfyui, fal-ai, huggingface, jina-ai, nanobanana, recraft, runwayml, sdwebui, stability-ai, voyage-ai |
| default | done | assemblyai, cartesia, deepgram, elevenlabs, fish-audio, inworld, playht, selfhosted-stt, selfhosted-tts |
| default | out | aws-polly (the reference has no handler; D300) |
| default | done | brave-search, exa, firecrawl, google-pse, jina-reader, linkup, ollama-search, searchapi, serper, tavily, tinyfish, xquik, youcom |
| default | deferred | nace, v1m (they serve `/v1/systemone`, the smart combo of step 2.4) |
| default | out | topaz (its data lists an image service with no address and no handler; the reference has none either) |
| specialized | done | azure |
| specialized | done | xiaomi-tokenplan |
| specialized | done | bedrock |
| specialized | done | ollama-local |
| specialized | done | vertex-partner |
| specialized | done | bedrock-xai |
| specialized | done | commandcode, opencode-go, opencode-zen |
| specialized | done | veoaifree-web |

`nvidia` lists an STT model but has no `sttConfig` in the reference, so its transcription path is unreachable and no adapter exists here either.

## Free Providers (`free`)

| Executor | Status | Providers |
|---|---|---|
| specialized | done | gemini-cli |
| specialized | done | kiro, kiro-social |
| specialized | done | freebuff |
| free lane, no credential | done | opencode (`noAuth`: a virtual `noauth` account) |
| specialized | out | devin-cli |

## Free-Tier Providers (`freeTier`)

| Executor | Status | Providers |
|---|---|---|
| default | done | agnes, api-airforce, bazaarlink, byteplus, cloudflare-ai, kilo-gateway, nvidia, poolside |
| default | done | nous |
| default | done | ollama |
| default | done | gemini, openrouter |
| default | done | coqui, tortoise |
| default | out | edge-tts, google-tts, local-device (scraped pages or a spawned process; D299) |
| default | done | searxng |
| specialized | done | kimchi, vertex |

## OAuth Providers (`oauth`)

| Executor | Status | Providers |
|---|---|---|
| default | done | kilocode, kimi, muse |
| default | done | cline, clinepass, xai |
| default | done | glm |
| default | partial (a login's headers and address suffix, the computed beta list and the request shape are data and `pipeline`, no executor code) | claude |
| specialized | done | codex, grok-cli |
| specialized | done | github |
| specialized | done | codebuddy-cn, codebuddy-intl, minimax-code, minimax-code-global |
| specialized | done | xiaomi-mimo, zed |
| specialized | done | qoder, qoder-cn |
| specialized | done | antigravity, cursor |
| specialized | done, `unverified` against a live plan (the Interactions wire and the error matrix are checked against the reference's documented answers and fakes) | google-ai-plan |
| specialized | out (D279) | iflow |
| specialized | out | trae, windsurf |

## Cookie Web Providers (`webCookie`)

| Executor | Status | Providers |
|---|---|---|
| specialized | done | deepseek-web |
| specialized | done | chatgpt-web |
| specialized | deferred | perplexity-web (the reference offers it for no service kind) |
| specialized | done | uc-web |
| specialized | deferred | grok-web |
| specialized | deferred | gemini-web, muse-web |

Auth: pasted credential over a plain HTTP client. A browser client is deferred (design doc 22); a browser handshake is declared per provider (D510).

The 0.6.13 sync moves OpenCode free traffic to the 2.7.0 inference paths (`/inference/openai/v1/...`, `/inference/anthropic/v1/...`), adds the Muse Ember/Crouton/Tinsel/Responses and MiniMax/Qwen Messages models, uses `x-api-key` on the Messages lane, and keeps the session on a non-overload 429. Antigravity image requests use the requested image model (Nano Banana 3 is also a chat model and omits sampling parameters); NVIDIA self-prefixed ids resolve back to their registry row; the `chatgpt` transport declares `openai-responses` thinking; Upstage Solar is direct. GitLab Duo is removed.

## Notes

- trae and windsurf are out. The reference ships both disabled: registry imports commented out, neither supports tool calling. Scope cut.
- devin-cli is out. It spawns a process; only the filter-gated `git clone` may be spawned (`design doc 11`, `design doc 22`).
- grok-web, gemini-web and muse-web are deferred. grok-web needs a Chrome-TLS client and the other two drive a browser (D322). chatgpt-web, uc-web and veoaifree-web are plain HTTP: their media calls run in `internal/llm/media/{chatgptweb,ucweb,veoaifree}`, registered in `media/mux`. A web video is rendered inside the create, so no job follows it (D317).
- chatgpt-web and grok-web chat are parked. 0.5.116 sets `serviceKinds: ["image"]` and `["image","video"]`, so its dashboard never offers them for chat: chatgpt awaits "more mileage" and a Turnstile demand needs a browser, grok's web chat is rate-gated and the plain-TLS path needs Chrome impersonation. chatgpt-web's image models are built; grok-web's stay deferred with its TLS client. The extended fork clears the flags, but core follows 0.5.116.
- perplexity-web is deferred. 0.5.116 sets `serviceKinds: []`, so it offers nothing. The extended fork serves chat with no browser and no impersonation, which is the shape this router could take at a Parity Sync.
- uc-web and veoaifree-web exist for image and video. The reference refuses their chat call.
- Media-only ids carry no chat model: huggingface, nace, v1m, xquik, local-device. dahl is a chat provider.
- mimo-free and mmf are out: the reference hides both and its own registry comment says the free service has ended; their only identity is a hash of the host name and user (divergence 278).
- bedrock takes static keys only (access key id, secret, optional session token). Profile mode dropped: the AWS config stack can run external credential commands.
- fireworks, nebius, perplexity and together are chat plus media: chat part, media blocks.

---

## Remaining work

The executor base and the per-provider executors are built.

- [x] Executor base: URL, auth block, header order with the overrides last, per-status retry, error parsing. A provider that names no fingerprint of its own leaves as the browser identity (`network.EdgeUserAgent`); a client identity header or an override is never replaced. The `baseUrls` fallback is the default executor's (D291)
- [x]: `executor.Mux` (an unregistered name fails the call, a node uses `Default`), per-provider `transport` fields (`headers`, `urlSuffix`, `retry`, `quirks`, `reasoningInject`), `{accountId}` in the address (checked against `^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`, a bad one sends nothing), a model's `upstreamId` on the wire, `azure`, and 45 data files. Param rules for cerebras, mistral, groq, cloudflare-ai and the volcengine kimi cap are in `params.json`; the MiniMax pair drop `output_config`
- [x]: the `codex` and `grok-cli` executors on `Default`, shared Responses shaping (`responses_body.go`: field allowlist rebuilt not edited, flat tools, `\p{` patterns stripped), the SSE peek with an idle bound, `/compact`, `Model.lite` and `levels`, the `inlineImages` quirk. The live-catalog guard is built; the `web_search` auto-injection is the one item still in the backlog
- [x]: the `github` executor on `Default`, the Copilot token mint, `responsesUrl` and `messagesUrl` beside `baseUrl` (a model's `targetFormat` picks the address as well as the codec), the GitHub device login, the `github` param rules
- [x]: five data files (kimi, muse, nous, kilocode and an `oauth` block in `grok-cli.json`), all on the default executor; the Nous and Kimi thinking writers and capability rows; four client-id variables (`OAUTH_KIMI_`, `_MUSE_`, `_NOUS_`, `_XAI_CLIENT_ID`; Grok CLI uses the xAI one). Models are the reference's today
- [x]: three data files (xai, cline, clinepass) on the default executor; the `workos` auth scheme, the `{baseUrl}` address placeholder, the `clineEnvelope` quirk, the Cline identity headers (divergences 165, 166, 247, 248)
- [x]: `executor.CodeBuddy` (both gateways), `executor.MinimaxCode`, five data files, the transport `thinkingFormat`, the `zai` thinking writer and the capability and level rows of the reference (divergences 249, 250)
- [x]: `executor.CloudCode` (Gemini CLI and Antigravity), `executor.Vertex` (and partner), `internal/llm/quota` and the selector hold, four data files, the capability rows (divergences 252 to 258, 259)
- [x]: `pkg/sigv4` and `pkg/eventstream`, the `bedrock`, `bedrock-xai` and `kiro` executors, the `kiro` format (codec, alias fold, conversation canonicalizer, stream reader, bounded session replay), the Kiro device dialect and hook, three data files, `transport.region` and `baseUrls` (divergences 159, 261 to 266)
- [x]: the signed and session protocols (commandcode, qoder, zed, freebuff, xiaomi, cursor, kimchi, the opencode family, tokenrouter, ollama), the cursor codec and paste login, with iflow, mimo-free and mmf out (D279, D278)
- [x]: the live-catalogue guard (`internal/llm/catalog`) for kiro, kiro-social, codex, cursor and kimchi: one list per account, kept 5 minutes in the memory-only cache, an unlisted id refused with 400 **before any send** so no lock is written, and a failed fetch letting the request through. The data-file `auth.probe` block and the per-provider probes (vertex, ollama-local, opencode-go, qoder; deepseek already had `/models`). `baseUrls` fallback (D102 closed), `timeoutMs`/`stallTimeoutMs`, `regions`/`defaultRegion`, `passthroughModels`, and the id pass
- [x] Still missing from the base, resolved: `regions` and `defaultRegion`, `baseUrls` fallback (D102), `stallTimeoutMs`/`timeoutMs` per provider. The JSON-schema to `json_object` fallback for compatible nodes is not needed by any provider and stays with the first one that does
- **Done when:** every provider in the parity table has an executor; each passes its fake-upstream tests; live checks are recorded with the release notes.

---

## Divergences

Deliberate differences from the references in this area. Numbers are stable and cited from other docs.

| # | What we do differently | Why it is better |
|---|---|---|
| 84, 95 | First 4096 bytes scanned, never logged; fixed message per test outcome | Error bodies carry keys, addresses, prompt fragments |
| 251 | A CodeBuddy rate-limit refusal (code 6004 or its words) becomes a 429 whose body carries the reset moment, parsed from the message in the zone it names or China time and kept only when it lies in the next 400 days. Any other body keeps its status | The reference trusts any parsed date; a bad one would pin an account for ever (improvement) |
| 261 | SigV4 signing and AWS EventStream framing are `pkg/sigv4` and `pkg/eventstream`: both reference vectors reproduced exactly, a query string refused rather than signed, and the frame decoder fuzzed. No AWS SDK is added | A subtly wrong signed request is refused by AWS with no useful explanation; pinning the verifier removes that class |
| 262 | A signed request never follows a redirect (`http.ErrUseLastResponse`). Kiro's is signed the same way, for its bearer and profile ARN | A redirect would replay a body, a session token or a profile ARN at whatever origin it named |
| 263 | The AWS region is the account's, else the provider data's default (`us-east-1`). `AWS_REGION` and `AWS_DEFAULT_REGION` are not read | Configuration is this program's own variables and settings row, never another program's environment (same reason as D162) |
| 264 | Kiro's `profileArn` is always the account's own, resolved at login by `ListAvailableProfiles` and preferred by region. The reference's shared default ARNs for another account's profile are not in the data at all | A shared ARN belongs to a different account; sending it earns 403 `bearer token invalid` |
| 265 | A conversation's opening turn is kept in the bounded cache (an hour, 32 KiB), keyed by API key, account and conversation. The reference keeps it in a 5000-entry process map with a sweep | Every structure that grows from input has a bound and a TTL |
| 266 | **The social login is built; the pasted refresh-token import is not.** Kiro reaches Google or GitHub through AWS Cognito, whose registered redirect is `kiro://kiro.kiroAgent/authenticate-success`, so no server receives the answer. `kiro-social` is a `code-pkce` login that opens the provider's address with the identity provider in `variant`, and the user pastes that `kiro://` address back into the existing paste box; the exchange repeats the constant redirect, and the identity provider is stored as `authMethod` so the renewal uses the same one. A refresh token pasted from another Kiro client is still not accepted | The router reuses its one exchange route and paste parser, so the scheme costs a dialect rather than a dashboard form; refusing a pasted refresh token keeps another tool's credential out |
| 259 | A refusal from Gemini CLI or Antigravity is rewritten to carry its retry hint as `error.resets_at` (`RetryInfo.retryDelay` on a 429; `quotaResetTimeStamp` then `retryDelay` on an Antigravity 429 or 409); a hint in the past, over seven days or unreadable is not used. Antigravity retries 429, 500 and 503 in place three times, waiting on `Retry-After`, `X-RateLimit-*` or the text `reset after 2h7m23s`, and gives the answer to the next account when the wait is over ten seconds | The lock reporter reads one field for every provider; a bad hint cannot pin an account for ever (improvement) |
| 165 | Header functions can never write credential header. `workos` auth scheme adds `workos:` marker to WorkOS JWT, leaves other tokens (ClinePass key) as they are. **Built** (`upstream.WorkOSToken`): the marker goes on every request, not only after a renewal | One place sets credential. The reference overwrites the marked header with the stored token, so the marker reaches the provider only on a renewed token |
| 171 | Token dropped after key minted | Nothing uses it again; one less long-lived secret on disk |
| 222 | **Retired.** A 401 or 403 on a login's token now renews the token and sends the request once more; a second refusal, and a refusal on an API key, is an account failure (locks it, next account). It was temporary until the refresh landed | The reference refreshes and retries once; so does the pipeline now |
| 176 | Fixed word `router`, as chat headers do (D164) | Host name does not leave the machine |
| 181 | Refused mint: fixed text (401 or 403) to client, nothing GitHub said in logs; server error on mint retryable | Provider text out of answers and logs |
| 98, 99 | "Test not supported yet", nothing written; node's own base URL | Working connection stays green |
| 102 | 429 not retried on same URL; account loop moves on; fallback URLs return with executors | No pointless repeat |
| 227 | The cache key sent to Codex and to the Grok CLI proxy is always the keyed session (a hash bound to the account), never a `prompt_cache_key` the client chose; with no session the field is removed | One client cannot pick the cache another client's conversation reads |
| 228 | The Codex peek has an idle bound: when no byte arrives for the stall timeout it hands over what it read and the normal stream timers act. The reference waits for output or 256 KiB with no timer | A stalled upstream is not hidden behind the peek |
| 229 | A Codex model id carries no hyphen effort suffix (`gpt-5.3-codex-high`); the level comes from the request (`reasoning`, `(high)`) and the model's `levels`. The reference removes the first match of `-high` anywhere in the name | An id is an exact registry row |
| 244 | **Retired.** A Kimi request goes to the lane of the client's own format (`transport.lanes`): Claude at `/coding/v1/messages?beta=true` with the token raw in `x-api-key`, OpenAI at `/chat/completions` and Responses at `/responses` with a bearer token; any other client is translated to the Claude lane. As the reference does | Number stays citable |
| 234 | A GitHub Copilot model is sent to `/v1/messages` when its name says Claude, and to `/chat/completions` otherwise, as the reference does. The one difference left is `gpt-5.3-codex`, which is listed in the data as a Responses model: the reference reaches `/responses` by remembering a 400 answer for the model in a per-process set, and this router does not learn at run time | The choice survives a restart and costs no failed first request per model (router improvement). Which other `gpt-*` ids need `/responses` is a live-account check |
| 248 | The Cline identity headers use fixed words: `User-Agent: Cline/3.0.76`, `X-CLIENT-TYPE: router`, `X-PLATFORM: router`, `X-IS-MULTIROOT: false`, with the reference's `HTTP-Referer` and `X-Title`. The client's product name is sent at a pinned version; the host's operating system and runtime version are never sent | The reference sends the host platform and Node version to a third party; this keeps host details off the wire (improvement; same reason as 164 and 176) |
| 236 | **Retired.** The Copilot identity headers go on all three endpoints and the operator's header overrides on the chat address only, as the reference does. The stripping rules for Claude-named models are not built, since those models go to `/v1/messages` where the reference never runs them | Number stays citable |
| 164 | Device name fixed word `router`; model is build OS and architecture; stable device id from account's stored data, else generated | Host name identifies the operator's machine to a third party |
| 166 | Only provider whose data sets `clineEnvelope`, only when `success` true, `data` an object; any other body passes unchanged. **Built** (`unwrapEnvelope`, non-stream only) | Unrelated envelope-shaped body not rewritten |
| 175 | Data-named headers on login calls pass same filter as upstream headers; content type, accept, framing, credential headers cannot be set | Data file cannot forge framing or replace credential on a token call |
| 159 | Static keys only (access key id, secret, optional session token); `apiKeyOptionalWith: profile` removed from data. **Built** | `credential_process` runs an arbitrary external command; only filter-gated `git clone` may start (`design doc 11`); AWS config package not approved (scope cut) |
| 160 | gemini-web, muse-web deferred; chatgpt-web answers error to Turnstile demand instead of opening browser **(parked with chatgpt-web's chat)** | No browser in the router (design doc 22) (scope cut) |
| 93, 104 | Registered pasted-credential providers or nodes only; set grows through, closes when last provider file lands; restricted key refused on chat (403), sees empty list until key access **** | Stopgaps, fail closed (temporary) |
| 158 | Not built, listed `out` in design doc 8; no executor, data file, callback listener | Reference does not serve them either; saves a gRPC-web protobuf protocol and a two-step session (scope cut) |
| 267 | The reference reads another application's local files to import a credential: Cursor's `state.vscdb` through SQLite (and, on Linux, `which cursor`), Zed's keychain through `secret-tool`/`security`/`powershell` and `db.sqlite`, and MiMo Desktop's cookie database. This router imports nothing: each provider takes a pasted credential, and the Zed and MiMo logins read their own callback. **Built** | Opening another program's database holds a key to data the operator never gave the router, and a process spawn is forbidden outside the git gate (`design doc 11`). Zed's and Cursor's tokens are pasteable; the MiMo account route takes its three identifiers as pasted provider data. CommandCode's `~/.commandcode/auth.json` auto-import (0.5.116) is not built for the same reason |
| 268 | Nothing about the host goes on the wire. The reference sends `process.cwd` and `os.tmpdir` in OpenCode's environment marker, `process.cwd` and `process.platform` in CommandCode's workspace block and its `x-project-slug`, the host name and user name in mimo-free's client hash, and the host platform in Cursor's client headers. This router sends fixed words (`/workspace`, `/tmp/opencode`, `linux`, `router`) and the build target's own operating system and architecture | The host's directory layout, user name and temporary paths are the operator's; same reason as D164 and D176 |
| 269 | OpenCode's free lane passes its gate on the TLS ClientHello, which the reference reaches only through `wreq-js` (one cached session, the cipher list alone, 120 s), installed with `npm install` at run time; the reference skips it entirely when a proxy is configured, and its "fail-open to native fetch" comment does not match the code, where a missing module becomes a 502. This router offers the same TLS suite set through the standard library's `tls.Config.CipherSuites` on the one guarded transport, with no extra module and no install, pinned by a test; the gate hashes a sorted list, so only the set matters. **Built**; if the gate still refuses, the lane answers the service's own 429 like any other refusal. `wreq-js`'s other consumer is grok-web, deferred with the other browser and Cloudflare web providers | A runtime package install is a process spawn and an unreviewed dependency; an explicit cipher list is a field on a transport the router already owns |
| 270 | Qoder's RSA public key is a literal in the reference's code. Here it is a PEM field in `qoder.json` and `qoder-cn.json`, parsed and checked at load (RSA, at least 1024 bits). **Built** | It is vendor data; a data file is where vendor data lives, and it fails the load rather than a request when wrong |
| 271 | The reference reads `QODER_CONTEXT_TIER` and `QODER_MODEL_QUEUE_MAX_WAIT_MS` from the environment. This router reads neither: the context tier comes from its own token estimate, and the queue wait is a fixed ten minutes | Configuration is this program's own variables and settings row, never another program's environment (same reason as D263) |
| 272 | Freebuff's sessions and cooldowns, and the gateway's other per-account state, live in the bounded memory-only cache with a TTL, and one claim in flight per account and model. The reference keeps them in a `globalThis` map with a sweep | Every structure that grows from input has a bound and a TTL (`design doc 20`), and a credential never leaves the process |
| 273 | Cursor's legacy ChatService path is not built. Its AgentService path is the one every translated request takes. The reference sends a request there only when it carries an image part; here such a request is refused with the client's own 400, because the second path needs a second protobuf schema (scope cut) | A clear refusal beats a parallel encoder nobody else uses |
| 274 | A Cursor refusal carried in the Connect end-stream trailer is read and answered with its status. The reference drops trailer frames, so the same refusal arrives as an empty turn | An error the service reported is still an error |
| 275 | The opencode and commandcode session ids are derived from the keyed session the pipeline binds to the account, so a conversation keeps one id and no client can choose another conversation's id. The free and Zen lanes mint the timestamp such an id decodes from the clock, once per conversation, kept in a bounded memo (4096 entries, 2 h idle) that a refusal empties; a restart mints new ids. The Go lane keeps the reference's own derived `ses_`+32-hex shape | The upstream decodes the free lane's time field and refuses one that is not close to now (the reference measured 1 in 10 digest ids accepted against 10 in 10 clock ids); the reference's Go lane uses its own shape and that is kept |
| 503 | A client's own `x-opencode-session` is not forwarded. The conversation the pipeline resolves from the client's session headers and body, bound to the account, keys the id instead | A client cannot choose another conversation's id or collide with one; a conversation keeps one id on every turn (same reason as D275) |
| 276 | A local Ollama daemon with no key gets no `Authorization` header. The reference sends `Bearer undefined` | An empty credential is not a credential |
| 277 | **Retired.** iflow is not built (D279), so the stale-key defect this row described cannot occur here | Number stays citable |
| 278 | mimo-free and mmf are not built. The reference hides both, and its own registry says the free service has ended | An executor for a closed endpoint is dead code |
| 279 | iflow is not built: no executor, no login, no cookie import. The reference hides it and its own README records that the free tier became paid in 2026. The 24h-lead renewal and the stale-key row (D277) go with it | A provider the reference hides behind a flag is not worth a signed request path, a code login and a cookie mint (scope cut) |
| 280 | A Cursor turn that ends with no text is asked once more 400 ms later with the last turns of the history only. The waits and the cut are fixed here; the reference reads `CURSOR_EMPTY_TURN_MAX_RETRIES`, `_THRESHOLD` and `_DELAY_MS` from the environment | Configuration is this program's own variables and settings row, never another program's environment (same reason as D263 and D271) |
| 281 | An imported Cursor token's expiry is the JWT `exp` claim, or none when the token is not a JWT. The reference stamps a guessed 24 hours | A guess that lands early drops a working account; one that lands late sends a dead token and takes the 401 anyway |
| 282 | DeepSeek's access token lives in the memory-only `connections` cache group with a one-hour TTL, keyed by a hash of the pasted credential; the reference keeps a 100-entry process map | Every structure that grows from input has a bound and a TTL, and a credential never leaves the process (same reason as D272) |
| 283 | The DeepSeek proof of work runs inline on the request's own goroutine, checks `ctx` every 1,024 nonces and stops at the reference's 250,000 ceiling; its hash is our own Keccak permutation (`pkg/keccak`) running 23 rounds | The reference spawns worker threads with a 10-second timer; a cancelled request must be able to stop (goroutine rule), and the service's work counts as a requested context's (design doc 11). Neither `crypto/sha3` nor `golang.org/x/crypto` can skip round 0, so no module is added |
| 285 | The web endpoint's calls carry fixed identity headers and no fabricated analytics cookie: the reference mints a random `intercom-*`/`Hm_lvt_*`/`_frid` cookie per request. `Accept-Encoding` is left to the transport, which negotiates gzip and decompresses it; the reference advertises br and zstd it may not decode. The timezone offset is a fixed `0` (UTC) | Fabricated identifiers carry no meaning; advertising an encoding the program cannot read invites an answer it cannot parse (same reason as D268) |
| 286 | The DeepSeek tool contract parses the one canonical `<tool>{"name","arguments","_nonce"}</tool>` block the strict prompt asks for. The reference also parses about ten ad-hoc dialects (`<tool:name>`, attributes, XML children, full-width DSML markers) and asks again once when a reply looks malformed (trade-off) | The prompt forbids the alternatives; a dialect zoo only rescues an instruction the model was told to follow |
| 287 | A bulk-imported account is built from the tokens themselves: the email and the ChatGPT account id and plan come from the JWT claims, and a device-flow provider records `authMethod: device_code`. No provider hook runs, so the import makes no network request (trade-off). It is one call (`POST /api/providers/bulk`, at most 100 lines, one result per line) instead of the reference's dashboard loop over validate and create (new feature) | A pasted list is stored, not verified; a paste path that dials the provider turns a storage action into a login. The phase-4 dashboard needs one call and one result list |
| 288 | Kiro's `KIRO_INTEGRITY_GATE=off` is not read: the integrity gate and its one-repair retry are always on. The reference reads the variable from the environment to skip both | Configuration is this program's own variables and settings row, never another program's environment (same reason as D263 and D271); a stream a client cannot parse is worth one repair attempt |
| 290 | The live-catalogue guard refuses an unlisted id with 400 for kiro, codex, cursor and kimchi too. The reference refuses only qoder; for the others it forwards the id and lets the upstream answer | An id the account's own list does not serve is a client mistake, and answering it locally keeps a dead account from being locked for it. Each provider is wired explicitly, so one can be turned back to pass-through by removing its fetcher (trade-off) |
| 291 | `baseUrls` fallback belongs to the default executor: it tries the next address once, for a 429 that is not retried in place, and keeps no state between requests. An executor that orders its own hosts (kiro) is left alone | A second address is a different edge of the same provider; one try is enough, and an in-place retry already covers the transient case (improvement) |
| 292 | A provider's `timeoutMs`/`stallTimeoutMs` is applied through a transport cloned once per bound and kept on the client, so the shared transport is never mutated | Providers with different bounds in flight must not see each other's setting, and a burst must not clone an empty pool for every call (improvement) |
| 444 | Kiro's second transport (`POST runtime.<region>.kiro.dev/v1/responses`) answers an enrolled account's `USER_REQUEST_RATE_EXCEEDED` 429 in `auto`, always in `always`, never in `off`; an account's `kiroCreateResponse` of `off` turns it off for that account. The mode is `UPSTREAM_KIRO_CREATE_RESPONSE`, not the reference's `NINEROUTER_KIRO_CREATE_RESPONSE`. The region joins the host that gets the token, so only a runtime region is used. The answer is relayed as it streams, rewritten into the events the Kiro codec reads, with no integrity gate and no repair re-ask; a 429 from it is waited out once, 1.5 s | The adapter writes the codec's own events, so reasoning, tool calls and usage are read in one place. The reference buffers nothing here either, and a gate would hold a stream the account cannot retry (improvement) |
| 445 | `opendesignControlKey` is sealed like every provider secret, shows as `***` and is never sent back by a form: an update carrying the mask leaves the stored value alone, and the field has its own password input. The usage reader presents it only to `amr-api.open-design.ai`, refuses to pick among several workspaces and rejects an answer for another workspace | The reference stores the key in the clear and takes the first workspace; a masked field written back would have replaced the secret with three asterisks (improvement) |
| 460 | MiniMax Code's response-header bound is a fixed ten minutes in its data, not the reference's connect timeout: the gateway holds the headers until a generation ends, so a short bound cuts a real answer (trade-off) | A fixed long bound leaves the shared timers to end a stalled stream |
| 446 | A lane may fix its own thinking shape (`lanes.<format>.thinkingFormat`), which wins over the model's on that lane only. QwenCloud's Anthropic lane asks for adaptive thinking; its chat lane does not | A provider-wide shape would turn the OpenAI lane's request into a Claude one (improvement) |
| 535 | The Interactions body reads the inner keys of the Gemini request in camelCase or snake_case alike (`functionDeclarations`, `functionCallingConfig`, `allowedFunctionNames`, `parametersJsonSchema`, `thinkingConfig`, `thinkingLevel`, `includeThoughts`, `maxOutputTokens`, `topP`, `stopSequences`), as the outer keys already are. The reference reads camelCase only | A native Gemini client may write the protobuf JSON either way, and a snake_case tool list or limit was dropped without an error |
| 162 | Not read; endpoint, version, deployment from account only | Configuration is product's own variables and settings row, never another program's names (scope cut) |
| 547 | A Codex 2xx with no `Content-Type` is named from how its body starts, where the reference reads any untyped answer as a stream. An SSE field or comment is a stream and a whole Responses object is JSON; a page, an empty body, an error object or any other JSON stays unnamed and is refused as a 502 whose text carries none of the upstream's words. A typed JSON answer that is no Responses object (an `error`, a failed or cancelled status, no `output` list) is refused the same way, for a chat call and for `/compact`, where it would have been an empty success. A body that does not start within the start wait (`STREAM_RESPONSES_JSON_IDLE` for a JSON client, else the longer of `STREAM_FIRST_CHUNK_TIMEOUT` and `STREAM_STALL_TIMEOUT`) is a 504 from the executor. The other Responses providers (chatgpt, grok-cli, github, opencode, muse, perplexity-agent) still refuse an untyped answer | An error or a page under a 200 never reaches the client as an empty answer that clears the account's locks, and a body that never starts is failed at once instead of waiting for the shared timers |

---

## Findings

One row per lesson; the decision is what the code does because of it.

| Finding | Decision |
|---|---|
| A provider's `timeoutMs` is a header bound; as `http.Client.Timeout` it cut answers still arriving and filed them as failed upstream. | The bound is on the transport's wait for response headers only. A body is the stream timers' business. |
| A new executor, request shape, header set or body quirk must follow the reference. | It follows 9router 0.5.131; the router's own rules (no secret, no token, no extra process) sit on top and are never traded away. |
| The loader must fail a file rather than guess at it. | `internal/llm/upstream` rejects an unknown field, a duplicate id or alias, an unknown category, format or executor, and a filename that differs from the id. |
| 9router 0.5.123 changed identities and catalogs more than behaviour. | Adopted: the Kiro IDE 1.4.154 identity from one builder (`upstream.KiroIdentity`, a per-account hash of the sign-in client, then the refresh token, profile, key and access token, with the streaming and runtime client variants) on inference, renewal, the model list and the usage read; Antigravity's 2.33.0 hub build, its identity prompt, the Hermes and OpenClaw rewrites and the Hydrogen, Neon, Argon and `-max` tiers with their levels, prices and quota buckets; GPT 6.2, Kimi K3.1, Nemotron 3 Ultra, Mistral Large 4 and Alibaba's Anthropic lane. The deferred part followed: Kiro's Responses transport, Gemini long decode, Antigravity's refused-prompt answer, and the OpenDesign Go, DeepRelay and QwenCloud providers with their readers and the Synthetic reader (D443 to D447). Declined: design doc 22. |
| A refusal from a provider must not be hidden. | Each executor maps a refusal to a status and a fixed word; the pipeline decides retry, fallback or lock. |
| A Cursor answer handed over after reading ahead leaked its read-ahead goroutine; `hopStream.swap` drained under its lock; a Nous mint read a 5xx as a refusal. | `handOver` closes the read-ahead, the drain runs outside the lock, and a 5xx is a transport failure. |
| A header bound for a provider with `transport.timeoutMs` cloned a transport per call, so each call paid a fresh handshake and left idle sockets behind for 90 s. | One clone per bound, kept on the named transport, so the pool is warm. A 502 or a stale socket is replayed through a client that keeps no connections, instead of clearing the shared pool for every provider. |
| A Claude login's device id, account uuid and billing line were derived from the access token, so every renewal looked like a new machine, and a native Claude Code client's own line was forwarded although the router had changed the body. | The device id is `sha256("claude-device:"+connection id)`, the account uuid is the one the provider reports for the login (read once from its profile, kept 12 hours, retried after 5 minutes, an uuid already known surviving a failed lookup, a stable stand-in until it is known), the user id is rebuilt on every request keeping a client's uuid session and parent, and the billing line is built last over the bytes sent (build from the first user text, `cch` an xxHash64 of the body with the model emptied and `max_tokens` removed), only for `https://api.anthropic.com` on port 443. The identity, headers and betas follow Claude Code 2.1.337; the beta list follows the model and the body; a confirmed native client keeps its own list and its request ids, and the flags the model and the body call for are added to it. `TestTheChecksumAndTheBuildHashMatchIndependentVectors`, `TestTheUserIDBindsToTheConnectionAndNotToTheToken`, `TestAnotherBaseNeverGetsTheFingerprint`, `TestTheBetaListFollowsTheModelTheBodyAndTheCredential`, `TestOnlyAConfirmedClaudeCodeRequestIsNative`, `TestOnlyTheProvidersOwnHostIsOfficial`, `TestTheClaudeAccountUUIDIsReadOnceKeptAndRetriedAfterAFailure`, `TestAClaudeCodeClientIsRebuiltOnTheConnectionNotTheTokenAndKeepsItsRequestIDs` |
| A client tool named like one of Claude Code's own was renamed and given a placeholder copy the upstream refuses as a duplicate; a tool reference still named the old tool. | A tool with a Claude Code name keeps it, no placeholder is added for a declared name, and `tool_reference` blocks follow the rename. `TestANativeToolNameKeepsItsNameAndGetsNoDuplicateDecoy`, `TestRenameHistoryLeavesNativeNamesAndFollowsToolReferences` |
| A Claude 502 retried three times never reached the model through a reset transport. | The Claude entry retries a 502 once, at once (`transport.retry`). |
| Antigravity requests lacked the native labels, kept empty system parts, reordered no Claude tool-result turn, and re-sent an exact refused body on every retry. | `request.labels` (last step, trajectory, whether Claude is used) follow the request id, and a client's own native id is kept with its labels derived from it; empty system parts go after the branding rewrite and the Antigravity identity leads; a Claude tool-result turn puts its responses first and drops the `<total_tokens>` notice; a placeholder thought signature yields to one remembered from the real answer; text-like inline data is decoded with its charset and any other type refused. A detail-free 429 is remembered by a hash of the account, model and content, and an identical re-send is answered as the request-scoped 400 without reaching the provider, for the stated delay or 2 minutes doubling to 30; `UPSTREAM_ANTIGRAVITY_MAX_429` (2, 1 to 12) bounds the upstream 429s one request spends. `TestAnIdenticalResendAfterARefusalIsAnsweredWithoutReachingTheProvider`, `TestABlockFollowsTheHintOtherwiseStartsAtTwoMinutesAndDoublesWithinTheHour`, `TestAClaudeToolResultTurnPutsTheResponsesFirstAndDropsTheTokenNotice`, `TestAnAntigravityRequestCarriesTheNativeLabelsOfItsTrajectoryAndStep`, `TestInlineTextIsReadAsTextAndAnythingElseIsRefused`, `TestARealSignatureIsSentAndAStandInNeverIs`, `TestAStreamThatNeverSpeaksIsA504AndOneThatClosesFirstIsA502` |
| Antigravity's Gemini schema cleaner let an unknown keyword through, kept an enum on a non-string, and often failed with "Unknown name". | `CleanGeminiSchema` rebuilds every node from the allowed keys only, infers the type, keeps an enum only on a string, and gives an empty object a `reason` property. `TestTheSchemaIsRebuiltFromTheAllowedKeysOnly`, `FuzzCleanGeminiSchemaIsAlwaysAnAllowedObject` |
| An Antigravity prompt that named another agent drew a fake quota error. | The rewrite removes Claude Code's, Codex's, ZCode's and the environment-note lines that trigger it. `TestTheForeignAgentIdentityLinesAreRewrittenAway` |
| A Codex stream refusal inside the 200 (a rate limit) was not recognised, the handshake was held without a bound, and an account with nothing to fail over to held the client anyway. | `rate_limit_error`/`rate_limit_exceeded` are refusal patterns, at most 16 handshake frames are held (a frame ends at a blank line, LF or CRLF, even when the two newlines arrive in different reads), and the handshake is held for one account as well (see the one-account row below). `TestARateLimitInsideTheStreamIsARefusalBeforeAnyOutput`, `TestARefusalBeforeOutputRotatesToAnotherAccountWhenThereIsOne`, `TestTheBootstrapWindowIsBounded` |
| A Codex lock whose upstream limit a reset outside this router had freed kept turning requests away until its old deadline. | Before a request reports every account limited, the pipeline asks the provider whether a locked Codex account's windows still have room (every three minutes, for a 429 lock only, see design doc 5), and clears the lock when they do; a spent reset credit clears the account's locks with its answer. `TestAStaleCodexLockIsProbedBeforeEveryAccountIsCalledLimited`, `TestAProbeThatFindsRoomClearsTheLockAndOneThatDoesNotKeepsIt`, `TestACodexCreditIsListedAndSpent` |
| An Azure account could serve only one fixed deployment, though the service bills and routes per deployment. | A pool connection (`deploymentMode: "pool"`) routes by the requested model and publishes its deployments in `/v1/models`; a fixed deployment still wins otherwise. `TestAPoolConnectionRoutesByTheRequestedModelAndAFixedOneWinsOtherwise`, `TestAzurePoolDeploymentsArePublishedBesideTheStaticModels` |
| The MiniMax Code gateway holds the response headers until a generation ends, and no bound covered it. | Its data sets `timeoutMs` to ten minutes, a bound for a wedged connection that a real answer does not reach. |
| The free and keyed OpenCode lanes derived their session id's time field from a digest, and `req.Session` was never filled, so every chat on a model shared one id the upstream saw as old. | The pipeline fills the bound conversation for all three lanes, the free and Zen lanes mint from the clock through a bounded memo, and Go uses the reference's derived id. `TestEveryOpenCodeLaneIsSentTheConversationKey`, `TestAnOpencodeSessionCarriesTheTimeItWasMinted`, `TestTheGoLaneSendsOneDerivedSessionPerConversation`, `TestTheZenLaneMintsItsSessionFromTheClock` |
| A Zen session id the upstream refused stayed in its memo, a late refusal of an old id removed the newer one, and disguised tool names came back only on Claude and plain OpenAI streams. | A refusal (403, 429) forgets the id it named and only that id; the OpenAI and Responses readers and the Responses passthrough give the client its own tool names back. `TestAZenRefusalRetiresTheConversationsSession`, `TestALateRefusalKeepsTheNewerSession`, `TestAResponsesAnswerGivesTheClientsToolNameBack`, `TestAResponsesPassthroughEventGetsTheClientsToolNameBack` |
| The Claude account lookup was keyed by the access token, so each renewal (every four hours) read empty keys and a failed lookup showed the stand-in id. | The keys hold a digest of the connection and the account email, so a renewal keeps them and a reconnect to another account reads new ones. `TestARenewedTokenKeepsTheKnownAccountWhenTheLookupFails` |
| The Codex backend refused `uniqueItems`, and the strip read a property named like a keyword and the literal `default` and `enum` values as schema. | `uniqueItems` is removed; `properties`, `$defs` and `definitions` are name maps; `default` and `enum` are copied byte for byte. `TestUniqueItemsIsRemovedAtAnyDepthAndNothingElseOfTheSchemaMoves`, `TestDefinitionMapsHoldNamesAndNotKeywords`, `TestDefaultsEnumsAndConstsAreDataAndStayAsTheyAre` |
| A Mistral Vibe key answered 402 once its `api_budget` was spent, because the request did not say it was Vibe's. | A parameter rule can fill a body path the client left empty (`defaults`); Mistral's rule sets `metadata.call_source` to `vibe_code` and keeps the client's own value. `TestADefaultFillsOnlyWhatTheClientLeftEmpty`, `TestMistralFillsTheVibeCallSource` |
| Kiro's model list answered 400 `Invalid profileArn` for an API-key account. | The list asks the way the executor does: `TokenType: API_KEY` and no profile for a key, `TokenType: EXTERNAL_IDP` for an external identity. `TestTheKiroModelListNamesTheTokenTypeOfTheSignIn` |
| OpenDesign Go's chat lane streams its thinking as `delta.reasoning`. | The entry sets the existing `reasoningAliasFields` quirk. `TestTheProvidersThatStreamTheReasoningAliasLiftIt` |
| MiniMax M4 takes `output_config.effort`, but the provider-wide rule dropped it for every model, and M4 and M3.1 Flash were not listed or priced. | M4 has a provider row without `dropOutputConfig` (a provider row wins before the rules), a 1,000,000 window and 262,144 output; both are listed, M4 is priced at 0.80/3.10, and MiniMax serves any id (`passthroughModels`). `TestMiniMaxM4KeepsItsEffortWhileTheOlderModelsDropIt`, `TestMiniMaxM4IsPricedOnBothSites` |
| OpenCode Go answered 400 to Muse Ember 1.1 Free for a `stop` sequence. | A param rule drops `stop` for that model on that provider alone. `TestMuseEmberFreeOnOpenCodeGoIsSentNoStopSequences` |
| With one eligible account the Codex handshake was released at the first frame, so an overload after `response.metadata` reached the client inside a 200 as an empty answer. | The handshake is held for any number of accounts (at most 16 frames): an overload is retried in place when nothing else can serve, rotated when another account can, and ends as a 503 when every attempt fails. `TestOneAccountRetriesAnOverloadThatFollowsTheHandshake`, `TestOneAccountAnswers503WhenEveryAttemptIsOverloaded`, `TestAnOverloadAfterTheMetadataFrameRotatesToAnotherAccount` |
| The Codex backend answers a stream under a 200 with no `Content-Type`, which was refused as an unexpected page (502) and skipped the look at its first events. | A Codex 2xx with no type is named from how its body starts: an SSE field or comment is a stream, a whole JSON object with an `output`, no `error` and no failed status is JSON, an overload or capacity error is retried or rotated like one inside a stream, and a page, an empty body or any other JSON stays unnamed and is refused. A body that does not start in time is a 504 (`STREAM_RESPONSES_JSON_IDLE` for a JSON client, else the longer of `STREAM_FIRST_CHUNK_TIMEOUT` and `STREAM_STALL_TIMEOUT`), one that goes quiet later is judged by what arrived, and a broken connection keeps its error. A type the backend does name is kept. `TestAnAnswerWithNoContentTypeIsReadAsTheStreamItIs`, `TestAnUntypedAnswerIsNamedByHowItStarts`, `TestAnUntypedAnswerThatNeverStartsIsATimeout`, `TestAnUntypedAnswerThatBreaksOrIsCancelledReturnsTheError`, `TestAnUntypedJSONErrorIsNeverAnAnswer`, `TestAnUntypedBodyLeftOpenIsJudgedByWhatArrived`, `TestAnUntypedAnswerTooLargeIsRefusedWithoutAnError`, `TestASlowFirstEventIsBoundedByTheFirstEventWait`, `TestAnUntypedCodexAnswerThatIsNoStreamIsNeverAnEmptySuccess`, `TestAnUntypedCompactionAnswerReachesTheClientAsItCame`, `TestAPageUnderA200KeepsItsOwnContentType`, `TestACodexStreamWithNoContentTypeIsAnswered` |
| The Codex schema validator also refuses a `pattern` that holds a lookahead or lookbehind group. | The strip removes such a pattern with the Unicode-property ones; a group inside a character class or behind an escaped parenthesis is a literal and stays. `TestLookaroundPatternsAreRemovedAndTheRestIsKept`, `TestPatternsThatOnlyLookLikeLookaroundStayByteForByte` |
| A Google AI Ultra plan's per-user quota is spent on the Gemini Interactions API, which no provider here spoke. | `google-ai-plan` (alias `gaip`): `google.AIPlan` rewrites the Gemini request the translator wrote into an Interactions body (`interactionsBody`: the steps, the tools flattened, the choice mapped, summaries asked for with a thinking level, media by type, an answer with no id given to the oldest open call of its name) and folds the events back (`folder`, `foldReader`) so the Gemini reader handles thinking, calls and usage. A signed thought is packed into the signature of the call after it, because a client that keeps one signature per call returns it whole; a placeholder, a skip marker or a packed value is never replayed, and an unsigned first call carries the skip marker. An `error` event before any output is an HTTP error sorted like the same refusal over HTTP (a quota event is told apart as a plan that lacks the model, the allowance or a burst; the stream is held up to 15 s, then handed over). A 429 is a plan that lacks the model (400, no lock), the shared monthly allowance (429, with `resets_in_seconds` when the wait is 300 s or more) or a burst; the 403 that says the plan user is still being enabled is waited out at 2, 4, 8 and 15 s and then ends as a 503. No key, project or proof header is ever sent. `TestACallGoesToTheInteractionsRouteAsAStatelessStreamAndComesBackAsGemini`, `TestNoHeaderThatCouldChangeWhoIsBilledIsEverSent`, `TestAnErrorEventBeforeAnyOutputIsAnHTTPErrorOfItsOwnStatus`, `TestAnErrorEventBeforeAnyOutputIsClassifiedLikeTheSameRefusalOverHTTP`, `TestAnErrorEventCutAcrossReadsOrLeftWithoutANewlineIsStillSeen`, `TestSnakeCaseInnerKeysAreReadLikeCamelCase`, `TestADelayBeyondAYearPromisesNoReset`, `TestThePlanUserStillBeingEnabledIsWaitedForThenGivenUpOn`, `TestASignedThoughtSurvivesAClientThatKeepsOnlyTheCallsSignature`, `FuzzFoldReader` |
| The OpenAI reader took a call's thought signature from the message and gave it to the first call only, though a client echoes it on each call. | A call's own `extra_content.google.thought_signature` is read for every call; the message-level one stays as the first call's fallback. `TestAToolCallsOwnSignatureIsReadAndTheMessageLevelOneStillWorks` |
