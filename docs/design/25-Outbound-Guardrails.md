# Design 25: Outbound Guardrails (`internal/gateway/guardrail`)

**Status:** done

The guardrails look for secrets and personal data in what a client sends, and redact, mask or refuse it before it leaves for an upstream. Neither 9router nor its extended fork inspects request content; their only redaction is in logs and in `redacted_thinking` handling. This area is new (D515).

## What is checked

The check reads the canonical request, the typed `translate.Request`, so OpenAI, Claude, Gemini, Responses and Ollama clients share one path. It covers the text of every message (system, user, assistant and tool results), a message's reasoning text, a mid-conversation system turn, the arguments of every tool call and the request's `user` field. Assistant turns are included because a client replays the history, and a masked secret that came back in an earlier answer is in it.

Not checked: tool definitions, images, files and audio, the reasoning text of a block that carries a signature (its provider checks the exact text, so a rewrite would fail the next turn), and the media endpoints (embeddings, images, speech, video, search and fetch). A field the hub does not model (`Extra`, which a request keeps only when it goes out in its own format) cannot be rewritten, so a match there refuses the request under an enforcing mode (see Limits).

| Kind | Detectors |
|---|---|
| Secrets | `private_key` (a PEM block to its end line), `aws_access_key`, `aws_secret_key`, `github_token`, `gitlab_token`, `slack_token`, `slack_webhook`, `stripe_key`, `anthropic_key`, `openai_key`, `jwt`, `gcp_api_key`, `azure_storage_key`, `url_credentials` (only the user and password of a URL), `auth_header` (Bearer or Basic with a value of 16 or more characters containing a digit), `secret_assignment` (a `password`, `secret`, `token` or `api_key` style name set to a value of 16 or more characters, replaced value only) |
| Personal data | `email`, `phone`, `payment_card` (Luhn), `iban` (mod 97), `id_nik` (Indonesian NIK, province and birth date structure), `id_npwp`, `us_ssn` (no 000, 666 or 9xx area), `uk_nino`, `ipv4` and `ipv6` (off until switched on) |

The first group of secret patterns is `redactor.Secrets`, the same table the log scrubber uses, so the two cannot drift. `secret_assignment` also requires the value to look random: at least two of lower case, upper case and digits, and Shannon entropy of 3.5 bits per byte or more. A template reference, a short word or a repeated character does not match. A 16-digit number is read as a NIK before a card, and a card must pass Luhn, start with 2 to 6 and not be one repeated digit, so a UUID, a hash, a version or a timestamp is left alone.

Custom rules are an admin's own: a regular expression (Go's RE2, so matching is linear in the text) or a keyword matched without regard to case. A rule has a name of up to 48 characters of `a-z`, `0-9`, `_` and `-`, a pattern of up to 512 bytes that does not match empty text, an optional action and an on switch. At most 32 rules, and the whole document is at most 32 KiB. Nothing is executed and no process is started.

## Actions

| Action | What the request does |
|---|---|
| `detect` | Goes out as it is. The match is counted by rule name |
| `redact` | Each match becomes `[REDACTED:<RULE>]`, for example `[REDACTED:GITHUB_TOKEN]` |
| `mask` | Each distinct value becomes `<<RLLMX_SECRET_n>>`, the same token for the same value. The answer gets the value back |
| `block` | The request is refused with a 400 in the client's own error format. The message names only the kind (a secret, personal data, or text a rule forbids) |

The setting is the `guardrails` key of the settings row (Go only, never imported): `mode` (`off`, `detect`, `redact`, `mask`, `block` or `custom`; no mode means `detect`, so a router with no saved setting scans and counts every request but changes and refuses nothing), `detectors` (per built-in id: `enabled` and an own `action`) and `rules`. A fixed mode (`redact`, `mask` or `block`) sets the action of every built-in detector and ignores a stored own action, except for `ipv4` and `ipv6`, which keep theirs in every mode because rewriting addresses breaks logs and configs; under `custom` each detector takes its own action, else `detect`. A custom rule's action is its own, else the mode's (`detect` under `custom`). `guardrail.Parse` is the one validator: the settings write calls it, so what is saved always compiles on the request path, and its errors name the field and never the pattern. Writing the setting is admin only.

## Where it runs

1. Stage `guardrail`, after the tool-loop check and before Auto Plan. It reads the policy and scans the parsed request once. It rewrites nothing and decides no block. A request the check cannot vouch for fails here under an enforcing mode: over the scan limit, or a failed check, is a 400.
2. `buildBody`, right after `translate.Prepare` and before the image prefetch and the token savers. It runs for every destination the request is built for, because a combo member, a panel member and a capacity adapter each read the client's body again. Here the destination is known:
   - A destination the operator exempted gets the request as it is, and the route line says `GUARD exempt`.
   - Any other destination is rewritten as the policy says. A finding whose action is `block` answers a 400 for this destination. Inside a combo that is a member failure, so an exempt member can still answer; when none can, the walk returns the 400.
3. The savers, the skill routers and the codec run on the rewritten request, so Headroom and RTK never see a secret.

An internal call, such as the Auto Plan planning request and its judge, re-enters `Handle` and is checked like any other, so it needs no code of its own. A request that carries something an enforcing policy would change is kept out of the response cache, which also keeps its prompt away from the embedding model.

## Exemptions

The only exemptions are set in the environment (`GUARDRAIL_ALLOW_PROVIDERS`, `GUARDRAIL_ALLOW_MODELS`, `GUARDRAIL_ALLOW_HOSTS`, `design doc 17`). All three are empty by default. There is no per-key bypass and the dashboard cannot exempt a destination; it only shows the list. A provider on this machine is checked like any other. A host name is compared as written and never resolved, so a name that is later pointed somewhere else does not carry its exemption with it. A bad entry stops the start.

## Mask and the answer

The vault is one request's table of value to token. It is created with the request, shared by the members of a combo so the tokens agree, and dropped when `Handle` returns. It is never logged, stored, cached or pooled. Go cannot overwrite a string, so dropping releases the references and does not zero the memory.

- A non-stream answer is restored on the hub response before the client codec writes it: text parts, reasoning and tool-call arguments. A restored value inside tool-call arguments is escaped, so the document stays valid. The arguments of a Responses custom tool call are raw text, not JSON, so they are restored unescaped: a masked key written by `apply_patch` keeps its newlines.
- A stream is restored by `stream.Job.Restore`. Text, reasoning and each tool call's arguments keep only a trailing piece that could still become a placeholder (a suffix that is a prefix of `<<RLLMX_`, or an open token no longer than the longest placeholder), give it up when the text diverges, and flush it into the chunk that carries the finish reason and before the writer closes. The buffer never holds more than one placeholder's length per field. SSE and NDJSON share the one path.
- A stream with a restorer always goes through the codecs, even when the client and the upstream speak the same format, because only the hub chunk can be rewritten whole. That loses what the codec does not model, and it only happens for a request that masked something.
- A fusion panel member keeps its placeholders, because its text goes to the judge and not to the client. The judge's answer is restored.

## Limits and failure

| Limit | Value |
|---|---|
| Scanned per field | 2 MiB |
| Scanned per request | 16 MiB |
| Replacements per request | 1,024 |

An enforcing policy fails closed: going over a limit, a recovered panic in a pattern, or a match in a field the hub cannot rewrite refuses the request with a 400. `detect` fails open: it scans up to the limit and lets the request go, and the part it did not scan goes out untouched. Only a match that a rule would replace counts toward the replacement limit, so a `detect` rule never refuses a request. An unreadable or invalid settings row uses the last policy that compiled, and a WARN line says so once per document; with none, the request is refused with a 503. A refusal's class in the usage row is `guardrail`.

Matches are counted by rule name only. A request the guardrails rewrote adds `guardrail` to the usage row's saver names, and the span carries `rllmx.guardrail` (a boolean). No log line, counter, span, error body or row holds a matched value, a snippet or a token.

## Dashboard and API

- **Guardrails** page (admin only): the mode, picked from a dropdown in the card head with every mode explained on the card; a list for the secret detectors and one for personal data (on switch and action each, the action locked to the mode unless it is `custom` or the detector keeps its own); the custom rules, one row each; the exemption lists the environment set (read only); and a dry-run box. The mode and the detectors save as they change, and only the custom rules have a Save button, so a half-written rule is never stored by a toggle.
- `GET /api/guardrails` (`ClassAlwaysProtected`): the built-in detector ids with their category, default and whether they keep their own action under a fixed mode, and the exemption lists.
- `POST /api/guardrails/test` (`ClassAlwaysProtected`): runs the posted settings, or the default ones (`detect`), over a sample of up to 64 KiB, in memory, and answers the findings and the sample as the request path would send it: unchanged for `detect` and `block` (`blocked` says whether a rule refuses), placeholders for `redact`, tokens from a fresh vault for `mask`, and nothing found under `off`. The answer can hold a detected value the caller posted, and it is never stored or cached.
- Metrics: `rllmx_guardrail_findings_total{rule,action}` and `rllmx_guardrail_refusals_total{reason}` (`docs/METRICS.md`).

## Parity

| Feature | Reference | Status |
|---|---|---|
| Outbound secret and PII detection, redaction, masking, blocking | None (9router 0.5.123 only scrubs logs) | diverged (D515) |

## Divergences

Deliberate differences from the references in this area. Numbers are stable and cited from other docs.

| # | What we do differently | Why it is better |
|---|---|---|
| 515 | A request is checked for secrets and personal data on the canonical request and redacted, masked or refused before it leaves for an upstream; a masked answer is restored on both streamed and non-streamed responses. The reference has no request-content check. **Built** | Prompts and tool output are where keys, tokens and customers' details leak to a third party, and a router sees every one of them in one shape **(New Feature)** |

## Findings

| Finding | Decision |
|---|---|
| The body is read again for every combo member, so a rewrite made once is lost. | The rewrite runs in `buildBody` for each destination. The first scan only counts, and it is the one that fails closed on a request it cannot read. |
| A block decided before routing could not let an exempt member answer, and a block decided late would send text out through the side calls. | Block is decided per destination. The side calls (planning, judge) re-enter `Handle`, so they are checked; the embedding of a held request is skipped by keeping it out of the cache. |
| A detect-only policy cut a field over the limit and sent the shortened text upstream, so the check changed a request it was told only to look at. | `text` scans a prefix and copies the rest unchanged. The scan limits still refuse an enforcing policy. |
| A secret after a JSON escape (`\nAKIA...` in a tool call's arguments) sat behind no word boundary, and a double-encoded `\"password\":` hid its quote, so the detectors missed both in enforcing modes. | Text that sits inside a JSON string is matched on a copy of the same length in which each escape is blanked. Offsets do not move, and the replacement still reads the original span. |
| A stream restored every tool call as JSON, which put a literal `\n` into a masked key that a Responses custom tool call carried. | The holdback keeps which calls are custom, and restores them as plain text. |
| A fusion request counted one finding once for each panel member and the judge. | The first scan counts the findings once for the request. A `detect` policy cannot change the request, so the second scan is skipped. |
| A dry run that redacted every match showed Detect only as if it changed text, so it did not tell an admin what a mode would send. | The dry run applies each rule's own action: Detect and Block leave the sample as it is, Redact and Mask rewrite it, and Off finds nothing. The answer can hold a value the caller just posted, so the route stays admin-session only and `no-store`, and the page does not show the text when a rule blocks. A handler test runs the sample under every mode. |
| A same-format stream is a raw passthrough, where a placeholder cannot be rewritten as a whole. | A request that masked something forces the translated path. The cost is written in the dashboard hint and in design 09. |
| A secret list kept here and another in the log scrubber would drift. | The scrubber's patterns became the exported `redactor.Secrets`, and both read it. |
| A stored own action on a detector under a fixed mode would show one action on the page and apply another, or the reverse. | `Parse` ignores it outside `custom`, so the page and the request path read one rule. A document saved before this rule loses that override; no release had shipped the setting. |
