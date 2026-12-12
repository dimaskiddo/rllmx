# Router-LLM - Reference Parity

How closely Router-LLM follows 9router. The reference is read-only and never copied (`AGENTS.md`, Clean-Room Rule). Update the matching row with the feature.

---

## 1. Pinned Reference

| Reference | Version | Commit | Commit date | Role |
|---|---|---|---|---|
| 9router | 0.6.1 | `2fb8f56f` | 2026-12-11 | Behavior baseline |
| 9router-extended | 0.5.123-extended | `14052060` | 2026-11-23 | Extended fork, not yet rebased on 0.6.1; its delta matches the baseline except where recorded |
| RTK | 1.3.0 | `b3693b49` | 2026-11-30 | Behavior reference for the token-saver filters only (design doc 10); never a baseline for another area |

RTK is Rust and Apache-2.0; nothing of it is ported, only its behavior is re-authored in Go. Where it and the 9router baseline disagree, the baseline wins everywhere except the lossless-filter rules of design doc 10, where RTK is the stricter reference.

The project also tracks the extended fork, [9Router-Extended](https://github.com/thunderkex/9router-extended), built on the same upstream release. On disagreement the baseline wins, and only the fork's own additions are adopted.

---

## 2. Where Things Are

Status changes go in the document holding the row; pins and status values stay here.

| File | Holds |
|---|---|
| [`design/`](design/) | One design document per area: status, design, parity tables, findings |
| [`DIVERGENCES.md`](DIVERGENCES.md) | Index of divergence identifiers; rows live in each design document |

---

## 3. Status Values

| Status | Meaning |
|---|---|
| `todo` | Planned for v1, not started |
| `partial` | Started, some behavior missing |
| `done` | Implemented, tested, documented |
| `unverified` | Built and tested against fakes; a live account, or a live engine such as PostgreSQL, is the missing evidence |
| `diverged` | On purpose differently; see the design document's `Divergences` section |
| `deferred` | Not in v1, may come later |
| `out` | Excluded for good (needs a spawned process other than the filter-gated `git clone`, outside scope) |
| `experimental` | Built and tested, but its behaviour or format may still change; documented as such where it is offered |
| `deprecated` | Still works, scheduled for removal; the design document names the replacement and the release it goes in |
| `n/a` | Policy or a list, not a build target (design document 22) |

`ROADMAP.md` is written for readers and uses three words. They map onto these: **built** is `done` or `unverified` (the second says the live check is still owed), **partial** is `partial`, and **planned** is `todo` or `deferred`.

---

## 4. History

A change to the pin in section 1 is recorded in the same change.

| Pin | Moved from | What changed in the wire | Unverified until |
|---|---|---|---|
| 9router 0.6.1 (`2fb8f56f`, 2026-12-11) | 0.5.131 (`4dc4d3d2`) | The Codex handshake held for a single account, tool-schema patterns with lookaround stripped for Codex, a bound on a Responses stream collected into JSON, 429 locks released when a usage read shows room (Codex and Claude on a request, any provider on the dashboard) and a Claude refill that frees them, OpenRouter's speech route with Eleven v4 Turbo and Fish Audio Drama 3, MiniMax M4 and M3.1 Flash with a live model list, OpenCode's console sign-in and its Muse Ember stop rule, the Google AI Ultra plan | The Google AI plan, the OpenCode console sign-in and MiniMax's live list are checked against the reference's documented wire and fakes only; a live account is the evidence still owed (`unverified`, design docs 04, 06 and 08). Not taken: per-key limits, expiry and notes (D532), the Headroom pipx fix, the dashboard restyle and the translations |
| 9router 0.5.131 (`4dc4d3d2`, 2026-12-09) | 0.5.128 (`1f3117cd`) | Claude's `C` signature form and blank signed thinking, a store for the signed thinking a client cannot send back, the Claude Code TLS lane, quota wording and a 413 as a rate limit, GLM-5.4 vision, Mistral Vibe, Kiro's catalog token type, Codex's schema strip, xAI speech and transcription, Gemini Live's protocol, HuggingFace's fal body, Codex image usage, Desearch | The Claude Code lane and the signed-thinking store are checked against the reference's documented wire and fakes only; a live Anthropic account is the evidence still owed (`unverified`, design docs 07 and 14) |
