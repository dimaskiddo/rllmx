# Design 07: Format Translation (`internal/llm/translate/`)

**Status:** done

OpenAI Chat is the hub: `internal/llm/translate`, whose hub is a typed Go value (`Request`, `Message`, `Part`, `Response`, `Chunk`), never a map.

- A codec per format reads a body into the hub and writes the hub back (`ReadRequest`, `WriteRequest`, `ReadResponse`, `WriteResponse`), registered by name.
- Every conversion goes `source -> hub -> target`. Direct pairs are not built; a new format needs one codec.
- Each codec has a stream half: `NewStreamReader` turns its events into hub `Chunk`s, `NewStreamWriter` turns chunks into frames (`stream_<format>.go`).
- `internal/llm/stream` runs them (design doc 9), and `gateway/pipeline` is the only caller.

Formats: `openai`, `openai-responses`, `claude`, `gemini`, `gemini-cli`, `vertex`, `codex`, `antigravity`, `kiro`, `cursor`, `ollama`, `commandcode`.

| Direction | Codecs |
|---|---|
| Request, to hub | claude, gemini, gemini-cli, antigravity, openai-responses to openai |
| Request, from hub | openai to claude, gemini, gemini-cli, antigravity, vertex, kiro, cursor, ollama, commandcode, openai-responses |
| Response, to hub | claude, gemini family, vertex, kiro, cursor, ollama, commandcode, openai-responses to openai |
| Response, from hub | openai to claude, antigravity (Gemini SSE), openai-responses |

**Around every translation:** strip unsupported content types, normalize thinking intent, give every tool call an id, add missing tool results, filter to the target's accepted fields, prepare Claude messages (cache control, trailing user turn), adapt tool names for Claude login tokens (and restore them on the way back).

**Detection:** by endpoint first (`/v1/responses` is Responses, `/v1/messages` is Claude), then by body: `input` without `messages` is Responses; `request.contents` with an Antigravity marker is Antigravity; `contents` is Gemini; OpenAI-only fields are OpenAI; Claude content blocks are Claude.

### Audit 2 Alignment

The reference translators were compared with base 9router 0.5.116 and the improvements recorded as divergences 183 to 189. The rules the implementation keeps:

| Rule | What it means |
|---|---|
| A history ending on a function call | The answer is a `functionResponse` |
| A system-only Gemini request | Becomes a user turn |
| Responses streams | Send a finish chunk on close and accept `response.done` |
| `thinking` | Dropped when the last message is not the user's |
| The Claude system prefix | Data (`thinking.claudeSystemPrefix`), not a literal |
| An OpenAI-shaped body | Loses the `developer` role, blocks of other APIs and blank messages |
| An empty Ollama answer | Carries `content: ""` |
| `metadata.user_id` | Follows the reference key order |
| An all-zero `usage` | Does not block the estimate |

### Semantics to Preserve

| Item | Rule |
|---|---|
| Thinking | Carried as `reasoning_content` in the hub. Claude thinking deltas and Gemini `thought` parts map to it; OpenAI to Claude opens a thinking block before text |
| Tool-call arguments | Buffered per index when the target needs a complete JSON string; the content block is opened once per index |
| Finish reasons | `end_turn`/`stop_sequence` and `stop`, `max_tokens` and `length`, `tool_use` and `tool_calls`, safety reasons and `content_filter`. A final `stop` becomes `tool_calls` when tool calls were emitted |
| Usage | Normalized per provider into prompt, completion, cached, cache-creation and reasoning tokens |
| Stream state | Each stream holds a state value (message id, tool calls by index, finish reason, usage, content block indices; Responses adds sequence numbers and text/argument buffers). A `nil` chunk means flush: translators close open blocks |

### Capabilities (`internal/llm/upstream/capabilities.go`, built)

Four embedded files under `data/capabilities/` (`capabilities.json`, `thinking.json`, `vision.json`, `params.json`) are decoded strictly, size capped and validated at start. The Command Code lane is answered by its own rows and rules alone, the last of them its default: a model of another vendor that it carries (`claude-fable-5-2`, `google/gemini-4-carbon`) takes the lane's window, output cap and thinking format, never a family row or rule written for that vendor, and its media input stays text and images. An inline media type in a Gemini request is read in lower case, so `application/PDF` is a PDF.

| Call | Resolution |
|---|---|
| `For(provider, model)` | The provider's own row (full name, then the name after the last slash; provider aliases share a table), the exact model row, the first matching ordered glob (case-insensitive, `*` only), the defaults, then the synced catalog. Only a provider row is returned as is; the other steps turn vision on when the name says so, and a name on the not-vision list never does |
| `Base(provider, model)` | The same without the synced catalog: what the tables say alone, which a sync compares against |
| `Levels(provider, model, declared)` | nil for a model that does not reason. Otherwise the registry's declared levels, then the first matching override (provider-qualified rows only for that provider), then the compatible-node rule, then the format's set, then the base set. `none` is removed when the model cannot disable thinking |
| `Budget(level)` | The token budget of a level |
| `ParamRules(provider, model)` | The `params.json` rules (drop or rename a parameter, drop or rename an assistant message field, flatten content, cap output tokens) in file order. The translator applies them last, to the final upstream body, on every pair |

The `qwen` rows are the reference's own, by hand: the seven `qwencloud` model rows carry the format, then the patterns `*qwen*-vl-*`, `*qwen*omni*`, `*qwen*coder*`, `*qwen*max*`, `*qwen3.5*`, `*qwen3.6*`, `*qwen3.7*`, `*qwen*plus*`, `*qwen*235b*`, `*qwq*` (which cannot switch off) and `*qwen*` sit before the GLM rows. The vision of the `vl` pattern is left to the name rule, so an embedding model whose name carries `vl` stays text-only. Nothing is set on a gateway's copy of a Qwen model unless the provider sets the shape itself (D448). The Claude and Gemini placeholder thinking signatures are data in `thinking.json`. A registry model may state its own `contextLength`: the window its gateway truncates to, where it differs from the vendor's. It only stops a catalog sync from writing a context delta; the capability answer still comes from the tables.

**The synced catalog.** `DATA_DIR/model-catalog.json` holds deltas from models.dev. A runner loads it at start, and refreshes it every 24 hours only with `CATALOG_SYNC=true`, the default being off (`internal/providers/catalog_sync.go`), and `POST /api/models/catalog-sync` refreshes it on demand. The file carries its own version, so a copy this build did not write is ignored and rebuilt.

- `models["<provider>:<baseId>"]` lists the input modalities models.dev declares for that gateway. A model is filed under every local id requests arrive with and under the upstream id, and a base id drops a `vendor/` prefix and a `:suffix` and is lower-cased. Modalities only ever turn a capability on.
- `providers[<provider>][<model>]` holds the gateway's own window and answer cap where either differs from the tables by more than 10 %, judged by `Base`. A stated `contextLength` never yields a context delta.
- The lookup runs after the exact-model and glob steps and never over a provider row. It is one atomic pointer swap per request and a map read per name.
- `GET /api/models/catalog-sync` answers the last sync and the installed file's summary; `POST` syncs now and answers 503 when one is already running.

The upstream JSON is about 4.3 MB. It is decoded one provider at a time under a 32 MiB byte cap and count caps, so a hostile answer cannot hold more than that; a failure is a class (`answered 502`, `did not answer in time`), never a piece of the body.

### Claude Request Shape

**Built (divergence 216).** `translate.Cloak` shapes a finished Claude body and `pipeline` decides when and with which headers. Claude *preparation* below is separate and was Built, because an Anthropic API key needs it.

**Follow the reference.** No gate, no opt-out: a deployer who does not want that request shape does not connect a Claude login.

- The registry's `oauth.disguise` flag says which provider uses it (only `claude`).
- Client headers never reach the upstream raw; the pipeline passes derived values.
- The shape follows 9router 0.5.128 (Clean-Room). It changes only when a step says so, and the rows kept are the ones a security rule or a router improvement requires.

A request is adapted when the upstream format is Claude, the connection is a login of a provider whose data sets `disguise`, and its token begins `sk-ant-oat`. A client that is not Claude Code also gets its tools renamed; a Claude Code client's tools are already right, so it gets steps 1 to 4 below and nothing else. Then, in this order, on the finished body:
1. a tool without a `type` is renamed with the suffix `_ide`, in the tool list, in every `tool_use` of the history, in the `tool_reference` blocks a tool result carries and in a forced `tool_choice` that names a renamed tool. A tool that already has one of Claude Code's own names (`Bash`, `Read`, …) keeps it, and so does a tool with a `type`, in the history as well as the list, so the model never sees one tool under two names (divergence 501); and no placeholder is added for a name the client declared, because a duplicate is refused; twenty placeholders minus those follow. A body with no tools is left as it is;
2. the client's own billing line is removed; when the request ends on `https://api.anthropic.com` (port 443 or none) and on no other host, the Claude Code identity line is put first when no system text carries one ("You are Claude Code" or "Claude Agent SDK");
3. `metadata.user_id` is rebuilt on every request: `{"device_id":…,"account_uuid":…,"session_id":…}` with the optional `parent_session_id`. The device id is `sha256("claude-device:"+connection id)`, so a token renewal does not make the account look like a new machine; the account uuid is the one the provider reports for the login (read once from its profile and kept, `quota.Reader.ClaudeAccountUUID`), with a stand-in derived from the connection id until it is known; the session is the client's own when it is a uuid, kept as the client typed it, else derived from the conversation id;
4. a billing block becomes `system[0]` last, over the bytes that are sent: `cc_version=<version>.<build>; cc_entrypoint=cli; cch=<5 hex>;`. The build is the first three hex digits of SHA-256 over the Claude Code salt, the 4th, 7th and 20th UTF-16 unit of the first user text that is not a `<system-reminder>` block (`0` where the text is shorter) and the version; the `cch` is the low 20 bits of an xxHash64 with Claude Code's seed over the body with the model emptied and `max_tokens` removed, taken while the block still carries `00000`. The version is the one this router advertises (`UPSTREAM_CLAUDE_CLI_VERSION`, else the latest published Claude Code, never below the build's floor `.337`). Any other base never receives the block;
5. every `tool_result` carries `is_error`, true when the client reported a failure and false otherwise, because the Zed wire refuses a block without it.

| Item | Behavior |
|---|---|
| Name map | Built for each attempt on each account, so a retry never carries another account's names |
| Answers | A tool name in the answer is restored by the map; a trailing `_ide` the map misses is dropped too, on every Claude answer, as the reference does (divergence 193, retired). A placeholder name is left alone, and so is a name that strips back to a placeholder, so the client sees "unavailable" rather than a silent call of a real tool. Non-stream: when the answer is read. Stream to a translated format: in the Claude stream reader, at the one event that names a tool. Stream to a Claude client: `stream.Job.Rewrite` on that event |
| `anthropic-beta` | Built per request from the registry's `oauth.beta` base flags plus a table that follows the model and the body: the login flag for a token, the 1M-context flag for a `[1m]` id, the advanced-tool and effort flags for Opus and Sonnet, the inline-tool, advisor and tool-change flags for those models on the provider's own API (not Sonnet 5 for the last), per-turn control for Opus 5.5 and Fable 5.1, and the flags a body field asks for (structured output, fast mode, one-hour cache, mid-conversation system, clear-at, safeguards, fallbacks, thinking binding and display updates, cache eviction and diagnosis). A confirmed Claude Code client (`X-App: cli`, a `claude-cli` agent with a native entry point, the claude-code beta or a billing line, and a user id or billing line) keeps its own list, minus the redaction flag when it asked for summaries. Any other client's flag passes only when the table or the provider's base list knows it (D504); each is a plain token, at most 32, header at most 2 KiB, without repeats |
| Session header | `x-claude-code-session-id` carries the session the user id holds, always as a uuid: the client's value passes when it is one, and anything else is derived from it, because the real tool sends nothing else |
| Identity headers | The `oauth.identity` set (user agent, `X-App`, `Accept: application/json` even when streaming, `X-Stainless-*`, the browser-access header) with `X-Stainless-Arch` and `-Os` taken from the host, and the `oauth.urlSuffix` (`?beta=true`), for a login's token only; an API key on the same provider gets neither. A confirmed Claude Code client's `x-client-request-id`, `x-claude-code-agent-id` and `x-claude-code-parent-agent-id` pass; its device headers never do |
| Other nodes | A node whose base URL is not Anthropic's also gets the key as a bearer token and loses `x-app`, the browser-access header and `claude-code-20250219` |
| Client headers | Never copied. `Input.Header` holds only the headers the pipeline reads (`pipeline.PickHeaders`), and every outbound header is built from the provider's data, its auth and the router's own values; `TestNoClientHeaderOrValueReachesAnUpstream` pins both ends for every executor family |

### Thinking Writers for OpenAI-Format Upstreams

The OpenAI codec writes thinking by the model's `thinkingFormat` (`internal/llm/translate/openai`, `WriteOpenAIThinking`). A format the data does not name keeps `reasoning_effort` with the level as the client asked.

| Format | Written (the reference's rule, `thinkingUnified.js`) | Levels |
|---|---|---|
| `nous` | `reasoning: {"enabled": true, "effort": <level>}`, the effort left out when there is no level; `auto` is `medium`; a budget is the level it stands for (the reference's thresholds, `budgetLevel`); `none` on a model that can switch off writes nothing | none, low, medium, high |
| `zai` | `thinking: {"type":"enabled"}`, plus `reasoning_effort` (`low` and `minimal` give `low`, `medium` and `high` give `high`, anything else `max`) only on a model whose capability row has `thinkingEffortSupported` (GLM 5.2 and later); `none` on a model that can switch off writes `enable_thinking: false` | none, thinking |
| `kimi` | `reasoning_effort`: `auto` is `high`, `minimal` is `low`, `xhigh` and `ultra` are `max`, `low`, `medium`, `high` and `max` pass, any other level is left out; `none` on a model that can switch off writes `thinking: {"type":"disabled"}` | none, low, medium, high, max |
| `qwen` | `enable_thinking: true` with `thinking_budget` from the asked budget or the level's (`auto` and an unknown level carry none, `none` carries `enable_thinking: false` when the model can switch off, else `true` with the smallest budget); the budget is held to the model's `thinkingMin`/`thinkingMax` when it names them. No `reasoning_effort` and no thinking object | none, low, medium, high (the base set) |

A model that cannot switch thinking off is asked for `minimal` instead of `none`, in `nous`, `zai`, `kimi` and `qwen` alike. A Command Code model whose capability row says `thinkingRequired` is the exception: a request that decides nothing is asked for the first level the model serves (`low` for `deepseek-v4.1-flash`), because its upstream refuses a call without an effort, and an explicit level is held to the set the model serves (`commandCodeEffort`). The levels are the `thinking.json` row, so the default is the first entry there. No other Command Code model changes.

An OpenAI-compatible node (`openai-compatible-*`) is written in its own vocabulary: an effort is clamped to the levels it reads (`auto` is `high`, `minimal` is `low`, an unknown level is dropped), a budget is the explicit `thinking` object, and thinking off is `off`: the value its level list carries where the plain OpenAI wire says `none`.

- The rows are data: `providers.nous` per model id; `providers.kimi` per model id with `thinkingCanDisable: false` for `kimi-k3`, `k3`, `kimi-for-coding*` and `kimi-k2.7-code*`.
- A Responses-format upstream such as Muse keeps the Responses writer.
- The level lists decide what the catalog and the dashboard offer. The writer sends the level the request carries, as the reference does.
- Only Codex moves a level to the nearest listed one (`design doc 8`).

### Fidelity and Strict Translation

A request is translated through the hub, and a destination can carry less than a client sent. `translate.Losses(request, clientFormat, destFormat, capability)` lists what would be left out, measured on the request as the client sent it, **before** `Prepare` swaps unreadable media for a line of text. Kinds fall in two groups: the ones that change what the model is asked (images, audio, documents, video, hosted tools, `response_format`, stop sequences) and the hints that only tune it (`top_k`, `seed`, frequency and presence penalties, earlier reasoning text). Only the first group is **refusable**.

What each writer leaves out even when the model behind it could use it is the table `writerDrops`, and `TestTheWriterDropTableMatchesWhatTheWritersDo` writes one request that carries every kind to every writer and fails when the table and the writer disagree:

| Writer | Leaves out |
|---|---|
| `openai` | `top_k` |
| `claude` | audio, unsigned earlier reasoning, `seed`, penalties |
| `openai-responses` | audio, `top_k`, `seed`, penalties, stop sequences |
| `gemini`, `gemini-cli`, `vertex` | hosted tools |
| `ollama` | audio, documents, hosted tools |
| `kiro` | audio, documents, hosted tools, earlier reasoning, `response_format`, `top_k`, `seed`, penalties, stop sequences |
| `commandcode` | audio, documents, hosted tools, `response_format`, `top_k`, `seed`, penalties, stop sequences |
| `cursor` | an image is refused by the writer (`ErrImages`); also audio, documents, hosted tools, `response_format`, `top_k`, `seed`, penalties, stop sequences |

Beyond the writer, a model's capability row decides images, audio, documents and video. A hosted tool is a declaration for the wire it came from, so it stays inside one family (Anthropic's, or OpenAI's two APIs) and is removed on any other.

Claude's reasoning entry is the unsigned case: the writer re-emits a signed thinking block unchanged, and `repairClaudeHistory` drops one without a signature. On the provider's own API it also drops one whose signature Anthropic did not issue, because Anthropic refuses the request otherwise. A signature is accepted in three forms, minus a client's `#` cache prefix: the single-layer `E` form and the double-layer `R` form whose decoded marker is `0x12`, and the `C` form of the newest models, a strict-base64 protobuf envelope checked field by field (a version, a container holding a channel block with a channel id, a non-empty signature, a `claude-*` model text and a UUID context id; from version 4, the CAQS form, a `thinking` or `narration` block kind in place of the model text, and a container signature may stand for the channel one). A signature the router did not recognise is still kept when this API key was handed it by Anthropic for the same provider and model (the issued set, `D522`), so a format change never drops a genuine block. A block with no text is kept when its signature is genuine, because the newest models stream a signature and no text. A gateway that only speaks the wire keeps what it was handed. `Losses` reads the signature before it reports the kind, and the route line never names `earlier reasoning` for a Claude destination: the destination keeps only a signed block, so reasoning that crossed from another model is always left out and no client can act on it, unless the router holds the block (`D521`).

A Claude answer carries reasoning only when the upstream speaks the Claude wire. A block built from another wire has no signature Anthropic signed, so a Claude-wire client would replay it and every later turn would drop it (D506).

**Default behaviour is unchanged:** the content is dropped, the request runs, and the route log carries one content-free note (`· DROPPED hosted tools, top_k`) naming the kinds.

**Strict mode** refuses instead. It is on when the settings row's `strictTranslationEnabled` is true (the Settings page's Routing card) or the request carries `X-Rllm-Strict: on`. The header can only tighten: `off` is ignored, so a client never loosens the operator's setting. A strict request that loses a refusable kind is answered 400 `invalid_request`, in the client's own format, with `<provider>/<model> cannot carry <kinds>; resend without it, or use a model that supports it`. The message names the kinds and never repeats the content, and no upstream is called. A hint kind is reported and never refused. A combo skips a member that cannot carry the request and answers with the refusal only when every member does; the capability adapters (vision, audio) still run first, so a combo with an adapter keeps serving. The router's own calls (the plan, a probe, a smart choice) are never strict.

A body that cannot be written for the chosen model now says which model and which format, not only "Invalid request body".

**Kept on the wire.** A Responses body keeps its `text` object (structured output and verbosity) and `parallel_tool_calls` on the Responses wire; `text.format` is also read as the hub's `response_format`, and a chat client's `response_format` is written to a Responses upstream as `text.format`. A Gemini body keeps its own `safetySettings`.

### Provider Thinking Override

`providerThinking` is `{<provider id>: {mode: <level>}}` in the settings row; the provider page writes it and the pipeline reads it for the destination provider of every request and every combo member (`internal/gateway/pipeline/thinking.go`). The order is the model's fixed value, the name suffix, the provider level, the client's field, the model default; a model that does not reason gets none. `auto` is not a decision: named by the model's fixed value, the suffix or the client's own field it holds no level, so the search goes on; with no provider level, the client's level, budget or off is used, a level moved with `ClampLevel` into what the model serves, and only a request with nothing else named stays auto, where each writer makes its own automatic choice. The level is moved to what the model serves with `translate.ClampLevel`: a served level stays, `max` and `ultra` read as the highest served, any other falls to the highest served level below it, a level under the floor rises to it. The page offers Auto, `none` and six levels; a stored value outside them (an imported `on`, `off`, `thinking`, `auto`) is no override. A stored `none` ends thinking wherever the format's writer has an off form, and a model that cannot switch off keeps its own clamp (the Command Code floor below). The response cache key already holds the effective thinking.

### Wire Format by Model

A model entry's `targetFormat` picks the codec **and** the address.

- A provider whose transport names `responsesUrl` or `messagesUrl` sends a Responses-format model to the first and a Claude-format model to the second; any other model goes to `baseUrl`. Both stay on the base address's host. GitHub Copilot is the first user.
- A Claude-named model goes to `/v1/messages` by its name, listed or not, because the live catalog gets new Claude models before a data file does.
- Only `gpt-5.3-codex` is data (`/responses`): the reference learns that from a 400 answer and we do not learn at run time (divergence 234).

A provider whose client format has its own endpoint is served there with no translation: the data's `lanes` map names one endpoint per wire format, each with its own query string, static headers and credential scheme. Kimi is the first user (divergence 244, retired).

### Provider Quirks

A provider's `transport` names the few body edits it needs, as data. The codecs read them from `Ctx.Entry`; nothing else in the pipeline knows a provider by name.

| Name | Effect |
|---|---|
| `quirks.preserveCacheControl` | A Claude client's cache marker on a text block is kept when the upstream is OpenAI format and reads it (the alicode family). Without it the marker never leaves, and a plain text message stays a string |
| `quirks.requireClaudeToolType` | A Claude-format tool with no `type` is sent as `custom` (MiniMax). A typed tool is never touched |
| `quirks.keepContextManagement` | A Claude client's `context_management` block stays on the body for an upstream that implements it (the `claude` data file; an `anthropic-compatible-*` node gets it from its kind). A gateway fronting another engine must not set it |
| `reasoningInject` (`all`, `toolCalls`) | An assistant turn with no reasoning text gets a single space as `reasoning_content`, for upstreams that refuse a thinking conversation without it. `toolCalls` limits it to turns that called a tool. With no provider setting the model decides: `kimi-*` gets `toolCalls`, a name holding `deepseek` gets `all`. The provider's scope beats the model's |
| model `upstreamId` | The id sent on the wire when it differs from the id clients use (blackbox). The usage row keeps the client's id |
| Capability `dropOutputConfig` | MiniMax drops `output_config` (a `capabilities.json` pattern row, as before) |

### Claude Preparation (`prepareClaude`)

Every body bound for a Claude upstream, translated or not, ends here.
- `output_config` goes when the provider quirk `dropOutputConfig` says so; `context_management` goes unless the transport sets `keepContextManagement`, which the `claude` data file and every `anthropic-compatible-*` node do because Anthropic implements the field.
- A rejected `disabled` thinking type becomes the model's `thinkingOffType`; forced tool choice is relaxed where the model refuses it; `max_tokens` is cut to the model's `maxOutput` and kept above the thinking budget.
- Cache markers: the last system block and the last cacheable tool (not `defer_loading`) get 1h, the last assistant block 5m, and the final tool results of an agent loop 5m while fewer than four markers are set; a conversation with no assistant turn yet marks its last message instead. Client markers are dropped, so at most four are ever sent. A tool-call conversation keeps its tools, system and earlier messages byte-identical from turn to turn (tested), which is what lets the upstream read its cache. Cache writes of the one hour lifetime are priced at `cache_creation_1h`, else twice the input rate (`PARITY.md` §4).
- History repair: blank messages go, text after a `tool_use` goes, neighbouring turns of one role merge with tool results first, a user turn is restored when the client did not end on the assistant.
- Thinking blocks are kept or dropped by provider. On Anthropic's own API the signature check accepts the `E`, `R` and `C` forms (up to 1 MiB), or a signature Anthropic issued to this key; a blank block is kept only with a genuine signature. A turn that holds a tool call and lost every thinking block makes the request go out with the model's off type and no `output_config`, because Anthropic needs the block back inside a tool-use turn and the router does not make one up (D507); when the router holds the turn's own blocks it puts them back instead (`D521`). A turn whose thinking blocks were two or more is read with no signature, because the hub keeps one reasoning text and a signature covers one block.
- Outside Anthropic, tools are limited to the provider's `claudeSupportedToolTypes` and tool-result images move into the user turn.

### Responses Codec

`ResponsesCodec` joins the Responses API to the hub.

| Direction | Behavior |
|---|---|
| Request reader | `instructions` becomes the system turn; an empty `input` becomes a `...` user turn; `reasoning` items become `reasoning_content` and `encrypted_content` on the next assistant turn; `function_call` and `custom_tool_call` items become tool calls (a call with no name is skipped); hosted tools without a name are dropped |
| Custom tools | Declared to a chat upstream as a function with one string parameter `input`. The name is kept on `Ctx.CustomTools` (the one field a request reader writes), so the answer and the stream name it as a `custom_tool_call` again |
| Request writer | Sends `store:false`, clamps call ids to 64 characters, flattens tool declarations. A Codex or Grok CLI call is then reshaped by its executor (design doc 8): the codec's body is the input, the backend's allowlist the output |
| Stream writer | Holds `response.completed` until the usage trailer arrives (Close sends it otherwise), numbers every event, ends with it. An error chunk is answered by the transport with `response.failed` (`failure.Frame`) |

### Gemini Codec

`GeminiCodec` joins `generateContent` to the hub.

| Direction | Behavior |
|---|---|
| Request reader | Takes `systemInstruction`, text, `thought` parts (reasoning on the assistant turn), `inlineData` as image, audio, PDF or video blocks (text-like data is decoded by its charset, up to 4 MiB, and refused beyond it; any other type is refused), `functionCall` and `functionResponse` (a call without an id gets one; a result without an id answers the oldest unanswered call of its name), `toolConfig` and the JSON response settings. Upper-case schema types are lowered |
| Request writer | Cleans every tool schema to the subset Gemini accepts (`cleanGeminiSchema`; an empty object gets a `reason` property there, but not in a response format's schema, where it would be forced into the answer, and a response format whose schema holds an object with no properties is sent as JSON mode with no schema at all, because Gemini refuses such an object (divergence 500); a `null` enum value is the string `null`), sanitizes function names, makes every call id unique over the whole history, pairs each result with its call, merges neighbouring turns of one role, starts and ends on a user turn, drops sampling fields for Gemini 4 |
| Signatures | A thought signature rides on the tool call as `extra_content.google.thought_signature` and is sent back when present. When a client returns the call without it, `Ctx.Calls` (the `toolcalls` cache group, scoped per API key; `design doc 20`) restores it; a signature the client kept wins. The capability table's placeholder is used only for a first call no Gemini model issued |
| Stream writer | Holds tool calls until the turn ends (a Gemini call carries whole arguments) and the closing chunk until the usage trailer arrives |
| Aborted generation | `MALFORMED_FUNCTION_CALL` is the hub's `aborted`: the upstream ended its own generation, so the answer is not one and a combo may try the next member. No client format writes `aborted`; a writer renders it as its normal stop |
| Usage | Completion tokens include thought tokens in both directions |

---

## Parity: Translators

All go through the OpenAI hub; no direct pairs (design doc 7). References under `translator/`.

| Translator | Reference | Status |
|---|---|---|
| claude to/from openai | `request/claude-to-openai.js`, `request/openai-to-claude.js` | done (D115) |
| gemini to/from openai | `request/gemini-to-openai.js`, `request/openai-to-gemini.js` | done |
| openai to/from openai-responses | `request/openai-responses.js`, `response/openai-responses.js`, `formats/responsesApi.js` | done (request, body and stream, both ways; D119-120) |
| openai to/from ollama | `*/*ollama*.js` | done (all four directions; D136) |
| Concerns: thinking, tool calls, usage, finish reasons, images, modality, params | `concerns/*` | done (also same-format, D138; param rules in `params.json`: claude temperature, groq, openai, GitHub; OpenAI-shaped bodies drop `developer`, foreign blocks, blank messages as `filterToOpenAIFormat`; audit 2 fixes D183-D188) |
| Capability, thinking-level and vision tables, and the models.dev catalog overlay (`/api/models/catalog-sync`) | `providers/{capabilities,thinkingLevels,visionPatterns}.js`, `lib/modelCatalog/sync.js`, `providers/catalogOverride.js` | done (`internal/llm/upstream`, `data/capabilities/*.json`; diverged 381 to 386) |
| Provider thinking level (`providerThinking`: the provider page's thinking select) | `open-sse/handlers/chatCore.js` (injection), `src/app/(dashboard)/dashboard/providers/[id]/page.js` | diverged (D472) |
| gemini-cli, antigravity (from openai, and the answer back) | `request/openai-to-gemini.js`, `response/gemini-to-openai.js` | done |
| openai to vertex | `request/openai-to-vertex.js` | done |
| kiro (openai to kiro; the answer is read as events) | `request/openai-to-kiro.js`, `request/claude-to-kiro.js`, `concerns/kiroConversation.js`, `config/kiroConstants.js` | done |
| cursor, commandcode (to and from openai) | `*cursor*.js`, `*commandcode*.js` | done (; `translate/cursor` flattens the conversation, `translate/commandcode` wraps it; D273 refuses an image with the client's 400) |
| Webtools translators for web providers | `*webTools*` | deferred |

---

## Remaining work
**Every client format and concern is built, the catalog overlay included; the deferred web translators are not.**

- [x] The OpenAI hub and the OpenAI, Claude, Responses, Gemini and Ollama codecs for request and non-stream answer
- [x] Claude preparation: cache markers (at most four, tool-call prefixes byte-stable), history repair, thinking-block signatures, `max_tokens` cap, tool-choice relaxing
- [x] The concerns: tool-call ids and results, finish reasons, usage invariants, modality, thinking, parameter rules applied last
- [x] The capability tables in `internal/llm/upstream`, and the models.dev catalog overlay (`overlay.go`, `overlay_sync.go`; the runner and the file in `internal/providers`)
- [x] The stream direction of every codec: readers and writers for OpenAI, Claude, Responses, Gemini and Ollama; hold-for-usage; the `<think>` tag split for Responses; Claude `Read` tool argument repair
- [x] Image prefetch (`internal/gateway/prefetch`,): Gemini and Ollama targets only, magic bytes decide the type
- [x] The Claude request shape: tool suffix, placeholder tools, billing block, user id, restore on body and stream
- [x] Built: gemini-cli, antigravity and vertex (`CloudCodeCodec`, `VertexCodec`; the Gemini writer takes a placeholder signature and the safety settings through `Ctx`)
- [x] Built: the kiro format (`translate/kiro.go`, `kiro_wire.go`, `kiro_canon.go`, `kiro_stream.go`, `kiro_alias.go`) Built
- [x] Built: the cursor and commandcode codecs (`internal/llm/translate/cursor`, `.../commandcode`), both upstream-only and blank-imported by the pipeline
- [x] Layout: one package per client format (`translate/openai`, `claude`, `gemini`, `responses`, `ollama`), beside the upstream-only `kiro`, `commandcode` and `cursor`. The root keeps the hub, the registry, `Ctx`, the frames and the concerns; the helpers two formats share are exported there rather than copied, and the per-format usage readers stay in the root's `usage_events.go` because they need nothing from a codec

---

## Divergences

Deliberate differences from the references in this area. Numbers are stable and cited from other docs.

| # | What we do differently | Why it is better |
|---|---|---|
| 169 | Caller system, developer turns dropped; fixed prompt the only system turn; user content keeps typed blocks | Gateway accepts one fixed shape; data file and test state it, so the loss is deliberate and visible |
| 80 | Both removed first, any order, in resolver. **(partial)**nothing sends `[1m]` beta header yet | Name with both resolves |
| 115 | Each kept or carried; one id rule | No silent loss |
| 112, 113, 114, 118 | Strict JSON (unknown fields, inverted ranges, repeated patterns, secret-shaped names stop start); level tables, signature, `dropOutputConfig` as data; commandcode, kiro special cases leave lookup; catalog overlay | Bad data stops the start |
| 121, 122, 123, 124 | Full Gemini codec both ways. Model id `^[A-Za-z0-9_.-]+$`; unknown action Gemini 404; list honors key access. Real signatures carried; placeholder only on first unsigned call of a model turn, never over real one. Every call id unique; results paired with oldest unanswered call | Gemini clients keep tools, attachments; bad id cannot change the path |
| 131, 132 | Explicit `stream` wins; original names restored; collisions get numeric suffix | Clients get the mode they asked for |
| 136 | Real Ollama codec, four directions; exactly one `done` line with `done_reason`, counts; `"stream": false` returns one JSON body; Ollama error shape; Ollama upstreams spoken natively | Tools, images, counts work |
| 138 | Same-format non-OpenAI bodies: thinking normalization, provider param rules only; OpenAI bodies: all concerns **(trade-off)** | OpenAI to OpenAI repaired. Cost: native bodies keep missing tool ids or results; hub round trip would lose native fields |
| 245 | **Retired.** The Kimi and Nous thinking writers follow the reference (`thinkingUnified.js`); "cannot switch off" comes from the capability row's `thinkingCanDisable`, which is data in both | Recorded so the number stays citable |
| 163 | Model entry may carry `defaultThinking` (used only when name, request, client fields ask nothing) and `thinking` (fixed by model id, beating request); both use name-suffix grammar. DeepSeek V4 Pro defaults to high, declares low to max, passes level asked; `-low`, `-medium`, `-high`, `-xhigh`, `-max`, `-none` pinned variants. Model declaring no levels keeps two-level wire | Coding client gets reasoning without naming it; every level reachable; default is operator-editable data |
| 168 | Per-format transport naming no headers inherits base ones; own URL suffix never inherited | Data stays short; header cannot be forgotten on one format |
| 183 | Codec also maps seed, stop, both penalties, `think`, `response_format` both ways; `developer` becomes `system`; tool calls numbered by running counter; content on final line kept; each answer opens with role chunk; `content: ""` for empty reply. Options with no hub equivalent (`top_k`, `repeat_penalty`, `min_p`, `num_ctx`, `keep_alive`) and `tool_choice` not forwarded | Endpoint has no tool choice field; rest keeps what a client asked for |
| 184 | Kept: native `reasoning{effort,summary}` for Responses upstreams, `output_config` keys, every Gemini system turn joined, Gemini `tool_choice`, `stop`, `seed`, `response_format`, Claude `top_p`, `user`, `stop`, Responses `incomplete` mapping, `reasoning_text.delta`, Gemini thought tokens counted apart from candidates, cache tokens kept on `message_stop` fallback, tool block reopened when its id changes, id-less tool result taking id at its position | Client settings reach upstream instead of vanishing in the hop |
| 185 | `metadata.user_id` built in reference order (`device_id`, `account_uuid`, `session_id`); billing block, placeholder tools, renamed tools re-encoded with sorted keys; `cch` hashes our encoded bytes, so the five characters differ from reference for the same request | Go maps have no order; only a byte fingerprint changes; hand-ordered encoder for the whole body costs more than it gains |
| 186 | Rules for every upstream format (so `temperature` also dropped from native Claude body); strip after injection; exclusion one glob; image fetch up to 3 redirects, 20 s limit, through SSRF guard; rules validated on load (no empty rule, no negative cap, no credential-shaped pattern, no exclude without match) | One rule table for every route; bad table stops the start instead of misrouting traffic |
| 190 | Endpoint alone decides: `/v1/chat/completions` OpenAI, `/v1/messages` Claude, `/v1/responses` Responses, `/v1beta/models/*` Gemini, `/v1/api/chat` Ollama. Body of another shape gets that format's error | One rule per route; wrong-shape body fails loudly instead of being served as a format the client did not choose |
| 142 | Every Claude-format body bound for Anthropic or a node fronting it | Removes only what Anthropic rejects; no dependence on a header |
| 193 | **Retired.** A trailing `_ide` is dropped from a tool name on every Claude answer when the map misses it, as the reference does; a placeholder name, or a name that strips back to one, is left alone | Recorded so the number stays citable. The map is still rebuilt for every attempt, so it is never lost across a retry |
| 216 | The Claude request shape (tool suffix, placeholder tools, billing block, user id) was built with the Claude OAuth provider in instead of | It needs an OAuth account to exist and to test against; Claude preparation, which an API key needs, is built |
| 217 | Every writer holds its closing event until the usage report or `STREAM_USAGE_WAIT` | A usage trailer sent after the finish chunk reaches Claude and Gemini clients too |
| 309 | The Claude Code version the fingerprint advertises is refreshed by the scheduler, not from a request: the value is read from memory and no request waits on npm. The same job refreshes the other agent CLI versions the router imitates (design doc 14) | The reference's first caller after the cache expires starts the lookup in the background; a cron keeps the same freshness with no request path at all, and one switch controls it |
| 218 | An upstream error event (Claude `error`, Responses `response.failed`, Gemini or Ollama error body, an OpenAI `error` object) fails the stream with the client's own error frame **(superseded by 467, which adds the upstream's text)** | The reference dropped it and the stream ended with no finish and no error |
| 467 | The error frame repeats the upstream's own type and message, stripped of markup and cut to 300 bytes. An error event before content whose type names a 4xx is filed under that status, and a combo ends on a refusal (`D516`) | The reference forwarded an error event in passthrough and, in one translation, turned it into content; a client that receives only a fixed sentence cannot tell a capacity blip from a bad request |
| 381 | The synced catalog is one immutable value behind an atomic pointer, applied after the exact-model and glob steps and never over a provider row; a sync compares against `Base`, so it never reads its own last answer **(built)** | The reference detaches its reader for the whole rebuild, so requests lose the catalog meanwhile, and leaving it attached made each delta relative to the last one, so the file erased itself over two runs |
| 382 | The upstream catalog is decoded one provider at a time under a 32 MiB byte cap and count caps, and a failure names a class, never an upstream body **(built)** | The reference parses all 4.3 MB in one object with no cap, and one hostile or broken answer holds the whole process |
| 383 | The catalog file carries version 3; a file the reference wrote (version 2) is ignored and rebuilt **(trade-off)** | Its deltas were computed against its tables, so applying them here would publish numbers no table of ours ever decided |
| 384 | No trimmed copy of the whole upstream catalog is written **(scope cut)** | Nothing but the reference's add-models skill reads it |
| 385 | The file is read once at start and swapped in memory; a hand edit applies at restart or the next sync **(trade-off)** | The reference stats the file on every capability lookup and parses it whenever the mtime moved, which a request pays for |
| 448 | The OpenAI codec writes the reference's `qwen` shape (`enable_thinking` and `thinking_budget`) and `qwen` is a provider-wide format a data file may name on a transport or a lane. The capability rows are the reference's patterns, but a Qwen model behind another gateway is not given the shape unless that provider names it, and a level's budget is the model's own table row rather than the reference's single map | The reference applies `qwen` to every provider's Qwen model, including gateways whose API may not read the fields; keeping it off a gateway unless it says so avoids a refused request (improvement) |
| 386 | The status answer names the file, not its absolute path, and a failure is bounded text **(built)** | The reference hands a dashboard reader the host's data path and stores any error text it receives |
| 472 | The provider thinking level (`providerThinking`) is a decision on the hub's own thinking, not a field injected into the body. It sits after the model fixed value and the name suffix and before the client's own field and the model default, so it beats the client the same way whatever format the client spoke. It is clamped to what the destination model serves (`ClampLevel`, the one rule Gemini already used), each combo member reads its own provider's entry, and only `none minimal low medium high xhigh max` are stored or read. A Claude client's `output_config.effort` is replaced with the decision and its other `output_config` keys stay. The write goes through one provider route (`PUT /api/providers/{id}/thinking`) that merges one entry in one transaction; the generic settings write refuses the key **(improvement)** | The reference injects `reasoning_effort` only when the body has none, so a client's Claude `thinking`, Responses `reasoning.effort` or Gemini `thinkingConfig` loses to it while `reasoning_effort` and `output_config.effort` win; a native passthrough forwards the injected field raw and the Codex path drops it; the picker can store `thinking`, `ultra` or `on`/`off` and the whole map is written by a read-then-patch that loses a concurrent save; the same select also rewrites the model names it copies |
| 474 | A request is translated through the hub and the content a destination cannot carry is now listed (`translate.Losses`), reported in the route line and, when `strictTranslationEnabled` or `X-Rllm-Strict: on` is set, refused with a 400 naming the kinds instead of dropped; a Responses `text` object and `parallel_tool_calls` and a Gemini `safetySettings` are kept on their own wire; a chat `response_format` reaches a Responses upstream; a hosted tool is removed on a different tool wire; the reference silently drops all of this by field allow-lists (new feature) | A client that needs a structured answer, a picture read or a tool run is told when the route cannot do it, instead of getting a plausible answer to a different question; the reference's allow-list strips a field and says nothing |
| 480 | A Command Code model whose capability row says `thinkingRequired` always carries `params.reasoning_effort`: no thinking, `none`, `auto` and a budget send the first level the model serves (`low` for `deepseek-v4.1-flash`), while an explicit level passes at the level it asked, clamped to what the model serves (`low` stays `low`). Only the models whose row says so are affected; the reference sends nothing and this upstream answers that with a refusal **(improvement)** | The reference sends nothing when the config is absent or off, and this upstream answers that with a refusal; a model that always thinks is asked for the least it will do instead |
| 482 | An answer an upstream's content filter cut is delivered with the filter finish in the client's own format (`content_filter`, `refusal`, `SAFETY`) and logged as status 200 with the class `content_filter`, even when it carries no text. Kiro `content_filtered`, `guardrail` and `policy` stop reasons, a Gemini `promptFeedback.blockReason` with no candidate, and a Responses `incomplete` for `content_filter` all read as this finish; no account is locked, no member is retried and the answer is never cached **(improvement)** | The reference reads Kiro's refusal as a stream error, never reads `blockReason`, and logs an answer it filtered as `200 OK`, so an operator could not tell a filtered 200 from a good one. The same prompt meets the same filter on the next account, so nothing is retried |
| 484 | An OpenAI-compatible node asked for thinking off is written `off`, the value its own level list uses, while the plain OpenAI wire keeps `none`; an unknown level is still dropped and a budget is still the explicit `thinking` object **(improvement)** | The reference writes `none` to such a node, and the node refuses it with a 400 on `reasoning_effort`; dropping the field instead would leave the node's default, usually thinking on, so the client's `none` would not be honoured |
| 485 | An `auto` named by the model's fixed value, the name suffix or the client's own field is a deferral, not a decision: the provider's fixed level still applies, otherwise the client's level, budget or off is used, a level moved into what the model serves, and only a request that named nothing else stays auto **(improvement)** | The reference treats an explicit `auto` as final: it writes `auto` on the OpenAI wire, which strict gateways refuse, or its own fixed level, discarding an effort the client sent beside it |
| 500 | A `response_format` schema that holds an object with no properties (a free-form map, an empty object) is not sent to Gemini: the request keeps `responseMimeType: application/json` and drops `responseSchema`; a fully specified schema is sent. The reference writes no Gemini response schema at all **(improvement)** | Gemini answers a 400 "properties: should be non-empty for OBJECT type" for the schema, and a placeholder property is filled by the model; JSON mode still answers |
| 501 | A history call to a tool the list keeps by name (a typed tool such as `bash_20250124` or a Claude Code name) keeps its name; calls to tools the list does not declare are suffixed as before. The reference suffixes every history call that is not a Claude Code name, typed tools included **(improvement)** | The list said `bash` and the history said `bash_ide`, so the model could call a tool no list holds |
| 504 | A client that is not a confirmed Claude Code may ask for only a beta flag the table or the provider's base list knows; anything else is dropped. A confirmed client keeps its own list unchanged **(improvement)** | The reference forwards every requested flag, so a T3 Code or SDK client's unknown flag would sit on a request disguised as Claude Code, a shape the real tool never sends, and could switch on an upstream feature this router does not translate. A newer Claude Code still sends its own list, so nothing is lost |
| 506 | A Claude answer carries a thinking block only when the upstream speaks the Claude wire; an answer translated from another wire carries none. The reference writes one there, unsigned **(improvement)** | A Claude-wire client replays a thinking block it was given. Anthropic signs only its own, so a block built from another model's reasoning can never be replayed: the next turn drops it and reports a loss the client cannot avoid, and the block's text names a model the client did not choose |
| 507 | On Anthropic's own API, a history turn that holds a tool call but lost its thinking block (foreign, unsigned or blank) is sent with thinking off for that request, not with a placeholder block. The reference inserts a one-dot thinking block carrying a fixed signature **(improvement)** | Anthropic needs the thinking block back inside a tool-use turn and signs only its own. A block made up by the router with a copied signature is one Anthropic never issued for the conversation, which is what a cloaked client must not send; thinking off is the request shape Anthropic documents as valid. The route line says so once |
| 521 | The router keeps the signed thinking blocks Anthropic issues, in memory only, for a client that cannot send them back (OpenAI, Responses, Gemini read the reasoning as text), and puts them back on the next request, when thinking is on, for the same API key, provider, model and account: the blocks that preceded the first call open the assistant turn, ahead of any text the client sent back beside it, and those of a later call sit right before it. A turn is stored only when every block of it can be replayed (one entry per tool call, each holding the whole turn), 1 hour, 2 MiB a turn, 1,000 turns and 64 MiB, and never for a client that speaks the Claude format. If Anthropic answers 400 naming the signature or a modified block, the restored turn is forgotten and the request is sent once more without it, and only restored blocks are removed, never the client's own; the wording is matched with or without the quotes the relaying surface puts round the names. What an attempt heard is dropped when the next one starts, so a failed account's blocks are never stored with another's turn, and the body is written again for an account only when the store holds a turn for it. **Built** **(improvement)** | A turn that lost its block was sent thinking-off (D507), so an OpenAI client lost extended thinking after the first tool call; the reference (`claudeThinkingStore`) keeps the same blocks but globally, keyed by tool call id alone, so one API key could read another's reasoning if it guessed an id |
| 522 | A signature Anthropic issued to this key is remembered for 12 hours (50,000 signatures, memory only, a hash of it, never the value) and kept whatever its format; a dropped signature of an unknown shape is named once in the log by its first four characters, at most 100 prefixes. **Built** **(improvement)** | The reference does the same keyed globally; per key means one tenant cannot make the router vouch for a signature it was never issued |
| 523 | Two or more signed thinking blocks in one turn are folded into one hub message with no signature, so the writer drops the fused text and D507 or D521 decides the turn. **Built** **(improvement)** | The reference concatenated the texts under the last signature, which Anthropic verifies against one block and refuses |

---

**The 0.5.123 sync.** The OpenAI to Claude writer drops a leading `x-anthropic-billing-header:` line from a system message, as the Claude reader always did, because a line that came from another format is not the client's own; a Claude Code client's line is put back after preparation, because the reference forwards a native request with it; the OpenAI stream reader reads a delta whose `content` is a list of parts (Mistral), taking `text` parts as the answer and `thinking` parts as reasoning; `MergeUsage` lets a later report that carries cache counts replace an earlier prompt that carried none, because that earlier figure is the input before cache accounting (the maximum would count the cached tokens twice); a Gemini thinking level is clamped into the set the model serves (`xhigh` falls to `high`, `max` is the highest, `minimal` rises to the floor), with the set carried on `Ctx.Levels`.

**The 0.5.116 sync.**

- A remote image part carries a concrete MIME in `fileData`, read from its address: `.jpg`/`.jpeg` → `image/jpeg`, `.webp`, `.gif`, `.bmp`, else `image/png`. The upstream refuses a wildcard.
- A compatibility-node's effort is clamped to what such a node reads (`auto` → `high`, `minimal` → `low`, an unknown level dropped), and its budget is sent as an explicit `thinking` object.
- Pinned by tests, already true here: the DashScope family keeps a Claude client's cache markers; a Gemini turn keeps every parallel tool result ahead of its text; a tool-result turn keeps its thinking request.

## Findings

One row per lesson; the decision is what the code does because of it.

| Finding | Decision |
|---|---|
| A filtered answer's finish was read by every format but Kiro and a Gemini prompt block, and dropped before the usage row. | `FinishFromKiro` and `FinishFromBlock` read them, the pipeline records the class `content_filter` on a 200, and the passthrough keeps the finish for Gemini and Responses (D482). |
| The non-keyed session header sent whatever `metadata.user_id` held, so a client's own string became `x-claude-code-session-id` on a request that was not cloaked. | The value is a uuid when the client sent one and derived from it otherwise (`translate.SessionUUID`), which is the only shape Claude Code sends; a cloaked body's header and its `session_id` still agree. |
| A same-format request must not lose what the hub does not model. | Unknown top-level fields ride in `Extra` and are written back to the same format; a conversion drops them, because a field one vendor accepts is at best ignored and at worst refused by another. |
| 4.34: the reader drops the client's `x-anthropic-billing-header:` line, and a Claude Code client was never disguised, so a native request reached Anthropic without the line the reference forwards. | A native identifier is not a reason to strip the client's own bytes: `BillingOf` reads the line off the incoming Claude body and `WithBillingLine` puts it back on the finished body. |
| 4.34: the writer dropped `context_management` unless a capability flag was set, and nothing set it, though the design says Anthropic keeps it. | The provider's transport decides, as every other body edit does: `claude.json` sets `keepContextManagement`, and an `anthropic-compatible-*` node gets it from its kind. |
| Two encodings of one request must be byte-identical so an upstream can read its prompt cache. | Every object is written through an ordered encoder, never a Go map. |
| A conversation ending with many parallel tool results was the only input that could exceed four cache markers. | A dedicated test now produces it. |
| An enum whose declared type was `integer` came out `integer` or `string` depending on walk order. | An enum is always strings with an explicit `string` type. |
| Go's JSON decoder names an unknown key in its error, and a key can be a pasted secret. | Loader errors give a fixed reason only; file content is never repeated. |
| Every codec must meet at one chunk shape, and every writer must hold its closing event. | Every reader emits hub `Chunk`s; each writer holds its close until usage arrives. |
| Gemini and Ollama carry a tool call in one part, so writing each fragment produced two calls. | Their writers collect fragments and send the call with the turn. |
| The request shape must not disturb any other byte of the client's body. | `Cloak` runs on the finished body with `gjson`/`sjson`, so key order and cache markers survive. |
| A Messages stream names a tool once, at `content_block_start`. | The same stream reader restores it for translated and passthrough paths alike. |
| `Uncloak` refused to strip a placeholder tool name, but no placeholder ends in `_ide`. | The guard could never fire and was removed; the comment says why. |
| The hub kept thinking mode, level and budget but not `display`. | `display` is carried now and joins the response-cache key. |
| 4.47: an agent client's picture could vanish before the hub saw it. The OpenAI reader took only `image_url`/`input_image`, so Ollama's and Hermes' message-level `images`, the AI SDK's `attachments`/`experimental_attachments`, and a `type: "image"` block were dropped at parse time and `DetectNeeds` saw nothing. | All four shapes become `PartImage`, an attachment that is not an image is not a part, and a bare base64 string is bytes with a media type as the Ollama reader already reads them. |
| 4.47: a stripped image left no trace, so a turn that held only the image went out empty and the upstream answered about nothing. | `StripUnreadable` leaves one line per omitted kind, the reference's words: the current turn names the reason, an older turn says the content was left out of the context. |
| 4.52: the tables answered vision for only a fraction of the shared families, so Kimi, MiniMax M3, the dotted DeepSeek V4 releases, Alibaba's intl plan and several Starlette-style resellers were stripped or lost their thinking mode. | The family rows are hand-authored from the reference family by family (Kimi K2.5 and later, MiniMax M3 versus M2, the Claude 3 line, Grok's code and image lines, `gpt-oss`, `llama-4`, `muse-spark`, `laguna`, `nemotron`, `hunyuan`), each provider row repeated where a provider answers a shared name differently. |
| 4.52: the reference's own model rows say Alibaba's Max line is text-only and `o1-mini` has no vision, while its broad `*qwen*max*` and `o1*` patterns claimed both. | The Max pattern and an `o1-mini` row now say text-only; the Qwen test pins it. |
| 4.49: the strip treated "we never heard of this model" as "it cannot read images", which is the one case where a picture can be lost for no reason. | `VisionSet` records whether a table, the catalog or an operator said anything about vision; only a known `false` strips, an unset model is tried with the image, and `Needs.Met` counts it as capable so ordering and the adapter leave it in front. |
| 4.92: `Extra` reached every writer whatever the target format, so a Claude client's `context_management` or `output_config` was sent to OpenAI and Gemini upstreams. | `Prepare` and `Convert` clear `Extra` when the client and target formats differ; the Claude writer keeps its own quirk filter for the same-format case. |
| 4.96: the router could drop an image, audio, a document, a hosted tool, `response_format` or a stop list without saying so, and the Responses `text` and `parallel_tool_calls` and Gemini `safetySettings` were lost even between two ends of one format. | `translate.Losses` and a measured per-writer table, a route-line note, strict mode (setting plus a tightening header) refused with a 400 naming the kinds, member skipping in a combo, and the three fields kept on their own wire (design doc 07). |
| 4.107: the Command Code writer sent `params.reasoning_effort` only when the hub held a level, so a request that asked for nothing, `none`, `auto` or a budget reached `deepseek-v4.1-flash` with no effort and the upstream refused it; `none` was also refused by the provider page and rewritten away, so an operator had no way to switch thinking off anywhere. | The requirement is data: the capability row marks the model as requiring an effort, the default is the first level in its `thinking.json` row, and the writer holds an explicit level to the same set. The page now offers `none` and every writer applies its own off form, so the select means the same thing on every provider. |
| 4.145: a Claude history that resends signed thinking blocks was reported as losing "earlier reasoning" on every turn, because the loss table was measured with an unsigned block and the route line did not read the signature. | Claude's writer re-emits a signed block and drops only an unsigned one; `Losses` decides reasoning per message, so the note names a loss only when the block will really be left out. |
| 4.163: a Claude client was handed an unsigned thinking block whenever the answer came from another wire, and every later Claude turn dropped it and said `DROPPED earlier reasoning`; a foreign signature (Responses `encrypted_content`, a Gemini one) was sent to Anthropic, which refuses it. | A Claude answer writes a thinking block only from the Claude wire, `repairClaudeHistory` keeps one on the provider's own API only with an Anthropic-shaped signature, and the route line never names earlier reasoning for a Claude destination. |
| 0.5.128: Anthropic's own API answered 400 to a forced tool choice beside thinking, to `top_k`, and to a low `top_p` beside thinking or temperature, and the writer sent them as the client had | `translate.SanitizeClaude` runs on the finished body for the provider's own API only (a custom gateway keeps what the client sent): a forced choice becomes `auto` for a model that cannot turn thinking off or refuses a forced choice, otherwise thinking and its effort are dropped for the turn; `top_k` goes; `top_p` goes below 0.95 with thinking on or beside `temperature`. `TestSanitizeClaude`, `FuzzSanitizeClaude` |
| 0.5.128: a system turn in the middle of a conversation was always folded into a user instruction | On the Claude provider, for Opus, Fable, Sonnet 5.5 and Haiku 5.5, with a system prompt and tools in the request and a user turn before the first such turn, the turn is sent as a system turn behind the mid-conversation beta. Anywhere else it is a user instruction. `TestAMidConversationSystemTurnStaysASystemTurnOnlyWhereAnthropicTakesIt` |
| 0.5.128: the one-hour part of a cache write was not read, so every write billed at the five-minute rate | `ReadClaudeUsage` reads `cache_creation.ephemeral_1h_input_tokens` (or the flat spelling), never above the writes, and `MergeUsage` keeps it across `message_start` and `message_delta`. `TestTheOneHourCacheWriteIsReadFromEveryClaudeShape`, `TestTheOneHourShareNeverExceedsTheWritesAndSurvivesTheMerge` |
| 4.164: the OpenAI and Responses readers never gave a disguised tool name back, so an OpenCode answer on those wires or read as JSON named the tool the router had sent; and the span counted a loss the route line hid | The readers and the Responses passthrough call `RestoreTool`; one `reported` list feeds the route line and the span. `TestAnOpenAIAnswerGivesTheClientsToolNameBack`, `TestAResponsesAnswerGivesTheClientsToolNameBack` |
| 4.165: a tool turn on Anthropic's API that lost its thinking block was sent with thinking on, which Anthropic cannot accept; the 16 KiB signature cap was below what a real signature may reach; the Gemini response schema was parsed twice | The writer sends thinking off for that request and the route line says so (D507); the cap is 1 MiB; the cleaned tree is checked before it is encoded. `TestAToolTurnThatLostItsThinkingIsSentWithThinkingOff`, `TestAToolTurnThatKeptAThinkingBlockKeepsThinkingOn`, `TestTheRouteLineSaysWhenThinkingWasSwitchedOff` |
