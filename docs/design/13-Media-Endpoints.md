# Design 13: Media Endpoints (`internal/gateway/`)

**Status:** done

Each endpoint resolves model and account as chat does, then calls a per-provider adapter registered by provider id and modality. Usage rows carry the modality in `endpoint`.

| Endpoint | Notes |
|---|---|
| Embeddings | OpenAI shape; Voyage 4 uses its own retrieval fields (`input_type`, `output_dimension`, validation) and normalizes total-token usage; custom embedding nodes supported |
| Images | OpenAI-style and vendor adapters; image models never stream |
| Audio | Speech, transcriptions, voice lists; Deepgram Flux/Aura batch TTS |
| Video | Create, edit, extend, then poll by id |
| Search | Normalizes results across search vendors; SearXNG through `MEDIA_SEARXNG_URL` |
| Fetch | URL to markdown; a vendor extracts it, or the built-in reader converts it; every target goes through the SSRF guard |

---

## Remaining work

| Slice | Scope | Status |
|---|---|---|
| Foundations | Media schema, index, `media/mux`, `internal/gateway/media`, embeddings, non-browser images, probes, one usage row per request | done |
| Vendor images | BFL, fal, HuggingFace, ComfyUI, SD WebUI, Runway, Cloudflare, NanoBanana, SenseNova intl, plus the codex and antigravity bridges; Stability AI is retired and answers 410 | done |
| Audio | TTS, STT, voice lists: `/v1/audio/speech`, `/v1/audio/transcriptions`, `/v1/audio/voices`, the two dashboard routes | done |
| Video | `/v1/videos/generations\|edits\|extensions` and `GET /v1/videos/{id}`: xAI's shape, OpenRouter and Vertex (Veo) | done |
| Search and fetch | `/v1/search` and `/v1/web/fetch`: 14 dedicated search vendors, 9 chat searches, 6 fetch vendors and the built-in reader; `MEDIA_SEARXNG_URL`; SSRF on every target | done |
| Browser and web media | chatgpt-web image, uc-web and veoaifree-web image and video, over a pasted web session; the rotated cookie is written back; grok-web, gemini-web and muse-web stay deferred (their chat or browser client is not built; the handshake is, D510) | done |

Bounds already built: a 25 MiB upload, a 32 KiB speech input, a 120 s speech timeout, a 300 s transcription timeout, a 120 s video round trip (`MEDIA_VIDEO_TIMEOUT`), a 15 s search, a 2,000-byte query, and a 5 MiB page the built-in reader converts. A web provider adds an 8,000-byte image prompt, a 100 MiB artifact, and a 300 s session.

A search or fetch names its provider in the body, because the provider is the model there. Its failure locks the account for `websearch:<id>` or `webfetch:<id>` only, so a spent search key never takes chat offline.

A provider with no connection of its own borrows one (`credentialFallback`: ollama-search from ollama), and the reporter attributes the result to the owner.

No search or fetch adapter sends a credential to an address a client chose. A fetch target is refused before any call when it resolves to a private or metadata address, because a vendor reads it from its own network, where our dialer never runs.

The built-in reader is the one path that reads the target here: one GET through a guarded client that follows at most five redirects, each hop dialled through the guard, and a 5 MiB bound.

`MEDIA_SEARXNG_URL` empty serves no SearXNG; when set, its host is permitted for these calls and nothing else, so a local SearXNG needs no `UPSTREAM_ALLOW_PRIVATE` entry of its own.

The 0.6.13 sync sends a video creation POST once at the transport layer (no replay body, fresh connection) while status polls keep normal retries. Voyage 4 adds `voyage-4-large`, `voyage-4` and `voyage-4-lite` with 256/512/1024/2048 output dimensions; Deepgram adds Flux/Aura batch speech with separate v2/v1 endpoints and Flux speed ranges; Antigravity refuses a non-image model with 400 and runs Nano Banana 3 without sampling parameters; Stability AI answers 410 Gone from its retired configuration.

A video create is a billable job. It moves to another account only on 401, 403 or 429, never after a network error, a timeout or a 5xx. Its answer carries `x-9router-connection-id` and `X-Rllm-Connection-Id`, and a poll reads the account from `x-connection-id`, then `?provider=`, then xAI. Runway's video models are served through the images route, as the reference does.

A web provider runs on its pasted session cookie over the plain HTTP client. chatgpt-web trades the cookie for an access token, solves the Sentinel challenge and reads one picture_v2 conversation; a Turnstile demand answers a fixed word, never a browser. uc-web mints a Clerk session per call and writes the rotated client cookie back to the connection. veoaifree-web sends its page nonce and takes no credential. Every result address is checked for https and a host before the guarded client reads it.

A web video is rendered inside the create: the answer is the completed generation and no job follows, so a poll reads nothing. The answer keeps the provider's https address rather than inlining the bytes as a data URL.

**Done when:** every endpoint passes its end-to-end test against fake providers, and oversized uploads and SSRF targets are rejected.

---

## Divergences

Deliberate differences from the references in this area. Numbers are stable and cited from other docs.

| # | What we do differently | Why it is better |
|---|---|---|
| 137 | Gemini audio request (`responseModalities` AUDIO or `speechConfig`) to non-Gemini target: 400; only `image/*` blobs become images | No text where speech asked |
| 128 | Max 16 images, 20 MiB per request, 10 MiB each, duplicates fetched once; stops when cancelled **(enforced by `internal/gateway/prefetch`)** | One request cannot exhaust memory |
| 161 | Moved to with media providers | Media providers, not chat providers (scope cut) |
| 293 | Stability's generate request is **multipart/form-data**; the reference sends JSON, which v2beta rejects. **Built** | A request the vendor documents and accepts |
| 294 | fal's `image_size` is an object (`{width,height}`); the reference sends the `"16:9"` string, which fal rejects. **Built** | A request the vendor documents and accepts |
| 295 | Runway's `ratio` is a pixel ratio (`1024:1792`); the reference sends `1:1`, which Runway rejects. **Built** | A request the vendor documents and accepts |
| 296 | An Antigravity answer with no image is an error; the reference answers 200 with an empty `b64_json`. **Built** | An empty image answer should report an error |
| 297 | An embeddings request is bounded (2,048 inputs, 32 KiB each); the reference accepts any size. **Built** | One request cannot exhaust memory (`AGENTS.md`) |
| 299 | The scraped and OS-spawned speech providers are out: `edge-tts` and `google-tts` screen-scrape Bing and Translate, and `local-device` runs the OS speech tool through ffmpeg. **Recorded** | Page scraping and process spawns are outside the router's rules (`design doc 11`, `design doc 22`) |
| 300 | `aws-polly` is out: the reference has no handler for its format, so no behavior exists to copy. **Recorded** | A dead entry is not a feature |
| 301 | Codex transcription takes only 16-bit PCM mono 24 kHz WAV and never converts; the reference runs ffmpeg for every format. **Built** | A spawned process is forbidden; a clear 400 beats a silent mismatch |
| 302 | A transcription upload is bounded at 25 MiB; the reference's route accepts the 128 MiB proxy cap. **Built** | One request cannot exhaust memory (`AGENTS.md`) |
| 303 | AssemblyAI gets the key raw in `Authorization`, as its API documents; the reference's own config falls through to `Bearer`. **Built** | The documented form |
| 304 | Speech is served as `audio/mpeg`; the reference writes the non-standard `audio/mp3`. **Built** | The registered media type |
| 305 | The reference's Gemini-native `/v1beta/models/…:generateContent` audio route is not built: the chat route owns that path. Gemini speech is served through `/v1/audio/speech`. **Deferred** | One path, one owner; the TTS adapter already reaches the same model |
| 298 | A no-auth service runs without a connection, and an existing connection is never reported or locked; the reference never touches credentials for these providers. **Built** | A local daemon's failure is not the account's, and a locked connection must not stop a service that needs none |
| 306 | A video create leaves one metadata usage row; the reference records none. **Built** | Every request this router serves is accounted for (`design doc 16`) |
| 307 | A refused video job answers a fixed word; the reference relays up to 2,000 characters of scrubbed provider text. **Built** | Client errors carry no internal detail (`design doc 19`) |
| 308 | A video job id is 1-512 characters of `[A-Za-z0-9._~:-]`; the reference escapes any text into the path. **Built** | One id cannot rewrite the address |
| 310 | `local-fetch` reads the target here: one guarded GET that follows at most five redirects, each hop dialled through the guard, then a local HTML-to-markdown conversion (`golang.org/x/net/html`). **Built** | The reference has no vendor-free path; a fetch that never leaves this process can be checked at every hop |
| 311 | `MEDIA_SEARXNG_URL` is empty by default and serves no SearXNG; when set, its host is permitted for the media client only. The reference defaults to `http://localhost:8888/search`. **Built** | An unconfigured route is not a broken one, and the address comes from the operator, never a request |
| 312 | `provider_options.baseUrl` from a client is ignored; the address comes from the provider's data or the setting. **Built** | The reference forwards the vendor's API key to a client-chosen public host |
| 313 | A refused search or fetch answers a fixed word; the reference relays up to 200-500 characters of provider text. **Built** | Client errors carry no internal detail (`design doc 19`) |
| 314 | A query is bounded at 2,000 bytes, a fetch target at 2,048, filters at 50, `max_characters` at the provider's own cap; the reference takes them as sent. **Built** | One request cannot exhaust memory (`AGENTS.md`) |
| 315 | OpenAI chat search goes to the provider's own chat address when its data names no search endpoint. **Built** | The reference sends it to an empty address and fails every time |
| 317 | A web video answers the completed generation and keeps no job; a poll answers 404. The reference is synchronous too, but its answer inlines the bytes. **Built** | A synchronous render has no job to read, and one answer shape is enough |
| 318 | A web artifact redirect is refused rather than followed three times as the reference does. **Built** | A redirect is the simplest way to leave the checked host; the guarded dialer sees every hop it makes, and this path makes none |
| 319 | A web video answer keeps the provider's https address instead of `data:<mime>;base64`. **Built** | A 100 MiB video as base64 costs three times the memory for no gain |
| 320 | A web image makes one item per request; `n` above one is refused. **Built** | One web turn produces one picture; a longer `n` would repeat a billable conversation |
| 321 | A cookie provider's probe answers "test not supported yet" without a call. **Planned** | Validating a web session needs a real render, which the probe will not start |
| 322 | grok-web and gemini-web, muse-web (browser DOM) stay deferred. The Chrome handshake grok-web needs is built (D510); the media client that would use it is not. **Recorded** | A browser client is a spawned process (`design doc 22`); the handshake is a declared profile in `network` |
| 323 | tokenrouter and venice are served through the OpenAI embeddings and images adapters, and GitHub's Copilot embeddings are served with the login's identity headers. The reference lists the configs and answers "does not support" for the first two, and has no data path for the third. **Built** | A provider whose data lists a service answers it |
| 324 | A media refusal of 401 or 403 reaches the client as 502, and the stored row keeps the `auth` or `access_denied` class, as chat does. The reference passes the provider's status on. **Built** | A client keeps a good key when the router's own credential is the one refused |
| 505 | A video create's `Content-Type` must be JSON or `multipart/form-data` with a boundary, and its `Idempotency-Key` at most 255 visible ASCII bytes; anything else is a 400 before a call is made. The reference forwards both unchecked. **Built** | A key the provider would drop or cut turns a retried job into a second billable one |
| 525 | Speech is served for the xAI API: `POST https://api.x.ai/v1/tts` with the voice in the body and no model, for the model `grok-tts` or `grok-tts/<voice>` (voice, then `voice_id`, `voice`, the name, `eve`), the codec from the client's `output_format.codec` or its `response_format` (`mp3`, `wav`, `pcm`, `mulaw`, `ulaw`, `alaw`), and a timestamped answer (`with_timestamps`) handed on as the JSON it is and never wrapped as audio. File transcription is served beside it: `POST https://api.x.ai/v1/stt` for `grok-voice-transcribe-2.0`, with the file after its fields, `keyterm` and `redact` repeatable, `json`, `text` and `verbose_json` only and word timing only. The address is the service's own and none is made up when it is missing. A format named in the query wins over the body's and reaches the adapter, so `?response_format=mulaw` asks the provider for that codec. A multipart field the SDKs send as `name[]` is the same field as `name`. Both routes bill an API key, so a login of the same provider is never picked (`keyOnly`), also when a refused request names the account it would have reached, and an answer the service names as the request's own (400, 413, 415, 422, 504 for transcription) locks nothing (`requestStatuses`). **Built** **(improvement)** | The reference does the same wire; it picks any connection and locks the account on a transcription timeout. Here a Grok login would answer 401 and a slow upload would take the key out of rotation |
| 526 | A speech name is cut at the model the router resolved, so the voice after it reaches the adapter and the provider's own prefix does not (`openai/tts-1/nova` reached the upstream as the model `openai`). A speech name that begins with a bare speech model id (`grok-tts/ara`) resolves to it when exactly one provider claims the id. A multipart field the client repeats keeps every value in order, and the 32 values the upload may carry count each one. **Built** **(improvement)** | The first was a bug in the existing speech path; the others are what xAI's routes need. A bound counted by distinct names would let one repeated name grow the form without limit |
| 527 | Gemini Live transcription speaks the current wire: `/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent`, `realtimeInput.audio` frames of `audio/pcm;rate=16000`, `audioStreamEnd`, a setup that names the model by its own id (never the router's `gemini/` prefix) and answers text only for `gemini-3.5-transcribe-live`, and the transcript ends at `turnComplete` or at a normal close that carries words, kept to 4 MiB at most. It takes raw `audio/pcm;rate=16000` or a 16 kHz mono 16-bit WAV of at most 120 s (the samples are cut out of it), and refuses any other audio with a 400 before a socket opens. The reference decodes every upload to PCM with `ffmpeg`. **Built** **(improvement)** | A spawned process is forbidden (D301); a clear 400 naming the shape beats a silent empty transcript, and the old wire is gone upstream |
| 528 | A HuggingFace image whose mapped path is served by fal sends fal's own body (`prompt`, `sync_mode`, `num_images`, `image_size` as width and height, `image_url` or `image_urls` for an edit) and reads its JSON answer, whose images are data URIs or addresses fetched through the guarded client; an account's own endpoint keeps the legacy `{inputs}` body and the raw-byte answer. The model map is keyed by the model's own id (the pipeline hands the adapter that id apart from the mapped path), no more images are read than the request's `n`, and a cancelled request ends the call instead of reading as an empty answer. **Built** **(improvement)** | The router forwards the body as it is, so the legacy body answered every mapped model 422 `body.prompt: Field required` |
| 529 | A Codex image answer carries the counts the provider reported (`usage`, only the counters, only whole non-negative numbers), and an image asked for as bytes carries them as `X-Usage-Prompt-Tokens`, `X-Usage-Completion-Tokens` and `X-Usage-Total-Tokens`, exposed to a browser through the CORS middleware's one list. A sum that would wrap writes no counts. The reference's streamed `done` event has no counterpart: image models never stream here. **Built** **(improvement)** | A client that asked for the bytes never sees the body the counts were in; the reference passes the provider's usage object whole |
| 530 | Desearch is a search vendor: `GET https://api.desearch.ai/web?query=…&start=<offset>` with the key as it is in `Authorization`, a web search only, an offset up to 100 and the router's own bound of 10,000 refused above that, results with no address left out. The reference's `maxRedirects: 0` and its key probe are not built: the guarded client re-checks every hop, and no search vendor has a probe here. **Built** **(improvement)** | A page past what the provider serves is the client's mistake and is answered before a call is made |
| 545 | A Google or Antigravity image answer carries the counts the provider reported (`usageMetadata`: the prompt tokens, and the candidate plus thought tokens as completion), only when both are whole numbers | The usage row names what the provider reported instead of none, as for a Codex image (D529) |

---

## Findings

| Finding | Decision |
|---|---|
| Media is a second request path, not a second pipeline. | `gateway/media` reuses the selector, reporter, refresher, minter and usage writer, and adds one read, one adapter call and one row. |
| A video create forwarded the client's `Content-Type` and `Idempotency-Key` as sent, so a provider could get a type it cannot parse or a key it would drop. | `videoHeaders` checks both before routing (D505); a usable pair is still forwarded verbatim. |
| A local daemon's failure is not the account's. | A no-auth service runs without a connection, and its connection is never reported or locked. |
| The vendors' own documented request shapes must be sent. | Stability's multipart body, fal's `image_size` object and Runway's pixel ratio replace the reference's; divergence 293-296. |
| Speech adapters must bound memory, and only a stream is not a file. | Every speech adapter reads its whole answer under the 64 MiB cap; only Gemini Live streams. |
| A transcription upload must be read once and re-sent per account. | It is read into memory under a 25 MiB bound, so a fallback never re-reads the client. |
| An SSRF-safe WebSocket client had to be ours. | `pkg/websocket` is a minimal RFC 6455 client that takes the caller's dialer and TLS settings. |
| Codex's native image endpoint accepts one shape only. | A tool model with a plain prompt, `n=1`, `size:auto` and a png; a request with reference images goes to the native `/images/edits` endpoint with those images as data URLs and the same controls; anything else is a 400. |
| A Free-plan account is refused before the call, from the token's own claim. | It is passed over without locking the account. |
| A video create is a billable job, so a re-send can pay twice. | It rotates only on 401, 403 or 429, the statuses a provider raises before it starts a job; a timeout or a 5xx is returned. |
| A video job belongs to the account that created it. | A create answers the account id in two headers, and a poll pins that account and never rotates. |
| A Veo job id is a resource path, not a flat id. | It is base64url-encoded on the way out and decoded only when it re-encodes byte for byte and matches the anchored operation shape. |
| A search provider is the model, and its failure is not the account's. | The route resolves the provider from the body and locks `websearch:<id>` / `webfetch:<id>`, so a spent search key leaves chat working. |
| A vendor fetches the target from its own network, where our dialer never runs. | The target passes `network.CheckPublic` before any provider is called: scheme, host, and every resolved address. |
| The provider's `searchViaChat.defaultModel` is the search model, not a client's. | The adapter fills the address's `{model}` from the entry, so a client cannot point a chat search at another model. |
| A web photo path is many calls, not one. | A web provider is a `media.Director`: the session, challenge, conversation, poll and download run inside one exchange. |
| A web session rotates its cookie in the middle of a call. | The answer carries the fresh value and the pipeline writes it back through one store method, never through the OAuth refresher. |
| Turnstile cannot be solved without a browser. | A demand answers a fixed word; the reference falls back to Playwright, and spawning a browser is outside this router's rules. |
| A web video is rendered inside the create. | The create answers the completed generation, and the job route refuses with a fixed word. |
| A search that outran its own 15 s budget was recorded as 499 `client_closed`, because the outer budget ends the context `timedOut` passes through and the caller read any ended context as a client leaving. | `stopped` writes the row on all three paths: the caller's deadline is a 504 `timeout`, a cancel stays 499. The two 15 s budgets are kept as they are. |
| `InlineImage` fetched a client-named source URL through the client that carries the operator's private allowance. | `FetchImage` checks the address with `network.CheckPublic` before the client is touched, as the fetch route already did (D326). |
| Firecrawl still scraped on v1 and asked for a plain-text format v2 does not serve. | The scrape address is `https://api.firecrawl.dev/v2/scrape`, the formats are markdown and html, the answer is read from `data[format]`, and `text` is refused locally with a 400. `TestFirecrawlScrapesOnV2AndRefusesPlainText` |
| The image download after a ChatGPT generation carried no credential; sending it to any host the answer named would leak the account. | The download sends the bearer token and cookie only to `chatgpt.com`; any other host the answer names gets the user agent alone. `TestTheAccountCredentialNeverLeavesTheServicesOwnHost` |
| A video create read its Content-Type twice by two rules, and the second took any type that spelled `json` anywhere, a multipart boundary included. | One media-type check (`jsonType`) serves the 400 and the routing. |
| The media lane found its browser client by the raw `tlsProfile` string while the chat executor parsed it, and handed the plain client to `Parse`, so a follow-up call (a poll, a download) left with Go's handshake. The two pipelines also built the profiled clients twice. | The map is keyed by `network.Profile`, `Parse` gets the lane's client, and `HTTP.Browser` is built once for both. `TestAProfiledMediaLaneUsesItsBrowserClientForTheCallAndTheFollowUp` |
| Five media wires changed upstream. | xAI speech and transcription, Gemini Live's protocol, HuggingFace's fal body, Codex image usage and Desearch are built (D525 to D530); the Claude Code TLS lane is in design doc 14 (D524). |
| Speech under a provider prefix reached the upstream as the provider's own name. | The adapter is handed the name after the resolved model, so every speech adapter reads a model and a voice (D526). |
| OpenRouter speech went through the chat-completions audio stream, which its newer speech models (Eleven v4 Turbo, Fish Audio Drama 3) do not serve, and a bare two-segment model id fell back to the default model with the id taken as the voice. | The call is the speech route's body (`model`, `input`, `voice`, `response_format`) and the audio bytes pass through with the upstream type. The model is the first two segments of the name and the voice what follows, then the body's, then the first the model lists; `json` is fetched as mp3 and wrapped. Both models are listed. `TestOpenRouterSpeaksTheSpeechBodyAtTheSpeechAddress`, `TestOpenRouterPassesTheAudioBytesThroughWithTheirType` |
