# Design 11: Skills, Session & Auto Plan (`internal/gateway/skill/`, `internal/gateway/conversation/`, `internal/gateway/plan/`)

**Status:** done

The skills registry, both routers, the catalog sync, the dashboard's read and sync routes, the Studio, rule hooks, config fields, the session cache and Auto Plan are built (steps 3.2, 3.3 and 3.4). Session ids are built.

### Skill Layout

A folder under `DATA_DIR/skills/<id>/`; the seven core skills ship embedded in the binary (`internal/gateway/skill/builtin/`). An operator folder with the same id replaces the embedded one.

| File | Content |
|---|---|
| `manifest.json` | id, name, description, hook, default enabled, legacy enabled key, routing mode, threshold, triggers, keywords, config schema |
| `prompt.txt` or `prompt.md` | The prompt. `prompt.txt` wins over `prompt.md`. |
| `rules.json` | Optional declarative rules: `{"rules":[...]}`, at most 16 KiB and 20 rules |

Bounds: manifest 32 KiB, prompt 64 KiB, id `^[a-z0-9][a-z0-9_-]{0,63}$`, name 128 bytes, description 4 KiB, 100 triggers or keywords of 128 bytes each; every manifest field refuses control characters, and a prompt refuses them too except a tab and a line break, which are its own text. A folder that fails a check is skipped and listed under `problems`; it is never half-loaded.

`install_command`, `update_command`, `uninstall_command` and `hook.js` are read only to be reported as unsupported. Nothing in a skill folder is executed.

The core prompts are the reference's own where it has a skill: caveman, ponytail, watermarks-remover, human-handwritten (our `prose-humanizer`), human-commit and taste-skill. Caveman and ponytail are the Token Saver's own prompts, so they carry no skill of their own (404 retired). Each built-in folder names its source, and an edit tracks it. `code-humanizer` and `safeguard-guardrails` have no reference counterpart and keep this router's own text. `prose-humanizer` and `safeguard-guardrails` are pinned to every request: not routable, and their mode cannot be changed from the dashboard. The fork's `commit-lint` is not shipped: `human-commit` writes commit messages and keeps Conventional Commits where a repo uses them (D491).

### Packages

`internal/gateway/skill` holds the registry (`manifest.go`, `registry.go`), the scorer (`scorer.go`), the two routers (`local.go`, `ecc.go`), the injector and `Apply` (`skill.go`), the settings projection (`setting.go`), config fields (`config.go`), declarative rules (`rule.go`), the Studio's folder operations (`studio.go`) and the catalog sync (`sync_ecc.go`). `internal/git` is the only package that starts a process (`clone.go`), and it downloads a tarball when git is missing (`github.go`).

The scorer is our own copy, not a shared package. `tests/imports_test.go` forbids a sub-package from importing a sibling, and the only shared home would be a parent with one consumer (divergence 400).

### Routers

| Router | Behavior | Bypass header |
|---|---|---|
| Local skill router | A skill in `smart` mode is injected when its own TF-IDF score clears its own threshold, at most two per request. An `always` skill is injected on every request. A skill that is not routable is fixed to its manifest mode; a fixed `smart` skill is still scored by its terms. | `x-9router-local-skill-router: off` |
| ECC auto router | Skills with `source: "ecc"` are scored with id x5, name x4, keywords x3, triggers x3 and description x1. Settings: `ecc_auto_skill_routerEnabled`, `...Confidence` (0.35), `...MaxSkills` (1, clamped to 1-5). The Skills page's Catalog card writes all three: the switch for the router, a threshold from 10% to 90% and a count from 1 to 3. | `x-9router-skill-router: off` |

Scoring is TF-IDF over lower-cased, stemmed words. Triggers and keywords are stored lower-cased, and a trigger counts only as whole words in the prompt: case, punctuation and spacing are ignored, and a plural matches its singular. A score is `min(1, dot x 1.8 + 0.35 trigger boost)`, so a present trigger alone clears the default threshold; a greeting or a bare sum is skipped; the query is cut at 4 KiB and 400 tokens.

The enabled switch is `<id>Enabled`, then the manifest's `legacy_enabled_key`, then `default_enabled`. At start a built-in with `default_enabled: true` and neither key stored has `<id>Enabled: true` written, so a skill a release adds is on without a toggle; a stored value, including one a 9router database carried, is never overwritten. The mode is `<id>RoutingMode`, then the manifest's `routing_mode`, then `smart`. Both live in the settings row, so a toggle never rewrites an imported file (divergence 401). A skill that is not routable is fixed: its manifest mode applies, a stored `<id>RoutingMode` is ignored and the settings route refuses one (divergence 496). A skill that is no longer installed has its keys removed at the next start, and a Studio delete removes them at once (it records the skill's ledger row first, deletes the folder, then removes the keys and the row, so a stop halfway is finished at the next start and a skill created later under the same id starts from its manifest): the `rllmSkillKeys` `kv` scope records the keys each skill owned, and a key older than the ledger is found by its hyphenated id (divergence 492). Only a key spelled from the gone skill's own id (`<id>Enabled`, `<id>RoutingMode`, `<id>_…`) is removed: a legacy key is shared, so a manifest that names a key the product reads can never make its removal delete it. The installed set is read after the settings, so a skill saved while the pass runs keeps its keys, and a missing skills folder sweeps nothing. A trigger folds on letters, digits and combining marks, so a word in Devanagari, Thai or Arabic is not split at its vowel signs.

The matched skills are stored on the usage row as ids only (`skills`), never their prompt text, so a served request says which skills were active (design doc 16).

### Catalog Sync (`skills:sync`, `/api/skills/sync`)

Two entry points, both admin actions: `rllmx skills:sync --source <folder|https-url> [--tag main] [--force]` and `POST /api/skills/sync`. A body that names no source takes the official catalog (`skill.ECCSource`, branch `skill.ECCBranch`), which the route always adds to the git allowlist; a source it does name must be https and on the `skillSources` allowlist. A local folder is the command line's business. Never at start-up, from a client request or from a skill's content.

A remote source is cloned through `internal/git`; when git is missing or refuses, the GitHub tarball is fetched over the guarded client. The clone is bounded at 60 s and 64 MiB, checked while it runs (divergence 403), is made beside the skills folder, and follows no redirect.

A skill folder is read through a root, so a link out of it is refused (divergence 420), and a catalog skill never replaces another of the same id (divergence 423). One sync runs at a time; the route answers 503 when one is in flight.

The sync reads only `SKILL.md` text: YAML frontmatter with `name` and `description`, then the body. It writes our own `manifest.json`, `prompt.md` and `_index.json` into `DATA_DIR/skills/ecc-imported/<id>/`. A destination whose manifest no longer says `source: ecc` belongs to the operator and is skipped unless `--force`. The CLI names its own source; the dashboard's button takes the official catalog, as the reference's does (D402).

`db:import-config --skills-from <folder|https-url>` copies whole skill folders, manifest and prompt, into `DATA_DIR/skills/`. It skips an invalid folder with a warning and reports the ignored files.

### Config Fields

A manifest may declare `config_schema` fields: `key`, `type` (`enum`, `text`, `number`, `slider`, `toggle`), `label`, `default`, `legacy_key`, `min`, `max`, `step` and `options`. The value lives in the settings row under `legacy_key`, else `<id>_<key>`. A slider's `step` is bounded by its range and the dashboard shows the value and both ends.

The default key carries the id, so two skills naming a field `level` do not share a value. `PATCH /api/settings` validates each value against its field: an enum option, a number within its range, a switch, or up to 256 printable bytes of text.

`{key}` in the prompt takes the stored value, else the field's default; a token with neither stays literal. A field with no placeholder is appended as an `Active Configuration:` list, with a slider's scale. `routing_mode` is never listed. The response-cache key carries every stored value, so a changed level never serves an older answer.

### Rules

A skill whose hook is `pre-route` or `pre-request` carries `rules.json`; every rule's stage must equal the hook. Each rule has a `when` and a `then`:

```json
{
  "rules": [{
    "stage": "pre-request",
    "when": { "modelRegex": "^claude-", "messageRegex": "(?i)refactor", "header": { "name": "x-client", "regex": "^cli$" } },
    "then": { "injectPrompt": "Prefer small, reviewable diffs.", "setHeader": { "name": "x-team", "value": "platform" } }
  }]
}
```

| Rule | Detail |
|---|---|
| Match | Every `when` field present must match. RE2, patterns at most 512 bytes, the last user message cut at 64 KiB |
| Header match | Only a header the pipeline already copies into a request, so a rule cannot read what the pipeline dropped |
| Bypass | `x-9router-local-skill-router: off` together with `x-9router-skill-router: off` leaves the rules off as well |
| `rerouteModel` | `pre-route` only, at most 256 bytes. A restricted key must first be allowed the name it asked for, then the rerouted target, so a rule never widens access |
| `injectPrompt` | `pre-request` only, at most 4 KiB, injected once per request and once per combo member |
| `setHeader` | `pre-request` only. `authorization`, `proxy-authorization`, `host`, `cookie` and `content-length` are refused, as is the provider's own auth header. One value per name, at most eight |

Headers are merged over the operator's overrides at send time and filtered again there, because an executor may apply an override without the shared guard. Deepseek ignores overrides, so a rule's header does not reach it. A rules file that fails a check fails the whole folder.

### Skills Studio

`GET /api/skills/{id}`, `POST /api/skills`, `PUT` and `DELETE /api/skills/{id}` create, read, edit and remove a custom skill; a delete also removes the skill's own settings keys and ledger row. Writes are serialised. Only a folder whose manifest says `source: custom` may be rewritten or deleted; the embedded core set and the catalog's imports are read-only. A generated body that names `hook_script`, an install command or `source` is refused with 400.

The id is derived from the name: lower case, letters and digits kept, a space or a dash between words, every other symbol dropped, and a numeric suffix when the result is taken by the embedded set, the catalog folder or a folder already there. The dashboard's form asks for the name alone. An explicit id from another client is still checked: it must match the manifest's alphabet, must not be the catalog folder or an embedded id, and the target must be a real directory, never a symlink. An update removes a `prompt.txt` or `rules.json` the new body drops, so no stale file keeps running (divergence 411).

### Dashboard

`GET /api/skills` lists every installed skill with its effective switch, mode and unsupported files, plus the folders that were skipped. It never returns prompt text.

`/dashboard/skills` groups the installed skills (prompt skills, hook rules, imported catalog, the operator's own), each with its switch, the routing mode and one control per `config_schema` field; a routable skill offers the mode select, labelled `When it applies` as on the Token Saver page, a fixed one shows no routing control, and the row marks a folder this build cannot rewrite. A switch in the list header turns every skill off at once (D433): it stops the local and catalog routers and the rule hooks, and the response-cache key is empty while it is off. The Studio dialog loads `GET /api/skills/{id}`, writes a prompt for a `system-prompt` skill or rule rows for the two request hooks, and never sends a script or an install command. A custom skill's mode is the Studio's one switch: the draft is written pinned (`routable: false`) and keeps the `routing_mode` the switch names, so the list shows it no routing control and a stored `<id>RoutingMode` cannot move it (4.153). The catalog sync card is one button plus the replace switch, and says how many skills it counted. The auto-plan card lives on the Token Savers page, keeps its switch in the header and writes the nine `autoPlan*` keys with the plan reader's own bounds.

### Session Id (`internal/gateway/conversation/`, built)

`Store.Resolve` returns the id a request belongs to. First match wins; every candidate is trimmed and dropped above 256 characters.

| Order | Source | Returned as |
|---|---|---|
| 1 | Claude Code: `metadata.user_id` as `..._session_<id>` or JSON `session_id`, then `X-Claude-Code-Session-Id` | `claude:<id>` |
| 2 | Antigravity: `request.sessionId`, or the conversation uuid in `requestId` | `antigravity:<id>` |
| 3 | Headers `X-Session-Id`, `Session-Id`, `Session_id`, `X-Amp-Thread-Id`, `X-Client-Request-Id` | as sent |
| 4 | Body fields `prompt_cache_key`, `session_id`, `conversation_id`, plain `metadata.user_id` | as sent |
| 5 | Hash of the first 50 characters of the assistant text (at least 50 needed; 5000 entries) | derived |
| 6 | One id per connection (1000 entries) | made up |

A made-up id is a random UUID plus the time in milliseconds, and it expires after two hours.

- The pipeline holds one store (`Deps.Sessions`, made when none is given) and resolves the id once an account is chosen, because the last fallback is one id per account.
- The Claude user id and `x-claude-code-session-id` carry the id without its `claude:` prefix.
- Codex's `session_id` carries `Bound`, the keyed hash, never the client's value.
- `translate.SessionOf` reads the session out of a user id.

**Session cache** (`internal/gateway/conversation/skills.go`, built). An in-memory LRU of 2000 conversations lasting four hours, keyed by the caller's API key and the `X-Session-Id` or `Session-Id` header. It holds the router-prefixed skill ids already injected and a failover count, never prompt or message text.

On a repeat turn a matched skill becomes the reference's one-line reminder instead of its full prompt. "Always" skills are never reminded. After a turn moves to another account, later turns of that conversation carry the failover notice. A request with no session header keeps no state. Session state is not part of the response-cache key (divergence 410).

### Model Auto-Switcher (`internal/gateway/switcher/`, built)

Settings: `autoSwitchEnabled` (off) and `autoSwitchRules`, at most 32 of `{model, target, limit}`. `model` and `target` are 1 to 128 characters, trimmed, and differ; each is a combo name or `provider/model`; `limit` is 1 to 100000. The settings write refuses the whole list when one rule is outside these bounds or holds another field, and the reader drops such a rule from a stored row and ignores a field an older build wrote.

A **task** is one user prompt and the steps the agent takes to answer it. A client sends the whole task with every step, so the steps already made are the assistant turns after the user's last prompt (`switcher.TaskSteps`). Nothing is stored: no timer, no table, nothing lost on a restart. A request moves when its task has made `limit` steps, so a task of limit 100 sends 100 requests to the watched model and the rest to the second one. The next prompt is a new task and starts on the watched model again. A tool result, an empty user turn, a text part that starts `<system-reminder>` and the router's own `[Image from tool result` label are not prompts. The edges: a subagent counts from its own prompt, a compacted conversation counts from its summary, and a client that sends tool results as plain user text never counts past zero, so it is never moved.

The step runs in `call.run` after auto plan and before the target is resolved, so the response cache, the key check, the budget and a combo's failover all act on the model the request was moved to. It does nothing for an internal call, with `x-9router-auto-switch: off`, or when a skill rule already reroutes the request. A rule matches the model as asked, its `provider/model` form, or its bare id when the rule names no provider; the first match wins. A combo is watched by its own name: a rule on `watched` moves a request that asked for the combo `watched`. The match is on the asked name only, so a rule on a combo does not look into its members and a rule on a member does not catch a request that reaches it through a combo. The move happens only between two things a restricted key may call: a key that may not call the watched model or combo is left to be refused for it, and one that may not call the target stays on the watched one and is not refused. A moved request logs `AUTO-SWITCH ON` on its feature line and one DEBUG line with the two names and the key id, never the text. Plan mode is not detected: a plan task is counted like any other.

**Choosing a limit.** The dashboard starts a new rule at 75 requests per task, half of the 150 the measurement below pointed to; the maintainer chose the lower start so a long task moves sooner. The measurement comes from one long agentic session of 340 user prompts (2026-11-29, the main thread only, one count per API message): a median of 41 requests per prompt, 109 at the 75th percentile, 194 at the 90th, 275 at the 95th and 505 at most. A limit of 100 would have moved 26 percent of those tasks, 150 would move 16 percent and 200 would move 9. 150 would keep five tasks in six on the watched model and move the long tail; 75 moves more than the 26 percent that 100 would. It is one maintainer's usage, not a measure of anyone else's: a deployment that keeps Opus for short plan tasks wants a lower number, and the field takes 1 to 100000.

### Auto Plan-Then-Code (`internal/gateway/plan/`, built)

Settings, all in the settings row: `autoPlanEnabled`, `autoPlanMode` (`auto` or `manual`), `autoPlanComboId`, `autoCodeComboId` (an id or a name), `autoPlanComplexityThreshold` (1-10, default 6), `autoPlanSmartClassify`, `autoPlanMaxTokens` (200-4000, default 800), `autoPlanTimeoutMs` (1000-60000, default 15000) and `autoPlanShowInResponse`. The last one is stored and answered but changes nothing: the plan never travels in the answer, as in the reference.

The package is `internal/gateway/plan`, not a top-level `plan`: `gateway/pipeline` must import it, and imports run down the domains only.

```mermaid
flowchart TD
    A[Request] --> B{Internal call, bypass header, or settings off?}
    B -- Yes --> Z[Unchanged]
    B -- No --> C{Pick the combos}
    C -- None --> Z
    C --> D{Restricted key may call the plan combo?}
    D -- No --> Z
    D -- Yes --> E{Has a plan, in a tool loop, or under 8 words?}
    E -- Yes --> Z
    E -- No --> F[Heuristic score from words, build words and scope]
    F --> G{Unsure and smart classify on?}
    G -- Yes --> H[One YES/NO call to a plan combo member]
    G -- No --> I{Plan needed?}
    H --> I
    I -- No --> Z
    I -- Yes --> J[Run the plan combo, non-streaming, bounded by timeout]
    J -- Failed or empty --> Z
    J --> K[Plan turn before the last user turn]
    K --> L[Optionally switch to the code combo]
```

**Classifier.** The heuristic scans the last user turn, cut at 16 KiB. A turn already carrying a `<PLAN>` marker, any tool turn or tool call, and a turn under eight words are skipped by name. A question or typo wording is skipped unless the turn also builds something and runs 25 words.

The score adds `0.15` at 12, 25 and 50 words each, `0.2` per build word capped at `0.4`, `0.2` per scope phrase capped at `0.4`, and `0.2` when both are present, clamped to 0..1. The plan is needed at `score >= threshold/10`.

A verdict within 0.25 of the threshold, with smart classify on, asks one member of the planning combo one YES/NO question; a failed call keeps the heuristic.

**The plan call** is a pipeline call of the router's own: an OpenAI-format body whatever the client speaks. It carries the client's turns with the architect instruction in front, and no tools, rules, skills or second plan. Its context is bounded by `autoPlanTimeoutMs`, and it leaves its own usage row.

The answer is cut at 32 KiB and inserted as one system turn before the last user turn; the same plan is never inserted twice. A combo member re-reads the client body, so the plan is put back into every member.

**The code switch** names the configured combo. A restricted key must be allowed both the planning combo and the code combo; a key that is not allowed either is not planned for, and its request runs as it named it, rather than paying for a plan and being refused a model it never named.

A request whose plan was injected is not read from or stored in the response cache.

An error at any step fails open. Bypass: `x-9router-auto-plan: off`. The outcome is one DEBUG line naming the verdict, the tokens and the combo, never the text.

---

## Parity: Extended Features

| Feature | Reference (extended) | Package | Status |
|---|---|---|---|
| Freebuff provider and OAuth device login | `executors/freebuff.js`, `src/lib/oauth/providers/freebuff.js` | `internal/llm/executor/freebuff.go`, `internal/llm/oauth` | todo |
| Freebuff strict model assignment | `src/sse/services/auth.js` | `internal/gateway/account` | todo |
| Health EMA, circuit breaker | `src/lib/routing/health.js` | `internal/gateway/health` | diverged (breaker used in routing) |
| Model probe | `src/lib/routing/modelProbe.js` | `internal/gateway/probe` | todo |
| Model ranking, combo suggestion | `src/lib/routing/modelRanking.js`, `/api/combos/suggest` | `internal/gateway` | todo |
| Latency SSE | `/api/health/latency-stream` | `internal/gateway/health` | todo |
| OpenRouter live model sync | `src/app/api/v1/models/route.js` | `internal/gateway/catalog` | todo |
| Skills registry (system-prompt hooks) | `src/lib/skillsRegistry.js` | `internal/gateway/skill` | done (3.2) |
| ECC auto skill router | `src/skills/autoRouter.js` | `internal/gateway/skill` | done (3.2) |
| Local skill router | `src/skills/localSkillRouter.js` | `internal/gateway/skill` | done (3.2) |
| Session LRU and continuity notice | `src/lib/session/cache.js` | `internal/gateway/conversation` | done (3.3) |
| Skills Studio | `src/app/api/skills`, dashboard skills page | `internal/gateway/skill`, `web` | done (3.3): routes; the dashboard page is not built yet |
| Auto Plan-Then-Code | `src/lib/autoPlanRouter.js` | `internal/gateway/plan` | done (3.4) |
| Model Auto-Switcher | none (the reference has no usage-based switch) | `internal/gateway/switcher` | done (D473) |
| Setup wizard | `src/app/setup/page.js` | `web` | todo |
| Proxy-pool fitness | `open-sse/services/proxyPoolFitness.js`, `proxyPoolFitnessRepo.js` | none | out (no proxies) |
| Hermes Agent memory (MEMORY.md and USER.md injected by the `hermes-toolkit` skill, `HERMES_HOME`, bypass header `x-9router-hermes-memory`) | `src/lib/plugins/hermes/memory.js` | none | out (it reads a local agent install, which a server deployment does not have; removed in 4.115) |
| Hermes process manager, installer and Telegram bridge | `src/lib/plugins/hermes/{process,install,telegram}.js` | none | out |
| Native autostart | `src/lib/autostart.js` | none | out |
| Update check, self-update | `src/lib/updater`, `updateCheck.js` | `internal/server/handler/about.go`, `internal/platform/upgrade` | done: the check is on demand and the upgrade is an explicit act (doc 18, doc 22) |
| Headroom auto-setup, watchdog | `src/lib/headroom/*` | none | out |

---

## Remaining work
**Nothing.**

- [x] Rule hooks: RE2 on bounded input; inject, reroute or set a header; deny `authorization`, `host`, `cookie`, `content-length`
- [x] Skills Studio routes: create, edit and delete a custom skill under `DATA_DIR/skills/`
- [x] Session cache: the LRU and the continuity notice
- [x] `internal/gateway/plan`, driven by the `autoPlan*` settings
- **Done when:** Auto Plan's settings drive the plan-then-code flow.

---

## Divergences

Deliberate differences from the references in this area. Numbers are stable and cited from other docs.

| # | What we do differently | Why it is better |
|---|---|---|
| 177 | All state per request or in bounded cache keyed by connection and session; compact route sets a flag on request | Reference races: two requests at once can send each other's session id, compact address, turn index |
| 178 | Session value derived from conversation, bound to connection by keyed hash; value client chose never sent | One tenant cannot pick cache key another tenant's conversation uses |
| 179 | Workspace ids, session ids, identity values must match plain token pattern, else left out | Stored value cannot add a header line |
| 180 | Falls back to id derived from provider and connection | Accounts of one router do not look like one machine to the provider |
| 200 | `os/exec` in one package, `git`, running only `git clone --depth 1 --single-branch --no-tags --branch <ref> -- <url> <dir>`; argument array; `https` URL on admin list that passes SSRF guard; minimal environment; timeout; size cap; falls back to GitHub API | Ref or URL injectable into the reference's shell string |
| 3, 11 | No install commands; declarative rules only (3.3) | No code execution; only spawned process is allowlisted `git clone` (scope cut) |
| 400 | The skill scorer is a copy inside `internal/gateway/skill`, not a package shared with the token savers | The import rule forbids a sibling import; a shared parent would serve one consumer and would couple two packages that change separately (trade-off) |
| 401 | A skill's switch and mode live in the settings row (`<id>Enabled`, `<id>RoutingMode`); the manifest only supplies the default | A dashboard toggle never rewrites an imported folder, so `skills:sync` keeps a clean diff and `--force` stays meaningful |
| 402 | The catalog sync takes an operator-named, allowlisted source; nothing is bundled or hardcoded | The reference pins an outside repository in a script; ours cannot fetch a catalog the operator did not name |
| 403 | The clone and the tarball are bounded at 64 MiB, checked while the clone runs and cut off | A repository cannot fill the data directory before an admin notices |
| 404 | **Retired.** The duplicate `caveman-style` and `ponytail-style` skills are gone: the Token Saver owns both prompts, so a skill of the same text would only give a second switch for one behavior | The saver's own switch is the only one an operator has to think about |
| 405 | The Studio writes only a folder whose manifest says `source: custom`; the id is checked server-side and a symlink is refused | The reference passes an unvalidated id into `path.join` and `fs.rm -r`, so `../..` deletes and writes outside the skills folder |
| 406 | A config value's default settings key is `<id>_<key>`, with `legacy_key` honored | The reference stores a bare `key`, so two skills declaring `level` read and write one value |
| 407 | A rule may match only a header the pipeline already keeps in a request | The reference's hook context is undocumented; ours cannot read a header the pipeline itself dropped |
| 408 | A reroute first checks the name the client asked for against a restricted key's list, then the target | A rule could otherwise turn a forbidden model into a permitted one |
| 409 | Session state is keyed by the caller's id and the session id together | The reference keys by a client-chosen session id, so one client can read or mark another's conversation state |
| 410 | Session state is not part of the response-cache key | The reminder and the full prompt carry the same instruction and the notice is advisory; adding it would split the cache per turn (trade-off) |
| 411 | An edit removes a prompt or rules file the new body drops | The reference leaves a stale `prompt.txt` or `hook.js` behind, so the old text keeps applying |
| 412 | Auto plan runs for every client format and every chat path the pipeline serves; the reference plans only inside its OpenAI-compatible handler | One router serves five client APIs, and Gemini names its model in the path, so a hook inside one handler would work for one client only |
| 413 | The smart classifier asks the planning combo's first member | The reference pins `gpt-4o-mini`; on a router with no such connection its second tier fails open every time, silently spending nothing and classifying nothing |
| 414 | The plan call is hermetic: an OpenAI-format body, no tools, no rules, no skills, no second plan, cancelled when its timeout expires | The reference copies the client body with its tools and leaves a timed-out plan request running; a tool-calling model would answer the planner with a tool call instead of a plan |
| 415 | A request whose plan was injected is neither read from nor stored in the response cache | The key hashes the client's body, which cannot see a plan written afterwards; a cached answer would stand in for a planned one (trade-off) |
| 416 | A restricted key that may not call the planning combo or the code combo is not planned for, and its request runs as it named it | The reference renames the model after its access check, so a restricted key can be moved onto a combo it may not call; refusing after the plan call is paid for would charge the key for a model it never named |
| 417 | No `/api/auto-plan/settings`; the nine keys live in `/api/settings` | The reference's own dashboard never calls that route and patches `/api/settings` directly, and one settings row is one place to validate and read |
| 419 | A manifest field's `legacy_key` may not name a credential, and a stored value under one is never rendered | The reference reads any settings key into a prompt, so a skill folder could send the dashboard hash or the SSO secret upstream |
| 420 | A skill folder is read through a root: a link to a file outside it is refused | A cloned or downloaded folder is not trusted, and a link to `jwt-secret` would become a prompt every request carries |
| 421 | `legacy_enabled_key` is read as the whole key the manifest names | The reference's reader appends its own suffix, so the legacy key could not be found |
| 422 | A skill is recorded in the conversation when the turn is answered, not when its body is built | A failed turn that the client retries would otherwise get a reminder for a prompt no model read |
| 423 | The catalog folder fills only ids nothing else holds | The reference lets a later folder replace an earlier one by listing order, so an import could replace a skill the operator wrote |
| 424 | Every internal call (the plan, its question and the smart router's) carries every bypass switch and no session id | A call this router makes for itself must not run a skill, a saver or a rule, or mark the conversation |
| 433 | One switch turns every skill off: it stops the local and catalog routers and the rule hooks, and leaves the response-cache key empty | An operator needs one emergency switch; per-skill toggles would mean hunting each row while a prompt runs |
| 455 | REA Allow is a built-in skill with its own switch, and enabling it asks for confirmation first | The reference runs it as a token-saver switch with no warning; a skill fits the page the operator already reads, and the dialog makes the safety cost visible before it is paid |
| 473 | A task's steps past a limit move from a watched model or combo to a second model or combo, counted from the request itself **(new feature)** | The reference's `opusplan` is one preset combo, and its only automatic switch is a capability reorder inside a combo; nothing reacts to an agent running the expensive model for a long task |
| 483 | A catalog skill the operator switched off is never injected by the catalog router, and one nobody touched is on; a setting under a switch that is off (a token saver's level, a skill's field, the catalog router's knobs, the response cache's fields, a key's cache switch) is refused or kept as stored by the settings API, the same rule the dashboard shows **(improvement)** | The reference's router scores every catalog skill whatever its switch says, and its settings route stores any key the page could not have sent, so the page and the API disagreed |
| 491 | The fork's `commit-lint` core skill is not shipped; `human-commit` writes commit messages and keeps Conventional Commits where a repo uses them **(scope cut)** | Two commit prompts with separate switches could be injected into one request and disagree on format |
| 492 | At start and when the Studio deletes a custom skill, the settings keys of a skill no longer installed are removed, found through a per-skill ledger of the keys it owned and, for keys older than the ledger, by a hyphenated id nothing installed holds. A key the product itself reads, or a secret, is never removed whatever a ledger row says, a ledger row that does not decode is kept, and nothing is removed while the skills folder is missing and the ledger names a skill nothing installed holds; a key is removed only when it is spelled from the gone skill's own id, so a legacy key a manifest shared with the product survives **(improvement)** | The reference keeps every switch it ever wrote, so a removed skill's keys stay in the row forever |
| 493 | A trigger or keyword is stored lower-cased, and a trigger counts only as whole words in the prompt, ignoring case, punctuation and spacing, with a plural matching its singular. A word is a run of letters and digits of any script, so a trigger in a language written with spaces matches as it does in English, and one in a script written without spaces matches only where punctuation or a space sets it off **(improvement)** | The reference checks the trigger as written against a lower-cased prompt with a raw substring match, so a capitalised trigger never fires and `clean up` fires inside "clean update" |
| 496 | A skill that is not routable is fixed to its manifest mode: it is never scored through a stored mode, a stored `<id>RoutingMode` is ignored, and the settings route refuses one; a Studio draft is pinned and keeps the mode its switch names, and a pinned draft that names none runs on every request **(new feature)** | The reference honors a stored routing mode for every skill, so a picker it offers can move a skill the manifest meant to pin |

---

## Findings

| Finding | Decision |
|---|---|
| The catalog router injected a skill its own switch had turned off, and the settings route stored writes under a switch the page had closed. | The router filters by each skill's switch before its count cut, a catalog skill nobody touched is on, and the settings, sync and key routes refuse a write under a closed switch with 409 (D483). |
| The extended fork stores `routing_mode` but never reads it for caveman and ponytail | Both routers honor it; recorded in design doc 10 as the same reference defect |
| The settings writer rejected any key it did not list, so an imported skill's switch could not be saved | PATCH accepts `<id>Enabled` and `<id>RoutingMode` for the manifest's id alphabet, and nothing else |
| The response-cache key hashed the client body before any skill ran | The key now carries the installed-set signature, the stored config values, the matched rule ids and the skill keys (design doc 20) |
| The reference catalog script trusts a fixed repository and unbounded checkout | The source is allowlisted and the clone is size-bounded (divergences 402, 403) |
| Six core skills duplicated the savers' style keys | Distinct ids keep both switches independent (divergence 404) |
| The 3.2 loader read `config_schema` as a single object, so every reference manifest that carries an array (caveman, commit-lint) failed to load | `config_schema` is a list of typed fields, checked field by field (design doc 10's prompt list) |
| The 3.2 registry scanned one level of the skills folder, so `skills/ecc-imported/<id>/` never loaded and the catalog folder itself was reported as broken | The registry reads the catalog folder's children, and the folder signature covers them |
| The 3.3 double skill bypass left every "always" skill to its manifest, so a bypassed request still carried them | Both bypass headers now stop the routers before any skill is scored |
| The reference's Studio deletes and writes any path a request names | The router refuses a non-custom folder, an embedded id, the catalog folder and a symlink before any write (divergence 405) |
| The reference's `dispatchHook` imports `hook.js` with no sandbox and is never called | Rules are data; nothing in a skill folder runs (design doc 22) |
| The reference's repeat-turn reminder keyed on the client's session id alone | The key includes the caller, so one key never reads another's state (divergence 409) |
| The reference's classifier pins `gpt-4o-mini`, a model the router may not serve | The second tier asks a member of the planning combo, so it spends a call the operator already configured (divergence 413) |
| The reference's code-combo switch runs after its key check | A key that may not call the code combo is not planned for, so it is never moved onto one and never charged for a plan it cannot use (divergence 416) |
| The 3.5 audit found the Studio wrote to the data directory and not the skills folder, so no skill could be created through the dashboard | one `skillsDir()` for the registry and the Studio |
| `legacy_enabled_key` never matched: the reader added `Enabled` to the whole key | `Readers` builds both readers in one place (divergence 421) |
| A skill folder could link `prompt.txt` to a file outside it, and a `legacy_key` could name a credential | the folder is read through a root and a credential key is refused (divergences 419, 420) |
| The smart router's question ran skills and savers and marked the session, so the real request got a reminder | every internal call carries every bypass switch and no session id (divergence 424) |
| The reference's plan call keeps the client's tools, and `Promise.race` leaves the timed-out request running | The internal call carries no tools and is cancelled by its context (divergence 414) |
| The reference's `stripPlanMarkersForClient` is imported and never called, so `autoPlanShowInResponse` is decorative | The flag is stored and answered, and the design says plainly that it changes nothing: the plan never travels in the answer |
| `/api/settings` is a fixed view, so a skill's saved config value was never read back and the control snapped to its default. | `GET /api/skills` carries each skill's stored `values`, read under the same `SettingKey` the write uses. |
| A prompt is message text, but the Studio checked it with the header rule (`text.HasControl`), so every multi-line markdown prompt was refused while an imported one was never checked | `checkPrompt` allows a tab and a line break and refuses the rest of Cc; the manifest fields keep the stricter rule |
| 4.78: a skill source cloned by `git` is checked and then resolved again by git itself, which leaves the rebinding window the dialer exists to close. | Accepted (A6): the source must be on the operator's exact list, and the tarball path dials through the guarded client; a repository on an attacker-controlled domain would be an operator mistake, not a client's. |
| 4.144: a catalog sync built an HTTP client per call and left its idle sockets for 90 s. | The client closes its idle connections when the sync ends, in the handler and in the CLI path. |
| 4.164: the start runner skipped the settings cleanup when no logger was set and the default-on seed failed, and a delete that could not record its ledger row said nothing | The cleanup always runs and the logger is only for the message; the delete logs the cause before answering 500 |
| 4.165: the start pass read the registry and the settings with no lock while a Studio write could land between them | The registry owns one write lock; the Studio holds it for each write and the start pass holds it for the seed and the prune. `TestTheStartPassWaitsForAStudioWriteInFlight` |
