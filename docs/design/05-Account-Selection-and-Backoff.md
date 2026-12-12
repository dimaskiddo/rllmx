# Design 05: Account Selection, Error Rules & Backoff (`internal/gateway/account/`)

**Status:** done

Built: `internal/gateway/account` (selector, error rules, backoff arithmetic, reporter) over the `modelLock_*` fields `internal/store/repository` writes and clears. Called by the account loop in `internal/gateway/pipeline`.

### Selection (`Selector.Select`)

Round-robin picks are serialized per provider by a mutex, so the usage counters they write cannot race inside one process (two processes on one database are unsupported). `fill-first` writes nothing and runs unordered. `least-busy` takes one memory-only mutex around reading the counts and claiming a slot. `Select` returns one connection or an error. `Selection.More` is true when another connection was usable beside the chosen one: the pipeline keeps a stream closed while it is, so the next account can still answer its failure. `Peek` makes the same pick with the write switched off, so a request refused before it reaches an account can name the one it would have used without moving a counter.

**Candidates:** the provider's **active** connections in priority order (unset priority sorts last), minus:
- rows whose stored data is not valid JSON (skipped, counted in `Selection.Skipped`, never written);
- connections already tried in this request (`Request.Exclude`);
- connections whose `testStatus` is `expired`, a refresh token refused for good (divergence 212);
- for Codex, connections whose own `providerSpecificData.enabledModels` is non-empty and lacks the requested model;
- connections **locked** for the model: `modelLock_<model>` or `modelLock___all` is a time in the future (an unreadable or null lock is no lock; a lock ending exactly now has ended).

The list is one snapshot of the active rows, kept for a second (`internal/store/repository`). A write through the store drops it at once, so a lock this instance records is seen by its next pick; another instance's write on a shared Postgres is seen within that second.

**Strategy:** `providerStrategies[provider].fallbackStrategy`, then, while `routingEnabled` is on, `settings.fallbackStrategy`, then `fill-first`; an unknown name is `fill-first`. With `routingEnabled` off, a provider that names no strategy runs `fill-first` and the global strategy is ignored. Settings are read through a 5 s snapshot. The settings write accepts that object shape or the bare strategy word, and keeps any other key inside a provider's entry. Only `fill-first`, `round-robin` and `least-busy` are accepted (`account.KnownStrategy`); combo words are not provider strategies.

| Strategy | Behavior |
|---|---|
| `fill-first` | First available connection; writes nothing |
| `round-robin` | Takes the most recently used connection while its stored `consecutiveUseCount` is below the limit (`providerStrategies[provider].stickyRoundRobinLimit`, then, while `routingEnabled` is on, `settings.stickyRoundRobinLimit`, then 3; zero, negative or unparsable values fall through), writing `lastUsedAt` and the count plus one. Otherwise the least recently used (never-used first, by priority), writing count 1. Both are persisted, so rotation survives a restart. The written time is never at or before the stored one, so two uses in one millisecond still order |
| `least-busy` | The usable connection serving the fewest requests in this process (`Load.InFlight`, counted over every model of the account). Ties go to the connection this process picked longest ago, then the lowest priority number. The slot is claimed inside the pick under one memory-only mutex (`Load.Start`); the pipeline holds it until the answer, a stream included, ends, and gives it back when a pick ends before any send. Writes nothing to the row. A peek reads and claims nothing. With no load source every connection counts as idle and picks take turns |

**Pinning.** `Request.Prefer` names one connection (the reference reads it from the `x-connection-id` header on image and video calls, so the header is read). While it is among the candidates it wins before any strategy and writes nothing; a locked, excluded or expired one falls back to the strategy.

**No candidate left:** if every candidate is locked, the error is `*AllLockedError` with the earliest lock end that applies to the model, "reset after 2m 30s" text, and the first such connection's last error and code. It becomes a 503 with `retryAfter`. No candidates, or locks without a future end, is `ErrNoConnections`.

**Not in the selector:** the Freebuff model-assignment hook. A provider whose data says `noAuth` (today only `opencode`) is served through a virtual `noauth` account that is never stored, selected, counted, locked or reported, so its requests reach the executor with nothing connected; any other provider with no stored connection still answers "No active credentials" (`design doc 8`).

The circuit breaker is not here either: it is per (provider, model) while `Select` serves one provider, so there is no second candidate to skip to. Combo ordering moves an open model's members last instead (`design doc 12`).

**The Antigravity quota gate is built.** A request carries `Request.Hold`, which names a connection spent for a model and the moment it frees. Such a connection counts as locked until then, and `AllLockedError` reports the earliest lock or hold. The selector reads memory only; `internal/gateway/account` does not import `internal/llm/quota`.

### Error Classification (`account.Classify`)

`DefaultRules` is a data table, checked top to bottom, text rules before status rules. Text is lower-cased, matched as a substring, and only its first 4096 bytes are scanned.

| Match | Result |
|---|---|
| Codex: `model is not supported when using codex with a chatgpt account` | 30 min |
| `codebuddy-intl`: `request illegal`, `conversation id missing` | exponential backoff |
| `nvidia`: `degraded` on a 400, the model cluster's own refusal | 15 min, the model only: the connection keeps its other models |
| `no credentials`, `improperly formed request` | 2 min |
| `request not allowed` | 5 s |
| `insufficient credit`, `credit balance is too low` | exponential backoff |
| a safety or policy block (`content policy`, `content_filter`, `content filtering policy`, `usage policies`, `safety system`, `violative`, `prohibited content`, `moderation`), on any 4xx but 401, 402 and 429 | request-scoped: no lock, no token renewal, and a 403 reaches the client as a 400 (`D517`) |
| `rate limit`, `too many requests`, `quota exceeded`, `exceeded your current quota`, `rate_limit_exceeded`, `tokens per minute`, `requests per minute`, `capacity`, `overloaded`, only for status 401, 402, 403, 413, 429 and non-4xx | exponential backoff (on any other 4xx the text may echo the request, so it stays request-scoped; a 413 carries the provider's own words, `D520`) |
| status 401, 402, 403, 404 | 2 min |
| status 429 | exponential backoff |
| other 4xx (400, 406, 408, 413 without quota wording) | request-scoped: no lock, error returned (a combo ends on it, design doc 4, `D516`) |
| anything else (5xx, network, status 0) | transient, 30 s |

**A Claude 400 about a restored thinking block is answered once.** When a request carried signed thinking the router put back for a client that could not send it (design doc 07, D521), and Anthropic answers 400 naming the signature or a block "in the latest assistant message cannot be modified", the stored turn is forgotten and the request is sent once more on the same account without those blocks. It locks nothing and never opens the breaker (a 400 is request-scoped); the first answer is never shown to the client when the second succeeds; a block the client sent itself is never taken out, so a client's own bad signature stays its own 400. A second 400 is the answer.

**The Claude login judges its own 429.** `account.ClaudeVerdict` reads the unified rate-limit headers of an answer from a Claude OAuth token. A 429 is a quota failure only when `anthropic-ratelimit-unified-5h-status` or `-7d-status` is `rejected`, or `-unified-status` is `rejected` and it is not an overage-only rejection (`-7d_oi-status` or `-overage-status` rejected, an overage-disabled reason, or a representative claim naming overage) while both shared windows are `allowed` or `allowed_warning`. A quota failure locks the whole account (every model, since the window is the account's) until the latest reset the answer names (`Retry-After`, the reset of each rejected window, `-unified-reset`), capped at 7 days and an hour (`account.MaxQuotaWindow`) instead of the 30 minute cap; with no reset named it takes the transient 30 s lock. Any other Claude 429 (a model limit, a fast-mode entitlement, credits) is request-scoped: nothing is locked and a combo may try its next member. A transport failure on that login (after the executor's own repeats) locks nothing and moves the request to the next account; it still counts against the provider's health, so the breaker opens when the endpoint is down. The verdict rides the failure as `Input.Scope` (`ScopeQuota`, `ScopeRequest`), so no other provider's rules change.

### Backoff

- Cooldown is `2 s x 2^(level-1)` for the **new** level, capped at 5 minutes. The new level is the stored one plus one, capped at 15, kept in `backoffLevel`.
- The stored level is read inside the same database transaction that writes the lock (`ConnectionsRepo.LockFromLevel`), so concurrent failures all count.
- A provider-reported reset time replaces the cooldown (level back to 0), capped at 30 minutes except for Antigravity. One in the past is ignored and does not turn a request-scoped error into a lock. The reset is read from the error body (`resets_at`, `resets_in_seconds`) or, when the body names none, from the response headers (`Retry-After` as seconds or a date, `X-RateLimit-Reset-After`, `X-RateLimit-Reset`); the body wins.
- GitHub's `you've reached your additional usage limit for your plan` on a 402 locks the whole account until the first instant of the next UTC month.

### Locking (`Reporter`)

```mermaid
flowchart TD
    A[Upstream failure] --> B{account-class error?}
    B -- No --> C[Request-scoped: write nothing, return the error]
    B -- Yes --> D[One transaction: read backoffLevel, compute cooldown]
    D --> E[Write modelLock_model or modelLock___all, testStatus unavailable, lastError, errorCode, lastErrorAt, backoffLevel]
    E --> F[Exclude the connection, try the next account]
    F --> G[Later success: ClearLocks]
```

- Lock values are ISO-8601 UTC strings with milliseconds in the connection's JSON `data`. `lastError` is cut to 200 characters. The error text is stored for the dashboard and logged at WARN: shortened, scrubbed by the redacting channel, with provider, model, connection, status and, when a lock is written, the cooldown. A refusal of the request itself gets its own line and writes no lock.
- The account-level lock is stored under the model name `__all`, so that name is reserved: the resolver refuses it as a model (400), `Reporter.Fail` writes no lock under it, `Succeed` clears none, and the one operation that drops every lock is `ConnectionsRepo.ClearAllLocks`, a method of its own (divergence 499).
- A success (`Succeed`, `ConnectionsRepo.ClearLocks`) removes that model's lock, the account-level lock and every lock that has ended. `testStatus` returns to `active` and the error fields and `backoffLevel` reset only when no lock in the future remains.

---

## Remaining work
**The selector is built and the pipeline calls it.**

- [x] `internal/gateway/account` `Selector`: per-provider mutex, persisted counters, `Exclude`, `Prefer`
- [x] Error rules as data, then backoff and lock arithmetic on top of the existing `modelLock_*` fields
- [x] `Reporter`: `Fail` and `Succeed`
- [x] Called from the account loop
- [x] Exclusion hook for Antigravity quota (`Request.Hold`)
- [x] The circuit breaker is not a selector concern; combo order reads it (`design doc 12`)
- [x] Credential-less providers: `opencode` is chat and needs none, so a request to it is served with a virtual `noauth` account (never stored); media providers with `noAuth` or `authType: none` are served with no connection the same way

---

## Divergences

Deliberate differences from the references in this area. Numbers are stable and cited from other docs.

| # | What we do differently | Why it is better |
|---|---|---|
| 167 | Executor returns it in `Result.ResetAt`; account lock uses it in place of backoff only when in the future, capped 30 minutes, backoff level cleared. Message with no zone read as UTC+8, as reference does | Wrong or distant date cannot lock an account for days |
| 82 | One mutex per provider | No cross-provider queueing |
| 170 | 402/403 whose body names quota or balance: 429 rate-limit error, account cooled down, next tried; other 403s stay auth errors | Empty plan temporary, not a bad key |
| 443 | An Antigravity 429 whose only text is "Resource has been exhausted (e.g. check quota)" with no details is a refused prompt, not a quota: the executor does not retry it in place, sends the request once more with the system text moved into the first user turn, and answers a second refusal as a 400 that says it is not the user's quota. The 400 is request-scoped: no account locked, no strike counted | Google fingerprints `systemInstruction` and refuses the same body every time; a lock or three retries only spent the account's pace on a body that cannot pass (improvement) |
| 517 | A safety or content-policy block is request-scoped at any 4xx status except 401, 402 and 429, before any other rule, and a login's 401/403 renewal skips it. The client sees a 403 block as a 400. **Built** | The reference reads a 403 as a dead credential: it locks the account for 2 minutes, renews the token and resends the refused prompt, so one blocked prompt locked a healthy account and was sent twice |
| 518 | A `least-busy` strategy: each pick takes the connection serving the fewest requests in this process, breaking ties by the connection picked longest ago, and claims its in-flight slot inside the pick. Per-instance counts, no stored state (improvement) | The reference has `fill-first` and `round-robin` only, neither looks at load, so a burst lands on one account and meets its 429 together; claiming the slot in the same step stops a burst seeing one idle account |
| 520 | A 413 is read for the provider's quota wording like a 429. A body that names `rate_limit_exceeded`, `tokens per minute`, `requests per minute` or `exceeded your current quota` backs the model off, and a 413 about size stays request-scoped. **Built** | The reference added the same four phrases with no status limit, so a 400 whose echoed prompt held "tokens per minute" would lock an account; here the phrases keep the `Limit` flag and only the 413 joins the statuses that count, because Groq answers its per-minute token quota with a 413 and the member was otherwise retried first on every request for the whole window |
| 212 | A connection whose `testStatus` is `expired` is never a candidate, and is not the last resort either | A dead refresh token cannot serve a request, so it burns no attempt and lands no 401 lock hiding the real state; the dashboard reconnect clears it |
| 490 | A `routingEnabled` setting (default on) is the master switch for the global strategy: off, `fallbackStrategy`, `stickyRoundRobinLimit`, `comboStrategy` and `comboStickyRoundRobinLimit` are ignored while `providerStrategies` and `comboStrategies` still act; a provider with no entry runs fill-first and a combo with no entry runs fallback. The settings write refuses a gated key while the switch is off, and the dashboard disables the same fields (improvement) | The reference has only the global strategy and per-provider overrides, so an operator cannot stop global routing while keeping a local override |
| 499 | A model id of `__all` is refused at resolution and can neither write nor clear a lock, and "clear every lock" is its own method instead of the model name `*`. The reference stores the account lock under `modelLock___all` and takes the model string as it comes **(improvement)** | A client that sent `node/__all` to a failing endpoint locked the whole account, and a success on a model named `*` lifted a running quota lock; the stored keys are unchanged |

---

## Findings

One row per lesson; the decision is what the code does because of it.

| Finding | Decision |
|---|---|
| Twelve concurrent 429s store level 12, not twelve times level 1. | `Reporter.Fail` classifies with the level read inside the lock transaction. |
| A 401 or a 5xx between two 429s does not restart their backoff. | Only a backoff rule raises the level; a provider-reported reset is the one thing that clears it. |
| A slow success does not undo the failure of a faster, later request. | `Succeed` passes when the request began, and a lock written after it is left alone. |
| The upstream's own message reaches the log, not only the dashboard. | `Reporter.Fail` logs the shortened message at WARN, through the redacting channel, with provider, model, connection and status; a request-scoped refusal gets its own line. |
| A failure reported on a context the caller already gave up on writes no lock and logs a framework error. | `serveFail` stops before the report when `ctx.Err()` is non-nil: a probe, the router's question or the fusion panel that ran out of its own budget locks nothing, because the caller's timeout is not the account's fault. A timeout the router's own body budget ends, with the caller still waiting, is reported and locks as before. |
| A caller whose deadline passes during the lock write must not lose the lock. | `Reporter.Fail` and `Succeed` write on `context.WithoutCancel(ctx)` under a budget: once the decision is made, a caller that has gone neither cancels the write nor turns it into a WARN, and a wedged database cannot hold it. `serveFail` still decides whether to report at all. |
| A request refused for its key's budget has no account, and picking one to name on its usage row would spend that account's rotation. | `Peek` runs the same candidate filter, strategy and sticky read as `Select` with the write switched off: the answer is the connection the next real pick returns, and nothing is recorded. The refusal names it on the row at attempt 0. |
| The lock write's deadline must outlast the store's busy wait, or a statement still queueing for the writer is cut off (`sqlite3: interrupted`). | The budget is 15 s, at least twice the busy wait, and a test parses the DSN's `busy_timeout` to keep it that way. `Selector.recordUse` writes on the same detached budget: a use that happened must not be lost because the caller left. |
| An unreachable token service must not take a cooldown on every account tried. | A transport mint failure is passed over with no report (media already did this); a refusal still reports. |
| A request must spend one rotation turn, not two. | The format lookup is a `Peek`; only the serving pick records a use. A test pins each selected account's key to the usage row's connection for a custom node, and a unit test pins that the format lookup leaves every count at zero. |
| Picks and failover attempts must not read, decrypt and parse the whole connection list each time. | The active list is one snapshot kept for a second and dropped by any write through the same store; `ClearLocks` and the selector read it instead of the table. Another instance on a shared Postgres can pick a locked account once more, which is why it is a second and not longer. |
| A success must not clear a failure recorded in the same millisecond it began. | `Reporter.Succeed` moves the request start back one millisecond before the comparison, so a failure written in that millisecond survives, while an exact boundary start keeps the strict rule the repository test pins. The media test that races a slow success against a new lock runs twenty times green. |
| Round-robin writes drop the one-second snapshot on every pick, so each pick reloads and decrypts the list (measured 340 µs and 451 allocations a pick, against 10 µs and 43 for fill-first). | Not changed: patching one row of a shared snapshot needs its own generation, and a stale `lastUsedAt` makes rotation wrong rather than slow. The measurement is recorded so a change can be judged on a number; `Get` still reads the list first. |
| Only a spent Claude window locks an account for its window; other Claude 429s must not lock. | A rejected unified window locks for the window's own reset up to 7 days and an hour; everything else on that login is request-scoped. `TestClaudeVerdict`, `TestAClaudeQuotaLockFollowsTheWindowNotTheThirtyMinuteCap`, `TestAClaudeQuotaRejectionLocksTheAccountForItsWindowAndAnotherAnswers`, `TestAClaudeRefusalOfOneRequestLocksNoAccount` |
| A refusal under the account lock's own name must not return silently. | It logs the refusal like every other, then locks nothing. |
| A token-service outage must not count against the provider's breaker once per account. | An endpoint that cannot be reached counts once per request, and a token mint that cannot be reached counts not at all, since the provider's own endpoint never failed. `TestATokenServiceOutageNeverReachesTheProvidersBreaker`, `TestAnUnreachableEndpointReachesTheBreakerOncePerRequest` |
| A provider's refusal of one prompt must not cost the account its place. | `Refuse` rules sit above every other rule, and `Refusal` is the one check the 401/403 renewal asks, so the table is the single judge. `TestClassifyTable`, `TestASafetyBlockOnALoginIsNotRenewedAndResent`. |
| A burst of concurrent requests must not all choose the same idle account. | `least-busy` reads the counts and claims the slot in one step under one memory-only mutex, and the pipeline gives a claimed slot back on every path that ends before a send (a pinned account that is not a candidate, a refused pace, an unknown model). |
| A request-scoped 4xx (an `invalid_request_error` event) after stream content must not count against the model's breaker. | The stream path asks `account.Classify` whether the failure is request-scoped before it tells the breaker, the rule the non-stream path already uses. `TestAnInStreamRefusalAfterContentIsNotCountedAgainstTheModel` |
| A limit reset outside the router must free the account before the stored deadline, and the Codex probe must not ask every locked account every minute. | `lockRecovery` (`internal/providers/lock_recovery.go`) asks a provider whose usage can say so, Codex every 3 minutes and a Claude login every 5, and only about a connection that is active, locked and last failed with a 429. It runs before a request reports every account limited, and in the background while another account serves (`Selection.Locked`, `Recoverer.Hint`, at most four reads at once). A read that finds room clears the lock with the probe's start as `since`, so a failure that landed during the read keeps it, and the row is read again before the clear is claimed. The background read hangs from the process's lifetime context, so shutdown ends it. `quota.Room` is the one test of room: every bounded window for Codex and the others, and a reading with no bounded window (all unlimited, or no total) shows none, so it frees nothing; for Claude the session, the week and the model's own family window, the family named by letters and digits alone ("claude opus 4.5" is `claude-opus-4-5`). `Connection.RateLimited` is the one test of a 429 last failure. `TestAHintedProbeEndsWhenTheRecoverysLifetimeEnds`, `TestOnlyA429LockOfARightfulAccountIsProbed`, `TestAFailureRecordedDuringTheProbeKeepsTheLock`, `TestAHintProbesInTheBackgroundAndNeverWaitsForTheRead`, `TestALockedAccountBesideAServingOneIsOnlyHintedAbout`, `TestClaudeHasRoomWhenNoWindowThatCoversTheModelIsSpent`, `TestRoomIsEveryWindowUnderItsShare` |
| The dashboard's usage read must not show room while the 429 lock stays. | A read of a connection whose last failure was a 429 is forced fresh and releases each lock the reading frees, every model judged alone and the account lock as the whole (`ConnectionsRepo.ReleaseLocks`); a connection with no lock left is made healthy again only when the account as a whole has room. A spent Claude refill clears the account's locks, as a Codex credit does. `TestAUsageReadThatShowsRoomReleasesA429Lock`, `TestAUsageReadLeavesARefusedTokenAndAnUnlockedAccountAlone`, `TestASpentClaudeResetFreesTheAccountsLocks`, `TestReleaseLocksJudgesEachLockOnItsOwn` |
