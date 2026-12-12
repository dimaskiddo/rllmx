# Design 23: CLI (`cmd/rllmx/`, `internal/command/`)

**Status:** done

`rllmx <name>` from the binary or the source tree; with no name `rllmx` starts the server. The command list is in `README.md`; the prompt rules are here.

Dispatch is cobra. `cmd/rllmx/cli.go` builds the root command that starts the server; `cmd/rllmx/commands.go` is the one table of subcommands. Each command is a file beside it (`db_migrate.go`, `keys.go`, `version.go`, …) that declares the command, its flags, its argument count and its help text. The body runs in `internal/command`, over a `command.Console` that reads the parsed flags and the terminal (`Ask` and `Secret`). Cobra's completion command is off, so the table is the whole surface, and `--help` lists each command's flags.

| Command | State | Notes |
|---|---|---|
| `version` | done | Version and commit, printed from the build |
| `health` | unverified | Exits non-zero when the local `/api/health` is not 200. A live listener confirms it |
| `db:backup`, `db:check`, `db:vacuum`, `db:migrate` | done | See design doc 15 |
| `db:import-config`, `db:import-analytics` | done | See design doc 15 |
| `keys:create\|list\|revoke`, `password:reset` | done | Hidden prompt through `ctx.Secret`; three tries, 2 s after a wrong one; the key printed once |
| `auth:mode` | done | Sets the sign-in policy and may configure the OIDC client; the client secret is a hidden prompt. See design doc 2 |
| `skills:sync` | done | Imports a skill catalog from a local folder or an allowlisted https source; no source takes the official catalog. See design doc 11 |
| `upgrade` | done | Downloads the newest release for the platform, verifies its checksum, replaces the binary and restarts it. See design doc 22 |
| `db:export-plain` | done | Asks the dashboard password, confirms, then writes the copy |

## Rules

- A command that changes or reveals a secret prompts with the console `Secret` prompt and never takes the password as a flag or environment variable.
- `db` commands ask no password: whoever can run them can already read the files. `db:export-plain` is the exception, because it writes every credential in plain text.
- Destructive commands confirm on the terminal: `db:vacuum` asks y/N, `db:import-config` shows its plan and asks y/N or takes `--yes`, `db:import-analytics --drop-old` needs a typed `DROP`.
- The confirmation is a typed answer read with `Ask`, never a defaulted yes/no. Without a terminal a command refuses unless `--yes` is given.
- A command not in the table in `cmd/rllmx/commands.go` does not exist. There is no other command source.

---

## Remaining work

None. `health` is `unverified` only because a live listener confirms it.

---

## Divergences

Deliberate differences from the references in this area. Numbers are stable and cited from other docs.

| # | What we do differently | Why it is better |
|---|---|---|
| 195 | Commands (`rllmx db:backup`) on local store only; passwords typed at hidden prompt, never from flag or environment; the server starts when no command is given | No remote command surface, no secret in process list or environment; one table listed by `rllmx --help` |
| 1, 2, 45 | No bypass header or token; self-calls in-process; terminal commands prompt | No shared long-lived secret, no remote command surface |

---

## Findings

| Finding | Decision |
|---|---|
| The framework registered its own command set, so an allowlist had to filter registrations after the fact. | One table in `cmd/rllmx/commands.go`; a command not in it does not exist. |
| Cobra's root command passes an unknown name to its own `RunE`, which starts the server. | The root takes `cobra.NoArgs`, so `rllmx artisan` is refused before a server is built. |
| Options left undeclared meant cobra parsed nothing: `rllmx db:migrate --help` listed no flags and a mistyped flag became a positional argument. | Each command file declares its flags and its `cobra.Args`; `command.Console` reads the parsed set; help text and refusals come from one place. |
| Command logic behind one `Signature`/`Description`/`Handle` interface kept 16 types in one package and named each command twice. | The file that declares the command is the command: cobra's `Use` and `Short` are the name and the help; the logic keeps its tests in `internal/command`. |
| One package holding 16 command types and their helpers meant a fix to one family touched another's file. | The runtime (`console`, the two runtimes, the lock and the confirmation) stays in `internal/command`; each family is a child package (`db`, `account`, `skills`, `system`); `tests/imports_test.go` refuses a sibling import or a parent that imports a family. |
| Commands exited inside the body: `db:import-analytics` never printed its reason and leaked its work folder; `-eFILE` was ignored; a failed relaunch exited 0; `upgrade` without a terminal printed nothing and exited 0; a stop signal installed for every command made Ctrl-C at a prompt do nothing; every invocation, `version` included, dialled Redis. | Failures return their error, `-eFILE` is read, a failed relaunch and an unconfirmed upgrade exit non-zero, only the server installs the signal context, `commands()` does not build the provider wiring, and a top-level error is scrubbed before it reaches the terminal. |
