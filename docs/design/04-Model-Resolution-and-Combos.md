# Design 04: Model Resolution & Combos (`internal/llm/routing/`)

**Status:** done

Built: `internal/llm/routing` (the resolver, the 5 s snapshot and the suffix grammar below) and `internal/gateway/combo` (policy, order, rotation, sticky choice), called by `internal/gateway/pipeline`. Built: the connection, node and override routes in the Parity table below. `internal/gateway` also holds the pipeline, the catalog, the conversation store, prefetch and account selection; the capacity adapter is built (D337 retired). Every route in the parity table is built; the Kiro API-key and MiMo key importers are deferred (doc 22).

### Resolution (`Resolver.Resolve`, built)

The input is at most 256 bytes with no control characters (`ErrTooLong`, `ErrBadInput`); an empty result is `ErrEmpty`, and a model id of `__all` (the name the account-level lock is stored under) is `ErrBadInput` (`design doc 5`, divergence 499). Two suffixes are removed first and reported on the `Target` (`ContextMarker`, `Thinking`), never left in the model name, so `claude-opus-5[1m](high)` and `claude-opus-5(high)[1m]` reach the same place:
- A trailing `[1m]` context marker (any case, stacked ones too).
- A trailing thinking suffix `name(value)`. Values: `none` or `off`, `auto`, a level (`minimal`, `low`, `medium`, `high`, `xhigh`, `max`, `ultra`) or a token budget up to 1,000,000. An unknown value is dropped without an override. `auto` names no level: the request falls through to the provider's fixed level and then to the client's own field, so an effort the client sends beside it is kept, moved into the levels the model serves.

Then:

| Rule |
|---|
| Split at the first slash (the rest is the model, so `openrouter/anthropic/claude-x` works). The prefix is a provider id, alias or extra alias from the registry (`cc` is `claude`, `cx` is `codex`, `ocg` is `opencode-go`), or a local name (`el`, `jina`, `jina-ai`, `polly`, `aws-polly`, `xmtp`, `xiaomi-tokenplan`) |
| Only a prefix that is **not** one of those is matched against user provider nodes, by exact prefix, trying node types `openai-compatible`, `anthropic-compatible`, `custom-embedding`. A node with an empty prefix matches nothing. The node id becomes the provider. A built-in name cannot be taken over by a node, and a built-in prefix never reads the node list. An unknown prefix passes on as the provider id |
| Combo name (a combo name with a slash is never reached), then user alias (`kv` scope `modelAliases`, value `"provider/model"` or `{"provider","model"}`; the result is **not** looked up as an alias again, so aliases cannot chain or loop; any other shape is ignored), then the built-in alias `grok-build` to `gcli/grok-build`, then prefix inference |
| Inference: the lower-cased name takes the first match. `codex-auto-review`, `gpt-5.x`, `gpt-6-`, `gpt-daybreak-`, `gpt-reserve...` is codex; `claude-` anthropic; `us\|eu\|ap\|global` + `anthropic\|meta\|amazon\|mistral\|xai` bedrock; `gemini-` gemini; `gpt-`, `o1`, `o3`, `o4` openai; `deepseek-` openrouter; anything else openai |
| A name that resolves to `anthropic` with no active `anthropic` connection, when a `claude` connection is active, is served by `claude`: the reference sends a bare `claude-*` id there rather than failing with no credentials. An explicit `provider/model` prefix is never rewritten |
| The resolver does not decide access. `routing.NewAllow` checks the resolved target afterwards, in the pipeline before the response cache and in the catalog for the listing |

Stored data comes through a `Snapshot` that reads aliases, nodes and combo names at most once every 5 s each (`Invalidate` drops them at once). A failed read is an error, never a guess, and is not cached. A node whose data is not JSON, or whose prefix is not a string, has an empty prefix.

### Combos

A combo has a name and an ordered list of `provider/model` strings or other combo names. The strategy comes from `settings.comboStrategies[name].fallbackStrategy`, then `settings.comboStrategy` while `routingEnabled` is on, then `fallback`.

| Strategy | Behavior |
|---|---|
| `fallback` | Try members in order |
| `round-robin` | Rotate the start member, with a sticky count (`comboStickyRoundRobinLimit`) |
| `smart` | A router model picks the member; session-sticky; confidence threshold; policy in `smartPolicy` |
| `fusion` | Ask a panel in parallel with tools stripped, wait for a quorum, then a judge model combines the answers |

**Built.** `Resolver.Expand` flattens a combo into `routing.Member` values (`internal/llm/routing/combo.go`). `combo.Read` and `combo.Order` apply the strategy (`internal/gateway/combo`), and `call.comboRun` walks the members (`internal/gateway/pipeline/combo.go`).

- `comboStickyRoundRobinLimit` below one counts as one; the rotation happens before the first attempt and advances whatever the outcome.
- A smart choice is remembered per combo and session for 2 h, at most 5,000 entries, and survives a router failure. `sessionSticky:false` or `smartPolicy:"per-turn"` asks again every turn; a confidence below the threshold keeps the declared order.
- The fusion panel is `min(max(2, minPanel), n)`, gives stragglers 8 s and the panel 90 s. A single answer is re-run with the client's own request instead of sent to the judge.

```mermaid
sequenceDiagram
    participant P as Pipeline
    participant C as Combo
    participant A as Account loop
    participant U as Upstream

    P->>C: model = combo name
    C->>C: strategy, order by capability
    loop each member
        C->>A: run member
        A->>U: request
        alt 2xx with content
            U-->>P: answer
        else upstream refused the request
            A-->>P: that answer, the walk ends
        else fallback-class, model-fit or router-made error
            A-->>C: failure, next member
        else empty answer
            A-->>C: failure (not for the last member)
        end
    end
    C-->>P: 503 with retryAfter when all failed
```

- Members are reordered so capable models come first when the request needs vision, pdf, audio or video, in three tiers: members meeting every need, members meeting the hard needs, then the rest. The declared order holds inside a tier, and the order a strategy produces is the order the loop tries. The **capacity adapter** pool is prepended when no declared member meets the need (`combo.AdaptersFor`, `call.adapterOrder`; D337 retired): the pool's models that meet it go first, rotating when the pool asks, with a model the key may not use filtered out and the reference default used for an enabled empty pool.
- A member may name another combo, and it runs as one: the inner combo keeps its own strategy, rotation key, session choice, judge and tuning, while the client's request keeps its name, its failover window and its one row. `ExpandNested` validates the whole tree with a visited set and a depth limit of 3, so a cycle is `ErrComboCycle` and a deeper chain `ErrComboDepth`, both a 400 before any account is tried (`D336`); the walk checks the path again at run time. A member that does not resolve is skipped; a combo with nothing reachable is `ErrComboEmpty`, also a 400.
- An upstream's refusal of the request ends the walk and is the client's answer (`D516`): a request-scoped 4xx the account rules judged (400, 405 to 412, 422 and the other 4xx outside 401, 402, 403, 404, 429), and a safety or content-policy block at any 4xx status, 403 included, which the client sees as a 400. The next member would be sent the same prompt, and a 4xx is the client's side of the exchange. Nothing is locked, no breaker hears of it, no grace is held and a smart session keeps its model, so the next request goes to the same member first. A 4xx that says the prompt does not suit this model (a window too short, an unsupported image or tool, a 413) and a 4xx the router made for the member (our own guardrail, a member that cannot be built) are not a refusal: the walk moves on, and the first of them is the answer if every member fails.
- Any other failure of a member moves the walk to the next one, and a request-scoped 4xx never locks an account. A 502, 503 or 504 with a cooldown of at most 5 s is waited out; a longer one ends the search with that answer (`D388`). A page on a success status is a 502 that is nobody's account's fault, so it moves on too, and the next account is tried without a lock. Every member the walk leaves is named in one log line with its reason and the member it moves to, so a request answered by a later model says why in the console, and the `try` count on a member's route line starts at one for each member.
- A failure before any content reaches the client moves the walk on, whether or not the upstream had already reported usage: the client's stream stays unopened until a frame carries text or a tool call, so a thinking model's reasoning, a role frame or a usage count never commits an answer that does not exist. Reasoning is held too; the hold ends at `STREAM_EMPTY_PEEK_DEADLINE` (45 s) or 256 KiB, whichever comes first, and a content-filtered finish releases it. A stream that opened to the client is never retried.
- An empty answer is a stream that never finished, or one the upstream aborted (`FinishAborted`): it counts as a failure for every member but the last, where it is returned as it stands, and it is a 502 even on the last member and for a solo model (`D487`). A turn that reported a finish is an answer whatever it carries, so a model that ended its turn with no text (a Claude `end_turn` of reasoning alone, an empty completion) answers the request instead of sending the client's prompt to the next member (`D490`).
- When every member fails: the first model-fit or router-made 4xx verbatim, else the last failure, with `retryAfter` when one gave it. A member that found no account is not an answer, and a 404 is a fallback rather than a refusal of the request, so neither is ever the preferred answer.
- One usage row per client request (`D335`): `comboName` names the combo, and the row's provider, model, connection and attempt belong to the member that answered, or to the member whose failure the walk returns when none answered.
- `fusion` runs the panel with tools stripped, non-streaming, a quorum of two, 8 s for stragglers and 90 s overall, then sends the answers to the judge. The panel is the declared members in declared order: no adapter pool and no capability reorder. A combo named as a panel member runs as one member, with the same prose-only request, and a failed member's reported tokens still join the row. Tool turns become prose for the panel (`[Called tools: …]`, `[Tool result: …]`), the judge reads `[Source N]` blocks in declared order and keeps the client's tools, and the default judge is the first declared member.
- A `smart` choice sticks to the session, slides while it is used, and is forgotten when the chosen member fails. The choice is asked of the provider's system-one endpoint when its data names one (`systemoneConfig`), bounded at 8 s, and read as `answers.route.{choice, confidence, probabilities}`. It is a plain POST to the address the data names, never through the provider's chat executor, with `Authorization: Bearer public` for a no-auth lane and a session header for the OpenCode lanes; a router model whose provider has none is asked as a chat question (`D489`). The question is skipped for a single member or an empty turn, members are named `provider/model`, and the rest of the order follows the router's probabilities.
- A combo may set `firstTokenTimeoutMs` and `firstTokenGraceMs` (`fallback`, `round-robin` and `smart`; `fusion` keeps its own panel timers). Every member except the last of the walk is given the timeout to commit an answer: for a stream, until the first frame that carries content opens the client's stream; for a JSON answer, until the whole answer is read. A member that runs out is cancelled, the walk moves on, and nothing is locked, because the account did not fail and the breaker hears nothing. Once the stream has opened the timer is gone, so a stream that began in time is never cut however long it runs. While a member is held for its timeout, its peek hold lasts that long, not the 45 s of `STREAM_EMPTY_PEEK_DEADLINE`. The last member keeps the gateway's deadlines, so the setting never makes a combo fail sooner than it would without it. A member that timed out is skipped by that combo for `firstTokenGraceMs` (default 5 minutes, 0 tries it again at once); when every member is inside its grace the full chain runs. The grace table is in memory, holds at most 4096 members, and a combo or combo-strategy edit clears it (`D513`).
- A member whose provider's breaker is open goes last, after the strategy and the capability order, for `fallback`, `round-robin` and `smart`; nothing is dropped, and `fusion` is not reordered (`design doc 12`, divergence 7).
- The smart router's chat fallback is an ordinary pipeline request on its own model name, so it writes its own usage row and none of its spend is added to the client's row (`D338`); the system-one call is a direct provider call that writes no row. A failed attempt's reported tokens join the request's one row (`D486`), and an adapter model's history is trimmed only when it does not fit its window (`D488`). The fusion panel and judge are members of the client's one request, and their tokens and cost are added to its one row, which names the combo and the judge (`D389`).

---

## Parity: Provider, Model and Combo Routes

| Endpoint | Package | Status |
|---|---|---|
| `/api/providers` (list, create), `/api/providers/{id}` (get, update, delete) | `internal/server/handler` | done |
| `/api/providers/{id}/overrides` | `internal/server/handler` | done (D147; `builtinHeaders` is the provider's own set, merged in send order and stripped of the computed beta list, the internal keys and the credentials; the identity defaults are rewritten to the live claude-cli version) |
| `GET /v1/models`, `/v1/models/info`, `/v1/models/{id}`, `GET /v1beta/models` | `internal/gateway/catalog`, `internal/server/handler` | done (`/v1/models` also carries `thinking_levels` for a reasoning model) |
| `GET /api/tags` (Ollama's model list) | `internal/gateway/catalog`, `internal/server/handler` | done (the caller's own catalog, so a restricted key sees its allow list) |
| `/api/providers/{id}/test`, `/api/providers/validate` | `internal/server/handler` | done for chat, API-key, node, cookie and deepseek-web probes; a key test checks the credential only and enqueues no model probe, model reachability being `/test-models` (chatgpt-web, gemini-web, muse-web, uc-web two-step, deepseek-web; a transport fault keeps the account with a warning); grok-web answers unknown-with-warning until a TLS-impersonating client exists (D459); AWS and pasted-token probes stay unsupported (D95-99, D215) |
| `/api/providers/{id}/models` | `internal/server/handler` | done: a node reads its own `/models`; an OAuth provider's live list is read through the shared five-minute catalog guard (kiro, kiro-social, codex, cursor, kimchi), with custom models added, disabled ones dropped, and the embedded list as the fallback. The Codex read names the Codex client, so it carries `codex_cli_rs/<live version>` beside its `originator` |
| `/api/provider-nodes` (list, create), `/{id}` (update, delete) | `internal/server/handler` | done |
| `/api/provider-nodes/validate` | `internal/server/handler` | done |
| `/api/providers/client` (usage list, filters, totals) | `internal/server/handler` | done (only the connections a quota reading answers) |
| `/api/providers/test-batch`, `/api/providers/{id}/test-models`, `/api/models/test` | `internal/server/handler`, `internal/gateway/probe` | done (llm models only) |
| `/api/providers/suggested-models`, `/api/providers/kilo/free-models` | `internal/server/handler` | done: a server-side address table keyed by provider (no caller URL, D458), ten-minute cache, kilo's list kept an hour and answered stale with a warning |
| `/api/models/*` (alias, custom, disabled, availability, catalog-sync) | `internal/server/handler` | done (D352, D353, D357, D387); `PUT /api/models` is a scope cut (D359); the sync itself is `design doc 7` |
| `/api/combos/*` (+ presets) | `internal/server/handler` | done (D356, D358) |
| `/api/pricing` | `internal/server/handler` | done (D354, D355) |
| `/api/translator/*` | `internal/server/handler` | done: the console-log read/clear/stream only; the translator playground is out (doc 22) |
| `/api/media-providers/tts/*/voices` | `internal/server/handler`, `internal/gateway` | done |
| Media model resolution (bare id, slash id, `provider/model`, per-kind) | `internal/llm/upstream` media index | done |
| A search or fetch provider named in the body (`provider`, else `model`), and a connection borrowed from another provider (`credentialFallback`) | `internal/gateway/media`, the provider's media block | done |
| `/api/oauth/{provider}/authorize`, `exchange`, `callback`, `status`, `device-code`, `poll` and `/callback` | `internal/llm/oauth`, `internal/server/handler`, `web` | partial (authorize, exchange, callback, status and `/callback` for claude and codex, D150-153; `device-code` and `poll` are); replaces `[provider]/[action]` |
| `/api/oauth/*` importers | `internal/llm/oauth` | built: plain import, bulk (codex, grok-cli), PAT (gitlab, qoder with its exchange), codex-token, zed, kiro-refresh and kiro-external-idp; kiro-apikey and mimo-key are deferred with their connection shapes (doc 22); Windsurf and Trae have no provider entry (doc 22) |

---

## Remaining work
**Routing, the combos and their management routes are built, the capability overlay and the capacity adapter included.**

- [x] `internal/llm/routing`: model string to combo, alias, node or provider; `Resolver`, `Snapshot`, `Reserved` for node prefixes
- [x] Registry loader and seed data for nine providers; the other ids arrive with their executor (`design doc 8`)
- [x] Capability rows and the models.dev catalog overlay (`design doc 7`)
- [x] `passthroughModels` on the 23 providers the reference marks (CommandCode, the opencode family, kimchi, bedrock, zed, openrouter and the rest): the flag raises a provider's model listing; an id its list does not name already reached the executor, so chat behaviour is unchanged
- [x] Combo expansion, sticky round-robin, per-combo strategies
- [x] Empty-stream failover; a refused request ends the combo and a model-fit 4xx moves it on
- [x] Capacity adapter: the per-capability fallback pool, prepended when no declared member meets the need (D337 retired)
- [x] Provider-connection, provider-node and override routes
- [x] The `Checker` and its four routes (`/test`, `/validate`, node `/validate`, `/models`)
- [x] `/api/combos*`: CRUD, presets and the suggestion routes (`design doc 4`, D356, D358)
- [x] `/api/models/*`: list, alias, custom, disabled and availability (`design doc 4`, D352, D353, D357)

---

## Divergences

Deliberate differences from the references in this area. Numbers are stable and cited from other docs.

| # | What we do differently | Why it is better |
|---|---|---|
| 86, 87, 88, 90 | Allow-list views (new fields hidden); key-like names masked; updates from fixed field list, tokens and locks refused, `providerSpecificData` merged in one transaction; node fields on a connection never change by update | Later field hidden by default; client cannot unlock or poison an account |
| 106, 125, 127 | 400 for repeated keys, `__all`, empty models; limit text rules only for 401, 402, 403, 429, non-4xx | One body, one reading; one request cannot lock a whole provider; prompt quoting "rate limit" cannot lock healthy account |
| 147 | Provider data, overrides share one name rule (letters, digits, dashes, not reserved); refuse every control character, C1 included | One definition of allowed header |
| 79 | One row, case-insensitive | One rule |
| 81 | 5 s snapshot with `Invalidate`; failed read fails the request | No wrong routing on storage fault; second instance may lag 5 s (trade-off) |
| 91 | Strict pattern, not a built-in, unique, base URL checks, on write only | Shadowing prefix would hide a built-in; existing rows still read (trade-off) |
| 225 | `GET /v1/models` lists only models a caller can call: a registry provider with at least one active, readable connection, and a node with one; every such connection counts and a model is listed if any accepts it. The reference lists the whole static catalog when no connection exists and counts only the first connection of a provider. Entries carry `created`; a read route changes no row (the reference refreshes credentials during a GET). Custom-model rows are matched by provider id, alias and node prefix, type `llm` only. Combos are listed first, one entry per chat combo: `id` and `name` are the combo's, `owned_by` is `combo`, a restricted key sees only the combos it names, and the limits are the members' smallest. The reference lists its combos the same way but publishes the largest `max_completion_tokens`; its Gemini list leaves combos out, and this one does not | An empty gateway advertises its configured combos and no invented models, a second account's models show, an alias-keyed row from a real 9router database appears, and automation that discovers combos from the list can see them |
| 458 | Suggested models take `?provider=`, resolved through a fixed server-side address table; the reference fetches any `url=` a caller sends | A caller-chosen URL is an SSRF hole |
| 459 | grok-web's session probe answers unknown-with-warning until a TLS-impersonating client exists; the other cookie probes make a real request | Cloudflare refuses a plain client, and marking a working account broken is worse than the warning |
| 226 | `/v1/models/info`, `/v1/models/{id}` and `/v1beta/models` are built from the same filtered list as `/v1/models`; the Gemini list has real token limits and `models/<id>` names. The reference answers `info` and `/v1beta/models` from the static catalog with no key filter, and invents 128000/8192 | A restricted key cannot learn a model it may not call; limits are the capability row's |
| 213 | An update takes a fixed field list only: a client cannot set `testStatus`, `lastError*`, `errorCode`, `backoffLevel`, a lock, a token or a node connection's copied fields. Only the server writes health, and the `Checker` records test outcomes. Toggling `isActive` does not clear a cooldown | A dashboard form cannot hide a real cooldown or poison an account (improvement) |
| 335 | A combo request writes **one** usage row, naming the combo in `comboName` and the member that answered in `provider`/`model`/`connectionId` (or, when none answered, the member whose failure the walk returns); the reference writes a row per member tried. **Built** | This router's analytics, quota and D306 all assume one row per request; a member's spend is visible through the row that answered |
| 336 | A combo member may name another combo, expanded with a visited set and a depth limit of 3; the reference nests with no guard. **Built** | A cycle is a 400 at the combo, never a stack overflow |
| 337 | **Retired.** The capacity adapter's per-capability pool is built (`settings.capacityAdapter`): a pool model is tried in front only when none of the declared ones can read the turn, and a request never gains a model the operator did not name outright | The pool is the operator's, and the declared order stays behind it |
| 350 | `/api/tags` is Ollama's list shape over the caller's real catalog, on the client class with an API key; a digest is the SHA-256 of the id and the family is the provider **(built)** | The reference answers a fixed fake list behind the dashboard, where no Ollama client can reach it |
| 352 | The alias map is written in one direction, alias to target, and an alias another model holds is a 409. Both routes that write it share one rule **(built)** | The reference's `/api/models` PUT stores model to alias while `/api/models/alias` stores alias to model, so its two routes disagree; it also lets a second model take an alias silently |
| 353 | `GET /api/models` lists the registry with custom models in and disabled out, and answers the alias that points at each model. Node models stay on `/api/providers/{id}/models` **(built)** | The reference reads its alias map backwards, so the `alias` field is nearly always the bare id, and a list route there mixes in rows the catalog does not resolve |
| 356 | Combo create and update validate the kind, allow an empty member list, answer the stored combo, and a duplicate name is a 409. A rename carries `settings.comboStrategies[name]` to the new name and a delete drops it **(built)** | The reference returns the request body echoed, leaves the strategy under the old name, and lets a rename race the unique index into a 500 |
| 357 | `clearCooldown` drops the named lock and the account lock, leaves every other model's lock alone, and `__all` names `modelLock___all` **(built)** | The reference's `__all` maps to a key that never exists, so the account lock cannot be cleared from that page, while its activation side effect wipes every lock on the connection |
| 358 | Presets enumerate the embedded provider list for both sources; the Claude list also includes the stored aliases that point at it **(trade-off)** | The reference reads the first Cursor account's live catalog from a presets preview; here the live list stays behind the model guard and the preview spends nothing |
| 359 | `PUT /api/models` is not built **(scope cut)** | The reference's model-to-alias write is the mirror of a map it does not own, and no dashboard page calls it |
| 388 | A member whose accounts are all locked, or that failed on its credentials or a quota, moves the walk on to the next member; a long cooldown still ends the search, and an upstream's refusal of the request ends it too (`D516`); a model-fit or router-made 4xx is kept as the answer if every member fails **(built)** | The reference falls through on every failure but a request-scoped 4xx, and this build had ended the walk on a 401, 402, 403, 429 or a locked account, so a combo whose first member was spent never reached its second |
| 389 | The fusion panel's tokens and cost are added to the client's one row, which names the combo and the member that answered (or the member whose failure answered). **Built** | The reference records one usage row per panel call and one for the judge, so a request shows as N+1; here a request is one row (`D335`) and a per-key token or cost budget sees the whole spend |
| 402 | A provider's `alias` is the token its badge shows (`ocg` for OpenCode Go), and every routing token the reference resolves stays in `aliases` (`opencode-go`, `ds-web`, `tr`). The reference splits the two: `alias` routes, `uiAlias` is only the badge **(built)** | Stored combos and aliases use the badge token (`ocg/…`), so one field both routes and labels; keeping the other spellings means no stored row breaks and no second field is needed |
| 390 | A smart combo asks the router model named in its own entry, and a global fusion strategy takes the panel defaults. **Built** | Both were defects of this build, not of the reference: the router was read from the policy of a combo named `""`, and a global `fusion` left the panel timeout at 0 and answered 503 every time |
| 391 | Round-robin rotates inside the tier of members that meet the request's needs and keeps the rest behind them. **Built** | The capability order was undone by the rotation, so a text-only member could lead a request with an image |
| 387 | `POST /api/models/catalog-sync` bounds the whole sync at 50 s, so it answers inside the dashboard's 60 s write deadline **(trade-off)** | The reference allows 60 s for the download alone and then parses it with no bound, so a slow day cuts the answer off mid-write |
| 338 | The smart router runs through the ordinary pipeline on its own model name, so it writes its own usage row and none of its spend is added to the client's row. **Built** | Router cost is visible without inflating the client's usage |
| 462 | The combo card reads its context window and its max output as the smallest across the members, a nested combo followed to depth 3 and an unknown name skipped; the reference's card takes the largest max output, while its own model list already takes the smallest. **Built** | Any member may answer, so the larger figure promises an output a smaller member refuses |
| 465 | An image turn is stripped only when a capability answer says the model cannot read it; a model the tables never mention is tried with the image, and a custom model that answers one has `vision` written into its row. **Built** | The reference's default is `false` with no way to tell "unknown" from "no", so a model missing from its tables loses the picture silently; a first success is the only evidence a router can get without asking the provider |
| 468 | An operator may declare audio input on a custom model, beside vision and reasoning; a declared `false` overrides a table that says the model reads sound. **Built** | The reference's custom-model flags cover vision and reasoning only, so a custom audio model could not be routed an audio turn |
| 469 | A provider node's models carry the same alias control as a registry provider's; the stored target is the node id, which is what routing resolves. **Built** | The reference offers an alias only on its registry list, so a node model could be reached by its prefix alone |
| 486 | A failed attempt's reported tokens and their cost join the request's one row, whether the attempt failed before content or as a nested run's last member. **Built** | The reference records nothing for a failed member, so the tokens an upstream billed before failing never reach a budget; here a request's row is the whole spend (D335, D389) |
| 487 | An empty answer is a 502 even on the last member and for a solo model. **Built** | The reference returns an empty 200 to the client on the last member, so a client cannot tell an empty completion from a filtered one |
| 488 | An adapter model's history is trimmed only when the request does not fit its window, and the oldest turns go first; a declared member's history is never trimmed. **Built** | The reference drops everything past the sixth older turn even when the request fits, and pops the newest kept turn first, so it loses recent context for no gain |
| 489 | A smart combo asks the provider's system-one endpoint when its data names one, and a router model whose provider has none is asked as a chat question. **Built** | The reference asks only its own endpoint and gets no choice otherwise, so a router model from another provider could not be used |
| 516 | An upstream's refusal of the request, a request-scoped 4xx or a safety block at any 4xx status, ends the combo and goes to the client; a prompt that does not suit one model (context window, image, tool, 413) still moves on. **Built** | The reference moves on for every request-scoped 4xx, so a prompt a provider's safeguard refused was sent to every other model and a client saw the last member's answer; a 4xx belongs to the client, and a retry elsewhere can only repeat the refusal |
| 490 | A turn that reported a finish is an answer even with no content: a Claude `end_turn` or `refusal` of reasoning alone, an empty completion from any format. Only a stream that never finished, or a Gemini `MALFORMED_FUNCTION_CALL`, is the empty answer that moves the walk on. **Built** | The reference retries every content-less stream but a filter, so a model that answered with nothing re-sends a long prompt to another provider and the client is served by a model it did not choose; the refusal it asked for is never returned. The reference's own empty check exists for the Gemini abort, which this build still fails over |
| 513 | A sequential combo may bound how long a member takes to commit an answer, and skips a member that missed it for a grace period. Neither reference has a per-combo timer: the extended build's `STREAM_FIRST_CHUNK_TIMEOUT_MS` is global and ends the request | A stalled first model no longer holds the client for the whole stream deadline while a healthy member is waiting, and the grace stops every following request from paying the same wait; the last member is exempt so the setting can only make a combo answer sooner **(New Feature)** |

---

## Findings

One row per lesson; the decision is what the code does because of it.

| Finding | Decision |
|---|---|
| A model must be listed exactly when some connection would accept it. | `account.ModelEnabled` is called by both the selector and the catalog. |
| 4.43: a combo could be called by name but was absent from every list route, so a client that discovers models from `GET /v1/models` could not find one. | `Catalog.List` inserts the chat combos first, through the same resolver a request uses: the name is the id, `owned_by` is `combo`, a member that does not resolve costs the entry its limits and not its place, and a restricted key is matched by combo name as the request path matches it. The web combos (`kind` webSearch/webFetch) stay out of a chat list. |
| A model must never be shown under a spelling the pipeline would route elsewhere. | Each `Allow` entry is resolved and compared with the listed `provider/model` exactly, case included. |
| A dead node must not be asked again on every request. | A failed or empty fetch is cached as an empty list for 30 s, keyed by node id and base URL, never the credential. |
| `claude-opus-5[1m](high)` and `claude-opus-5(high)[1m]` must reach the same target. | The resolver strips a trailing marker and a trailing thinking suffix in a loop before anything else. |
| A node must not shadow a built-in name whatever the stored row says. | `Registry.Reserved` decides: an id, an alias, an extra alias or a local name. |
| A prompt the upstream refused must not be sent to the next model. | `serveFail` marks the failure `refused` from the account rules' own verdict, and `classifyMember` ends the walk on it. A model-fit text, a 413, a 404 and a router-made 4xx stay moves. `TestARefusedRequestEndsTheComboAndReachesTheClient`, `TestARefusalLeavesTheProviderServingTheNextRequest`. |
| A failure that is one account's must not end a combo that has other members. | `classifyMember` sorts a failure into refused, request-scoped, retry or fallback; only the refused and a long cooldown end the walk. A walk test puts a 429 first and a serving member second. |
| 4.105: a combo row carried the account of an earlier member: a member whose provider had no active connection showed the account the previous member picked. | Each member starts with no account beside its cleared status fields, and the failure the walk settles on restores that member's own account, so the row's provider, model and account always describe one member. |
| A combo's row must say what the client got. | The walk keeps each failure with its error class and settles the row with the class of the answer it returns, not of a member tried after it; a served member clears what an earlier one set. |
| A turn the upstream finished is its answer, even with no text. | `stream.Ended` accepts every finish but an abort, the pump releases the held frames when the stream ends, and only an unfinished stream or `FinishAborted` is the empty answer the walk moves past. Every member the walk leaves logs its class and its successor. |
| The router and the panel must be asked on the request's context. | `Order` takes the context and passes it to the router; a client that leaves ends the question. |
| 4.47: the capacity adapter's default named a model this build does not list, so its own capability filter emptied the pool and an enabled vision pool did nothing. | `AdapterDefault` is `mimo/mimo-v2.6-flash`, a listed model the MiMo rows give vision, and a test resolves the name against the real registry and caps. |
| 4.47: smart ordering and the breaker reordered the whole list, so a member that cannot read the turn could lead the capable ones. | Both reorder inside each tier: the capable prefix first, the rest behind it, and round-robin already rotated the prefix only. |
| 4.48: a custom model's Vision/Reasoning flags never reached the resolver. The dashboard stored them under the provider's alias while every lookup passed the registry id, the set was loaded only when the models page was opened, and a set flag could only turn a capability on. | `declared` reads under every name the provider is known by, a one-shot runner loads it when the stores open, and a set flag replaces the resolved one so an unticked box turns Vision off. A flag missing from the stored `caps` leaves the table's answer alone. |
| 4.52: the same model name reaches several providers, and the table answered some of them from the name alone while a provider gated it. | A provider row states the exception (commandcode's MiMo, MiniMax's M2, the intl token plan's Max), the family pattern answers everyone else, and seven more providers are mapped to their models.dev name so a sync fills what the table does not carry. |
| 4.49: a custom model with no flags had no way to earn one, so an image turn to a model that does read pictures lost the picture. | A 2xx answer to a turn carrying an image, on a model with no vision answer yet, writes `caps.vision` into that model's existing `customModels` row and updates the resolver; a built-in has no row and is never taught, and a table's answer is never rewritten. A failure teaches nothing. |
| 4.56: the custom-model dialog offered two flags, and the write path kept only those two, while the resolver already carried `AudioInput` and audio routing already read it. | `Declared.Audio` joins vision and reasoning: the stored `caps.audio` is loaded, applied over the table both ways and merged by `Declare`, so the learned-vision write keeps it. |
| 4.58: a combo naming a node model showed no capability badges, because the dashboard's index was built from `/api/models`, which leaves node models on the provider route (D353). | `model-choices.js` builds one index from `/api/models` plus `/api/models/custom`, node caps under the node id and the prefix a client types; `/api/models` stays registry-only. |
| 4.59: the vision and audio adapter pickers offered every name the shared list held, including models the pool would skip. | The two pickers read filtered arrays over the same index; a combo name is absent by construction, as `adapterOrder` skips a combo entry. |
| 4.68: a combo row named the combo on every failure (all members refused, a cancel between members, a budget refusal), and a one-member fusion named it even on success. | The walk writes each member into the row as it is tried and the returned failure's member when it settles; the fusion answer names its member before the failure check, and the one-member branch shares that path. A pre-walk refusal still names the combo, because no member was chosen. |
| 4.73: a learned vision flag was merged under the registry id while the operator's flags sat under the alias, so the lookup found the vision-only entry first and hid the stored reasoning and audio; `Remember` wrote only vision whatever it was given, and a built-in model cost two store reads and a false log line on every image request. | `Declare` merges into the entry that already exists under any owner name; `Remember` writes each flag it is given and says whether a custom row exists, and a model with none is not looked up again for a minute. The custom row and its key live in `catalog`, read by the controller, the loader and the learner. |
