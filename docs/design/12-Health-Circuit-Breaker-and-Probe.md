# Design 12: Health, Circuit Breaker & Probe (`internal/gateway/health`, `internal/gateway/probe`)

**Status:** done

**Built:** the health table and the breaker (`internal/gateway/health`), routing on the breaker (combo order), the model probe with its cache and its background runner (`internal/gateway/probe`, `probeRunner`), the test and suggest routes, and the latency feed. `active-providers` stays in `design doc 16` with the usage routes.

| Part | Behavior |
|---|---|
| Health | One entry per provider id for the rate and latency, and one breaker per (provider, model), in memory and per process: a second instance keeps its own, and a restart starts clean (design doc 24 says why this is not shared). A node's id counts as a provider. EMA latency (alpha 0.2) is updated by a success only; the success and failure counters are scaled by 0.99 once they reach 100, so the rate stays about today's. A provider's circuit state on the feed is the worst of its models |
| Liveness | `GET /api/health` answers `{"ok":true}` without touching a store or the cache. `GET /health` answers the same plus `version` and `commit` when `HTTP_HEALTH_BUILD_INFO` is on (the default), and only `{"ok":true}` when it is off |
| Breaker | Per (provider, model). Five failures in a row on one model open that model for 60 s; the provider's other models stay closed. After that it is half-open: traffic goes through and the first outcome decides. A success closes it from any state; a failure while half-open starts the wait again. Half-open is derived on read, never stored, so reading health cannot change routing. A model that has not failed since its last success has no entry at all, and the table holds at most 4,096 pairs: a new pair past that drops the oldest one whose breaker is not open (the oldest of all when every one is), so a client typing made-up model names cannot grow it. A name over 256 bytes is not kept |
| What counts | A failure is recorded only where the account loop moved on (`Reporter.Fail` fell back). A request-scoped 4xx (an upstream's refusal included, over HTTP or as an error event before content), an empty answer, an expired or gated account, the live-catalog 400 and a client that left record nothing. An account-level 401, 402, 403 or 404 moves the loop on and counts, as it did for the provider breaker; the breaker only reorders, so the cost of a wrong count is one member tried later. A success is recorded where the account is accepted, with its time to first byte. A stream that opened and then broke is a failure. A cache hit records nothing |
| Routing on it | Combo order moves a member whose model is open to the end, after the strategy and the capability order, for `fallback`, `round-robin` and `smart`. Nothing is dropped: an open model still answers when it is all that is left, and the provider's other models keep their place. `fusion` is not reordered, because its panel asks every member anyway. Account selection does not read it: `Select` serves one provider, so there is never another candidate to skip to (divergence 7) |
| Heartbeat (push) | With `UPTIME_HEARTBEAT_URL` set, `heartbeatRunner` sends the monitor a `GET` every `UPTIME_HEARTBEAT_INTERVAL` (60 s), after the stores are ready, with the Edge user agent and no redirect followed. A ping goes out only while this instance's store answers a read and its own `GET /api/health` answers over loopback, so a monitor that goes quiet means the instance is unwell; a hung listener or a dead store stops the pings, a failing monitor does not stop the instance. The URL carries the monitor's token and is never logged: a failure is written as a class (`timeout`, `network error`, `address refused by the guard`, `status 5xx`, `local store`, `own health check`), once when it starts and again every 15 minutes while it lasts, with one line when pings are accepted again. Empty URL: no runner and no request (D519) |
| Active check | `breakerRunner` looks every 30 s for a model whose breaker is half-open and sends it one ping through the first active connection of its provider that is not locked for it. At most 8 trials a tick, three at a time, and one per model every 5 minutes, so a model that stays down costs one small completion per 5 minutes. The ping is the probe's own pipeline request, so the pipeline records the outcome once: a good answer closes the breaker, a bad one starts the wait again. The runner never writes to the health table. A model with no usable connection is left to real traffic |
| Probe | One ping is an ordinary pipeline request pinned to one connection (`Input.Connection`), with the cache bypassed and a fixed internal caller. It can lock, clear and spend, as the reference's does through its own chat route. Body: `"hi"`, `max_tokens` 1024, no stream, 10 s. A pinned request never falls back to another account: if the pinned connection is not a candidate, the answer is 503 |
| Probe candidates | The connection's own `models` or `providerSpecificData.enabledModels` with `defaultModel` first, else the provider's list (custom models in, disabled out, chat kind only), else the node's `defaultModel` under its prefix. A background probe spends at most 3 of them, the connection's own list included; an explicit `test-models` spends up to 50. The first candidate runs alone so a token refresh happens once; the rest run three at a time |
| Probe cache | In memory, keyed connection and model, 5 minutes, 2,000 entries with the oldest evicted. `test-models` reads through it with force; `suggest` reads it without spending |
| Auto-probe | A bounded queue of 64 connection ids, de-duplicated, drained by `probeRunner` one connection at a time on the runner's context. A full queue drops the job. `Create`, an `Update` that leaves the connection active, and a passing `/test` enqueue; a bulk add does not. A queued connection is pinged for at most three models; when none can be named it gets the key check instead, recorded as `/test` records it |
| Suggestion | `GET /api/combos/suggest` ranks the cached probe results, the health table and the real price table; it never probes. Weights default to 0.4/0.3/0.2/0.1 and a bad value falls back to them. The score is `r·reliability + l·(1−min(lat/10000,1)) + c·(1−min(cost/10,1)) + q·tier/100`, times a prompt boost (1.3 reasoning, 1.2 mini, 1.15 code model for a code prompt). The answer takes the best of reasoning, flagship, standard and mini first, then fills by score |
| Accept | `POST /api/combos/suggest/accept` creates the combo with `kind:"auto"`. Any existing name is 409: accepting never overwrites, an auto combo included |
| Latency feed | `GET /api/health/latency-stream`: SSE of the health table, sent on connect and again only when it changes, with a `: keepalive` comment every 30 s. Providers with an active connection are seeded so a quiet provider is still on the feed. It needs a dashboard session |
| Breaker routes | `GET /api/health/breakers` (a session) lists the models that are open or waiting for a trial: provider, model, state, failures in a row and seconds left. `POST /api/health/breakers/reset` (always protected, an admin's) takes `{"provider","model"}` and closes that one model's breaker. Neither carries a key, a prompt or an upstream message. The provider page shows its provider's rows and a Reset button |
| Live-catalog guard | For kiro, codex, cursor, kimchi and qoder the account's live model list (5-minute cache) is checked before dispatch; a model not on it gets 400. If the list cannot be fetched, the request goes ahead |

`POST /api/providers/test-batch`, `POST /api/providers/{id}/test-models` and `POST /api/models/test` are dashboard routes and need a session. The three of them and the latency feed are exempt from the dashboard write deadline (`apphttp.IsLongDashboardCall`); each bounds its own work instead: 5 minutes for a batch, 2 minutes for `test-models`, the writer's timeout per frame for the feed.

---

## Parity: Probe and Suggested-Model Routes

| Endpoint | Package | Status |
|---|---|---|
| `/api/combos/suggest`, `/suggest/accept` | `internal/gateway/combo`, `internal/server/handler` | done |
| `/api/health/latency-stream` | `internal/server/handler`, `internal/gateway/health` | done |
| `/api/usage/active-providers` | `internal/gateway/health`, `internal/server/handler` | done (the usage routes, `design doc 16`) |
| `/api/providers/test-batch`, `/api/providers/{id}/test-models`, `/api/models/test` | `internal/server/handler`, `internal/gateway/probe` | done (llm models only) |
| `/api/headroom/{status,proxy}` | `internal/server/handler` | done |
| `/api/skills`, `/api/skills/{id}`, `/api/skills/sync` | `internal/gateway/skill`, `internal/server/handler` | done (the Studio's write routes are 3.3) |
| `/api/auto-plan/settings` | `internal/gateway/plan` | out: the `autoPlan*` keys travel in `/api/settings` (divergence 417) |

---

## Remaining work
**Health, the breaker, the probe and the live usage route are built. Every area below is built; the auto plan's switch and its requests go through the same breaker and probe.**

- [x] `internal/gateway/health`: the health table, the breaker, latency and success rate
- [x] Routing on the breaker: combo order
- [x] `internal/gateway/probe`: the model probe, its cache and the background runner
- [x] `providers/test-batch`, `providers/{id}/test-models`, `models/test` through the pipeline
- [x] `/api/combos/suggest` and `/suggest/accept`, `/api/health/latency-stream`
- [x] `/api/usage/active-providers` and the in-flight table with the usage routes (`design doc 16`)
- [x] The auto plan area (3.4); its keys travel in `/api/settings`, not the reference's dedicated route

---

## Divergences

Deliberate differences from the references in this area. Numbers are stable and cited from other docs.

| # | What we do differently | Why it is better |
|---|---|---|
| 7, 8 | Routing honors the breaker: combo members of an open provider go last. **Built.** Account selection does not read it, and the IP limit stays a 5-minute model lock | The reference's breaker only feeds its dashboard and its suggest fallback, and it can stay open while the provider serves; a pool-based skip needs pools (Deferred) |
| 339 | A success closes the breaker from any state, a failure while half-open starts the wait again, half-open is derived rather than stored, and the counters decay as floats. **Built** | The reference leaves the breaker open after a success and its counter decay only fires from 100, so a provider can look dead while it answers |
| 340 | A stream that opened and then broke counts as a provider failure. **Built** | The reference records nothing there, so a provider that drops every stream keeps its reliability score |
| 341 | The probe is an in-process request pinned to its connection, with the cache bypassed and an internal caller instead of a borrowed API key, and the pipeline records the outcome once. **Built** | One attempt on the connection asked about; no key is spent impersonating a client; a probe is not counted twice |
| 342 | `test-models` caps the list at 50 and runs it three at a time. **Built** | The reference sends every model at once with no ceiling |
| 343 | `suggest` never probes: it ranks cached results, the health table and the real price table. **Built** | A GET that spends tokens and changes locks is a surprise, and the reference's cost weight never meant anything because its price map is empty |
| 344 | Accept never overwrites a combo: any existing name is 409. **Built** | The reference deletes an auto combo and creates it again, which changes its id under a client that just read it |
| 345 | The latency feed needs a dashboard session, sends no wildcard CORS header, and polls the table instead of subscribing to an emitter. **Built** | The reference's feed is public and its listener cleanup never runs, so its listeners leak |
| 346 | `test-batch` has no proxy test and no OAuth retry. **Built** (scope cut) | This router has no outbound proxy, and a second token exchange is the refresher's job |
| 347 | `models/test` tests chat models only; a media kind is refused with a 400. **Built** (scope cut) | Media models answer through their own routes and their own probe |
| 511 | The breaker is per (provider, model), a half-open model gets a real trial from a background check, and an admin can reset one. Neither reference keys a breaker by model: the baseline has none, and the extended build's is per provider | One overloaded model no longer turns away a provider's healthy ones, a breaker closes because the model answered and not only because traffic happened to arrive, and the table stays bounded under client-chosen names **(New Feature)** |
| 519 | An uptime heartbeat: with `UPTIME_HEARTBEAT_URL` set, a runner sends a `GET` to a push monitor every interval while the instance's store and its own `/api/health` answer, never logs the URL, and reports a failure once as a class **(New Feature)** | The reference has no outbound liveness signal, so an operator who keeps `/health` private has no way to learn that the gateway stopped, hung or lost its network |
| 464 | A save-time background check pings at most three models, the default first, and checks the credential when the connection names none. **Built** | The reference pings five on every save of an active connection, so switching one on costs five completions; one model alone could be one the provider retired, and a connection with no model still needs an answer |

---

## Findings

One row per lesson; the decision is what the code does because of it.

| Finding | Decision |
|---|---|
| A per-provider breaker turns away every model of a provider for one model's trouble. | The key is (provider, model); the provider's rate and latency stay per provider so the suggest ranking and the feed keep their numbers. |
| A table keyed by a name the client types grows with the client. | A pair exists only between a failure and the next success, the table is capped at 4,096, and the oldest closed one goes first. |
| A half-open breaker that waits for traffic stays half-open on a quiet router. | A background check sends one ping per model every 5 minutes and lets the pipeline record it; no second writer touches the table. |
| A breaker read that changes state cannot be cached, ordered or raced safely. | Half-open is computed in `Open` and in `Snapshot`; `Record` is the only writer. |
| A provider-level breaker inside a one-provider selector would turn every candidate away. | The breaker orders combo members instead; the selector keeps its lock rules. |
| A probe through the pipeline needs exactly one attempt or it measures the wrong account. | `Input.Connection` pins the selector, and a pin that is not a candidate ends the request. |
| A dashboard GET that spends is a trap for a polling UI. | Suggest reads the probe cache and never calls a provider. |
| A feed that repeats an unchanged table every two seconds is noise on a phone. | The first frame is unconditional and later frames only on a change. |
| A background probe with a whole model list spends a completion per model on every save, and the usage log shows it. | The queue spends three models, and a connection with nothing to ping is judged by its key. |
| A liveness route that names the build tells a scanner which release runs, and one that does not cannot help an agent identify it. | `/api/health` stays bare; `/health` names version and commit unless `HTTP_HEALTH_BUILD_INFO` is false. |
