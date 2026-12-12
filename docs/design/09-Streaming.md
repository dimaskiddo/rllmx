# Design 09: Streaming (`internal/llm/stream/`)

**Status:** done

`internal/llm/stream` is built as a library; `gateway/pipeline` calls it.

| Part | Holds |
|---|---|
| Writers | `NewSSE`, `NewNDJSON`, `WriterOf` |
| Upstream readers | `Reader` for SSE, `Lines` for NDJSON |
| `Run` | The pump with its three timers, translate and passthrough modes |
| `Collect` | Forced SSE turned into JSON |
| The rest | `Tracker`, `AddClientBuffer` and the content-type helpers |

The stream half of each format lives in `internal/llm/translate` (`StreamReader`, `StreamWriter`, `Frame`). The empty-stream peek is combo failover.

| Item | Behavior |
|---|---|
| Parse | Upstream SSE is parsed by our own reader in `internal/llm/stream` (event limit 1 MiB, also over a single unterminated line; strips a BOM, accepts `\n`, `\r`, `\r\n`; joins multi-line `data`; drops comments, `id`, `retry`; a last event with no blank line still counts). Bare JSON lines (Ollama, commandcode) are not SSE events and go through `Lines`, which takes JSON objects only, with or without a leading `data:` field name. The executor labels the answer as what it carries. CommandCode's upstream sends lines under an event-stream header, so its answer is marked NDJSON. The `event:` line is kept for Claude and Responses framing. `tmaxmax/go-sse` is not a dependency here |
| Modes | *Translate* when source and target formats differ; *passthrough* otherwise (fix ids, add `object` and `created`, drop empty `tool_calls`, drop non-JSON lines, and, for a provider whose data sets `reasoningAliasFields`, copy a string `reasoning` into `reasoning_content` without overwriting one that is there) |
| Emit | Claude: `event: <type>` + `data:`. Responses: `event: <name>` + `data:`. Ollama clients: one JSON line each through `NewNDJSON` (divergence 219). Everything else: `data:`. `[DONE]` closes OpenAI-style streams and Responses passthrough; Claude, Gemini and Ollama clients never get one |
| Hold for usage | Every writer holds the closing event of a turn (OpenAI finish chunk, Claude `message_delta` + `message_stop`, Responses `response.completed`, Gemini closing chunk, the Ollama `done` line) until the usage report arrives or `STREAM_USAGE_WAIT` (3 s) passes, then closes without it (divergence 217) |
| Codex peek | Before the stream is handed to the pump, the Codex executor reads the start of a 200 answer for an error event (up to 256 KiB, 16 handshake frames, or until the first output delta, whatever the number of accounts). It ends at once when no byte arrives for `STREAM_STALL_TIMEOUT`, hands over what it read, and the timers below take over (D228). The bytes read are replayed first, so the client sees the whole answer |
| First chunk | `STREAM_FIRST_CHUNK_TIMEOUT` (200 s) |
| Stall | `STREAM_STALL_TIMEOUT` (360 s; `Timers.Stall` is set per call, so a registry entry can override it when one needs to). Any upstream event restarts it |
| JSON idle | `STREAM_RESPONSES_JSON_IDLE` (120 s) replaces both waits above, when it is shorter, for a Responses stream that is collected into one JSON answer, and bounds the start of a Codex answer the same way for such a client. Past it the call ends as a 504 that a combo and the account loop route on (D531) |
| Error event before content | An error event whose type names a client-side status (`invalid_request_error`, `permission_error`, `request_too_large`, the Gemini `INVALID_ARGUMENT` family and the like) ends the stream under that 4xx with the upstream's words, and the account rules read it as they read the same answer over HTTP; a server-side type stays a 502 (`failure.StatusOfType`) |
| Stream dies after a 200 | A format-appropriate error frame from `failure.Frame`: OpenAI error + `[DONE]`, Claude `event: error`, Responses `response.failed`, Gemini a data frame, Ollama an error line. 504 only for a stall or a missing first chunk, 502 for any other break (divergence 135). A body read that fails after the upstream started answering is filed as `connection_lost`, with the break named in fixed words (`reset`, `closed early`, `timed out`) and logged as `stream <provider>/<model> broke after <ms>ms · <bytes> B · <class>: <reason>`; an error event inside the upstream stream is `upstream_5xx` and gets the same frame, carrying the upstream's own type and message stripped of markup and cut to 300 bytes, because a client told only "an error" cannot tell a capacity blip from a bad request (divergence 467) |
| Cut stream | A body that ends with no finish event, no `[DONE]` marker and content already sent is a cut answer: it fails with `ErrTruncated` (502, class `truncated`) instead of being closed with a finish the upstream never sent. The decision is made before the codec's `Flush`, which is what synthesises a missing finish. An empty answer, a client that left, a stall and an error keep their own paths |
| Passthrough end | An OpenAI passthrough that reached its `[DONE]` after content with no `finish_reason` gets one closing chunk, `tool_calls` when a call streamed and `stop` otherwise, carrying the stream's own id and model, because the upstream did end the answer and a strict client rejects a stream that never names a reason. A passthrough that closed with nothing at all writes no byte: it is an empty answer, so a combo may still answer it from its next member (divergence 502) |
| Quiet stream | `STREAM_KEEPALIVE` (15 s, 0 off) writes `: keepalive` on an SSE client's open stream, never on NDJSON. It starts no earlier than the first frame while another combo member can still answer, because that window belongs to failover; on the last account of a single target, of the last member and of the fusion answer, the first quiet tick opens the stream with the comment, so a slow provider does not look dead to the client. An account with another account still usable stays closed, because the next one can answer its failure. It does not restart the stall timer: the deadline is fixed when the wait begins and cleared only by a real upstream event (divergence 466) |
| Client disconnect | Cancels the upstream request through the request context |
| Non-SSE upstream error | An HTML page becomes a clean JSON error with the page title |
| Forced SSE to JSON | `Collect` reads the whole stream through the upstream's `StreamReader` and returns one hub `Response` (text, reasoning, tool calls by index, signature, images, finish, usage); the client codec's `WriteResponse` renders it. One implementation for every upstream format |
| Completion | `Run` returns a `Result` (raw usage, estimate flag, finish, content length, first-byte time, whether a byte reached the client, the cause, the failure status); the pipeline turns it into one usage row; `Wrote` decides whether the next account may still be tried |

**Placeholder restore (built).** A request that masked a secret (`design doc 25`) sets `Job.Restore`. The stream then always takes the translated path, whatever the formats, because only a hub chunk can be rewritten whole, and each text, reasoning and tool-call delta goes through a holdback that keeps only a trailing piece that could still become a placeholder, never more than one placeholder's length per field. The held piece is flushed with the chunk that carries the finish reason and before the writer closes. A same-format stream that masked something therefore loses the events the codec does not model.

**Peek failover (built).** While another combo member or account can still answer, the answer is held until a frame carries content (text or a tool call) and the client's stream opens on that frame with everything held written first. Role frames, usage counts and reasoning deltas are not content: a member that reports usage or thinks and then fails moves the walk on (`design doc 4`).

The hold ends at `STREAM_EMPTY_PEEK_DEADLINE` (45 s) or at 256 KiB of held frames, whichever comes first, and open then rather than losing the answer. A finish the upstream chose (a filtered answer included, and any stop reason in any format) releases the hold at end of stream, so a turn that ends with no text still reaches the client as the turn it is. A stream that never finished opens nothing, so it is an empty answer for the walk. A stream that opened to the client is never retried. A combo member under a first-token timeout holds for that timeout instead (`design doc 4`, D513), so the hold never opens the stream before the timer has decided.

This is the only place a stream is buffered. The upstream stall timer bounds the wait

### Usage Extraction

`Tracker` is fed the upstream's own payload in the upstream format, before any translation, so the stored row comes from one reading of what the provider reported. `ExtractUsage(format, data)`:

| Format | Source |
|---|---|
| OpenAI | `usage`; cached from `prompt_tokens_details` or `prompt_cache_hit_tokens`; cache writes from `prompt_tokens_details.cache_creation_tokens` |
| Claude | `usage`, `message_start.message.usage`, `message_delta.usage`; prompt = input + cache read + cache creation |
| Gemini | `usageMetadata`; prompt includes cached; completion = candidates + thoughts, thoughts also reported as reasoning; candidates derived from the total when missing |
| Responses | `response.usage` or `usage` |
| Ollama | The `done:true` line |
| Kiro | `inputTokens`, `outputTokens` and the cache read and creation counts of a `metricsEvent` |
| Command Code | `usage` on `finish-step`, `totalUsage` on `finish`: `inputTokens`, `outputTokens`, `cachedInputTokens`, `reasoningTokens` |

Usage is read in one place: `translate.ReadUsageEvent(format, data)` finds the object per event and calls the same per-format readers the non-stream answers use. `Tracker` only merges what it returns.

Partial reports merge by field-wise maximum (`translate.MergeUsage`). Cached and cache-creation counts are cut back to the prompt, reasoning to the completion. With no report, usage is estimated at four characters a token from the request body and the streamed text, and `Usage.Estimated` says so; a stream with no text is not estimated.

**Buffer rule.** `AddClientBuffer(format, data)` adds 2000 tokens to every prompt count, and to the total beside it where the format has one, in every client-bound payload that carries a usage object, streaming or not. A prompt count of 0 stays 0. It is the last step before a write and never reaches the row.

---

## Remaining work
The library the pipeline calls is built.

- [x] SSE and NDJSON readers, the NDJSON writer, usage capture, the client buffer, the three timers, translate and passthrough modes, forced SSE to JSON, content-type helpers
- [x] `Run` and `Collect` wired into the pipeline, the usage row recorded, an HTML upstream page answered with a 502
- [x] Empty-stream failover: an empty member moves to the next, the last member's empty answer stands, and an opened stream is not retried
- [x] The peek hold: frames are held until content, released at `STREAM_EMPTY_PEEK_DEADLINE` or 256 KiB, and a filtered finish opens
- [x] Per-provider stall override from the registry (`stallTimeoutMs` in a provider's transport, read by `Transport.Stall`)

---

## Divergences

Deliberate differences from the references in this area. Numbers are stable and cited from other docs.

| # | What we do differently | Why it is better |
|---|---|---|
| 101, 103 | Body carries `retryAfter`, OpenAI `type`, `code`; timer covers every stream | Combo picks earliest member |
| 29, 41, 135 | Client's format on every route; 413, 408; broken stream 502 frame, stall only 504 | SDKs parse their shape; size, timeout distinguishable |
| 14 | Only formats that stream NDJSON accept it | Stricter parsing |
| 447 | A Gemini 4 Hydrogen request that asks for more than 65536 output tokens is run as hops: the same request again carrying only the latest continuation token (at the top of a Gemini API body, inside `request` for Cloud Code), up to 20 calls and 1 Mi tokens. A JSON answer joins the hops' parts into one candidate with the usage added, within 16 MiB; a stream hides each hop's own ending, offsets its usage by the hops before it and relays it as it arrives. A hop that fails, the cap, the byte bound or a cancelled context ends the turn as `MAX_TOKENS` with what came; a first answer that cannot be read is an error, so the pipeline can fail over | The reference runs the same loop with no byte bound on a joined answer and no ceiling on a hop that never sends a token; a client that asked for a long answer gets a truncated one rather than none (improvement) |
| 233 | What a stream may add up to is capped at 64 MiB (text, reasoning and tool-call arguments together), for a stream collected into one answer and for a translated stream alike. Past it the stream ends with the client's own error frame ("The upstream answer is too large") and the account is failed over like any broken stream | A forced-stream upstream that keeps sending just under the stall timer grew memory without end; the non-stream answer already had this cap (improvement) |
| 100, 116 | Exactly one `[DONE]` on every path | No double marker |
| 119 | Error chunk (`response.failed` for Responses clients); completion on usage or stream end | Error never an answer; no timer |
| 191 | OpenAI, Claude, Responses: missing `stream` false, as their APIs; Gemini streams by URL action (`:streamGenerateContent`), never body; only Ollama route streams unless body says `"stream": false`, as Ollama does | Matches each vendor's documented default; bare request returns one JSON body |
| 219 | Ollama clients stream NDJSON through `stream.NewNDJSON` | The reference sent them SSE, which an Ollama client does not parse |
| 466 | The SSE writer arms its 60 s write deadline only around a write and clears it once the frame is flushed, and every open SSE answer writes `: keepalive` after `STREAM_KEEPALIVE` (15 s) of silence: a comment line every SSE reader ignores. NDJSON gets none. **Built** | A pending write deadline is a stream reset on Go's HTTP/2 server even with nothing to write, so a chat that was merely thinking was cut at 60 s and recorded as a client leaving; the reference has no write deadline and no comment, so the same silence ends at the client's or proxy's own timeout. A request with no member and no account left to fail over to opens on the first quiet tick instead, so the client receives a byte it can hold on to |
| 149 | HTML on any call, or type neither stream nor JSON on streaming one: 502 `upstream_5xx`, client's error shape, page title (no markup); account not locked, answer clears no lock; JSON, missing type pass as before | Client sees failing status instead of 200 carrying an error; gateway page says nothing about the credential |
| 502 | An OpenAI passthrough that reached `[DONE]` after content without a `finish_reason` gets one closing chunk, `tool_calls` after a streamed call and `stop` otherwise, with the stream's id and model. A `[DONE]` with no content at all writes nothing, so the answer is empty and a combo may answer it from its next member. A body that stops with no `[DONE]` and no finish stays the cut answer it was | The reference forwards the bare `[DONE]`, and a strict client (T3 Code, the AI SDK) raises "stream ended without finish_reason" on the first chat; its 200 with a lone `[DONE]` also hides a failed upstream from combo failover (improvement) |
| 531 | A Codex call whose client reads one JSON answer holds the start of the stream for at most `STREAM_RESPONSES_JSON_IDLE`, releases it quiet, and the collection then waits the same bound again before the 504, so a stalled answer fails within twice the bound | The reference fails after one bound. The start of the stream is released to the shared timers rather than failed in the executor, so one timer path decides every stall |

---

## Findings

One row per lesson; the decision is what the code does because of it.

| Finding | Decision |
|---|---|
| The writers, not the pump, own the hold-for-usage rule. | Each writer has a `Held` the pump arms; one usage timer serves every format. |
| A Gemini function call and an Ollama tool call arrive whole. | Those two writers collect fragments and send the call with the turn. |
| `translate.ReadUsageEvent` made the old "two copies of each usage rule" note false. | The stream tracker calls the response readers. |
| A hold must also end when the upstream ends. | `releaseHeld` runs at end of stream in both the translated and the passthrough path, so a finished turn with no text still opens the client's stream; only an unfinished answer leaves the hold in place for the walk. |
| 4.131: a body read that failed after content reached the client was filed `upstream_5xx` with no line saying why, so a 502 the operator did not cause read as one of our timers. | `pull` wraps every non-EOF source error in `ErrConnectionLost`; the row keeps the class, `ReasonText` names how the connection went in fixed words, and the pipeline logs one warning with the provider, the model, the bytes already sent and the reason. |
| 4.131: an OpenAI-shaped chunk that carried `"error": null` failed a healthy stream, because `Exists()` is true for a null. | `translate.StreamError` accepts an object or a non-empty string; both the translated reader and the passthrough reader use it. |
| `NewSSE` and `NewNDJSON` must share flush, deadline and sticky error. | Both embed one `sink` by pointer; `go vet` rejects copying a mutex. |
| A literal byte-order mark in Go source is a compile error. | The reader and its tests use the `bom` constant. |
| 4.50: the sink armed a 60 s write deadline before every frame and left it armed. On HTTP/2 Go implements that deadline as an `AfterFunc` that resets the stream 60 s after the last frame with nothing pending, cancelling the request context; the row read `499 client_closed` with 0 tokens. | The deadline is cleared after each flush, so it bounds only the write in progress. A blocked write still fails at 60 s. |
| 4.50: an open stream sent nothing while the upstream was thinking, and the upstream's own comment lines were dropped before they could keep anything alive. | `Job.Keepalive` writes `: keepalive` through the client after that much silence, for an SSE client only; the timer restarts on every real event, so a live stream sends nothing extra. |
| 4.53: a client that received an error frame learned only that the stream broke, so every incident was diagnosed from its duration. | `Chunk.Err`'s type and message reach the frame, stripped of markup and cut short. The fixed sentence stays in front of them. |
| 4.53: a body that stopped without a finish was closed with a made-up `stop`, so a cut answer looked complete and the row said 200. | The end is judged before the codec flushes, on the finish the upstream actually sent (a `[DONE]` marker counts). A cut stream fails with `ErrTruncated`. |
| 4.160: T3 Code on OpenCode showed "stream ended without finish_reason" on a first chat. The upstream sent its `[DONE]` after content without a finish, and a passthrough client read exactly that; a `[DONE]` with no content was served as a 200 carrying nothing. | The passthrough supplies the missing finish only after a `[DONE]` the upstream itself sent, and writes nothing for a stream that never carried content, so it becomes an empty answer (divergence 502). A body that ends with no marker at all is still cut. |
| 4.53: passthrough forwarded an error event it did not recognise, and a socket-framed provider's exception (a bare `{"error":…}` under an event named `error`) reached the client as it came with a 200 row. | `failed` takes the event name as well as the body, and every format's error is rendered through `failure.Frame`. |
| 4.55: a keepalive tick re-entered `pull.next` and re-armed the stall timer, so a silent upstream was kept alive by our own comments and `STREAM_STALL_TIMEOUT` could never fire for an SSE client. | The wait keeps its deadline across a keepalive; only a real upstream event clears it. |
| 4.55: a keepalive that fired before the first frame reached a client that was not open, was read as the client leaving, and ended the request as 499 with no failover. | Both loops skip the comment until something has been written; the pre-open window stays with failover. |
| 4.70: a streamed answer stayed silent until the provider's first token, so a slow provider looked like a dead connection and the client or a proxy in front closed it: 499 with no tokens. | A request with no member and no account left to fail over to opens on the first quiet tick with `: keepalive`; a member that still has a later one stays closed. Once open, a later failure is an error frame, not a retry. The wait for upstream headers is still silent and bounded only by the provider's own timeout. |
| 4.71: 4.70 opened the stream on the first quiet tick for any single-model request, so the first of several accounts that stayed silent could no longer hand the request to the next. | `Selection.More` says another connection was usable; `OpenWhenQuiet` needs no later member and no later account. |
| 4.71: a Claude passthrough stream set its finish at `message_start` (an absent stop reason read as `stop`), so a cut Claude answer was never told. | Only `message_delta`'s stop reason counts as a finish. |
| 4.71: passthrough judged a cut by text length only; a stream of tool-call arguments or `reasoning` that broke was closed with `[DONE]`. | Passthrough and translate share one counter (text, reasoning, tool-call arguments). |
| 4.71: a forced-stream answer read by `Collect` that stopped with no finish was delivered and cached as a 200. | `Collect` applies the cut rule before its flush and fails with `ErrTruncated`: 502, class `truncated`, nothing cached. |
| 4.164: a passthrough OpenAI stream that had written a role chunk and then ended at `[DONE]` with no content returned without the `[DONE]`, because the empty-answer test looked at content and not at bytes written | The empty-answer rule also needs that no byte reached the client. `TestARoleOnlyPassthroughStreamStillEndsWithDone` |
| 0.6.1: a Responses stream collected into one JSON answer was bounded by the 200 s and 6 min waits, so a client that asked for no stream waited minutes on a stalled upstream | `STREAM_RESPONSES_JSON_IDLE` (120 s) takes over both waits when shorter, for the Responses wire only; the Codex executor gets the same bound for its start through `Request.Buffered`. `TestAResponsesAnswerCollectedIntoJSONGetsTheTighterIdle`, `TestAStalledResponsesStreamEndsAsA504ForAJSONClient`, `TestAJSONClientsPeekIsHeldToTheShorterIdle` (D531) |
