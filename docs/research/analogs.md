# Analogs: how monitoring tools do health checks

## 1. Purpose

This document surveys how modern monitoring tools and cloud platforms run health checks and send alerts. It covers self-hosted tools, SaaS products, cloud load-balancer and DNS checks, and Kubernetes probes. The goal is to find the common denominator in check types, defaults and alert semantics, and to show where each health_check design decision (ADR 0001-0013) comes from. Values marked `~` are approximate and `varies` means the value depends on plan or configuration. Verify them against vendor docs before relying on them.

## 2. Comparison of analogs

| Analog | Model | Config style | Check types | Default interval / timeout / threshold | Alert semantics |
|---|---|---|---|---|---|
| Uptime Kuma | Self-hosted (Node, SQLite) | UI, state in DB | HTTP, keyword, JSON query, TCP, ping, DNS, Docker, push, gRPC, MQTT and more | Interval 60s; retry interval = interval; retries set by user (2-3 recommended); timeout ~48s (varies) | DOWN after retries are exhausted; UP notification; optional resend every N beats (default 0 = off) |
| Gatus | Self-hosted (Go, ~40 MB RAM) | YAML file, git-friendly | HTTP, TCP, ICMP, DNS, SSH, STARTTLS, TLS, WebSocket, gRPC | Interval 60s; failure-threshold 3; success-threshold 2; timeout ~10s (varies) | Conditions DSL (`[STATUS] == 200`, `[RESPONSE_TIME] < 300`, `[BODY].status == UP`, `[CERTIFICATE_EXPIRATION] > 48h`); `send-on-resolved`; reminders via per-alert `repeat` settings (varies) |
| Healthchecks.io | SaaS and self-hostable; passive | UI/API; cron-style or period + grace | Inbound pings (heartbeat, cron) | Period ~1 day and grace ~1 hour (varies, user-set) | DOWN when an expected ping is missing; recovery notice when pings resume |
| Better Stack | SaaS | UI/API | HTTP, keyword, ping, port, heartbeat, SSL expiry and more | Interval ~30s-3min by plan (varies) | Confirmation period before alerting; escalation policies; resolve notification |
| UptimeRobot | SaaS | UI/API | HTTP, keyword, ping, port, heartbeat, SSL/domain expiry | Interval ~5 min on free plan, down to ~30-60s on paid (varies) | Confirmation before alerting (varies); alert contacts; up/down notifications; optional reminders on paid plans (varies) |
| AWS Route 53 health checks | Cloud (managed) | Console/API/IaC | HTTP, HTTPS, HTTPS with string match, TCP; calculated and CloudWatch-alarm checks | Interval 30s (10s "fast"); failure threshold 3 (range ~1-10); timeout varies by type | Status change drives DNS failover and optional CloudWatch alarm; checkers in multiple regions vote |
| GCP Uptime checks | Cloud (managed) | Console/API/IaC | HTTP, HTTPS, TCP | Interval ~1 min (1/5/10/15 min options); timeout ~10s (varies) | Alerting policy fires when the check fails for a configured duration; checkers in multiple regions |
| Kubernetes probes | In-cluster | Pod spec YAML | `httpGet` (200-399), `tcpSocket`, `exec`, `grpc` | period 10s; timeout 1s; failureThreshold 3; successThreshold 1 | Liveness failure restarts the container; readiness failure removes the pod from endpoints. No notification. |

**Common denominator** (carried into health_check):

- HTTP(S) with a status check and an optional keyword or JSON-field match.
- TCP port, ICMP ping and TLS certificate expiry.
- Failure threshold 3 and success threshold 1-2.
- Timeout ~5-10s.
- A resolved notification that includes the downtime duration.
- An optional reminder, off by default.

## 3. Notification channel landscape

| Channel | API | Auth / prerequisites | Cost | Notes |
|---|---|---|---|---|
| Telegram Bot API | `POST https://api.telegram.org/bot<TOKEN>/sendMessage` with `chat_id`, `text` | Token from @BotFather; `chat_id` of the user or group | Free | Easy setup. Plain text avoids `parse_mode` escaping problems. |
| SMTP | STARTTLS (port 587) or implicit TLS (port 465) | Host, user, password; any provider | Free or provider-dependent | Universal, but slower to notice than push or SMS. |
| Viber | Viber REST Bot API: `POST https://chatapi.viber.com/pa/send_message`, header `X-Viber-Auth-Token` | Bot token; receiver is a Viber user id who subscribed | Commercial | Since 2024-02-05 new Viber bots are created only on commercial terms. The alternative is Viber business messages through aggregators such as TurboSMS, Infobip or Sinch (also paid). |
| SMS: TurboSMS | `POST https://api.turbosms.ua/message/send.json`, Bearer token, JSON `{recipients[], sms{sender,text}}` | Account, token, registered sender name | Paid, Ukraine-focused | The same API also sends Viber messages. |
| SMS: Twilio | `POST /2010-04-01/Accounts/{SID}/Messages.json`, Basic auth, form `To`/`From`/`Body` | Account SID, auth token, sender number | Paid, global | Best coverage outside Ukraine. |
| Webhook | Generic HTTP POST | URL and optional headers | Free | Escape hatch for any other SMS or chat gateway. |

## 4. What we adopted and why

| Analog practice | health_check decision | ADR |
|---|---|---|
| Gatus: single small Go binary, ~40 MB RAM | One static Go binary `hc` (server, UI and CLI) with embedded UI | [0001](../adr/0001-language-runtime.md) |
| Uptime Kuma: SQLite storage | Embedded SQLite via pure-Go `modernc.org/sqlite` (WAL, one connection) | [0002](../adr/0002-storage.md) |
| Uptime Kuma: UI-managed state; Gatus: GitOps config | DB is the source of truth; JSON seed, export and import cover reproducible setups | [0003](../adr/0003-config-source.md) |
| Common denominator of Kuma, Gatus, Route 53, Better Stack | Check types `http` (status, keyword, JSON field), `tcp`, `icmp`, `tls` expiry | [0004](../adr/0004-check-types.md) |
| Gatus: conditions DSL | Not adopted; fixed `http` options give the same coverage without a parser | [0004](../adr/0004-check-types.md) |
| Kuma/Gatus: interval 60s; Gatus/Route 53/Kubernetes: failure threshold 3; Kubernetes: success threshold 1 | Interval 60s (min 10s), timeout 10s, failure threshold 3, success threshold 1; persisted state machine | [0005](../adr/0005-defaults-state-machine.md) |
| Kuma/Gatus/Better Stack: DOWN after confirmation, resolved notice with duration | Incident opens at the Nth failure but is dated from the first failure; RECOVERED carries downtime | [0005](../adr/0005-defaults-state-machine.md) |
| Uptime Kuma: resend interval off by default | Reminders off by default, configurable (5-10080 min) | [0005](../adr/0005-defaults-state-machine.md) |
| Uptime Kuma: per-monitor notification binding with defaults | Default channels plus per-target override; persistent outbox with bounded retry and backoff | [0006](../adr/0006-notification-routing.md) |
| Provider research: Viber bot is commercial-only | Adapter interface; Telegram, SMTP, Viber (TurboSMS or Bot API), SMS (TurboSMS or Twilio), webhook, log | [0007](../adr/0007-providers.md) |
| Gatus and Kuma ship a built-in dashboard | Server-rendered `html/template` UI, no JS framework or build step | [0008](../adr/0008-ui-tech.md) |
| Kuma: UI and API; Gatus: one binary | Same binary as CLI over the REST API; local `hc check` for one-off probes | [0009](../adr/0009-cli.md) |
| Self-hosted tools commonly ship without auth on localhost | No auth; loopback default bind, cross-site request checks, masked secrets | [0010](../adr/0010-security.md) |
| Kuma and Better Stack: short alert texts | Fixed plain-text templates for DOWN/RECOVERED/REMINDER/TEST; separate 160-char SMS body | [0011](../adr/0011-message-format.md) |
| Kuma/Gatus demo-friendly self-hosting | `hc demo` toggleable target plus compose and seed file | [0012](../adr/0012-demo.md) |
| Gatus: minimal dependencies | Two third-party modules; fake provider servers for every channel in tests | [0013](../adr/0013-layout-testing.md) |

## 5. Deliberately not adopted (future work)

Prioritised proposals for these and other improvements: [improvement-proposals.md](../improvement-proposals.md).

| Feature | Seen in | Reason deferred |
|---|---|---|
| DNS, gRPC, WebSocket, SSH, Docker checks | Kuma, Gatus | Beyond the "tiny" v1 scale; HTTP, TCP, ICMP and TLS cover health endpoints |
| Push / heartbeat checks | Healthchecks.io, Kuma | Needs a different (passive) model and inbound endpoint |
| Public status pages | Kuma, Gatus, Better Stack | Out of scope for a single-operator tool |
| Multi-region checking | Route 53, GCP, Better Stack, UptimeRobot | Requires distributed probes; one vantage point per instance |
| Escalation policies | Better Stack | SaaS-level complexity; use multiple channels or a webhook |
| Message templates | Kuma and others | Fixed templates keep golden tests simple |
| Conditions DSL | Gatus | Needs a parser for little gain over fixed options |

## 6. Sources

- [Viber REST Bot API](https://developers.viber.com/docs/api/rest-bot-api/)
- [AWS Route 53: how Route 53 determines health of endpoints](https://docs.aws.amazon.com/Route53/latest/DeveloperGuide/dns-failover-determining-health-of-endpoints.html)
- [Kubernetes probes](https://kubernetes.io/docs/concepts/workloads/pods/probes/)
- [Gatus](https://github.com/TwiN/gatus)
- [Uptime Kuma](https://github.com/louislam/uptime-kuma)
- [TurboSMS API](https://turbosms.ua/en/api.html)
- [Telegram Bot API: sendMessage](https://core.telegram.org/bots/api#sendmessage)
- [Twilio Message resource](https://www.twilio.com/docs/messaging/api/message-resource)
- [Healthchecks.io docs](https://healthchecks.io/docs/)

Better Stack, UptimeRobot and GCP Uptime checks values come from general knowledge, not from the sources above, and are marked `~` or `varies`.
