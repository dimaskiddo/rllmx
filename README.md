<p align="center"><img src="docs/images/01-Logo-Optimized.jpeg" alt="Router-LLM logo" width="200"></p>

# 🔀 Router-LLM - Single Endpoint for Every LLM Provider

**Router-LLM** (short name **RLLM**, binary `rllmx`) is an LLM gateway in Go. One base URL routes each request to a configured provider, in the OpenAI, Anthropic, Gemini, Responses and Ollama shapes.

It is a Go rewrite of [9Router](https://github.com/decolua/9router) and its fork [9Router-Extended](https://github.com/thunderkex/9router-extended), written independently. It opens an existing 9router database as a drop-in replacement, and ships as one static binary with an embedded dashboard under the MIT License. The reference versions are pinned in [docs/PARITY.md](docs/PARITY.md).

**Scope:** an LLM request router. No MITM interception, tunnels, installers, launchers or cloud sync.

---

## ✨ Why Router-LLM?

*   **🔌 Single Endpoint:** chat, messages, responses, Gemini, Ollama, embeddings, images, audio, video and search on one port.
*   **🔁 Format Translation:** any client format to any provider, streaming included.
*   **🧩 Combos:** fallback, round-robin, smart and fusion routing over a list of models.
*   **♻️ Account Rotation:** many accounts per provider, with cooldown, backoff and per-model locks.
*   **🔑 OAuth Logins:** Claude Code, Codex, GitHub Copilot, Gemini CLI, Kiro and more, refreshed automatically.
*   **✂️ Token Savers & Skills:** trim tool output and prompts, and add skills that are data, never code.
*   **🛡️ Guardrails:** secrets and personal data are redacted, masked or refused before a request leaves.
*   **🚦 Per-Key Limits:** model allow-lists, budgets and rate limits for each API key.
*   **🩺 Health Aware:** latency tracking, a circuit breaker and a quota tracker for each provider.
*   **🗂️ Drop-In Database:** the 9router SQLite schema, PostgreSQL optional, credentials sealed.
*   **📈 Usage Analytics:** one row per request with tokens and cost, and never a prompt or body.
*   **⚡ Cache:** exact and similar-request response cache, in memory or on Redis.
*   **🔭 Observability:** Prometheus `/metrics`, optional OpenTelemetry tracing and an uptime heartbeat.
*   **📊 Dashboard:** keys, users, providers, combos, usage, quota and settings, with password, OIDC or SAML sign-in.

The full feature list is in [ROADMAP.md](ROADMAP.md).

---

## 📸 Screenshots

<p align="center"><img src="docs/images/02-Login.png" alt="Sign-in page" width="640"></p>
<p align="center"><img src="docs/images/04-Providers.png" alt="Providers page" width="800"></p>

Every page, from Endpoint & Keys to About: **[docs/SCREENSHOTS.md](docs/SCREENSHOTS.md)**.

---

## 🏗️ Architecture at a Glance

```mermaid
graph TD
    Client["Claude Code / Codex / OpenAI SDK / curl"] --> API["HTTP API :20128"]
    Browser["Dashboard"] --> API

    subgraph "Router-LLM"
        API --> Auth["API key / session"]
        Auth --> Guard["Guardrails,<br/>tool-loop check"]
        Guard --> Cache["Response cache<br/>exact + semantic"]
        Cache --> Pipe["Pipeline"]
        Pipe --> Combo["Model resolution, combos"]
        Combo --> Acct["Account selection, cooldown"]
        Acct --> Tr["Translators (OpenAI hub)"]
        Tr --> Exec["Executors"]
        Exec --> Stream["Stream translation, usage"]
        Pipe --> Skills["Token savers, skills"]
        Stream --> Store[("SQLite / PostgreSQL")]
        Acct --> Store
    end

    Exec --> Up["Provider APIs"]
```

See **[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)** for the module map and design decisions.

---

## 📚 Documentation

| Doc | Covers |
|---|---|
| [.env.example](.env.example) | The same variables as a file to copy |
| [ROADMAP.md](ROADMAP.md) | What is built, partial and planned |
| [docs/design/](docs/design/) | One design document per area |
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) | Module map, approved modules, Go conventions |
| [docs/WORKFLOWS.md](docs/WORKFLOWS.md) | Pipeline, startup order and operator procedures |
| [docs/DIVERGENCES.md](docs/DIVERGENCES.md) | Every deliberate difference from the reference |
| [docs/PARITY.md](docs/PARITY.md) | The reference version and the status vocabulary |
| [docs/MIGRATING.md](docs/MIGRATING.md) | Moving from 9Router to Router-LLM and back |
| [docs/ENVIRONMENT.md](docs/ENVIRONMENT.md) | Every environment variable |
| [docs/METRICS.md](docs/METRICS.md) | The `/metrics` export for Prometheus and Grafana |
| [docs/TRACING.md](docs/TRACING.md) | Optional OpenTelemetry tracing |
| [docs/SCREENSHOTS.md](docs/SCREENSHOTS.md) | Every dashboard page |

---

## ⚠️ Upgrading

**Back up `DATA_DIR` before an upgrade.** It holds the database and the sealed credentials, and `DB_ENCRYPTION_SECRET` is the only key to them.

```sh
rllmx upgrade --check   # is there a newer release?
rllmx upgrade           # download, verify the checksum, replace this binary, restart
```

An administrator can run the same upgrade from the dashboard's About page. Container deployments pull the new tag instead (`docker pull dimaskiddo/rllmx:latest`) and are recreated with the same volume.

> **Credentials are sealed on first start.** 9router cannot open the database afterwards. Going back is `rllmx db:export-plain`. Keep the secret: losing it loses every stored credential.

---

## 🚀 Getting Started

### 📋 Prerequisites

*   **Go** 1.26+ (only to build from source)
*   **Make** (for builds)
*   **Docker** (optional, for the container)

---

## 🛠️ Deployment

### 🐳 **Using Container**

```sh
docker run -d \
  -p 20128:20128 \
  -p 127.0.0.1:1455:1455 \
  -e OAUTH_CALLBACK_HOST=0.0.0.0 \
  -e JWT_SECRET=change-me-to-a-long-random-secret \
  -e AUTH_INITIAL_PASSWORD=change-me \
  -e DB_ENCRYPTION_SECRET=$(openssl rand -hex 32) \
  -v rllmx-storage:/usr/local/rllmx/storage:rw \
  --name rllmx \
  dimaskiddo/rllmx:latest
```

Open `http://localhost:20128`, sign in with `AUTH_INITIAL_PASSWORD`, add a provider and create an API key. Generate `DB_ENCRYPTION_SECRET` once: losing it is unrecoverable.

The image runs as uid 1000 and ships no shell. Use a named volume as above; a bind mount must be writable by that user (`chown -R 1000:1000 /path/to/storage`). Port 1455 is for the Codex login only; details are in [docs/MIGRATING.md](docs/MIGRATING.md).

### 📦 **Using Pre-Built Binaries**

Download the archive for your platform from the [Releases Page](https://github.com/dimaskiddo/rllmx/releases), unpack it, and run it from the folder that holds `.env`.

```sh
cp .env.example .env        # set DB_ENCRYPTION_SECRET, JWT_SECRET and AUTH_INITIAL_PASSWORD
./rllmx                     # Windows: .\rllmx.exe
```

Verify a manual download with `sha256sum -c checksums.txt --ignore-missing`. `rllmx upgrade` does this on its own.

### 🏗️ **Build From Source**

```sh
git clone https://github.com/dimaskiddo/rllmx.git
cd rllmx
make build            # binary in dist/rllmx
go run ./cmd/rllmx    # start from source
```

---

## 🕹️ Usage & Commands

`rllmx <name>`; a name this table does not list does not exist.

| Command | What it does |
|---|---|
| `rllmx` | Start the HTTP server (the default with no command). |
| `rllmx version` | Version and commit hash. |
| `rllmx upgrade [--check --yes]` | Replace this binary with the newest release, checksum verified. |
| `rllmx health` | Check the local server; the exit code is the result. |
| `rllmx keys:create\|list\|revoke` | Create, list or deactivate a client key. Asks for the dashboard password. |
| `rllmx password:reset` | Replace the dashboard password and end every session. |
| `rllmx auth:mode` | Choose password, OIDC, SAML or SSO sign-in. |
| `rllmx skills:sync --source <folder\|https-url> [--tag main] [--force]` | Import a skill catalog; with no source, the official one. |
| `rllmx db:backup\|check\|vacuum` | Back up SQLite, verify it, or run a full vacuum. |
| `rllmx db:migrate` | Create or update the schema without starting the server. |
| `rllmx db:import-config --from <path>` | Seed an empty database from a 9router database. `--dry-run` writes nothing. |
| `rllmx db:import-analytics --from <file> [--drop-old]` | Move usage history from a 9router database. |
| `rllmx db:export-plain [--out <dir>]` | A copy with credentials in plain text, for going back to 9router. |

Commands use the local database only. Providers and remote administration live in the dashboard.

### Connecting a client

Point the client's base URL at the router and use a key created in the dashboard.

```sh
# OpenAI SDKs and compatible tools
export OPENAI_BASE_URL="http://localhost:20128/v1"
export OPENAI_API_KEY="sk-..."

# Claude Code
export ANTHROPIC_BASE_URL="http://localhost:20128/v1"
export ANTHROPIC_AUTH_TOKEN="sk-..."
```

Model addressing: `provider/model` (`openai/gpt-5`), a combo name, or an alias.

### Migrating from 9router

Import into a store this build owns; the source is only read. Steps, `.env` and the way back: **[docs/MIGRATING.md](docs/MIGRATING.md)**.

---

## ⚙️ Configuration

Environment variables or `.env`; the process environment wins. Every variable and its default: **[docs/ENVIRONMENT.md](docs/ENVIRONMENT.md)**.

| Variable | Required | Purpose |
|---|---|---|
| `DB_ENCRYPTION_SECRET` | yes | 64 hex characters, `openssl rand -hex 32`. Seals every stored credential |
| `AUTH_INITIAL_PASSWORD` | yes | The first dashboard password |
| `DATA_DIR` | no | `storage/app`: databases, backups, skills; logs in `storage/logs` |
| `DB_CONNECTION` | no | `sqlite` (default) or `postgres` |

Routing, token savers and the cache are runtime settings in the dashboard.

---

## 🧪 Testing

```sh
make test        # go test ./... (CGO off)
make test-race   # with the race detector (needs a C toolchain)
make test-pg     # the PostgreSQL suite (reads TEST_PG_DSN)
make test-docker # the container image on a bind mount
```

---

## ✍️ Authors

*   **Dimas Restu Hidayanto** - *Initial Work & Architecture* - [DimasKiddo](https://github.com/dimaskiddo)

See also the list of [contributors](https://github.com/dimaskiddo/rllmx/contributors).

---

## 🙏 Acknowledgements

All three were read as behaviour references; the Go code is written independently, with no shared source.

*   **[9Router](https://github.com/decolua/9router)** by decolua and contributors (MIT): the database format, client APIs and translation rules.
*   **[9Router-Extended](https://github.com/thunderkex/9router-extended)** by thunderkex (MIT): the skill registry, Skills Studio, routing health and auto plan.
*   **[RTK](https://github.com/rtk-ai/rtk)** by the rtk-ai contributors (Apache-2.0): how the token saver's filters keep tool output lossless.

---

## 🏗️ Dependencies

Pure Go, no CGO. The approved list and the rules for adding a module: [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md).

| Dependency | Role |
|---|---|
| **[gin](https://github.com/gin-gonic/gin)**, **[cobra](https://github.com/spf13/cobra)**, **[robfig/cron](https://github.com/robfig/cron)**, **[validator](https://github.com/go-playground/validator)** | router, command line, schedule, body rules |
| **[sqlx](https://github.com/jmoiron/sqlx)**, **[modernc.org/sqlite](https://modernc.org/sqlite)**, **[pgx](https://github.com/jackc/pgx)**, **[go-redis](https://github.com/redis/go-redis)** | database and cache |
| **[tidwall/gjson](https://github.com/tidwall/gjson)**, **[sjson](https://github.com/tidwall/sjson)** | JSON edits that keep a stored row byte-identical |
| **[go-jose](https://github.com/go-jose/go-jose)**, **[goxmldsig](https://github.com/russellhaering/goxmldsig)**, **[etree](https://github.com/beevik/etree)** | OIDC and SAML verification |
| **[utls](https://github.com/refraction-networking/utls)**, **[quic-go](https://github.com/quic-go/quic-go)** | browser and Claude Code handshakes, HTTP/3 |
| **[OpenTelemetry Go](https://github.com/open-telemetry/opentelemetry-go)** | optional tracing |
| **[brotli](https://github.com/andybalholm/brotli)**, **[klauspost/compress](https://github.com/klauspost/compress)**, **[protobuf](https://pkg.go.dev/google.golang.org/protobuf)**, **[xxhash](https://github.com/cespare/xxhash)** | Brotli, `zstd`, Cursor's wire format, the Claude CLI checksum |
| **[godotenv](https://github.com/joho/godotenv)**, **[flock](https://github.com/gofrs/flock)**, **[uuid](https://github.com/google/uuid)**, **[golang.org/x](https://pkg.go.dev/golang.org/x/net)** | `.env`, the data-directory lock, row ids, HTML, text, sync and terminal helpers |

The dashboard vendors Alpine.js, Tabler CSS, Lucide, Chart.js and Sortable.js, each pinned and hash-checked.

---

## ⚠️ Disclaimer

**Do with your own risk (DWYOR).** Provided "as is", without warranty of any kind.

- Protect `DATA_DIR`; it holds provider credentials and OAuth tokens.
- Do not expose the port to untrusted networks without API keys and a strong dashboard password.
- Routing subscription-based accounts may conflict with a provider's terms of service. That is your responsibility.

---

## 🔐 Security

Report a vulnerability through GitHub Security Advisories (the **Security** tab), not in a public issue.

- Credentials and OAuth tokens are sealed with `DB_ENCRYPTION_SECRET`.
- No token, key, cookie or prompt text is ever logged.
- Every outbound request goes through an SSRF-guarded dialer, with TLS always verified.
- Guardrails redact, mask or refuse secrets and personal data on the outgoing request.

More in [`docs/design/`](docs/design/).

---

## 🤝 Contributing

Open an issue before a large pull request; small fixes are welcome directly. [`AGENTS.md`](AGENTS.md) holds the engineering rules. Run `make test` and `staticcheck ./...` before opening a PR.

---

## 🧩 Compatibility

Router-LLM opens an existing 9router database (schema version 2 and later) as a drop-in replacement, and unmodified rows stay byte-identical. Client APIs: OpenAI, Anthropic, Gemini, OpenAI Responses and Ollama. Linux, macOS and Windows on amd64 and arm64.

---

## ⚖️ License

**MIT License**. See [LICENSE](LICENSE).

---
**Router-LLM**: *Single endpoint for every model.* 🔀
