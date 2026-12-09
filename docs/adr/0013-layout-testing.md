# ADR-0013: Project layout, build and testing strategy

**Status:** Accepted (2026-12-09)

## Context

The project needs a code layout that keeps dependencies one-way, a reproducible build, and a test suite that exercises every external provider without credentials or network access. Acceptance criteria require all four channels testable now, with live delivery deferred to 2026-12-10.

## Options considered

| Option | Pros | Cons |
|---|---|---|
| **`internal/` packages layered by domain; stdlib tests; fake servers** | One-way dependencies. Fast, offline tests. No extra dependencies | Hand-written fakes (for example fake SMTP) |
| Public `pkg/` API | Importable | Nothing is meant to be imported |
| testify or gomock | Less boilerplate | Extra dependencies |
| Docker-based fake providers | Realistic | Slow; needs Docker in CI |

## Decision

Layering: model -> store -> check / monitor / notify -> service -> api / web -> app (wiring); cli talks to the API over HTTP.

The use-case layer ("app.Service") lives in `internal/service`, not in `internal/app`: `app` wires `api` and `web`, which both need the service, so keeping the service in `app` would create an import cycle. `internal/app` re-exports it as `app.Service` / `app.NewService`.

### Layout

```
cmd/hc/main.go                 subcommand dispatch, version var, time/tzdata import
internal/model/                Target, Channel, Result, Incident, Alert, Settings, State; effective-config resolution
internal/store/                sqlite open, migrations.go, targets.go, channels.go, results.go, incidents.go, alerts.go, settings.go, prune.go
internal/check/                checker.go (interface, For, Cause), http.go, tcp.go, icmp.go, tls.go
internal/monitor/              statemachine.go (pure), scheduler.go, pruner.go
internal/notify/               notifier.go, message.go, dispatcher.go, telegram.go, email.go, viber.go, turbosms.go, twilio.go, webhook.go, log.go
internal/service/              service.go (CRUD, validation, reload), config.go (import/export, seed)
internal/app/                  server.go (wiring, graceful shutdown; re-exports service.Service as app.Service), umask_*.go
internal/api/                  REST handlers, JSON helpers, middleware (host allowlist, origin check, headers, logging)
internal/web/                  UI handlers, templates/*.html, static/style.css, static/app.js (embed.FS)
internal/cli/                  client.go (HTTP client), cli.go, targets.go, channels.go, misc.go, targetflags.go, usage.go, output.go
internal/demo/                 demo target server
deploy/demo-seed.json
scripts/demo-check.sh
docs/adr/, docs/nfr.md, docs/research/analogs.md
Dockerfile, docker-compose.yml, Makefile, README.md, .gitignore, .dockerignore
```

### REST API (`/api/v1`, JSON)

`{ref}` is a numeric id or a unique name. Errors are `{"error":"msg"}` with status 400 (validation), 403 (host or origin), 404, 409 (duplicate name) or 500.

| Method | Path | Purpose |
|---|---|---|
| GET | `/health` | Self-health: `200 {"status":"ok","version":"..","db":"ok","targets":N,"uptime_s":..}`, or `503` with `"db":"error"` |
| GET | `/api/v1/status` | All targets with state, last check, latency, 24 h uptime, open incident |
| GET / POST | `/api/v1/targets` | List / create |
| GET / PATCH / DELETE | `/api/v1/targets/{ref}` | Read (with `effective` values and `channels` names) / partial update / delete |
| POST | `/api/v1/targets/{ref}/check` | Run now. Returns a Result. Not persisted; does not affect state |
| GET | `/api/v1/targets/{ref}/results?limit=100` | Recent results, newest first, max 1000 |
| GET | `/api/v1/targets/{ref}/incidents?limit=50` | Incidents for the target |
| GET / POST | `/api/v1/channels` | List (masked) / create |
| GET / PATCH / DELETE | `/api/v1/channels/{ref}` | Read (masked) / partial update / delete |
| POST | `/api/v1/channels/{ref}/test` | Synchronous test send (ADR-0006) |
| GET | `/api/v1/incidents?open=true&target={ref}&limit=50` | Incidents with each one's alerts (kind, channel, status, attempts, last_error) |
| GET / PATCH | `/api/v1/settings` | Read / partial update |
| GET | `/api/v1/export?secrets=true` | Export (ADR-0003) |
| POST | `/api/v1/import` | Merge-only import (ADR-0003) |

There is no `POST /api/v1/check` and no import replace mode.

Target JSON:

```json
{"id":1,"name":"api","type":"http","address":"https://api.example.com",
 "params":{"path":"/health","expect_status":"2xx"},
 "interval_s":null,"timeout_s":null,"failure_threshold":null,"success_threshold":null,"reminder_m":null,
 "enabled":true,"channels":["ops-telegram"],
 "effective":{"interval_s":60,"timeout_s":10,"failure_threshold":3,"success_threshold":1,"reminder_m":0}}
```

### Server lifecycle

- `hc serve` opens the DB, migrates, seeds if applicable (ADR-0003), then starts the scheduler, dispatcher, pruner and HTTP server.
- On SIGINT or SIGTERM it shuts down within a 10 s budget: HTTP `Shutdown`; the scheduler stops scheduling and **waits for in-flight checks** (their results are stored); the dispatcher stops picking alerts and **finishes the send in progress** and its status write (not cancelled by shutdown); then the DB is closed. Checks still running at the deadline are cancelled and discarded; a send still running stays pending and is resent on the next start.
- At start it sets umask `077`, `chmod 0600` on the DB file, warns when the data directory is group/world-accessible, and makes the configured logger the `slog` default (used by the ICMP permission warning).

### Build

- **Dockerfile:**
  - Build stage `golang:1.27.5-alpine`: `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/hc ./cmd/hc`.
  - Final stage `gcr.io/distroless/static-debian12:nonroot` with `/hc`, `ENV HC_LISTEN=0.0.0.0:8080 HC_DB=/data/hc.db HC_IN_CONTAINER=1`, `VOLUME /data`, `EXPOSE 8080`, `ENTRYPOINT ["/hc"]`, `CMD ["serve"]`.
  - `/data` is created in the build stage, owned by 65532, and copied into the final image.
- **Makefile targets:**

| Target | Command |
|---|---|
| `build` | `CGO_ENABLED=0` build of `./cmd/hc` |
| `test` | `go test ./...` |
| `test-race` | `CGO_ENABLED=1 go test -race ./...` |
| `test-icmp` | tests with build tag `icmp` |
| `lint` | `gofmt -l .` must print nothing; `go vet ./...`; `! grep -rnE 'TODO\|FIXME\|XXX' --include='*.go' .` |
| `docker` | image build |
| `demo` | `docker compose up -d --build` |
| `demo-check` | `scripts/demo-check.sh` |

"Lint clean" means gofmt, go vet and the marker grep. There is no golangci-lint dependency.

### Testing strategy

Standard library `testing` only, no assertion library. `t.Skip` is not used to stub anything. Time is injected through a `func() time.Time` clock in the scheduler, dispatcher and pruner.

| Area | Approach |
|---|---|
| State machine | Table-driven: threshold (fail x2 stays up, x3 goes down), recovery (success threshold 1 and 2), flapping, unknown to down at startup, unknown to up silently, reminder timing (none before the period, one per period, none when `reminder_m = 0`), `started_at` = first failure, `resolved_at` = first success |
| Checkers | `httptest.Server` for status classes, keyword, json_path, redirects and timeouts. `net.Listen` for TCP open and a closed port for refused. `httptest.NewTLSServer` plus an in-test certificate with NotAfter = now+5d for `expiry_days`. ICMP: an injected `pinger` interface for result mapping, including the permission-error cause; a real ping to `127.0.0.1` sits behind build tag `icmp` |
| Notifiers | One `httptest.Server` fake per provider asserts method, path, auth header and body, and returns success, 429, 500 and 401. TurboSMS fake returns 800, 802 and 105. Email uses an in-test fake SMTP server (EHLO, AUTH PLAIN, MAIL, RCPT, DATA, QUIT; plain and implicit-TLS variants) |
| Messages | Golden-string tests for 4 kinds x body, subject and SMS, plus truncation |
| Dispatcher | Fake notifier failing N times with an injected clock: backoff `backoff[attempts-1]` scheduling, final `failed`, expiry, panic recovery, and ordering (DOWN fails once, RECOVERED is sent only after DOWN is sent or failed) |
| Store | Temp-dir DB: migrations, CRUD, cascade delete, uptime query, pruning |
| Scheduler | Reload during an in-flight check drops the stale result; disable and edit semantics |
| API/Web | `httptest` against the full handler with a temp DB: CRUD, masking round-trip, 409 on duplicates, cross-site POST 403, `Host: evil.example` 403, `127.0.0.1:8080` and `[::1]:8080` 200, invalid-effective-config 400 with offender list, `/health`, template grep for inline handlers |
| CLI | Commands run against an `httptest` server hosting the real API: parsing, global flags anywhere, `--json`, exit codes |
| End to end | `internal/app` test: real scheduler at 100 ms interval, `demo` server toggled down and up, `log` notifier captured. Asserts one DOWN, one RECOVERED, an incident with a duration, no duplicate DOWN |

## Consequences

- The suite runs in seconds with no network beyond loopback.
- ICMP integration coverage is opt-in through build tag `icmp`, because it depends on host sysctl and capability settings.
- The race detector is a separate target because it needs CGO.
- Live provider delivery is verified manually on 2026-12-10, as the spec states.

## Amendments applied

- **A1, A19:** shared validation covered by API and seed tests.
- **A2, A3:** dispatcher backoff and ordering tests.
- **A6, A18:** Host allowlist and CSP-cleanliness tests.
- **A12:** scheduler reload race test.
- **A15:** mux patterns.
- **A17:** CLI global-flag tests.
- **N1:** `test` vs `test-race` targets.
- **N2:** lint marker grep.
- **N3:** `time/tzdata` import.
- **N6:** no `POST /api/v1/check`.
- **N10:** shutdown waits for in-flight work.

## References

- Related: all other ADRs; [nfr.md](../nfr.md)
