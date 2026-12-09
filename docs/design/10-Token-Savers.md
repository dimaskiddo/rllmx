# Design 10: Token Savers (`internal/gateway/saver`)

**Status:** done

The package splits by saver: `rtk` holds the filters and their detector, `headroom` the sidecar client, `caveman` and `ponytail` their own levels and topic, and `prompt` the shared scorer and injector. `saver` itself wires them and holds `Options`, `Stats` and `Apply`.

The savers run on the hub request inside the pipeline's build step, after `translate.Prepare` and the image prefetch, before the codec writes the body. Every format therefore gets them with no per-format code. The body is built once per destination, so an account retry reuses the compacted request.

Every step fails open: a missing setting, a filter that cannot shorten the text, a sidecar that does not answer or an unknown level leaves the request exactly as it was. A request with the header `x-9router-token-saver: off` runs no saver at all.

| Saver | Setting | Behavior |
|---|---|---|
| RTK | `rtkEnabled` (on) | Compacts the text of successful tool results in place with filters that lose nothing the model needs: git status, find, ls, tree, search lists, build output, pytest, `go test -json`, cargo test, a vitest/jest text run and a Maven run, compiler and linter diagnostics, duplicate logs. A test runner's passing rows go with a count and every failure stays verbatim. Git diff and log and grep are shortened only in ways that keep every changed line and every match as written. Line-numbered dumps and long unstructured blobs are detected and left as they came; a Read tool's output is never touched |
| Headroom | `headroomEnabled`, `headroomUrl`, `headroomCompressUserMessages`, `headroomTimeoutMs` | Sends tool output, and user text when allowed, to the operator's compression sidecar at `<url>/v1/compress` |
| Caveman | `cavemanEnabled`, `cavemanLevel`, `cavemanRoutingMode` | Appends a terse-answer instruction to the system prompt; the card carries the reference's own name and description |
| Ponytail | `ponytailEnabled`, `ponytailLevel`, `ponytailRoutingMode` | Appends a minimal-code instruction to the system prompt; the card carries the reference's own name and description |
| Custom prompt | `customPromptEnabled`, `customPrompt` | Appends the operator's own text, independent of the two above |
| PXPIPE | `pxpipe*` | Deferred |
| Sliding-window trim | `tokenSaverEnabled`, `tokenSaverBudget` | Stored and imported, no behavior (D9) |

The order is RTK, Headroom, caveman, ponytail, custom prompt. Each prompt is appended to the first system message as its own `"\n\n"`-delimited segment, or the message is created at the top. An existing segment is never added twice, so a rebuilt body cannot double it.

**Activation modes.** `cavemanRoutingMode` and `ponytailRoutingMode` take `always` or `smart`. The defaults are the extended fork's: caveman `always`, ponytail `smart`.

In `smart` mode the latest user text is scored against that saver's own triggers, keywords and description. Triggers and keywords are kept lower-cased, and a trigger counts only as whole words in the text, ignoring case, punctuation and spacing. The instruction is injected only above a threshold: 0.35 for caveman, 0.30 for ponytail. Greetings and bare arithmetic never match, and the scorer reads at most 4 KiB and 400 tokens. A prompt saver that was on but did not match is named in the request's feature line as `CAVEMAN SKIPPED` or `PONYTAIL SKIPPED`, so an absent match is not mistaken for a disabled saver. RTK has no mode: the line prints `RTK ON (filters)` with what it compacted, `RTK ON` when it ran and nothing qualified, and `RTK OFF` when switched off. The usage row still lists only the savers that acted.

**RTK details.** A block under 500 bytes or over 10 MiB is passed through, and the detector reads only its first 1 KiB and its last 1 KiB: a runner prints its summary at the end. A block is searched whole for a `diff --git` or `@@` line, because a `git show` can open with a header longer than that and a diff is never normalised. The most specific shape wins, and a filter's output is accepted only when it is non-empty and strictly shorter than its input. A tool result the client marked as an error is never touched, so a trace reaches the model whole.

*Detection order:* git log, git diff, git status, cargo test, Maven, vitest/jest, tsc, pytest, `go test -json`, build output, porcelain status, grep, find, tree, ls, search list, numbered dump, duplicate log, long blob.

*Lossless, or left alone.* A filter keeps what a model needs byte for byte and says so when it cuts: a block that does not fit its shape comes back exactly as it was, and no filter falls through to another one, which could mangle it differently. Two filters would drop something that cannot be fetched again, so they stay off and a matching block is left untouched: the numbered dump (the middle of a file the model will edit) and the long-blob truncation (the middle of an output nobody can run again).

*Git diff.* The `diff --git`, `index`, mode, rename and `---`/`+++` header lines become one `File:` line, and a `Binary files … differ` line stays as written. Each `@@` line and every line of its body stay as written, with no indent, and so does a `\ No newline` marker. A hunk is read by the counts in its `@@` line, so a deleted line that starts with `--` (a SQL comment) is a change and not a header, and a block whose body disagrees with its counts comes back whole. A block that carries a diff is never normalised, so a change in trailing blanks or a carriage return stays visible.

*Git log.* Each commit keeps its `commit`, `Merge`, `Author` and `Date` lines, its subject and the first 3 lines of its body; sign-off and co-author trailers go, and a shortened body ends with `[+N lines omitted]`. More than 50 commits end with `[N more commits not shown; re-run with -n to see them]`. A log with a patch inside, or in a one-line form, comes back whole.

*Grep.* Each file is listed once, in the order it first appeared, with every match as `line:content` and the content untouched, indentation included, under a count line. A Windows drive prefix belongs to the path. If any non-empty line is not a match (a context line, a `--` separator, an error message), the block comes back whole.

*Read tools.* The tool name of each result is found through its call id (a Claude `tool_use`, an OpenAI or Responses call, a Kiro tool use). The output of `read`, `read_file`, `readfile`, `read_file_v2`, `view` and `view_file`, in any case, is never rewritten, because a later edit has to match the bytes on disk.

*Normalisation.* For a result of 500 bytes or more from a known tool that is not a Read tool, the colour codes and window titles are removed, a progress line redrawn with a carriage return keeps only its last frame, trailing blanks go, and three or more identical adjacent lines of at least 8 characters become one line with `[xN]`. The result is used only when it is shorter, and it is also what is kept when the filter saves nothing (the hit is named `normalize`). An unknown tool is never normalised, because it could be a reader under another name.

*Filters.* Git status lists every file with no cap, lists conflicting files by name, reads the long form's untracked paths and skips its parenthesised hints, and returns a block that holds no status at all as it came instead of inventing "clean". A block of mostly `N|content` lines is never porcelain, because a padded number can look like the two status columns. Build output keeps every line it does not recognise, in order: only a run of progress lines of one kind (compiling, cargo checking, downloading, pip resolving, a pnpm, bundler, composer, brew or make run, a terraform refresh) becomes a count, npm deprecations past 3 and npm or yarn warnings past 5 become one counter where the first was dropped, and repeated blank lines become one. The duplicate collapse and the tree filter have no line cap, and `ls` keeps a noise directory by name. Pytest keeps everything from the first `FAILURES` or `ERRORS` header verbatim, and a run with none comes back with only its colour removed. `go test -json` is recognised only as a leading stream (a byte order mark and `go: downloading` lines allowed first) and keeps a header with the counts, every package and build failure, every output line of each failed test and any line that is not an event; a package failure that follows a test failure is not counted twice, and a stream with nothing finished comes back unchanged.

*Test runners and diagnostics.* A cargo, vitest, jest or Maven run drops its passing rows (two or more adjacent ones become one count; a lone one is kept because a count would be longer) and keeps every failure, the failed-test section, each test's own output and the summary. The reference's ten-failure and 200-character caps are not copied. A compiler or linter block (mypy, ruff, go vet and build, gcc, eslint's unix format, tsc) is grouped by file like grep, keeping every row as written with its message whole; a leading `# package` header and the trailer that totals the rows are kept, and any other line returns the block as it came. RTK's grouping caps, its 120-character cut and its "top codes" line are not copied.

Every cap that remains is a package constant: 10 matches per file, 10 names per directory and 20 directories, 5 extensions in an `ls` summary, and 120 head with 60 tail lines for a truncated block that no longer runs.

**Headroom details.** The client posts `{messages, model}` to `<url>/v1/compress`, under a timeout from 100 ms to 60 s (default 3 s), and reads at most 8 MiB. The projection sends every successful tool result, and user text when `headroomCompressUserMessages` is on. The system prompt and any message with more than one part are never sent.

An answer is applied only when the row count, roles and tool call ids all match, and only for a row whose text is non-empty and shorter. One mismatch discards the whole answer.

The sidecar address is the settings row's `headroomUrl`, which is empty until the operator sets it, then the `SAVER_HEADROOM_URL` configuration value, then `http://localhost:8787`. Each distinct host gets a client built through the outbound guard with that host added to the allow list, so a local sidecar needs no `UPSTREAM_ALLOW_PRIVATE` entry.

**Dashboard routes.** `GET /api/headroom/status` answers the configured address and whether it serves `/health` within 1.5 s. `/api/headroom/proxy/*path` forwards GET, POST, PUT, PATCH and DELETE to the sidecar. Both need a dashboard session.

The proxy strips hop-by-hop headers, does not forward `Host`, follows no redirect, and caps the body at 8 MiB. `Cookie`, `Authorization` and `Set-Cookie` never cross it in either direction, the answer is sent under `Content-Security-Policy: sandbox` and `nosniff`, and any user info is stripped from an address before it is shown.

**Response cache.** The key carries a saver fingerprint: the enabled switches, the levels, both activation modes, the user-message flag, and a hash of the custom prompt and the sidecar address. An answer produced with one configuration is never served for another.

---

## Dashboard

`/dashboard/token-saver` writes `rtkEnabled`, `headroomEnabled`, `headroomUrl`, `headroomCompressUserMessages`, `headroomTimeoutMs`, the four `caveman*` and `ponytail*` keys, and `customPromptEnabled` with `customPrompt`. The Auto-Plan card follows the Watermark Remover and writes the nine `autoPlan*` keys (design doc 11). The Model Auto-Switcher card follows it and writes `autoSwitchEnabled` and `autoSwitchRules` (design doc 11): a watched model, the model or combo to move to, and the total requests one task may send before it moves; it is a router step, not a saver, so it never edits a prompt. The cards stack in one column, because each body appears and hides and a two-column grid leaves a short card beside a tall one. The level buttons offer lite, full and ultra; a stored `wenyan*` level shows as ultra outside a Chinese locale, and the sidecar's process controls are not offered here (D398).

## Parity: Token Savers

| Feature | Reference | Package | Status |
|---|---|---|---|
| RTK filters (18), the Read-tool exemption and the upstream-style normalisation | `open-sse/rtk/filters/*`, `index.js`, `autodetect.js` | `saver/rtk`, `saver` | done |
| The proxy's adjacent-duplicate collapse (`[xN]`) and its build-log progress kinds | RTK 1.3.0: `proxy/src/pipeline/normalize.rs`, `src/cmds/*/…_cmd.rs`, `src/filters/*.toml` (only their progress rows) | `saver/rtk` | done |
| Test-runner filters: cargo test, vitest/jest text, Maven surefire | RTK 1.3.0: `src/cmds/rust/cargo_cmd.rs`, `src/cmds/js/vitest_cmd.rs`, `src/cmds/jvm/mvn_cmd.rs` | `saver/rtk` | done |
| Diagnostics filters: mypy, ruff, go vet and build, gcc, eslint unix, tsc | RTK 1.3.0: `src/cmds/python/mypy_cmd.rs`, `src/cmds/go/go_cmd.rs`, `src/cmds/js/lint_cmd.rs`, `src/cmds/js/tsc_cmd.rs` | `saver/rtk` | done |
| Command-keyed TOML filters, `max_lines`/`tail_lines`/`on_empty` swaps, docker/kubectl/aws/gh/psql, the log analyzer, `base64-elide`, lockfile, toon, minify-json, CCR and ingest truncation | `src/filters/*.toml`, `src/cmds/{cloud,git}/…`, `proxy/src/pipeline/ingest_filter.rs` | none | out (lossy, or the command line is known only there) |
| Git diff, git log and grep kept lossless, with a count and a way back where they cut | RTK 1.3.0: the git diff and log compaction, the grouped-grep method and its all-or-nothing parse, the proxy's lossless-only rule (D494, D495) | `saver/rtk` | done |
| Numbered dumps and long-blob truncation held back | RTK 1.3.0: reads are never rewritten and the cap runs only where the full text is stored | `saver/rtk` | diverged (D494) |
| Detection and the smaller-only rule | `open-sse/rtk/autodetect.js`, `applyFilter.js` | `saver/rtk` | done |
| The two built-in prompt styles, level and activation mode | the reference's `rtk` prompt files, the extended fork's skill manifests | `saver/caveman`, `saver/ponytail`, `saver/prompt` | done |
| Watermark Remover: the skill's prompt (smart or always) and the strip of invisible characters from every answer | `skills/watermarks-remover`, none for the strip | `internal/gateway/skill`, `internal/platform/text`, `internal/gateway/pipeline` | done (the prompt is the extended fork's own text; the strip is D428); the usage row reports the prompt half under savers |
| Custom prompt | `open-sse/rtk/customPrompt.js` | `saver`, `saver/prompt` | done |
| Headroom client | `open-sse/rtk/headroom.js` | `saver/headroom` | done |
| `/api/headroom/status`, `/api/headroom/proxy` | `src/app/api/headroom/{status,proxy}` | `internal/server/handler` | done |
| Sidecar process management (`start`, `stop`, `restart`, `detect-port`, `extras`, `auto-setup`, `update`) | `src/app/api/headroom/*`, `src/lib/headroom/process.js` | none | out (D398) |
| Dashboard HTML rewrite inside the proxy | `headroom/proxy/[...path]/route.js` | none | out (D399) |
| `x-9router-token-saver: off` bypass header | `open-sse/handlers/chatCore.js` | `internal/gateway/pipeline` | done |
| Sliding-window trim (dead code in the extended fork) | extended `open-sse/rtk/trim.js` | none | out (D9) |
| PXPIPE | `open-sse/rtk/pxpipe.js` | none | deferred |

---

## Remaining work
**Step.** None. A live Headroom sidecar was never called here; the tests stand a fake one in its place, so a real deployment is the missing evidence.

---

## Divergences

Deliberate differences from the references in this area. Numbers are stable and cited from other docs.

| # | What we do differently | Why it is better |
|---|---|---|
| 134 | Kept as entered (spaces trimmed) | Providers with trailing slash validate |
| 9 | Dropped; `tokenSaverEnabled`, `tokenSaverBudget` kept and imported with no behavior | Dead in the reference (scope cut) |
| 395 | `cavemanRoutingMode` and `ponytailRoutingMode` are honored | The extended fork ships the option in its manifests but injects from the enable flags alone, so its "Smart" label does nothing |
| 428 | Watermark Remover also strips the invisible characters from a delivered answer, raw UTF-8 and `\uXXXX` escapes, streaming included | The reference only asks the model not to emit them; asking is not a guarantee, and a client that copies the answer carries the mark either way |
| 396 | Retired: the level texts are the reference's own, kept verbatim | The maintainer directed using the reference texts directly; each package names its source, and an edit tracks the reference |
| 397 | Headroom is sent tool output and, when allowed, user text; the system prompt is never sent | A compression proxy that rewrites the operator's instructions can change behavior in ways no setting explains |
| 398 | No sidecar install, start, stop, restart, port detection, extras or update | Process management is out of scope (`design doc 22`); the operator runs the sidecar |
| 399 | The proxy does not rewrite the sidecar's dashboard HTML | The sidecar's own UI is not part of v1, and rewriting a third party's HTML invites breakage |
| 418 | The proxy never forwards the dashboard session or an `Authorization` header, drops `Set-Cookie`, and sandboxes what the sidecar sends | A sidecar page is served on the dashboard's origin: a process that took the port could have read the session and run script as the administrator |
| 494 | Git diff, git log and grep are shortened only by dropping what no reader needs (header lines, trailers, the middle of a long log), keep every changed line and match as written, say how many commits were left out, and return a block whole when it does not fit their shape. The numbered dump and the long-blob truncation stay off | The reference cuts the context of a diff, a log's body and all but 10 matches per file with no count, skips any grep row it cannot parse, and keeps the head of a long output, which loses an error line at its end **(improvement)** |
| 495 | A block that carries a diff is not normalised | The reference strips trailing blanks and carriage returns from every line, so a change that only adds or removes them shows as `-foo` against `+foo` **(improvement)** |

---

## Findings

| Finding | Decision |
|---|---|
| `tools/mutant.sh` marks the case-insensitive bypass, inject-once, the failed-tool-result skip, the minimum size, the UTF-8 head cut, the cache fingerprint, the sidecar row identity, the no-grow rule, the proxy credential rule and the loopback rule CAUGHT | pinned by tests |
| Three designed mutants are equivalent and stay MISSED: the arithmetic skip (an all-digit query tokenizes to nothing), the trigger boost (a trigger's own words are already in the document vector) and the segment separator (every built-in prompt is one line) | accepted, no behavior to pin |
| The extended fork's `routing_mode` is honored here and ignored there (D395) | fixed |
| The settings row seeded `headroomUrl` with the localhost default, so `SAVER_HEADROOM_URL` was never read on a fresh install | the seed is empty |
| The response key left out whether caveman and ponytail were on, so toggling one served the old style for the cache lifetime | both switches are in the key |
| The scorer was a copy of the skill scorer (D400) | one package, `internal/platform/relevance`; the 24 smart verdicts are pinned |
| The caveman and ponytail level texts are the reference's own, with their source named in each package (D396 retired) | kept verbatim; an edit tracks the reference |
| The 0.5.128 sync made RTK lossless by switching five filters off; the real RTK engine shows three of them can run without losing a line: git diff, git log and grep are re-authored to keep every changed line and match, to count what they cut and to return a block whole when it does not fit | git diff reads a hunk by its `@@` counts (a deleted `-- comment` is a change), git log is cut by commit with a count, grep refuses a block with a stray line, and a diff is not normalised; the numbered dump and the truncation stay off. `TestAGitDiffKeepsEveryBodyLineByteForByteAndReadsHunksByTheirCounts`, `TestAWhitespaceOnlyDiffChangeStaysVisible`, `TestAGitLogKeepsHeadersCutsBodiesDropsTrailersAndCountsTheCommitsItDoesNotShow`, `TestGrepKeepsEveryMatchAsWrittenAndRefusesABlockWithAStrayLine`, `TestTheFiltersThatCannotSayHowToGetTheRestLeaveAMatchingBlockExactlyAsItCame`, `TestAFailedTestKeepsItsOutputWhenTheStreamNamesNoPackage` |
| 4.161: the reference's runner and lint filters cut failures at ten, truncate messages at 120 characters, print only the head of a long output, and key most of their filters on the command line, none of which this proxy has | The runner filters drop only passing rows, with a count, and keep every failure and summary; diagnostics are grouped by file with each message whole; the command-keyed, capping and replacement filters are `out`. The detector reads the last 1 KiB too, because a runner's summary comes after the detail. `TestARunnerSummaryAtTheEndFindsItsFilter`, `TestACargoRunKeepsEveryFailureAndCountsWhatPassed`, `TestAJSTestRunKeepsTheFailedTestsAndTheSummary`, `TestAMavenRunKeepsTheFailingClassAndTheTotals`, `TestDiagnosticsKeepEveryRowAndTheirSummary`, `TestTscGroupsErrorsByFileWithTheirFullMessage` |
| 4.164: the runner filters counted a lone passing row as a run, which lost the test name and could make the block longer, and missed a failing Maven run whose totals read `[ERROR]` and the surefire 3 rows that read `-- in` | A run of two or more is counted and a lone row stays; the Maven totals and pass rows read both spellings; the gem progress kind needs a bare version. `TestALonePassingRowKeepsItsNameBesideACollapsedRun`, `TestAFailingMavenRunWithModernRowsIsDetectedAndCollapsed` |
