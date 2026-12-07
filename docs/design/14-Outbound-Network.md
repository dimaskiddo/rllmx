# Design 14: Outbound Network (`internal/platform/network/`)

**Status:** done

Built: `network.Classify`, `network.Allow`/`ParseAllow`/`With`, `network.CheckPublic`, `network.NewDialer` (the guard), `network.NewTransport`/`NewClient`, `network.NoRedirect`, and every consumer: the provider executors, which share one guarded client built in `internal/providers`, the SSO identity-provider client, the health probe, the key `Checker`, web fetch and media, the quota readers, the trace export, captcha, the agent-version job and the GitHub tarball. `TestOnlyTheNetworkPackageBuildsAClientOrADialer` fails any package outside `internal/platform/network` that builds its own client or dialer.

Four deviations from the target below, all deliberate:

- The probe follows three redirects. It followed none before; a relocation to the health path is what a load balancer does, so up to three hops are followed and a fourth refused. `internal/server/probe_test.go` pins both.
- The agent version lookup reads a registry, not a provider. It reads `registry.npmjs.org` through the same guarded client: seven packages (Claude Code, Codex, Gemini CLI, OpenCode, Qoder, CodeBuddy, Command Code), four reads at a time, once at start and then on `SCHEDULED_CRON_AGENT_VERSION` (every six hours by default), each with a three-second ceiling and a 256 KiB cap. It runs on the scheduler, so no request waits on it (D309). A failed read waits for the next run rather than a ten-minute retry, and the build's floor serves in between. A product with no published package keeps a static value: grok, kimchi, kiro, antigravity, cursor, copilot, zed, and freebuff, whose `codebuff-cli/0.0.x` matches no published release.
- A request with no identity of its own leaves as a browser. Every request through the guarded client that sets no `User-Agent` and carries no client identity header leaves with one Edge value (`network.EdgeUserAgent`), never the Go client or the HTTP/3 client's own name: the npm registry, the models.dev catalog, a GitHub release read, a custom node, any provider whose data names no fingerprint, and the control-plane calls (OAuth token, refresh and device, quota, catalog, media, prefetch, web fetch, key checks, the SSO client, captcha, the health probe, headroom). The default sits in the client's transport (`namedTransport` in `internal/platform/network/identity.go`) and again in the header builders (`executor.Headers`, `media.Headers`, `Checker.doAccept`, the SSO client), so it never depends on one call site remembering. A provider fingerprint, a client identity header, a data file's own header and an operator override are never replaced; a call that carries a client identity header must name that client's UA itself (the Codex catalog read does). The same job refreshes the identity from Microsoft's Stable feed for Windows x64: the build claims Edge 158.0.4370.45 until the first answer, an answer never lowers it, and `SCHEDULED_AGENT_VERSIONS=false` leaves it at the build's value. A web-session provider keeps its own browser identity, because that call is the provider's API rather than a read of public information. These reads keep the standard TLS curve list rather than `UPSTREAM_TLS_CURVE`: `edgeupdates.microsoft.com` closes a hello that offers only x25519. A read that never reaches the feed is asked once more, on a slow network; a feed that answered is not asked again.
- An agent-CLI provider answers as its own runtime, not as a browser. A provider that imitates a command line tool declares `userAgent` in its data file, and every call for it that carries no fingerprint of its own leaves with that value: a provider on Node (`node`), Bun (`Bun/1.4.4`), a Go worker (`Go-http-client/2.0`), an axios or google-auth-library client, or the CLI's own agent string where the CLI sets one on its token calls. `userAgent: "none"` sends no header at all, which is what a Rust CLI on `reqwest` does, so the token endpoint sees the same absence a real run does. The declaration is read by `upstream.UserAgentOf` and applied by the same builders as the browser default; an explicitly empty `User-Agent` key is the marker that tells `namedTransport` not to fill it in, and Go then omits the header on HTTP/1.1, HTTP/2 and HTTP/3 alike. The value is data, so a provider moves with its CLI's next release without a code change, and a provider that declares nothing keeps the browser identity (D481).
- The `/api/health` probe permits its own host. The target comes from `SERVER_`/`APP_*` settings, not from a request, so the probe adds that one host to the allow list it uses. A redirect is still checked against that list, so the probe cannot be steered elsewhere.

### Transport

One configuration for every upstream call (`network.NewTransport`, `network.NewClient`, both built).

| Item | Behavior |
|---|---|
| TLS | Always verified. TLS 1.3 is negotiated whenever the peer supports it, which brings the hybrid `X25519MLKEM768` group; a TLS 1.2 peer still connects. The key-exchange groups are `UPSTREAM_TLS_CURVE`: `x25519` (the default) offers that group first, then P-256 and P-384, so the hello still differs from the standard offer while a server without x25519 answers; `pq` offers `X25519MLKEM768` with `x25519` behind it; `default` offers the standard list. The free OpenCode lane keeps x25519 alone, because its ClientHello was tuned for it. Go can restrict the set, not its order, so the ordering stated here is the offer as Go writes it Go can restrict the set, not its order, so one group is the faithful equivalent of the reference's `ecdhCurve` |
| Response headers | Bounded by `UPSTREAM_CONNECT_TIMEOUT` |
| HTTP/2 | Where the provider supports it. Every client is stdlib `net/http`; `golang.org/x/net/http2` only where stdlib cannot (h2c for Cursor) |
| HTTP/3 | A chat upstream call goes over QUIC only to a host that advertised `h3` in an `Alt-Svc` header (same host and port, lifetime capped at 24 hours, `clear` withdraws it). The first contact and every host on HTTP/1.1 or HTTP/2 stay on TCP and never wait on a QUIC handshake. An advertised host answers over HTTP/2 when the QUIC attempt failed before the request was written; once the QUIC stream took the request the failure is returned, because the upstream may already hold the call (`UPSTREAM_HTTP3`, default on). The wait for HTTP/3 response headers is bounded like HTTP/2's. The QUIC dial goes through the same guard, so a private or metadata target obeys the list; a host that failed over QUIC is not tried again for 5 minutes however often it advertises, and a plain-HTTP or local upstream never attempts it and never teaches it. `quic-go` is the framework's own requirement (through gin), so it adds nothing to the build |
| DPI-shaped networks | Adopted in Go terms (D289). The SSRF guard dials its own permitted addresses, so it races them itself: the first address gets 250 ms and the next joins while it is still pending (RFC 6555 fast fallback), and the first success wins. A pooled connection the far end dropped silently costs one immediate replay on a fresh connection before any wait; the classifier covers a reset, a broken pipe, a closed socket and an early end, and deliberately excludes a name that does not resolve, a refusal, an unreachable host, a timeout, a TLS refusal and a cancelled request. The idle pool stays at 90 s because the replay absorbs a dead socket and Go keeps no TLS session here |
| User agent | A provider call carries that provider's agent fingerprint where its data names one. A provider whose data declares `userAgent` sends that value on the calls that carry no fingerprint of their own, or no header at all for `"none"`; every other request with no identity of its own carries `network.EdgeUserAgent`, refreshed on `SCHEDULED_CRON_AGENT_VERSION`: a custom node, a provider whose data names nothing, and the control-plane and non-provider reads. A client identity header (`Originator`, `X-App`, `X-Client`, `X-Grok-Client-Identifier`) is never given the browser value beside it, and an operator's own `User-Agent` override still wins, because overrides are applied last |
| Proxy | None. `HTTP_PROXY`, `HTTPS_PROXY`, `ALL_PROXY` and `NO_PROXY` are not read |
| Redirects | `MaxRedirects` 0 means the default of 5, a negative value follows none, a caller may lower it. Never https to http. Image prefetch, probes and the SSO client's GETs use 3; the key `Checker` refuses any redirect to another host, port or scheme. The provider executors and every control-plane call that carries a credential in a header or a body follow none: the quota readers, the Zed hosted client, the Freebuff sessions, the trace export, the OAuth token calls and the SSO token POST |
| Body cap | 1 MiB by default; a negative value turns the cap and the overall timeout off for streamed answers |

### No outbound proxy

- Every transport dials direct and reads no `HTTP_PROXY`, `HTTPS_PROXY`, `ALL_PROXY` or `NO_PROXY`.
- There is no proxy setting, no per-connection proxy, no pool, and no relay deployer (Vercel, Netlify, Deno, Cloudflare).
- A database imported from 9router may carry per-connection proxy keys, `proxyPools` or `proxyPoolFitness`. The keys (`connectionProxyEnabled`, `connectionProxyUrl`, `connectionNoProxy`, `connectionProxyPoolId`, `proxyPoolId`) are dropped by the import and by the next start, after a backup; the two tables are left as stored (divergence 214).
- MITM and tunnels are Deferred.

### SSRF Guard

The guard lives in the dialer (`network.NewDialer`), so it covers every dial of every request, including each redirect hop. The dialer resolves the name itself, keeps only permitted addresses and connects to one of them directly, so the checked address is the connected address (no rebinding gap).

| Class (`network.Classify`) | Addresses | Rule |
|---|---|---|
| Public | Everything else | Always allowed |
| Internal | Loopback, `10/8`, `172.16/12`, `192.168/16`, `100.64/10`, `0/8`, multicast, reserved (`192.0.0.0/24`, `198.18.0.0/15`, the three TEST-NETs, `2001:db8::/32`, `fec0::/10`), the Teredo and 6to4 ranges (`2001::/32`, `2002::/16`), the SIIT form `::ffff:0:a.b.c.d`, `fc00::/7`, `ff00::/8`, unspecified | Needs a match in the operator's list |
| Never | `169.254.0.0/16`, `fe80::/10`, `fd00:ec2::254`, `100.100.100.200`, `168.63.129.16`, invalid | Refused even when listed |

- IPv4 inside IPv6 (`::ffff:a.b.c.d`, NAT64 `64:ff9b::/96`, deprecated `::a.b.c.d`) is judged by the embedded address; a zone suffix is ignored.
- The list is `UPSTREAM_ALLOW_PRIVATE`: host names (case and a trailing dot ignored; a listed name may resolve to internal addresses), single addresses and CIDR ranges. It comes from the environment on purpose, so a dashboard session cannot widen it. A bad entry stops the start and the error never repeats the value.
- `network.ErrBlocked` names no address.
- The guard covers the provider executors (one shared client), key checks, media, web fetch, image prefetch, headroom, the quota readers, the trace export, captcha, the agent-version job, the GitHub tarball and the SSO identity-provider client. A provider or IdP on a private network needs a list entry.
- Two hosts are added per call instead of from the list: the host of `SAVER_HEADROOM_URL` (and the built-in `http://localhost:8787`) on the Headroom client, and the host of `MEDIA_SEARXNG_URL` on the media client. Each is permitted only on that one client, so a sidecar on a private network needs no entry while a custom node at the same address is still refused. The start line names both (`startup sidecar_hosts=...`), host only, because a URL may carry a path token.
- `network.CheckPublic` applies the same classes to an address a third party will fetch: scheme, host, and every resolved address. A search or fetch route runs it on the target before a vendor is called, because the vendor reads the page from its own network, where our dialer never dials.

### Key Checks & Model Lists (`internal/server/handler`)

One `Checker`, built once in the provider wiring (`internal/providers`) on `network.NewClient` (15 s, 3 redirects, 1 MiB, the operator's list), serves `POST /api/providers/{id}/test`, `POST /api/providers/validate`, `POST /api/provider-nodes/validate` and `GET /api/providers/{id}/models`.

| Rule | Detail |
|---|---|
| Redirects | Any redirect to another host, port or scheme is refused, so a typed key never reaches a second address |
| Outcome text | One fixed message per outcome: `Invalid API key`, `blocked address`, `could not connect`, `timed out`, `certificate not trusted`, `redirected to another address`, `response too large`, `endpoint not found`, `provider error`, `unexpected response`, `test not supported yet`. Upstream text, status codes and addresses are never returned, stored or logged |
| Node connection | Probed at the node's own base URL, never the copy on the connection |
| Special providers | OAuth, cookie, AWS-signed and similar answer `test not supported yet`; the row is not written |
| Empty key | `Invalid API key` without a request |
| Save gate | The dashboard saves a connection or creates a node only once its key check passed, or when the answer says `test not supported yet`; that answer carries `unsupported: true`, so a caller does not read it as a bad key. The create and update routes themselves stay permissive: bulk import makes no request (D287) and a caller is not second-guessed |

| Probe kind | Request |
|---|---|
| OpenAI | `GET /models`, then a one-token chat only when a model id is given |
| Anthropic | `GET /models`; for a saved connection a one-token `POST /v1/messages`, where anything but 401 and 403 means the key works |
| Embedding | `GET /models`, then `POST /embeddings` with a model, reporting `dimensions` |
| Registry | The entry's validation URL, else `/models` next to its chat URL, with the entry's own auth rule and static headers |

---

## Remaining work

The dialer, the transport, the client, the redirect policy and the allow list are built, and every outbound call uses them; `TestOnlyTheNetworkPackageBuildsAClientOrADialer` keeps it that way.

- [x] The key `Checker`
- [x] Web fetch, media, the provider executors, the quota readers and the catalog sync run on `network.NewClient`
- [x] The image prefetch deliberately does not get the operator's allow list: its URLs come from the client, and D326 keeps a client-named page public on every hop
- [x] `UPSTREAM_CONNECT_TIMEOUT` governs the executors, the quota readers and the catalog sync; the image prefetch client keeps its own fixed timeout and no allow list, on purpose (D326)

---

## Divergences

Deliberate differences from the references in this area. Numbers are stable and cited from other docs.

| # | What we do differently | Why it is better |
|---|---|---|
| 15 | Never retried insecurely; no switch | No silent downgrade |
| 209 | The probe follows at most three redirects, and its own host is the one entry on the allow list it uses | A load balancer's relocation to `/api/health` works; a redirect anywhere else is refused by the same guard, so a compromised local answer cannot steer the probe |
| 214 | The outbound proxy and proxy pool feature is removed, not deferred: no `proxyPools` table is created, no `outboundProxy*` default is merged, no route or setting takes a proxy field. On a database imported from 9router the `proxyPools` and `proxyPoolFitness` tables stay as stored, but the five per-connection keys (`connectionProxyEnabled`, `connectionProxyUrl`, `connectionNoProxy`, `connectionProxyPoolId`, `proxyPoolId`) are removed by the import and by the start of a database that carries them (`internal/store/repository/proxy.go` is the one list), after a `proxy-cleanup` backup; `db:import-config` still skips the three `outboundProxy*` names | A router that dials direct has nothing to configure. A setting that never acts is a trap in the edit dialog, where it reads as a feature that does not work; the copy keeps the original bytes for anyone who wants them back, and the tables stay because dropping foreign data is worse than ignoring it (scope cut) |
| 215 | A key check stores and returns only its own fixed message (`Invalid API key`, `could not connect`,.), never the provider's text, status or address. A failing check creates no cooldown; a passing one is the operator's re-validation and clears every health field and lock | The reference stores the provider's error text in the connection, where a key, an address or a prompt fragment can land; a probe is not a request and must not hide or invent a lock (improvement) |
| 289 | The reference's transport tuning reads three environment names (`NINEROUTER_TLS_ECDH_CURVE`, `FETCH_KEEPALIVE_TIMEOUT_MS`, `FETCH_FRESH_RETRY`) and keeps a kill switch for its stale-socket replay. Here the curve is this program's own `UPSTREAM_TLS_CURVE` with three values, the idle pool is fixed at 90 s with room for 4096 idle connections, 1024 of them per host, so a burst of agent calls finds its warm connections the next time, and the replay always runs once. The reference's browser-identical handshake path stays disabled, as it does in the reference | Configuration is this program's own variables and settings row, never another program's environment (same reason as D263 and D271); a replay whose whole point is to be invisible should not depend on an operator remembering it exists (trade-off) |
| 230 | A host name on the operator's allow list is still refused when it resolves to a link-local or metadata address (`169.254/16`, `fe80::/10`, `fd00:ec2::254`, also through the mapped, compatible and NAT64 forms). The list lifts the Internal class only; the Never class has no entry that lifts it. `64:ff9b:1::/48` is Internal | Whoever controls DNS for a listed name could otherwise point it at the cloud metadata service; the dialer already held this rule for an address literal and the name path did not (improvement) |
| 4 | Loopback calls only; no compose file ships **(out)** | No exposed sidecar; the Dockerfile is the shipped deployment, and a bundled compose file is packaging with nothing to test |
| 146 | One rule in `network`: `localhost`, loopback address, brackets, trailing dot, IPv4-mapped form; zoned address never local | Guard, URL checks, provider checks cannot disagree |
| 31, 75, 76 | Guard is the dialer: resolve once, keep permitted addresses, dial that address, every redirect hop too; covers every user-defined base URL. Link-local and the metadata services (`169.254.0.0/16`, `fe80::/10`, `fd00:ec2::254`, Alibaba `100.100.100.200`, Azure `168.63.129.16`) always refused; loopback, private only via `UPSTREAM_ALLOW_PRIVATE`. **(built)** the prefetch is the one client without the list, by D326; image prefetch has no allow list (stricter); web fetch | No rebinding window; cannot be forgotten on a new route; a listed CGNAT range cannot expose Alibaba's metadata service, and a public-address metadata service needs no list entry |
| 96, 97 | Every probe uses guarded client; redirect to another host, port, scheme refused | Local request not a trusted target; typed key stays at one address |
| 126 | The key `Checker` follows no redirect, and when the shared client follows one it refuses any hop that downgrades to plain HTTP | Credential never reaches another host or crosses to clear text |
| 326 | The built-in page reader ignores `UPSTREAM_ALLOW_PRIVATE`: a page a client names is read only when it is public, on every hop, even when the operator listed a private range for a provider. **Built** | The list names providers the operator runs, not pages a caller may read and have handed back |
| 478 | The agent version lookup covers every agent CLI whose version npm publishes, not only Claude Code, and moves on the scheduler instead of a dedicated timer. A refreshed value replaces the one in every header the request carries, an operator's saved override included, and never drops below the version the build ships with | The reference's other fingerprints are pinned in its source, so they go stale with every release; here a provider that raises its minimum client version needs no rebuild. Putting it on the scheduler gives it one switch (`SCHEDULED_AGENT_VERSIONS`) and one log line, and rewriting at the single point a request is built means no header can be forgotten |
| 471 | A chat upstream call goes over HTTP/3 (QUIC) only to a host that advertised `h3` in `Alt-Svc` (same host and port, at most 24 hours), falls back to HTTP/2 when the failure came before the request was written, runs over the same SSRF-guarded dialer, and bounds the wait for response headers as HTTP/2 does; a host that failed over QUIC is skipped for 5 minutes, and a plain-HTTP or local upstream never attempts it. **Built** | The reference speaks HTTP/2 at best, so a provider that serves QUIC pays a TCP and TLS handshake the QUIC path does not and a multiplexed request avoids TCP head-of-line blocking; gating on the advertisement keeps every HTTP/1.1 and HTTP/2-only provider, custom nodes included, from waiting out a QUIC handshake |
| 482 | `UPSTREAM_TLS_CURVE` names a third value, `pq`, which puts the hybrid `X25519MLKEM768` group first and keeps `x25519` behind it. The value is opt-in, the default stays `x25519`, and the free lane (`opencode.OpenCodeCipherSuites`) keeps plain `x25519` whatever the operator picks, because its gate reads the ClientHello the tool sends | The reference has no post-quantum option at all. An operator on a network that does not inspect the hello can turn on a key exchange a future quantum computer cannot record-and-break, while the one lane whose whole point is a fixed fingerprint keeps the hello it was tuned for (improvement) |
| 481 | An agent-CLI provider's token exchange, refresh, device login, hook, quota read and key check left as an Edge browser while its chat and device calls carried the CLI fingerprint, and the reference sends its runtime's own value or nothing (`undici` on Node, no header on `reqwest`) | The provider's data declares `userAgent`, the runtime or library value its CLI actually sends on those calls, and `"none"` for a CLI that sends none. The value fills only calls that name no fingerprint, an empty value omits the header, and an operator override still wins (improvement) |

---

0.5.116 also carried a transport change, alongside a Node one. Its subject is a DPI-shaped network (`736be957`); nothing in the reference branches on the provider.

| Reference part | How it lands here |
|---|---|
| Fast fallback | A race in the guard (RFC 6555) |
| A restricted TLS key-exchange group | `UPSTREAM_TLS_CURVE` |
| An immediate stale-socket replay | `executor.Default`, with the reference's exclusion list |
| A 4 s keep-alive cap | Not copied: the replay makes a dead socket cheap, so the pool stays long |
| A browser-identical handshake (uTLS/JA3) | What the reference disables too; out of scope |

## Request pacing

A provider meters per account, so a burst of retries or parallel callers can look like an anomaly. `internal/platform/ratelimit` paces outbound calls with one token bucket per connection, and the pipeline waits for a slot after every local check and before the send.

| Item | Behavior |
|---|---|
| Key | The connection id. Each account of one provider gets its own bucket, so a second account adds throughput |
| Rate | `UPSTREAM_RATE_LIMIT_RPM` (60) allows a minute's calls; `UPSTREAM_RATE_LIMIT_BURST` (10) may leave at once. `0` turns pacing off |
| Queue | A call waits the shortest time to the next token, selecting on `ctx.Done()`; no lock is held while waiting. `UPSTREAM_RATE_LIMIT_MAX_WAIT` (30s) refuses a longer wait with a 503 `capacity` and `Retry-After: 1` |
| Bound | The bucket map is capped at 4096 keys and drops one entry at the cap, so a database with many connections cannot grow it without limit |
| Scope | The request pipeline (chat, embeddings, probes, role calls). Media generation keeps its own client and is the next place the group is wired when a media provider rate-limits |
| Retries | An in-place retry inside one executor attempt is not paced again; failover to another connection is, because it is a new key |

## Findings

| Finding | Decision |
|---|---|
| The image prefetch checkbox contradicted D326 | Closed as designed: a client's image URL is read from public addresses only, on every hop, whatever the operator's list says |
| The reference paces nothing outbound; a burst only becomes a 429 and then a lock | The bucket is ours, and it is per connection because the provider meters the account |
| A check that can answer "not supported" cannot be the only gate on a save | The answer carries `unsupported`, and the dashboard lets that one through; a cookie, AWS-signed or unprobed provider would otherwise never be addable |
| 4.55: a pooled HTTP/2 connection can be dead with nothing being written to it, so the failure surfaced as a request that hung until the header timeout | The shared transport carries `HTTP2.SendPingTimeout` (30 s) and `PingTimeout` (15 s), which close a connection that stopped answering instead of waiting for a request to find out |
| 4.55: the transport kept no TLS session, so a dropped or expired connection paid a full handshake on its next call | Each `NewTransport` owns an LRU session cache of 64, keyed by server name by the standard library; a caller's own cache (the local probe) is left alone |
| 4.55: a bare 30 s keepalive leaves Go's defaults, which declare a vanished peer dead after about two minutes | The guard's dialer states idle, interval and count: 30 s, 10 s, 3 |
| HTTP/3 was considered as dns-proxy runs it (QUIC first, HTTP/2 fallback) | Built in 4.65 as dns-proxy runs it: a hybrid transport tries QUIC and falls back to HTTP/2, over a guarded UDP dial. Measured cold-connection TTFB: `api.openai.com` 329 ms (h2) to 287 ms (h3), `generativelanguage.googleapis.com` 86 to 89 ms (no gain), `api.anthropic.com` serves no h3. The win is the first handshake only; the pooled h2 path already costs nothing per request. Two additions dns-proxy lacks: a 3 s QUIC handshake deadline and a 5 min per-host negative cache, because a blackholed UDP/443 would otherwise wait out the 60 s connect timeout |
| The reference caps its keep-alive at 4 s | Still not copied, and now less needed: a dead socket is found by the ping, and a re-dial resumes the TLS session |
| 4.72: any HTTP/3 error, including one after the request was written, was answered by a second send over HTTP/2, so a POST could be processed twice; and HTTP/3 had no bound on the wait for response headers, which HTTP/2 has. | The HTTP/3 attempt carries a `WroteRequest` trace: only a failure before the write falls back. A header timer ends the attempt, is disarmed when headers arrive, and the context is released when the body closes. |
| 4.83: HTTP/3 was tried first on every HTTPS host, so a provider with no QUIC service (any HTTP/1.1 or HTTP/2-only custom node, and Anthropic) made one request in five minutes wait out the 3 s QUIC handshake, because a dropped UDP path gives no refusal. | A host goes over QUIC only after an `Alt-Svc` `h3` entry on its own host and port was read from an https answer (`parseAltSvc`, fuzzed); the first contact is always TCP. A failed host is not relearned until its 5 minute mark runs out. |
| 4.80: the headroom controller built a guarded client per call, and three packages fell back to the unguarded `http.DefaultClient` when wired without one; a release archive or model list past its cap was read as a truncated body. | One client per sidecar host; an unwired client is a refusal; `file.ReadCapped` refuses past the cap. |
| The reads that are not provider calls named this router to npm, models.dev and GitHub, with the build's version number in the user agent | They claim one Edge identity, refreshed from Microsoft's Stable feed on the same cron as the agent versions, so the traffic looks like a browser and tracks the current release without a rebuild |
| 4.103: a custom node's chat, check, model list and embedding calls carried no user agent, so the upstream saw `Go-http-client` | The node branch sets the Edge identity on the transport headers, the node check and model list set it on their own maps, and the embedding config carries it. Operator overrides still win. This is new behaviour, not a port: the reference sends no user agent for a node |
| 4.104: every provider without a fingerprint, and every control-plane call, still named the Go client; the node-only lines left the rest uncovered | The default moved to the guarded client's transport, which every outbound call goes through, and to the four header builders, so the node-specific lines became redundant and were removed. A request that already names a client is never given the browser value beside it; the Codex catalog read, the one that named a client without a UA, now carries the live Codex one |
| 4.143: one 5 s attempt at the Edge feed had no margin on a slow night, the read failed before any header arrived, the claim stayed put, and the job printed the same failure twice (its own warning, then the runner's from the returned error). | Two 7 s attempts, repeated only when an attempt got no answer at all and the caller is still live: a status, a parsed-but-empty feed or a cut-off body stands. The job budget is 30 s, which costs nothing because nothing waits on it, and its own warning is gone so the runner prints the cause once. The per-run client's idle sockets close when the job ends. |
| A version a registry or the Edge feed answers goes into every header the program sends, and a failed read said only "no usable version" or "too large". | A fetched version is capped at 32 bytes, a stored one is raised only by a compare-and-swap so a late read never lowers it, a read says its status or cause, and the scheduled job reports a run in which the browser release failed or no product answered as failed. |
| A dashboard session could set `headroomUrl` to any internal host and the sidecar client added that host to the allow list, so `/api/headroom/proxy` reached past `UPSTREAM_ALLOW_PRIVATE`. | Only the host of `SAVER_HEADROOM_URL` or the built-in default is added. A row that names another host on a private network still needs the environment entry, which the dialer enforces when the saver calls it; the settings write does not dial, so it does not pre-check the address. |
| `git clone` checked the source with `CheckPublic` and then let git resolve the name again. | The clone is pinned to the checked address with `-c http.curloptResolve=host:443:addr`, which needs git 2.37 or newer; an older git ignores the key and behaves as before, so `docs/MIGRATING.md` names the floor. |
| The reserved, documentation, Teredo, 6to4 and SIIT ranges classified as public, so a provider record could point at one. | They are Internal, and the SIIT form is matched on its bytes because netip folds a prefix that starts with a mapped address. |
| The test that keeps every outbound call through the guard knew `http.Client{}` but not `new(http.Client)`, `net.DialTCP`/`DialUDP`/`ListenPacket`, or a non-literal `InsecureSkipVerify`. | The test refuses all of them. |
| Fetched images run `CheckPublic` and then dial on the media client, which carries the operator's private list, so a name can resolve public at the check and into that list at the dial. | Recorded as hardening, not a finding: the only addresses reachable are the operator's own `UPSTREAM_ALLOW_PRIVATE` entries, and the image prefetch path already uses a client with no list (D326). A future change that gives the media client a caller-named fetch needs the same split. |
| 4.144: the quota reader and the selector's gate built the same Antigravity client two ways with two version parsers, `CheckPublic` re-implemented `PublicAddr`, and a listed host name that resolved to the metadata service was allowed through the check (the dialer still refused it). | `quota.FetcherFor` builds both. `CheckPublic` calls `PublicAddr`. A name resolves to any `Never` address is refused even when the operator listed it, and a test pins it for both entry points. |
