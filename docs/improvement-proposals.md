# Improvement proposals

**Status:** Proposals, not yet decided (2026-12-09).

This document lists ways to extend health_check after v1. It starts from what v1 already scans and the best practices it adopted, then proposes improvements in priority order. Each proposal says where it comes from, why it helps, a short design sketch, the effort, and where it fits in the code. A proposal that is accepted becomes an ADR first, following the protocol in [adr/README.md](adr/README.md): research, options with pros and cons, then an architect decision.

**Sources:** [research/analogs.md](research/analogs.md), [ADR-0004](adr/0004-check-types.md) (check types), [ADR-0005](adr/0005-defaults-state-machine.md) (defaults and state machine).

---

## 1. Baseline: what v1 scans

| Type | What it does | Fails when |
|---|---|---|
| `http` (default) | `GET {address}/health` | The status code is not in `expect_status` (default `2xx`). Optionally: `keyword` is missing from the body, or the JSON field `json_path` is not equal to `json_value` (for example `checks.db.status` = `UP`). Also supports extra headers, `insecure_skip_verify`, and up to 5 redirects |
| `tcp` | Connects to `host:port` | The port does not accept a connection |
| `icmp` | Ping, 3 packets | No reply arrives within the timeout |
| `tls` | Reads the certificate | The handshake or verification fails, or the certificate expires in fewer than `expiry_days` (default 14) |

Each failure produces one short cause string, for example `HTTP 503`, `timeout after 10s` or `JSON status = "DOWN", expected "UP"`. The same string appears in the notification.

## 2. Best practices adopted in v1

| Practice | Value in v1 | Taken from |
|---|---|---|
| Check interval | 60s (minimum 10s) | Uptime Kuma, Gatus |
| Timeout | 10s, must be less than the interval | Gatus, GCP |
| Failure threshold before DOWN | 3 failures in a row | Gatus, Route 53, Kubernetes |
| Success threshold before UP | 1 | Kubernetes |
| DOWN notification | Sent once per incident, no repeats while the target stays down | Kuma, Gatus, Better Stack |
| RECOVERED notification | Includes the downtime, counted from the first failed check | Kuma, Gatus, Better Stack |
| Reminder | Off by default, configurable from 5 min to 7 days | Uptime Kuma |
| Delivery | A persistent outbox in the DB with retry and backoff, so no alert is lost | Common practice |
| History | Results kept 30 days and incidents 180 days, used for uptime % | Kuma, Better Stack |

---

## 3. Proposals

### Summary

**Priority:**
- **P1:** cheap, and fills a real gap for `/health` monitoring.
- **P2:** worth doing.
- **P3:** only if there is a real need.

**Effort:**
- **S:** under a day.
- **M:** 1–3 days.
- **L:** more than 3 days.

| # | Proposal | Priority | Effort | Source |
|---|---|---|---|---|
| 1 | Response-time threshold (`max_latency_ms`) | P1 | S | Gatus `[RESPONSE_TIME]`, Better Stack |
| 2 | Self-monitoring (dead man's switch) | P1 | S | Healthchecks.io, common SRE practice |
| 3 | DNS check type | P1 | S–M | Kuma, Gatus |
| 4 | Prometheus `/metrics` endpoint | P2 | S | Gatus, Kuma |
| 5 | Push / heartbeat checks | P2 | M | Healthchecks.io, Kuma |
| 6 | Optional auth for non-loopback deployments | P2 | M | Kuma, Gatus |
| 7 | Maintenance windows | P2 | M | Kuma, Better Stack, UptimeRobot |
| 8 | Domain expiry check | P3 | M | UptimeRobot, Better Stack |
| 9 | gRPC health check | P3 | M | Gatus, Kuma, Kubernetes |
| 10 | Public status page | P3 | M | Kuma, Gatus, Better Stack |
| 11 | User-editable message templates | P3 | M | Kuma |
| 12 | Escalation policies | P3 | L | Better Stack, PagerDuty |
| 13 | Multi-location checking | P3 | L | Route 53, GCP, UptimeRobot |
| 14 | Conditions DSL | Not recommended | L | Gatus |

### 3.1 Response-time threshold (`max_latency_ms`) — P1, S

- **Why:** a `/health` that answers 200 in 9 seconds is effectively down for users, but v1 treats it as UP. Every analog with HTTP checks can alert on slow responses.
- **Design:** a new optional `max_latency_ms` param for `http` (and possibly `tcp`). When `latency_ms` is greater than it, the check fails with cause `slow response: 2350ms > 1000ms`. It goes through the existing threshold logic, so one slow response does not page anyone.
- **Where:** `internal/check/http.go` and `tcp.go`, param validation in the service, one field in the UI target form, an amendment to ADR-0004.
- **Risk:** none. The param is optional and off by default.

### 3.2 Self-monitoring (dead man's switch) — P1, S

- **Why:** if `hc` itself crashes, or its host loses network, no alert is sent: silence looks the same as "all good". This is the main blind spot of any single-instance monitor.
- **Design:** an optional outgoing heartbeat setting, `heartbeat_url`. After each scheduler cycle, `hc` sends a GET to that URL, for example a free Healthchecks.io check. When the pings stop, the external service raises the alarm.
- **Where:** `internal/monitor` (scheduler hook), one field on the settings page.
- **Alternative:** document a second `hc` instance on another host that monitors the first one's `/healthz`. This needs no code.

### 3.3 DNS check type — P1, S–M

- **Why:** DNS problems are among the most common causes of outages. A `dns` check catches a record that changed or disappeared before HTTP checks start failing with vague errors.
- **Design:** a new type `dns`:
  - address `hostname`;
  - params `record_type` (A, AAAA, CNAME, MX, TXT), optional `expect` (a value that must be in the answer), optional `resolver` (`ip:53`).
  - The stdlib `net.Resolver` covers A, AAAA, CNAME, MX and TXT, so no new dependency is needed.
- **Where:** a new `internal/check/dns.go`, registered in `check.For`, plus a UI form section and a new ADR (or an amendment to ADR-0004).

### 3.4 Prometheus `/metrics` endpoint — P2, S

- **Why:** lets users who already run Prometheus and Grafana pull state, latency and uptime into their own dashboards and alerting without scraping the UI.
- **Design:**
  - Write the text exposition format by hand to keep zero new dependencies.
  - Gauges: `hc_target_up{target}`, `hc_target_latency_ms{target}`, `hc_target_consecutive_failures{target}`.
  - Counters: `hc_checks_total{target,result}`, `hc_alerts_sent_total{channel,status}`.
  - Serve it on the same port.
- **Where:** `internal/api`, read-only, so the existing host allowlist is enough.

### 3.5 Push / heartbeat checks — P2, M

- **Why:** covers what an active probe cannot reach: cron jobs, backups, workers behind NAT, and services with no `/health` endpoint. The job calls `hc` when it finishes, and silence for longer than the period plus a grace time means DOWN.
- **Design:**
  - A new type `push` with a random secret token.
  - Inbound `GET/POST /push/{token}`; the token is the only auth.
  - The scheduler marks a failure when `now - last_ping > period + grace`, and the existing state machine and outbox are reused.
- **Where:** a new route in `internal/api`, which is the first unauthenticated write endpoint, so it needs a security review. Plus a scheduler branch in `internal/monitor` and a new ADR.
- **Risk:** `/push` must be reachable from the job's host. That conflicts with the loopback-only default bind, so the docs must cover exposing only this path, for example through a reverse proxy.

### 3.6 Optional auth for non-loopback deployments — P2, M

- **Why:** v1 deliberately has no auth (ADR-0010), and the loopback bind plus cross-site checks make that safe on one machine. In a VPC, other hosts can reach the UI and change config or read history. An opt-in protection layer makes the "deploy anywhere" requirement safer.
- **Design:**
  - Optional `HC_AUTH_USER` / `HC_AUTH_PASSWORD_HASH` (bcrypt), giving HTTP Basic auth on UI and API.
  - Or `HC_API_TOKEN`, a Bearer token for the CLI.
  - Off by default. When it is unset and the bind address is not loopback, log a warning at startup.
- **Where:** `internal/api/middleware.go`, the CLI `--token` flag or `HC_TOKEN`, an amendment to ADR-0010.

### 3.7 Maintenance windows — P2, M

- **Why:** planned deploys and restarts now produce DOWN and RECOVERED pairs that train people to ignore alerts.
- **Design:**
  - A per-target (or global) "pause until" timestamp, set from the UI or CLI (`hc pause <target> 30m`).
  - Checks keep running and history is recorded, but no alert is queued.
  - An incident still open when the window ends alerts normally.
  - A recurring schedule (cron-style) is a possible later step.
- **Where:** schema migration, `internal/monitor` (the `Evaluate` output is filtered before the outbox), UI, CLI, an amendment to ADR-0005.

### 3.8 Domain expiry check — P3, M

- **Why:** an expired domain takes everything down, and certificate checks do not catch it.
- **Design:**
  - A `domain` type using RDAP (HTTPS and JSON, the modern replacement for WHOIS) to read the expiration event.
  - Fails when the domain expires in fewer than `expiry_days` days.
  - Checked at most once a day, whatever the interval.
- **Risk:** RDAP coverage differs between TLDs, and some country-code TLDs (ccTLDs) have no RDAP. Those must fail with a clear cause, not a false DOWN.

### 3.9 gRPC health check — P3, M

- **Why:** the standard health check for gRPC services (`grpc.health.v1.Health/Check`, used by Kubernetes `grpc` probes).
- **Cost:** pulls in `google.golang.org/grpc`, which is far larger than the two current dependencies and grows the binary. It is worth doing only if gRPC services are actually monitored.

### 3.10 Public status page — P3, M

- **Why:** shows read-only status to users or a team without giving access to config.
- **Design:** an opt-in `/status` page listing the selected targets with state and 90-day uptime, and no names of channels or causes. It makes sense together with 3.6, so the config UI can be locked while the status page stays open.

### 3.11 User-editable message templates — P3, M

- **Why:** lets teams add links to runbooks or dashboards to alerts.
- **Design:** Go `text/template` per channel with a fixed set of variables (target, cause, duration, time). The template is checked when it is saved, and the built-in format is used if rendering fails.
- **Cost:** the golden tests from ADR-0011 must cover both the default and custom templates.

### 3.12 Escalation policies — P3, L

- **Why:** for example, if a DOWN alert is still open after 15 minutes, also send an SMS to a second person.
- **Note:** this needs acknowledgement (who has seen the alert), which is a new concept for v1. A reminder plus several channels covers most of this need today.

### 3.13 Multi-location checking — P3, L

- **Why:** one vantage point cannot tell "the service is down" from "my network is down".
- **Cheaper alternative:** run two `hc` instances in different networks. Self-monitoring (3.2) reduces the risk further.
- **Full version:** remote probe agents, a vote ("DOWN if at least 2 of 3 locations fail"), and an agent protocol. That is the scale of a separate project.

### 3.14 Conditions DSL — not recommended

Gatus-style expressions such as `[STATUS] == 200 && [RESPONSE_TIME] < 300` need a parser and an evaluator, and they make the UI harder to use. The fixed `http` params plus `max_latency_ms` (3.1) cover the same `/health` cases. Revisit this only if users ask for combinations that the params cannot express.

---

## 4. Suggested order

1. **Batch 1 (about 2 days):** 3.1 latency threshold, 3.2 self-monitoring, 3.3 DNS check. Each is small and independent, and together they close the biggest gaps in v1.
2. **Batch 2:** 3.4 metrics and 3.6 optional auth. These are needed before any shared VPC deployment.
3. **Batch 3, by demand:** 3.5 push checks and 3.7 maintenance windows.
4. **Everything else** only when a concrete use case appears.
