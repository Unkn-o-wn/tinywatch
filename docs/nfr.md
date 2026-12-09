# Non-functional requirements

Targets for `health_check` (`hc`). Each requirement has an ID, a measurable target, the reason it exists and how to verify it. ADR references point to the decision that implements it. Values are v1 targets; items marked "manual" are checked by a person, not by the automated suite.

## Footprint

| ID | Requirement | Target | Why | Verification |
|---|---|---|---|---|
| NFR-FP-1 | Container image size | Under 25 MB | Single static binary on distroless (ADR-0001) | `docker image ls health_check:local` |
| NFR-FP-2 | Idle memory | RSS under 40 MB with 50 targets | Matches Gatus (~40 MB); runs on the smallest VPS | Run the demo seed plus 50 targets, read RSS via `docker stats` or `ps` (manual) |
| NFR-FP-3 | Runtime dependencies | None: no interpreter, no external DB or service | Same behavior in Docker, bare metal and VPC | Image is `distroless/static`; binary built with `CGO_ENABLED=0` |

## Performance

| ID | Requirement | Target | Why | Verification |
|---|---|---|---|---|
| NFR-PERF-1 | Steady-state CPU | 200 targets at 60 s interval under 5% of 1 vCPU | Scale is "tiny"; monitoring must not need capacity planning | Load run with demo targets (manual) |
| NFR-PERF-2 | Check concurrency | At most 32 concurrent checks; first checks staggered over `[0, min(interval, 10 s))` | Avoids self-inflicted bursts at startup | Scheduler unit test; log timestamps |
| NFR-PERF-3 | UI and API latency | Status page and API reads under 100 ms on a local DB | Indexed queries over 30 days of rows (about 43k per target at 60 s) | `curl -w '%{time_total}'` against a seeded DB (manual) |
| NFR-PERF-4 | Minimum interval | 10 s, enforced by validation | Prevents self-inflicted load on targets | API validation tests (ADR-0005) |

## Reliability

| ID | Requirement | Target | Why | Verification |
|---|---|---|---|---|
| NFR-REL-1 | Restart safety | State and outbox persist; a restart sends no duplicate DOWN and loses no pending alert | Operators restart hosts; alerts must be exactly-once per channel at the enqueue level | `internal/app` test restarts the scheduler while a target is DOWN and asserts one incident and one DOWN alert; pending alerts are resumed by the dispatcher on start |
| NFR-REL-2 | Atomic alerting | A state change, its incident row and its alerts commit in one transaction | Every DOWN yields exactly one alert per channel (ADR-0006) | Store transaction test; end-to-end "one DOWN, one RECOVERED" |
| NFR-REL-3 | Delivery retries | Up to 5 attempts; backoff 10 s, 30 s, 2 m, 5 m (`backoff[attempts-1]`); retry only on network error, timeout, 429, 5xx, SMTP 4xx; 1xx, 3xx (redirects are not followed) and other 4xx are permanent | Survive short provider outages without hammering | Dispatcher tests with injected clock |
| NFR-REL-4 | Notifier isolation | An adapter error or panic never affects monitor goroutines | A broken channel must not stop monitoring | Dispatcher panic-recovery test |
| NFR-REL-5 | Per-channel ordering | DOWN is sent or finally failed before a later RECOVERED on the same channel | Out-of-order messages mislead operators (head-of-line selection, ADR-0006) | Dispatcher ordering test |
| NFR-REL-6 | Stale alert expiry | Pending alerts older than 1 h are marked failed (`expired`) | Prevents a flood of old DOWN messages after the monitor host was offline | Dispatcher expiry test |
| NFR-REL-7 | Stale result protection | A result for a target that was disabled, deleted or edited during the check is dropped | Avoids resurrecting state after a config change (ADR-0005) | Scheduler reload test |
| NFR-REL-8 | Single-connection safety | No in-process DB deadlock: querier-based store functions, rows closed before the next statement, no network I/O in a transaction | One SQLite connection is used (ADR-0002) | Code review rule plus store tests under `make test-race` |
| NFR-REL-9 | Check failure semantics | A check succeeds only if all conditions hold within the timeout; timeout is strictly less than interval | Unambiguous up/down decisions | Checker and validation tests |

## Alert latency

| ID | Requirement | Target | Why | Verification |
|---|---|---|---|---|
| NFR-LAT-1 | Detection time | Detect time = `interval x failure_threshold`. Defaults: 60 s x 3 = 3 min worst case, 2-3 min typical, plus up to one interval of phase | Confirmation avoids false alarms; users can lower either value | State-machine tests; demo (10 s x 2 = about 20 s) |
| NFR-LAT-2 | Delivery start | A queued alert is attempted within about 2 s (dispatcher poll interval) | Short, predictable path from incident to message | Dispatcher test with injected clock; demo logs |
| NFR-LAT-3 | Recovery time | RECOVERED after `success_threshold` successes (default 1) | Fast all-clear | State-machine tests |
| NFR-LAT-4 | Honest duration | Incident `started_at` is the first failure of the streak; `resolved_at` is the first success | Downtime reports reflect reality, not the confirmation delay | State-machine tests |

## Retention

| ID | Requirement | Target | Why | Verification |
|---|---|---|---|---|
| NFR-RET-1 | Raw results | 30 days default (1-365) | Bounded DB size; enough for 24 h uptime and recent history | Pruner test |
| NFR-RET-2 | Incidents and alerts | 180 days default (7-3650); test alerts use the same cutoff | Longer memory for post-mortems | Pruner test |
| NFR-RET-3 | Pruning | Runs at startup and hourly; `PRAGMA optimize`, no VACUUM | Keeps cost low and predictable | Store tests |

## Security

Posture: no authentication (ADR-0010). The service is for a trusted network.

| ID | Requirement | Target | Why | Verification |
|---|---|---|---|---|
| NFR-SEC-1 | No-auth posture documented | README and this document state that anyone who can reach the port has full control | An unauthenticated tool must not be exposed by accident | Doc review |
| NFR-SEC-2 | Safe default bind | Bare metal `127.0.0.1:8080`; Docker `0.0.0.0:8080` inside the container, published only on `127.0.0.1` by compose; non-loopback bind logs a warning (info when `HC_IN_CONTAINER=1`) | Fails safe | Start-up log test; compose file review |
| NFR-SEC-3 | Host allowlist | All requests, including `/health`, require Host to be `localhost`, `*.localhost`, an IP literal or in `HC_ALLOWED_HOSTS`; otherwise 403 | Blocks DNS rebinding, which Origin checks do not stop | API test: `Host: evil.example` gives 403; `127.0.0.1:8080` and `[::1]:8080` give 200 |
| NFR-SEC-4 | Cross-site protection | Non-GET requests are rejected with 403 if `Sec-Fetch-Site` is present and not `same-origin` or `none`, or if `Origin` is present and its host differs from `r.Host` and is not in `HC_ALLOWED_HOSTS`. `/api/v1` non-GET requires `Content-Type: application/json` | Stops CSRF from a malicious page | API tests for cross-site POST |
| NFR-SEC-5 | Content Security Policy and headers | `default-src 'self'; style-src 'self'; script-src 'self'`; `X-Frame-Options: DENY`; `X-Content-Type-Options: nosniff`; `Referrer-Policy: same-origin`; no inline script, handlers or styles | Limits XSS and clickjacking | Header test; template grep for inline handlers |
| NFR-SEC-6 | Secrets masking | API returns `"********"` for set secrets; `"********"` or absent keeps the value; `""` clears; export masks unless `?secrets=true` | Secrets do not leak through reads | Masking round-trip test |
| NFR-SEC-7 | Secrets in logs | Secrets never appear in logs or `last_error`; provider request URLs (Telegram `/bot{token}/`) are dropped from errors entirely | Logs are often shipped elsewhere | Notifier tests assert the token is absent from network errors |
| NFR-SEC-8 | File permissions | DB file `0600`, data directory `0700` | Secrets are stored in plaintext in the DB | Store test checks modes |
| NFR-SEC-9 | Non-root runtime | Container runs as distroless `nonroot` (uid 65532) | Limits blast radius | `docker inspect`; Dockerfile review |
| NFR-SEC-10 | SSRF stance | No address restrictions on probes; documented | Probing private addresses is the purpose of the tool | Doc review |

### Threat model

**Assets:** provider secrets (bot tokens, SMTP passwords, SMS tokens, webhook headers) stored in the SQLite file; the ability to change monitoring and alerting; the operator's network position.

**Trust boundary:** the operator and the network segment that can reach the HTTP port are trusted. There are no user accounts.

| Threat | Mitigation | Residual risk |
|---|---|---|
| Remote user reaches the port (exposure error) | Loopback default, compose publishes on `127.0.0.1`, startup warning, README guidance (SSH tunnel or auth proxy) | Full control if the operator exposes the port. Accepted and documented |
| Malicious web page sends requests to the local UI (CSRF) | `Sec-Fetch-Site` and `Origin` checks, JSON-only API writes, CSP, `X-Frame-Options` | Non-browser clients can forge headers, but they need network access already |
| DNS rebinding to a localhost service | Host allowlist on all requests | Operator who adds a hostname to `HC_ALLOWED_HOSTS` accepts that name |
| Secret exfiltration through the API or export | Masked reads; `?secrets=true` export is covered by Host and origin checks | Anyone with allowed access can export secrets |
| Secret theft from disk or backups | File mode `0600`, directory `0700`, non-root container | Plaintext at rest by design: an on-host key would add no protection. Treat backups as secret |
| Secrets in logs | Redaction and error trimming | Operator-written webhook URLs may contain tokens in the path; keep them out of logs |
| Probes used to scan internal networks (SSRF) | None by design | Anyone with UI access can probe from the host. Accepted |
| XSS in the UI | `html/template` autoescaping, strict CSP, no inline code | Low |
| Alert flood or loss | Outbox with bounded retry, 1 h expiry, per-channel ordering | Provider outage longer than about 8 minutes fails that alert, visible in incident details |

## Portability

| ID | Requirement | Target | Why | Verification |
|---|---|---|---|---|
| NFR-PORT-1 | Architectures | linux/amd64 and linux/arm64 builds; macOS for development | Typical VPS and ARM hosts | Cross-build in CI or `GOOS/GOARCH go build` |
| NFR-PORT-2 | Deployment modes | Docker, bare binary with systemd, and VPC hosts with no runtime | Same artifact everywhere | README guides; demo via compose |
| NFR-PORT-3 | No CGO | `CGO_ENABLED=0` build; pure-Go SQLite | Static binary and trivial cross-compile (ADR-0001, ADR-0002) | `CGO_ENABLED=0 go build ./cmd/hc`; `file` shows static |
| NFR-PORT-4 | No external services | SQLite embedded; no queue or cache | Smallest operational surface | Architecture review |
| NFR-PORT-5 | Timezones | `time/tzdata` embedded | IANA zones work in distroless | Test with a non-UTC `timezone` setting |
| NFR-PORT-6 | ICMP privileges | Unprivileged ping first; privileged retry only for euid 0; clear cause and one warning per target per process otherwise. Needs `net.ipv4.ping_group_range` or `CAP_NET_RAW` | Works with least privilege on Linux | Pinger-injected unit test; `make test-icmp` (opt-in) |

## Operability

| ID | Requirement | Target | Why | Verification |
|---|---|---|---|---|
| NFR-OPS-1 | Structured logs | `log/slog`, text or JSON via `HC_LOG_FORMAT`, level via `HC_LOG_LEVEL`; failed attempts at `warn`, final failures at `error` | Fits any log pipeline | Manual run; notifier tests |
| NFR-OPS-2 | Health endpoint | `GET /health` returns 200 with status, version, db, targets, uptime; 503 with `"db":"error"` on DB failure; `hc health` uses a 3 s timeout | Docker and orchestrator health checks | API test; compose healthcheck |
| NFR-OPS-3 | Graceful shutdown | On SIGINT or SIGTERM: HTTP shutdown; the scheduler stops scheduling and waits for in-flight checks (stored normally); the dispatcher stops picking alerts and finishes the send in progress and its status write (not cancelled, bounded by the 15 s send timeout); all within the 10 s budget, then close the DB. Checks still running at the deadline are cancelled and discarded; an unfinished send stays pending and is resent on the next start | No half-written state or lost sends | Scheduler shutdown test, dispatcher shutdown test, Serve lifecycle test |
| NFR-OPS-4 | Backup and restore | Backup is one file: `sqlite3 hc.db ".backup x"`, or stop and copy. Config export as JSON | Simple recovery | README procedure; restore test (manual) |
| NFR-OPS-5 | Config reproducibility | JSON seed (once), export and merge-only import | Repeatable setups without YAML | Seed and import tests |
| NFR-OPS-6 | Schema upgrades | Ordered migrations tracked in `PRAGMA user_version`, run in a transaction at startup | Safe upgrades | Store migration test |
| NFR-OPS-7 | Version visibility | `hc version`, `/health` version, build-time ldflags | Support and debugging | Build check |

## Maintainability

| ID | Requirement | Target | Why | Verification |
|---|---|---|---|---|
| NFR-MNT-1 | Dependency budget | Two third-party modules: `modernc.org/sqlite`, `github.com/prometheus-community/pro-bing` | Each dependency must earn its place | `go.mod` review |
| NFR-MNT-2 | Lint clean | `make lint`: `gofmt -l .` empty, `go vet ./...`, no `TODO`, `FIXME` or `XXX` in `.go` files | Enforced hygiene without extra tools | `make lint` |
| NFR-MNT-3 | Test suite | Stdlib `testing`; offline (loopback only); runs in seconds; no `t.Skip` stubs. `make test` and `make test-race` (needs CGO) | Fast feedback and no flaky network | `make test`; `make test-race` |
| NFR-MNT-4 | Provider fakes | Every adapter has an `api_base` override and a fake-server test | All channels testable without credentials | Notifier tests |
| NFR-MNT-5 | Layered architecture | model, store, check/monitor/notify, app, api/web/cli; one service layer for UI, API and CLI | One-way dependencies; no divergent business logic | Code review |
| NFR-MNT-6 | Pure state logic | `Evaluate` has no I/O; time injected through a clock | Deterministic tests | State-machine tests |
| NFR-MNT-7 | Documented decisions | ADRs 0001-0013 kept in `docs/adr/` | Decisions survive staff changes | Doc review |

## Usability

| ID | Requirement | Target | Why | Verification |
|---|---|---|---|---|
| NFR-USE-1 | UI language | English | Single supported language in v1 | UI review |
| NFR-USE-2 | Concise messages | Alert fits 3-4 lines; includes status word and emoji, name, URL, cause, time, duration; SMS is one line, ASCII, at most 160 characters | Readable on a phone lock screen; one GSM-7 segment | Golden-string tests (ADR-0011) |
| NFR-USE-3 | Immediate test feedback | "Send test" returns success or the provider error right away (UI and `hc channel test`) | Users configure channels without waiting for an outage | API test; manual |
| NFR-USE-4 | Works without JavaScript | All forms and navigation work with plain HTML; JS only adds delete confirmations and field-group toggling | Simple, robust UI | Manual check with JS disabled |
| NFR-USE-5 | Actionable errors | Validation errors name the field; an invalid effective config lists each offending target | Users can fix problems without guessing | API tests |
| NFR-USE-6 | CLI ergonomics | `--help` with examples and a "Global flags" section; `--json` output; exit codes 0, 1, 2, 3 | Scriptable and discoverable | CLI tests |
| NFR-USE-7 | Demo acceptance | `docker compose up` plus toggle shows DOWN and RECOVERED in about 20 s each, using the `log` channel | Evidence without credentials (ADR-0012) | `make demo-check` |

## Related documents

- [ADR index](adr/README.md)
- [Analogs research](research/analogs.md)
