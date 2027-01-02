# Design 15: Storage (`internal/store/repository/`, `internal/store/dialect/`, `internal/store/document/`)

**Status:** unverified. Built and tested on SQLite; the PostgreSQL run below is the missing evidence.

Two databases, SQLite (default, 9router's format) or PostgreSQL, both reached through `internal/store/sqldb`.

| Piece | What it gives |
|---|---|
| `sqldb.Conn` | `Select`, `Insert`, `Delete`, `Statement`, `Exec`, `Transaction`, `WithContext`, `Close`, and the catalog questions (`HasTable`, `Columns`, `Indexes`, `Sql`), the interface for every 9router table |
| `sqldb.Open` | `database/sql` with sqlx scanning over modernc's SQLite driver or pgx; one pool per connection, sized by `DB_MAX_OPEN_CONNS` (8 on SQLite, 32 on PostgreSQL), idle equal to open, 1 h lifetime |

SQL is written once with `?` and `dialect.Rebind` rewrites it for PostgreSQL (quoted text skipped), because PostgreSQL knows only `$1, $2`. `dialect` owns the stored-value formats and `document` the byte-preserving JSON editor, so a package outside the store imports those two.

| Connection | Holds | Schema |
|---|---|---|
| `sqlite` or `postgres` | Configuration (the writer) | The 9router schema, the compatibility contract |
| `sqlite_ro` | Configuration, read-only (`mode=ro`, `query_only`, no WAL pragma) | Commands that must not write: `db:check`, and the analytics key lookup that `db:import-analytics` builds before the import |
| `sqlite_backup` | Configuration, read-only (`mode=ro`, no `query_only`, no WAL pragma) | `db:backup` only: SQLite refuses `VACUUM INTO` under `query_only`, and `mode=ro` already stops every write to the source |
| `sqlite_analytics` or `postgres_analytics` | Usage rows | RLLMx's own |

### 15.1 Main Store

SQLite at `${DATA_DIR}/db/data.sqlite` (`storage/app/db/data.sqlite`), or PostgreSQL via `DB_*`. `DB_CONNECTION` (default `sqlite`) must be `sqlite` or `postgres`; anything else stops the start. `internal/config/database.go` declares `sqlite`, `sqlite_ro`, `sqlite_backup`, `sqlite_analytics`, `postgres`, `postgres_analytics` with their DSNs; `data.Connect(name)` opens one, and every caller owns its pool. `DB_DATABASE` and `DB_DATABASE_ANALYTICS` name them.

| Backend | Driver | Notes |
|---|---|---|
| SQLite | `ncruces/go-sqlite3` (CGO-free, `database/sql`) | `DB_DATABASE` points at the 9router file. The driver sets no pragma, so the DSN carries them: `busy_timeout(5000)`, `journal_mode(WAL)`, `synchronous(NORMAL)`, `foreign_keys(ON)`, `temp_store(MEMORY)` on each connection, plus `_txlock=immediate` (every `Transaction` starts `BEGIN IMMEDIATE`). `secure_delete` is `ON` for `data.sqlite` (sealed secrets) and `FAST` for `analytics.sqlite` (metadata only, design doc 16): a delete zeroes content there only where it costs no extra write. A `PRAGMA` runs through `Statement` or `Select`; its value cannot be bound. `SQLITE_DQS 0`, so string literals use single quotes |
| PostgreSQL | `jackc/pgx/v5` (`database/sql` adapter, extended protocol) | Same tables. JSON stays `TEXT`. Types follow the driver. Only the additive plan creates DDL (see "No implicit DDL") |

| Rule | Detail |
|---|---|
| Writes | A read-then-write runs in `Conn.Transaction(...)`; a returned error or a panic rolls back |
| Raw SQL | Plain SQL with `?` (rebound for PostgreSQL) through `Select`, `Insert`, `Delete`, `Statement`. Every table and column is quoted and named exactly as stored. A row struct tags every selected column `db:"camelCase"`: outside a transaction the scanner ignores an untagged column, inside one it fails with `missing destination name` |
| Lookups | A one-struct `Select` finding no row returns `sql.ErrNoRows` and logs an error holding the bound arguments. A lookup by secret (an API key) selects into a slice and checks its length |
| Row types | Plain structs, never models, every table including analytics. A timestamp is a `string` (`TEXT`, `2006-01-02T15:04:05.000+07:00`: the server zone with its offset, `Z` when that zone is UTC); a boolean binds as 0 or 1. No mapper converts anything |
| No implicit DDL | Nothing creates, alters or drops a shared table by itself. An additive plan is computed first from `sqlite_master`/`information_schema` and the index lists; when nothing is missing nothing is written. Otherwise the plan's idempotent DDL is applied and a second transaction seals plain secrets and writes the check row; a start that stopped between the two finishes the work. There is no migration runner, and a `migrations` table an older database carries is left untouched and never read |
| Helpers | Sealing at the storage boundary, `kv` scopes with exact key formats, unknown JSON keys kept, NUL bytes stripped and the timestamp format are thin wrappers in `internal/store/repository` and `internal/store/sealer` around the connection call |
| Tests | One suite, one engine per run: SQLite by default, PostgreSQL when `TEST_PG_DSN` names a server (`make test-pg`). `tests.UsingPostgres` selects, `tests.OpenAny` opens; PostgreSQL gets one schema per test, created and dropped by the helper. A test green on SQLite and broken on PostgreSQL stays invisible until the variable is set |
| Tests that stay SQLite | `tests.RequireSQLite` skips a test whose subject only exists in a file: `VACUUM INTO` backups and `OpenSnapshot`, `ExportPlain`, `Vacuum`, the WAL checkpoint, the pragma reads (`integrity_check`, `auto_vacuum`), the byte-for-byte `dumpTables` comparisons, and reopen-by-file. Each call site states why. Everything else, including the schema plan, migration, sealing, every repository, `Tx` and its advisory lock, `Check` and the analytics store, runs on both |
| Fixture | `internal/store/repository/fixture_test.go` opens a copy of a real 9router database from `references/data.sqlite` (or `RLLMX_FIXTURE`). Skips when absent; never writes the original and checks its size and mtime after. Proves the additive plan is empty, that reading writes nothing, that a written row keeps every column but `updatedAt`, and that migration seals every plain secret |
| Dependencies | `tidwall/gjson` and `sjson` (row editing, below), `gofrs/flock` (the data lock), `joho/godotenv`; approved in `docs/ARCHITECTURE.md` (Approved Modules) |

### Tables

DDL follows the reference (`src/lib/db/schema.js`, pinned in `PARITY.md`). Every column is `TEXT` unless noted; `INTEGER` is `BIGINT` on PostgreSQL. Index names are the reference's.

| Table | Columns | Indexes |
|---|---|---|
| `_meta` | `key PK`, `value NOT NULL` | |
| `settings` | `id INTEGER PK CHECK (id = 1)`, `data NOT NULL` | |
| `providerConnections` | `id PK`, `provider NOT NULL`, `authType NOT NULL`, `name`, `email`, `priority INTEGER`, `isActive INTEGER DEFAULT 1`, `data NOT NULL`, `createdAt NOT NULL`, `updatedAt NOT NULL` | `idx_pc_provider (provider)`, `idx_pc_provider_active (provider, isActive)`, `idx_pc_priority (provider, priority)` |
| `providerNodes` | `id PK`, `type`, `name`, `data NOT NULL`, `createdAt NOT NULL`, `updatedAt NOT NULL` | `idx_pn_type (type)` |
| `apiKeys` | `id PK`, `key NOT NULL UNIQUE`, `name`, `machineId`, `isActive INTEGER DEFAULT 1`, `createdAt NOT NULL`, `accessRestricted INTEGER DEFAULT 0`, `accessAllow`, `expiresAt` (the reference's column, added to an older file on open; read in any UTC offset and left out of the zone conversion below) | `idx_ak_key (key)` |
| `combos` | `id PK`, `name NOT NULL UNIQUE`, `kind`, `models NOT NULL`, `createdAt NOT NULL`, `updatedAt NOT NULL` | `idx_combo_name (name)` |
| `kv` | `scope NOT NULL`, `key NOT NULL`, `value NOT NULL`, `PRIMARY KEY (scope, key)` | `idx_kv_scope (scope)` |

`accessRestricted` and `accessAllow` are the only columns an older file may lack; the migration adds them.

**Go-only tables.** Created beside the compatibility set by their own migrations (numbers 100 and 101). A 9router database gains them on open and every row it already had is untouched; the migration plan and the repair pass walk them like any other table, but a fixture of the 9router layout is measured against the compatibility set alone.

| Table | Columns | Indexes |
|---|---|---|
| `users` | `id PK`, `username NOT NULL UNIQUE`, `email UNIQUE` (NULL when empty), `password NOT NULL` (the bcrypt hash), `provisioned INTEGER DEFAULT 0`, `createdAt NOT NULL`, `fullName` and `ssoName` (NULL when empty; added columns) | the two unique constraints |
| `userKeys` | `keyId PK`, `userId NOT NULL` | `idx_userkeys_user (userId)` |
| `replayEntries` | `key PK` (a hash, never a bare id), `payload NOT NULL` (sealed, additional data `rllm/v1/replayEntries/<key>`), `expiresAt INTEGER NOT NULL` (ms), `sizeBytes INTEGER NOT NULL` | `idx_replay_expires (expiresAt)` |

**Legacy usage tables.** 9router also has `usageHistory`, `usageDaily` and `requestDetails`, and a `proxyPools` table.

| Table | What we do |
|---|---|
| `usageHistory`, `usageDaily`, `requestDetails` | Never created, never written; `db:import-analytics` reads them, `--drop-old` removes them |
| `requests` feature columns | `savers` and `skills`, `TEXT`, added to the analytics store with the trace work. Additive: an older analytics file gains both on open, and the rows written before the change read back empty |
| `proxyPools`, `proxyPoolFitness` | Never created; an existing table keeps its rows untouched |
| Migration 5 | Belonged to `proxyPools` and stays retired, so later tables keep the names a database already recorded |

### JSON Shapes

| Where | Content |
|---|---|
| `providerConnections.data` | `displayName`, `accessToken`, `refreshToken`, `idToken`, `apiKey`, `expiresAt`, `expiresIn`, `lastRefreshAt`, `projectId`, `testStatus`, `lastError`, `errorCode`, `lastErrorAt`, `backoffLevel`, `lastUsedAt`, `consecutiveUseCount`, dynamic `modelLock_<model>`, `providerSpecificData` (copilot token, base URL, API type, account id, device id, enabled models, assigned model). The five per-connection proxy keys are removed by the import and by the start of a database that carries them (design 14, D214) |
| `providerNodes.data` | prefix, base URL, API type |
| `combos.models` | JSON array |
| `kv` scopes | `modelAliases`, `customModels` (key `providerAlias\|id\|type`; a flag missing from its `caps` is undeclared, not off, and a learned vision flag is written here with `sjson` so the row's other fields survive), `mitmAlias`, `pricing`, `disabledModels`, `providerModels` (key = provider id, value `{provider, models: [{id}], syncedAt}`, written by the scheduled model-list sync). Go-only scopes use the prefix `rllm`: `rllmKeyLimits` (key = API key id), `rllmSkillKeys` (key = skill id, value = the settings keys it owned), `rllmAuth/sessionEpoch`, `rllmCrypto/check` |

### Row Editing

| Rule | Detail |
|---|---|
| Unknown fields | Kept on every write. A row is edited in place with `tidwall/sjson` after `gjson.Valid` confirms it parses (`sjson` returns garbage on corrupt input without an error), so other bytes are untouched (checked with big numbers and unicode) |
| Duplicate top-level key | The row counts as corrupt: `sjson` edits the first, a JavaScript reader takes the last |
| Key addressing | Backslash-escape every ASCII byte that is not a letter, digit, `_` or `-` (22 key shapes checked), so `google/gemma-4-31b-it:free` is one top-level key |
| String encoding | Without HTML escaping, as the reference does (`sjson` would turn `<`, `>`, `&` into `<` and friends) |
| Ids | v4 UUIDs from `google/uuid` |
| Create | Keeps whitelisted fields, takes `priority = MAX + 1` for its provider. A create that names a rank (`ConnInput.Priority`, 1 or more) is placed there and the provider's list is renumbered (divergence 548). A create that overwrites an existing name keeps that row's place and ignores the rank |
| Update | Merges only the patched keys. `testStatus` to `active` clears the error fields, sets `backoffLevel` 0 and nulls every `modelLock_*` |
| Priorities | Renumbered 1.N only on a priority update, a create that names a rank, or a delete. An updated row takes the rank it asked for, or the last place when that is past the end; an unranked row sorts last, as in every list; other ties go to the most recently updated (divergence 548) |
| Dedup on create | OAuth by email; Codex also by `chatgptAccountId`; others by workspace id or `username` with both sides present; API keys by provider and name (`ErrNameConflict` when overwriting is refused) |
| Atomic helpers | `MarkUnavailable`, `ClearLocks`, `TouchUsage`, `UpdateCredentials` each read and write in one transaction. This closes four reference races: backoff level read outside the write, lost counter increments, clearing from a stale snapshot, replacing `providerSpecificData` from the caller's copy |
| Corrupt rows | A list returns a corrupt connection flagged `Corrupt` with raw text; every write refuses it (`ErrCorruptRow`); refresh, lock and backoff skip it. A restricted key whose `accessAllow` does not parse allows nothing; an unrestricted one stays unrestricted |

### Sealed Secrets (`internal/store/sealer`, format owner; divergences 139 to 141)

| Item | Detail |
|---|---|
| Value | `enc:v1:` + unpadded base64url of `nonce(12) \|\| AES-256-GCM ciphertext+tag`. Stays a string, so TEXT columns and JSON string fields keep their types |
| Keys | `DB_ENCRYPTION_SECRET`: 64 hex characters, required. HKDF-SHA256 derives two subkeys: info `rllm/v1/aes-gcm` (cipher) and `rllm/v1/nonce` (synthetic-nonce HMAC) |
| `Seal` | Random nonce |
| `SealFixed` | Nonce is `HMAC-SHA256(nonceKey, aad \|\| 0x00 \|\| plain)[:12]`. Used only for `apiKeys.key`, so the unique index and `WHERE "key" = ?` still work; it leaks only equality |
| Binding | Additional data names the place: `rllm/v1/apiKeys/key`, `rllm/v1/providerConnections/<id>/<path>`, `rllm/v1/settings/<field>`, `rllm/v1/check`. A ciphertext moved to another row or field does not open |
| Sealed | `apiKeys.key`; connection `data`: `apiKey`, `accessToken`, `refreshToken`, `idToken`, `sessionToken`, `copilotToken`; `providerSpecificData`: `apiKey`, `sessionToken`, `copilotToken`, `accessKeyId`, `secretAccessKey`, `mimoPassToken`, `cookie`, `clientSecret`, `opendesignControlKey`, `dpopJwk.d` (the private scalar of a device key); `settings.oidcClientSecret` |
| Not sealed | `password` (bcrypt hash), `mitmSudoEncrypted` (never read) |
| Boundary | Sealing happens in `internal/store/repository` only. A write keeps the stored ciphertext of an unchanged value, so untouched rows stay byte-identical. A field that does not open marks a connection `Corrupt` or a key `Unreadable` |

```mermaid
flowchart TD
    A[repository.Open] --> B{Secret set and check row matches?}
    B -- No --> X[Refuse before any write]
    B -- Yes --> C[Plan schema change and sealing]
    C --> D{Anything to change?}
    D -- No --> Z[Write nothing]
    D -- Yes --> E[Backup: pre-encryption-* if plain secrets, else schema-change-*]
    E --> F[Framework migrator applies the missing tables, columns and indexes]
    F --> G[One transaction: seal plain secrets, write the check row]
    G --> H[SQLite: VACUUM and WAL truncate, secure_delete on]
```

- One backup, then two atomic steps. The migrator gives each migration its own transaction and cannot share one with sealing, so sealing is repeatable: a start that stopped between them finds the schema current and seals what is still plain. The backup precedes both.
- The same transaction converts stored timestamps still in another zone: every TEXT timestamp column, `_meta.migratedAt`, and the connection `data` keys that hold a time (`modelLock_*`, `lastErrorAt`, `lastTested`, `lastUsedAt`, `expiresAt`, `lastRefreshAt`, `rateLimitedUntil`, `lastPingAt`, `lastPingedResetAt`, `providerSpecificData.agentKeyExpiresAt`). The pass is idempotent, so no marker is needed: a converted row renders to itself, the next start counts zero and writes nothing. A zone change takes one `local-timestamps-*` backup, which is never pruned. A numeric `expiresAt` and a sealed value are left as they are, a value already at the server's offset is left byte for byte whatever its precision (a row written without milliseconds is not rewritten, or backed up for, on a UTC host), and a data-only rewrite never moves `updatedAt`. Rows ordered by `createdAt` compare as text, which is wrong only inside a daylight-saving fall-back hour; instances that share one PostgreSQL share `TZ`.
- A failed backup aborts. Rows with damaged JSON are left alone with a warning.
- `pre-encryption-*` is never pruned; `schema-change-*` is pruned to 3.
- PostgreSQL converts too, with a `pg_dump` warning. The read-only open used by commands never converts.
- `rllmx db:export-plain` (asks the dashboard password, SQLite only, built on the `ExportPlain` store function) writes a `VACUUM INTO` copy with every secret opened and the `rllmCrypto` rows removed and the `replayEntries` rows emptied (they are sealed under this secret and the previous program has no such table).
- Old usage tables keep the plain keys they always had; `import-analytics --drop-old` removes them.

### Schema Handling

| Item | Detail |
|---|---|
| `_meta` keys | `schemaVersion` 1 (migration level), `backupSchemaVersion` 2 (gates the pre-change backup). `appVersion`, `migratedAt`, `totalRequestsLifetime` are 9router bookkeeping: on an existing database rllmx never changes `schemaVersion`, `backupSchemaVersion` or `appVersion` and does not bump the counter (it lives in the analytics store). The Go-only tables are part of the same additive plan, not a migration table |
| Fresh database | `_meta` empty or missing. Stamped `schemaVersion` 1, `backupSchemaVersion` 2, `appVersion` `rllmx-<version>` and `migratedAt`, each only when absent, so 9router opens it as migrated |
| Plan first | Compute missing tables, columns and indexes. Nothing missing and the check row present means nothing written and no backup. Otherwise backup, then the plan's own forward-only DDL is applied (one statement per table, column or index). Never drop, rename or retype. An added column is nullable or has a `DEFAULT` |
| Newer database | A newer `backupSchemaVersion` starts read-write only on known tables and columns, with a warning |
| Backup | `VACUUM INTO` a full copy at `db/backups/<label>-rllmx-<version>-<YYYYMMDD-HHMMSS>/data.sqlite`, directory `0700`, file set to `0600` afterwards (the copy follows the umask). Three newest automatic backups kept; `rllmx db:backup` never prunes. Includes `requestDetails` when present. PostgreSQL: use `pg_dump` |
| Unknown objects | `proxyPools`, `proxyPoolFitness`, `sqlite_sequence`, a stale `sqlite_stat1` are left alone; `PRAGMA optimize` may add `sqlite_stat1/4`, which comparison tests ignore |
| Names | Go-only tables use plain identifiers (letters, digits, underscore), so 9router's backup, which interpolates names unquoted, still works on a shared file |
| PostgreSQL columns | `information_schema.columns` filtered by `table_schema = current_schema`, exact names; the migrator's `addColumn` uses `ADD COLUMN IF NOT EXISTS` |

**Ownership in the container:** the image runs as uid 1000, gid 1000 and owns only `storage/`; the binary and `.env` are root-owned, so the process cannot replace its own file. A bind-mounted `DATA_DIR` must be writable by uid 1000, and a start that cannot create its folder names the path and the refusal.

**Files in `DATA_DIR`:** `jwt-secret`, `machine-id`, `db/data.sqlite`, `db/analytics.sqlite`, `db/backups/`, `db/analytics-backups/`, `skills/`, `model-catalog.json` (version 3; a copy another build wrote is rebuilt), `rllmx.lock`. Directories `0700`, files `0600`. `DATA_DIR` defaults to `storage/app`; logs sit in `storage/logs` (`rllmx.log`), so `storage/` is the one volume to keep. The main store holds only router configuration.

**Seeding and import.** `rllmx db:import-config` seeds an empty store from a 9router database (`internal/store/importer`); `rllmx db:import-analytics` moves old usage history. Steps and rules: `docs/WORKFLOWS.md`.

### 15.2 Analytics Store (`internal/store/analytics/`)

| Item | Detail |
|---|---|
| Location | SQLite `${DATA_DIR}/db/analytics.sqlite`, created with `auto_vacuum=INCREMENTAL` (verified on open, warning if another mode). PostgreSQL: schema `rllmx_analytics` on the main server or the database named by `DB_DATABASE_ANALYTICS`, created before its tables (`Schema` has no create-schema call, so `CREATE SCHEMA IF NOT EXISTS` goes through `Statement`; `HasTable` looks in every schema, so PostgreSQL names are schema-qualified) |
| Planning | The analytics tables are planned and created by their own idempotent pass in `internal/store/analytics`; this file can be deleted and recreated on its own |
| Privacy | The row type has no field for a body, header, prompt or upstream message; a test fails if one is added. Writing is unconditional |
| `errorClass` | One of `none`, `auth`, `access_denied`, `key_quota`, `rate_limit`, `quota`, `invalid_request`, `not_found`, `no_account`, `upstream_5xx`, `network`, `timeout`, `stream_stall`, `truncated`, `connection_lost`, `client_closed`, `capacity`, `expired`, `unknown`; anything else is stored as `unknown`. `capacity` and `expired` are the two the pipeline writes for a pacer refusal and a reconnect-needed account; `truncated` is a stream that ended without a finish, and `connection_lost` one whose body read failed after it started answering |
| API key | Stored by id and `apiKeyName` (copied at write time, 64 characters, control characters removed; the only free text), never the secret |
| `estimated` | `1` when token counts were guessed because the provider reported none; old rows read 0 |

| Table | Columns |
|---|---|
| `requests` | `id` (integer PK, identity on PostgreSQL), `ts` (unix ms), `requestId`, `apiKeyId`, `apiKeyName`, `connectionId`, `provider`, `model`, `endpoint`, `sourceFormat`, `status`, `errorClass`, `stream`, `cached`, `estimated`, `promptTokens`, `completionTokens`, `cachedTokens`, `cacheWriteTokens`, `reasoningTokens`, `cost`, `latencyMs`, `ttfbMs`, `comboName`, `attempt`, `importId` (unique, null for live rows) |
| `rollupHourly`, `rollupDaily` | Key `(bucket, provider, model, connectionId, apiKeyId, endpoint)`, every dimension `NOT NULL DEFAULT ''`; sums `requests`, `errors`, the five token counts, `cost`. Absolute epoch-ms buckets: an hour bucket is a whole hour of the timeline, a day bucket is local midnight, so the daily chart labels and the stored key agree |
| `meta` | Lifetime request counter |

Indexes on `requests`: `(ts)`, `(apiKeyId, ts)`, `(connectionId, ts)`, `(provider, model, ts)`. A column an older file lacks is added on open: plan first, no write when current, SQLite backed up first (`${DATA_DIR}/db/analytics-backups/`, `0700`/`0600`), a failed backup aborts.

**Writer.** `Enqueue(Record) bool` never blocks; a closed writer or a full queue (10,000) drops the row and counts it.

- One goroutine flushes at 500 rows or 1 s, in one transaction: insert, pre-aggregate, upsert rollups in sorted key order.
- A failed flush drops that batch and logs it.
- `Close(ctx)` stops accepting, then drains until the context ends.
- Measured: a burst sized to the queue is kept; sustained traffic above the write rate shows in the drop counter.

**Opening another file.** The legacy import, `--drop-old` and any test need a second SQLite connection.

- `repository.Opener` builds one; `providers.SQLiteOpener` registers a fresh `database.connections.<name>` key per call, because the framework caches a built connection by name for the process's life (a shared name would hand every caller the first file it opened).
- The pool is closed through `Conn.Close`.
- The db commands take the same opener through `commands.Deps`, and both stores open through `data.OpenAnalytics`, so a command sees the file the server sees.

**Retention.** `ANALYTICS_RETENTION_DAYS` (90) prunes `requests` and `rollupHourly` in batches. `rollupDaily` is kept, so long charts and key quota totals stay correct.

### 15.3 Maintenance

Jobs are registered by `data.NewJobSet` and started by the schedule runner in `bootstrap/schedule.go` (robfig/cron). They run in the server process and stop with it.

- Each event is named and uses `SkipIfStillRunning`; the framework always recovers a job panic.
- The scheduler has no jitter and no clock injection of its own, so a job takes its start offset and clock as arguments (a fake in tests), watches the process context, and keeps its last start, end and error in memory for the API.
- The crons come from `SCHEDULED_CRON_HOUSEKEEPING`, `SCHEDULED_CRON_ANALYTICS_RETENTION` and `SCHEDULED_CRON_AGENT_VERSION`, read once by `settings.LoadSchedule` with the scheduler's parser: a value the parser refuses falls back to the default and is reported at start. `SCHEDULED_CRON_VACUUM` is retired: still accepted so an existing file starts, and reported at start as no longer used. `SCHEDULED_ENABLED=false` registers no event at all and leaves only the start-up pass, which is what a second instance of a shared database wants. The agent version job is per instance, so it stays registered and runs its own cron even with the upkeep off.
- Times are the server's local zone: `app.timezone` is `carbon.Local`, so `TZ` or the host zone decides, and a `CRON_TZ=` prefix overrides one expression. Stored timestamps are written in that same zone with its offset, and day buckets cut at its midnight.
- Shutdown waits for a running job with no limit, so jobs stay short. A failing job is logged and kept in memory and never blocks start.
- The start-up pass runs a job once after the gate opens, except those marked to wait for their cron: the vacuum and the retention prune. A restart therefore costs one `PRAGMA optimize` per file, never a file rewrite, a statistics rewrite or a batch delete. `SCHEDULED_ENABLED=false` keeps exactly that pass.
- The server logs one `schedule started jobs=N timezone=...` line and each job's cron, offset and next run in local time (`schedule disabled; start-up maintenance only` instead when it is off), and the deleted row count of a prune that removed anything. A successful run is otherwise silent; a failure logs at Warning.

| Job | Schedule | Work |
|---|---|---|
| Housekeeping | `SCHEDULED_CRON_HOUSEKEEPING` (02:00 daily, offset 15 min) and at start | `PRAGMA optimize` on the main SQLite file. SQLite only |
| Vacuum | Housekeeping, at the hour | Full `VACUUM` of the main SQLite file, only when more than 5% of its pages are free. SQLite only: PostgreSQL has autovacuum and two instances would repeat the work. Never at start |
| Analytics housekeeping | Housekeeping, offset 30 min and at start | `PRAGMA optimize` on the usage file. SQLite only |
| Analytics prune | `SCHEDULED_CRON_ANALYTICS_RETENTION` (03:00 daily, offset 9 min) | Prune on the usage file, then `PRAGMA incremental_vacuum(1000)` only when more than 5% of its pages are free. Never at start |
| Agent version | `SCHEDULED_CRON_AGENT_VERSION` (every six hours, offset 1 min) and at start | Reads the published version of every agent CLI the router imitates from the npm registry (design doc 14). Each product keeps the higher of the build's floor and the published value, so a read never lowers a fingerprint. Per instance, and skipped when `SCHEDULED_AGENT_VERSIONS=false` |
| Provider models | `SCHEDULED_CRON_PROVIDER_MODELS` (every six hours, offset 2 min; `SCHEDULED_PROVIDER_MODELS=false` registers none) | Reads each provider's live model list through one active account and saves the ids in the `providerModels` scope for the catalog to merge with the built-in rows. A failed read keeps the last list; a saved list holds at most 5000 distinct non-empty ids |
| Replay prune | `SCHEDULED_CRON_ANALYTICS_RETENTION` (03:00 daily, offset 5 min) and at start | Drops expired `replayEntries` rows, then the soonest to expire until 30,000 rows and 128 MiB hold. Runs on PostgreSQL too: the table is shared and the prune is idempotent |

Job names: `housekeeping`, `vacuum` (main file), `analytics-housekeeping`, `analytics-prune` (usage file), `agent-version`, `provider-models` (per instance). Each takes its own start offset; the start-up pass skips it. On PostgreSQL only the prune is registered (autovacuum owns statistics there).

The upkeep keeps only the steps that earn their I/O. A full `VACUUM` reads and rewrites the whole file, so it runs only when the free pages are worth it; `rllmx db:vacuum` stays the way to force one. The free-page return writes every page it truncates, and a daily prune frees a day of rows that the next day's inserts reuse, so it too runs only above 5% (a 30-day prune of the sample usage file, 57k rows, measured 6,151 WAL frames; returning 1,000 of its pages measured 578). `PRAGMA optimize` is the whole statistics step: since SQLite 3.46 it runs its own bounded analyze, only on a table whose statistics are stale, so a bare `ANALYZE` beside it would rewrite `sqlite_stat1` every night, make every pooled connection reload the schema, and drop the `sqlite_stat4` histograms the limit prevents. No scheduled checkpoint remains: a `PASSIVE` checkpoint folds the pages the automatic one folds anyway. Shutdown and the migration keep `wal_checkpoint(TRUNCATE)`, where a running job has nothing else reading. The threshold reads `page_count` and `freelist_count`; the conditional vacuum costs one query per night. The budget check (`keyTotalsIn`) reads one key's totals over a closed bucket range on both rollups, so each rollup carries `(apiKeyId, bucket)`; `apiKeyId` is fifth in the primary key, and without the index the range starts at the first bucket of the table. Two costs are accepted: the implicit unique index on `requests.importId` is part of the column constraint, so dropping it means rebuilding the table, and the stored usage totals are reused for one second so the dashboard's headers and the pipeline's check read each window once. The queued part is added live, and the writer's flush counter invalidates the stored copy at once, so no request is counted in neither and a spent budget is refused as before.

| Command | Behavior |
|---|---|
| `db:vacuum` | Full `VACUUM`; asks y/N or takes `--yes`; refuses while `rllmx.lock` is held (`gofrs/flock`) |
| `db:check` | Full `integrity_check` plus a schema comparison naming tables, columns and indexes, never a row value. Changes nothing; exit 1 on any problem |
| `db:migrate` | Creates or updates the schema the server expects, using the same migrator and the same backup-before-change rule; seals what is still plain. Takes `rllmx.lock`, so it refuses while a server runs. The one command that may open the empty file a start-up leaves behind; a path with no file is refused, so a mistyped `DB_DATABASE` never makes a database |
| `db:backup [--out dir]` | `0600` copy. PostgreSQL: the command prints a `pg_dump` hint and exits 2 itself, since a command has no other non-zero exit |
| `db:import-analytics [--from file] [--drop-old]` | Copies the source with `VACUUM INTO`, imports in batches of 5,000 into the usage store, verifies the row count, the five token sums and the cost, and seeds the lifetime counter once. Takes `rllmx.lock`. `--drop-old` needs a terminal and a typed `DROP`, refuses when a row was unreadable, writes `db/backups/before-drop-*` and then drops `usageHistory`, `usageDaily` and `requestDetails` |
| `db:import-config --from <file or dir> [--dry-run] [--yes] [--with-sso] [--skills-from <dir>]` | Seeds an **empty** destination from a legacy source read through a private copy: connections (locks and error state removed), API keys, nodes, combos, four `kv` scopes and the allow-listed settings, in one transaction with the original ids and timestamps. Secrets are re-sealed for the destination; a sealed source is refused. The destination needs the schema `db:migrate` creates; a missing or empty file is refused, and the dry run and the apply check it before anything is copied, skills included. Prints counts and key names only. Takes `rllmx.lock`, a dry run included |

There is no `migrate:*`, `db:wipe` or `db:seed` command: the schema arrives through `db:migrate` and the additive migration only, so nothing drops or rewrites the 9router tables.

- `cmd/rllmx` declares the whole command set; `internal/command` holds the runtime, with `db`, `account`, `skills` and `system` as its families. Every command that writes takes the store lock.
- Prompts are typed answers read through the `Console`: y/N for `db:vacuum` and `db:import-config`, `DROP` for `--drop-old`. Each refuses without a terminal unless `--yes` is given.

---

## Parity: Database Contract

| Item | Reference | Status |
|---|---|---|
| Configuration tables and indexes (`backupSchemaVersion` 2) | `src/lib/db/schema.js` | done on SQLite; written but never run on PostgreSQL (`TEST_PG_DSN`, `make test-pg`; SQLite-only cases listed above) |
| `usageHistory`, `usageDaily`, `requestDetails` tables | `src/lib/db/schema.js` | diverged (not created or written; read only by `rllmx db:import-analytics`) |
| `settings` single row with `CHECK (id = 1)` | `src/lib/db/schema.js` | done |
| `_meta` keys and backup-before-change rule (`schemaVersion` 1 = migration level) | `src/lib/db/migrate.js` | done |
| `_meta.totalRequestsLifetime` bump | `src/lib/db/repos/usageRepo.js` | diverged (counter in the analytics store; importer seeds from this key once) |
| `modelLock_<model>` fields | `src/sse/services/auth.js` | done (written and cleared by `internal/store/repository`, read by `internal/gateway/account`) |
| `kv` scope `rllmResponseCache` (per-key response-cache flag) | none | done: `KVRepo.ResponseCacheEnabled` reads it, the key API writes it, and a key's delete removes it |
| `kv` scope `rllmKeyLimits` (a key's budget) | none | done: `quota.Limits` reads, writes and deletes it; the key API sets it |
| `kv` scope `rllmKeyRates` (a key's admission limits: `rpmLimit`, `tpmLimit`, `concurrencyLimit`, `queueTimeoutMs`) | none | done: `quota.Rates` reads, writes and deletes it; the key API sets it. A database written by the reference ignores the scope |
| `kv` scope `rllmSkillKeys` (the settings keys each skill owned) | none | done: the start-up skills cleanup reads it, records each installed skill's keys and drops a removed id (divergence 492, design doc 11) |
| `kv` scopes and key formats | `src/lib/db/repos/*` | done (the four shared scopes; Go-only scopes arrive with their step) |
| API key, machine id, JWT and bcrypt formats | `src/shared/utils/apiKey.js`, `machineId.js`, `src/lib/auth/dashboardSession.js` | done (`internal/access/identity` golden vectors, `internal/access/auth` `iss`, `method`, `pv`) |
| `proxyPools`, `proxyPoolFitness` tables | `schema.js`, extended `proxyPoolFitnessRepo.js` | out (not created, read or dropped; left alone if present, divergences 202, 214) |
| Legacy `db.json`, `usage.json`, `disabledModels.json`, `request-details.json` import | `src/lib/db/migrate.js` | out |

**Environment check (maintainer):** the PostgreSQL paths are written and have never run here. `make test-pg` with `TEST_PG_DSN` pointed at a PostgreSQL server is the evidence a `done` status waits on; no code is outstanding. The proxy tables are `out`, which is a decision.

---

## Parity: RLLMx Additions

No reference counterpart.

| Item | Status |
|---|---|
| Analytics store (`requests`, rollups, `meta`), writer, retention, legacy importer | done on SQLite; PostgreSQL paths built (`internal/store/analytics`) |
| PostgreSQL mapping | built; run `make test-pg` with `TEST_PG_DSN` against a server |
| Sealed secrets: `enc:v1:` values in `apiKeys.key`, connection `data`, `settings.oidcClientSecret`; check row in kv scope `rllmCrypto` | done (converted after a full backup; no plain secret left in the file or its WAL) |
| Pre-encryption backup (never pruned), `rllmx db:export-plain` | done (SQLite only) |
| `rllmx db:backup`, `check`, `vacuum` | done |
| `rllmx db:migrate` (rides the schema without a server start) | done |
| `rllmx db:import-config` (seed from a 9router database) | done |
| `rllmx db:import-analytics` (usage history import) | done |
| Skill folder import in `import-config` | new |

---

## Divergences

Numbers are stable and cited from other docs.

| # | What we do differently | Why it is better |
|---|---|---|
| 5, 13 | Not read; setting is the control; docs follow SQLite code | No dead switch |
| 32 | `db import-config` into empty SQLite or PostgreSQL database | **New feature** |
| 198 | Retired: the database layer is `internal/store/sqldb` with plain SQL over `database/sql` | Recorded so the number stays citable (architecture choice) |
| 27, 36 | `VACUUM INTO` full copy (`0700`/`0600`); failed backup aborts | No change without restore point |
| 37, 38, 39, 40 | Such column panics at start, `db check` reports it; one small pool, writes serialized by `BEGIN IMMEDIATE` and busy timeout (`db check` separate read-only connection); corrupt rows returned raw, never written; repeated key counts as corrupt; `db check` runs `integrity_check`, compares schema | Read runs while write transaction holds its own connection; unreadable data never destroyed |
| 83, 92 | Skipped, counted, never written; one transaction each | Corrupt row not chosen then overwritten |
| 140 | First start on plain database copies whole file (`pre-encryption-*`, never pruned), aborts on failure; `db export-plain` writes decrypted copy | Original always recoverable |
| 35, 85 | Lock level, lock clearing, usage count, `providerSpecificData` patches each in one immediate transaction (30 callers tested) | No lost updates |
| 139 | AES-256-GCM (`enc:v1:`) under `DB_ENCRYPTION_SECRET`, bound to row and field; synthetic nonce in key column for exact lookup; freed pages overwritten, file rebuilt | Copied file, backup, WAL, PostgreSQL schema yield no credential; usage rows hold key id and name only |
| 133 | `<source fingerprint>:<row id>`, totals verified per source | Second database not skipped as imported |
| 141 | Sealed database no longer opens in 9router; `db export-plain` makes usable copy; `import-config` refuses sealed source | Credentials at rest outweigh two-way drop-in (trade-off) |
| 202 | Not created, read, dropped: `db:import-analytics --drop-old` removes exactly `usageHistory`, `usageDaily`, `requestDetails`; `proxyPoolFitness` left by an extended install stays untouched | No feature reads the table; dropping data this program does not understand is worse than leaving it (scope cut) |
| 479 | A stored timestamp is the server's local time with its offset (`2026-11-29T22:07:00.000+07:00`), and an existing database is converted at the next start. The reference writes UTC `Z`; a host in UTC here writes the same bytes, so a UTC deployment stays interchangeable | An operator reading the file, a backup or the database directly sees the same clock the logs and crons use; the offset keeps the instant unambiguous. The cost is that 9router's lexical `ORDER BY createdAt` sees offset strings, so `docs/MIGRATING.md` says to convert back with one start under `TZ=UTC` first |
| 537 | The signed thinking blocks, the signatures an upstream issued and the Gemini call signatures are also saved in `replayEntries`, sealed, for 7 days, 30,000 rows and 128 MiB. A request reads memory first and the table on a miss. Writes go through one bounded queue off the request path and are dropped when it is full, so a slow disk costs a replay, never a request; shutdown drains it. A queued write that lands after a `Delete` of the same key can bring the entry back until it expires; the entry is a signature the next turn replaces, so no tombstone is kept. `db:export-plain` empties the table. **Built** **(improvement)** | No provider re-issues a signature and the clients these stores exist for do not echo it, so a restart in the middle of a tool loop lost the turn. The payload holds the model's reasoning text, so it is sealed with its key as additional data, and a row copied under another key or read under another secret is a miss |
| 548 | A priority update places the row at the rank it names and renumbers the rest; a create may name a rank too; an unranked row sorts last when a list is renumbered. The reference renumbers by sorting on the new number with ties to the most recently updated row, so a move down stops one place short, and it sorts an unranked row first, so a delete moved it to the front. It also keeps a create's rank in the row unrenumbered | A move means "take this place" in both directions, the arrows send one write instead of up to N that can land in any order, and a delete never changes who is unranked |

---

## Findings

| Finding | Decision |
|---|---|
| lib/pq sent every argument as text, so a number bound to a TEXT column worked; pgx encodes by the described type and refuses it. | Every bound argument matches its column (`int64`/`float64` for BIGINT and DOUBLE PRECISION, `string` for TEXT, a counter converted with `strconv` before `kvPut`). `TestThePostgresDSNIsReadBackByTheDriver` pins the DSN the driver reads, and `make test-pg` is the run against a live server. |
| pgx's simple-query mode pastes values into the statement text on the client. | The default exec mode (extended protocol, statement cache) stays. `default_query_exec_mode=cache_describe` in the DSN is the fallback for a pooler in transaction mode or a plan that changes under `ALTER TABLE`. |
| The framework migrator never reran a recorded migration, so a dropped column stayed missing until `repair`. | One additive plan applies the same idempotent DDL; the migrator and its table are gone. |
| A database written before the memory skill was removed may hold `hermes-toolkitEnabled`, `hermes-toolkitRoutingMode` and `hermes-toolkit_char_limit`. | Removed at the next start by the skills cleanup (divergence 492 in design doc 11); an import from 9router skips them. |
| An earlier column reader scanned the primary-key position into a bool and failed on `kv`'s two-column key. | `sqldb.Columns` reads `pragma_table_info` / `information_schema.columns` instead. |
| The framework migrator logs a migration once and never re-runs it. | `Store.Migrate` repairs a dropped index or column from its own plan. |
| The framework's database provider registered its own destructive commands with a bare `artisan.Register`, outside any filter. | The framework is gone: the only commands are the table in `internal/bootstrap/commands.go`. |
| A database opened before the user tables existed got an empty plan, so `repair` never ran and every owner read logged `no such table`. | `readCatalog` and `computePlan` walk the compatibility set and the own tables; a missing own table or index is in the plan and `NeedsMigration` reports it. |
| Quoted and unquoted rollup names differ on PostgreSQL, which folds the unquoted one. | `sqldb.QuoteIdent` builds every identifier in the usage queries and in the catalog DDL, and a test fails a query that splices a bare name. |
| `DB_SCHEMA` was spliced into `CREATE SCHEMA` and the DSN without a check, and the analytics store accepted any caller's schema string. | `dialect.ValidIdent` holds a schema name to letters, digits and underscore, checked at config start and in `analytics.Open`; the refusal never repeats the value. |
| A double-quoted identifier SQLite cannot resolve falls back to a string literal, so a mistyped column name silently compared against text. | Every SQLite DSN carries `_dqs=0`, so an unknown identifier is an error. |
| The drivers were chosen by the framework, not by this build. | modernc's SQLite driver and pgx replace them; DSN pragmas are asserted from a live connection, pgx binds arguments in the extended protocol, and a meta-test lists each file that builds statement text so a new one is reviewed. |
| A cap checked before the insert lets parallel first sign-ins each see room. | `CreateWithin` counts and inserts in one transaction. |
| A stored timestamp was UTC while the crons and the log were local, so a host outside UTC could not read its own database in the clock it configured. | Stored timestamps are local with an offset, converted once at start behind a backup; every comparison that decides behaviour (`byLastUse`, `reorder`, the overrides page) orders by the instant a value names, not its bytes; SQL `ORDER BY createdAt` is left lexical and its one limit is in the roadmap. |
| The image ran as uid 1000 while its builder stage, README and MIGRATING said 65532, so a bind mount prepared as documented was unwritable; the binary was owned by the user that runs it despite README saying it is root-owned; a failed start dropped the path and the refusal. | The image keeps 1000:1000 and owns only `storage/`; the binary and `.env` are root-owned; the docs say 1000; the start error names the path and the cause; `tests/docker_test.go` fails any drift and `make test-docker` runs the image on a bind mount (design doc 15). |
| The start-up pass ran every periodic job once, so each restart rewrote the main file (`VACUUM`) and deleted the expired usage rows, and `SCHEDULED_ENABLED=false` still paid for both. | The vacuum and the prune are marked to wait for their cron; the start-up pass keeps the statistics pass. The vacuum runs only when more than 5% of the pages are free. |
| Every successful request opened a write transaction to clear locks it did not have, taking the single writer slot in front of every other write. | `ClearLocks` reads the row first and opens the transaction only when it would change something. |
| The budget check's `total` window scanned both rollups from the first bucket, because `apiKeyId` is fifth in the primary key. | Each rollup carries `(apiKeyId, bucket)`. |
| The upkeep ran a bare `ANALYZE` beside `PRAGMA optimize` every night, rewriting `sqlite_stat1` and making every pooled connection reload the schema; on PostgreSQL it repeated autovacuum's autoanalyze. | `PRAGMA optimize` is the statistics step, and the upkeep is registered on SQLite only. |
| A scheduled `PASSIVE` checkpoint moved the pages the automatic checkpoint moves anyway, and the free-page return rewrote the end of the usage file every night for pages the next day's inserts reused. | No scheduled checkpoint; the free-page return runs only when more than 5% of the pages are free, still capped at 1,000 pages a night. |
| The usage file zeroed every page the prune freed, though it holds metadata alone. | `secure_delete(FAST)` on `analytics.sqlite`; `data.sqlite` keeps `ON` for its sealed secrets. |
| The storage settings lived in a dotted-key table, and the connection DSNs were built in `internal/config`, away from the driver that reads them. | `settings.Store` is typed and `internal/store/data` builds the DSNs beside the driver, so the engine and its pragmas stay in one place. |
| The schema lookups sent `?` to PostgreSQL unrebinded, so migrate and analytics open failed on that engine; `AS maxPrio` was lowercased by PostgreSQL and missed the `db:"maxPrio"` tag; the two added analytics columns were created as numbers while the DDL declares text; `HasTable`'s new error was read as "table missing", so a sealing pass over an unreachable database wrote its check value; the start-up ping had no deadline. | `dialect.Rebind` on all three lookups, the alias quoted, `addedColumns` carries a type and default per entry, every `hasTable` caller returns the error, and the ping has a 10 s budget. `Table.Seq`, `Column.Added` and the test-only `validateTables` are gone; the plan refuses a column `ALTER TABLE` cannot add, and a test exercises that against a real database. |
