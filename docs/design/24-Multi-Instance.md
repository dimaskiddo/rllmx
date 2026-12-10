# Design 24: Running More Than One Instance

**Status:** partial. The supported topologies and the per-instance state are written down, and the two correctness gaps that had a shared home are closed; health and breaker state stay per instance by design. The multi-instance tests run in one process over a shared cache and one database; a real two-process run on PostgreSQL and Redis (`make test-pg`) is the evidence still owed.

## Supported topologies

| Topology | Status | Notes |
|---|---|---|
| One instance, SQLite | Supported | The default. A file lock on `DATA_DIR/rllmx.lock` refuses a second server on the same data directory |
| One instance, PostgreSQL | Supported | |
| N instances, PostgreSQL, no Redis | Supported with limits | Account locks and rotation counters are shared through the database. Every cache and every item marked "per instance" below is not. A dashboard sign-in needs sticky routing |
| N instances, PostgreSQL, Redis | **Recommended** | As above, plus the settings, key, model, response and limiter caches are shared, and a purge on one instance reaches the others |
| N instances, one SQLite file | **Unsupported** | The lock only covers one `DATA_DIR`. Two data directories pointing `DB_DATABASE` at one file bypass it, and every in-memory item below diverges with nothing to reconcile it |

Put the instances behind a load balancer with **sticky routing for the dashboard** (any stable key: the session cookie, or the client address). The API routes need none: a client request is self-contained.

## State inventory

Each item is one of three kinds: **shared** (its source of truth is the database or a shared cache, so every instance sees it), **per instance** (memory in one process), or **per instance with a shared floor** (memory, plus a copy another instance can read).

| State | Where | Kind | What a second instance sees |
|---|---|---|---|
| Account locks (`modelLock_*`), backoff level, error state | `providerConnections.data` | Shared | The same lock, as soon as it reads the row. The selector reads rows per request |
| Round-robin position and sticky counters of accounts | `providerConnections.data` | Shared | Written under a per-provider semaphore that is in memory: two instances can both take the same slot, which costs rotation accuracy and nothing else |
| Settings, API keys, the model snapshot | Database, with a 5 s snapshot and the `settings`, `apikeys` and `models` cache groups | Shared | A write on one instance purges the cache group, which every instance on one Redis sees. With no Redis the others see it after the snapshot's TTL |
| Usage and analytics rows | Database | Shared | The writer batches in memory, so the live feed and a budget meter read the rows already written plus this instance's queue |
| Provider health and breaker | `internal/gateway/health`, memory | Per instance | Each instance learns from its own failures: five in a row open its breaker. It only changes routing preference, never access, and a restart starts clean |
| In-flight counts, and the `least-busy` pick order built on them | memory | Per instance | The usage page shows this instance's. A `least-busy` pick balances only the requests this instance is serving, and the "picked longest ago" tie-break is this instance's own sequence, so N instances each spread their own traffic and a shared account can still be busy through another instance |
| Combo rotation and smart sticky choice | memory | Per instance | The combo starts at a different member on each instance. A smart choice is re-made once on the other instance |
| Guardrail policy and masked values | `internal/gateway/guardrail`, memory | Per instance | The policy is read from the settings row, so a write reaches every instance within 5 s. The vault that maps a masked value to its token lives for one request on one instance and is never shared or stored |
| Key and address admission (rate buckets, concurrency slots, the waiting line) | `internal/access/quota`, memory | Per instance | Each instance admits up to the full limit, so N instances admit N times `rpmLimit`, `tpmLimit`, `concurrencyLimit` and `AUTH_IP_RATE_LIMIT_RPM`, and a request waits only in the line of the instance that received it. Nothing is shared through Redis, because a strict first-in-first-out line cannot be held across processes. Divide a limit by the instance count to keep a total |
| Combo first-token grace | `internal/gateway/combo`, memory | Per instance | A member that timed out is skipped only by the instance that saw it, and a restart forgives every member |
| Uptime heartbeat | `internal/providers`, memory | Per instance | Each instance pings its own `UPTIME_HEARTBEAT_URL` and checks its own store and listener, so a monitor entry is one instance's. Give each instance its own push URL; one shared URL stays quiet only when every instance has stopped |
| Login, API-key and metrics lockout | memory floor plus the `limiter` cache group | Per instance with a shared floor | A lock is copied to the shared store; the failure count is not. With N instances a caller gets up to N times five tries before the first lock, then every instance honours the lock within two seconds |
| SAML assertion replay set | memory floor plus the `limiter` cache group | Per instance with a shared floor | An assertion id is claimed with one atomic add, so a captured response cannot be presented to a second instance |
| OIDC and SAML pending sign-ins | memory | Per instance | **A sign-in must finish on the instance that started it.** Sticky routing is required |
| Dashboard OAuth login sessions (provider logins) | memory | Per instance | Same: start and callback on one instance |
| Upstream pacer | memory | Per instance | Each instance paces at `UPSTREAM_RATE_LIMIT_RPM`, so N instances send up to N times the rate |
| Semantic index of the response cache | memory | Per instance | An entry is found only on the instance that stored it (divergence 461). The exact layer is shared through Redis |
| Metrics | memory | Per instance | Scrape every instance and sum |
| Maintenance jobs (purge, rollups, vacuum) | each instance | Idempotent | Every instance runs them; on PostgreSQL two running at once do the same work twice. `SCHEDULED_ENABLED=false` on the extra instances leaves only their start-up pass |
| Agent CLI versions | memory | Per instance | Each instance reads the registry for itself and keeps the value in its own memory, so the version job runs on every instance even with `SCHEDULED_ENABLED=false` |

## What was closed

- The login limiter now does what design 20 said it did: each lock is copied to the `limiter` group under the SHA-256 of the client key (an address never reaches Redis), a success deletes it, and `Locked` reads the larger of the local and the shared lock, re-reading the shared copy at most every two seconds. Redis down means the in-process lock alone, never a lifted lock.
- The SAML replay set claims each assertion id in the same group with an atomic set-if-absent, so replaying a captured assertion against another instance fails. Redis down means the in-process set alone.
- `cache.Cache.Add` (atomic claim, fail open) and `cache.Cache.Shared` (does a shared store exist) are the two additions both use.

## Not done on purpose

- Health and breaker state are not shared. Sharing them puts a Redis or database write on the request path for a preference that each instance relearns in five failures. The cost is a few extra attempts against an unhealthy provider, once per instance.
- There is no leader election. Maintenance is idempotent; electing one instance would add a failure mode for no correctness gain. A deployer who wants one instance to own the schedule sets `SCHEDULED_ENABLED=false` on the others (design doc 15); the agent version job is the exception and keeps its own cron, because what it refreshes lives in one process's memory.
- Only one start runs while the timestamp format changes. The first start of this build converts every stored timestamp to the server's zone; an older instance still running reads an offset value as unparseable, and an unparseable lock counts as no lock. Stop the whole fleet, start the new build once, then scale out (design doc 15).
- There is no shared pending sign-in store. It would move a secret (the PKCE verifier and nonce) into Redis; sticky routing keeps it in one process.

## Verification

| Check | Where |
|---|---|
| Two limiters over one cache share a lock, end it on time, clear it on success, never write an address, survive the store failing | `internal/access/auth/limiter_test.go` |
| Two replay sets over one cache admit an assertion once, also under concurrency; no Redis stays per process | `internal/access/saml/request_test.go` |
| `Cache.Add` claims once across instances and never refuses what it could not check | `internal/platform/cache/cache_test.go` |
| A lock one selector's reporter writes is honoured by another selector on the same database; twelve concurrent failures from two reporters leave one lock | `internal/gateway/account/select_test.go`, also run by `make test-pg` |
| Two real processes on one PostgreSQL and one Redis | Maintainer, not run |

## Findings

| Finding | Decision |
|---|---|
| Design 20 and design 02 said the login limiter kept a Redis copy, and no code did, so each instance gave a guesser a fresh budget. | The limiter copies each lock to the shared store (4.95). |
| The SAML replay set was per process, so a captured response could be presented once on each instance. | The set claims the id in the shared store first (4.95). |
