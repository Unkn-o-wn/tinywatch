# ADR-0006: Notification routing and delivery reliability

**Status:** Accepted (2026-12-09)

## Context

Operators want "notify me about everything" as well as "this target goes to the SMS team". Providers fail, and the monitor host may restart. Every DOWN must produce exactly one alert per channel, and DOWN must arrive before RECOVERED on each channel.

## Options considered

| Option | Pros | Cons |
|---|---|---|
| **Default channels plus per-target list, DB outbox with bounded retry** | Survives restarts and provider outages. Atomic with the incident | Alerts expire after bounded attempts |
| Fire-and-forget goroutines | Simple | Messages lost on restart; no record |
| Escalation policies | Powerful | SaaS-level complexity |
| Per-channel parallel worker pool | Throughput | Unneeded for one operator; breaks ordering |

## Decision

### Routing

- If a target has rows in `target_channels`, it notifies exactly those **enabled** channels.
- Otherwise it notifies every enabled channel with `is_default = 1`.
- If none apply, the event is logged at `warn`: `no notification channels for target "<name>"`.

### Enqueue

In the same transaction as the state change, one `alerts` row is inserted per channel with `status = 'pending'` and `next_attempt_at = now`. `subject`, `body` and `sms_body` are rendered at enqueue time (ADR-0011), so retries send the same text.

### Dispatcher (`internal/notify/dispatcher.go`)

One goroutine polls every 2 s. It picks pending alerts only when no older pending alert exists for the same channel (head-of-line per channel):

```sql
SELECT a.* FROM alerts a
WHERE a.status='pending' AND a.next_attempt_at<=?
  AND NOT EXISTS (SELECT 1 FROM alerts b
                  WHERE b.channel_id=a.channel_id AND b.status='pending' AND b.id<a.id)
ORDER BY a.id LIMIT 50
```

- Sends are sequential, in id order. Each runs under `context.WithTimeout(15s)`.
- **Message context.** `notify.Message` carries `Target string` and `IncidentID int64` (0 for test). The dispatcher fills them through `alerts -> incidents -> targets` joins.
- **On success:** `status = 'sent'`, `sent_at = now`.
- **On error:** `attempts` is incremented and `last_error` stored (trimmed to 500 characters, never containing secrets).
  - Retryable (network error, timeout, HTTP 429 or 5xx, SMTP 4xx) **and** `attempts < 5`: `next_attempt_at = now + backoff[attempts-1]`, with `backoff = [10s, 30s, 2m, 5m]`. Attempt 1 failing waits 10 s, attempt 4 failing waits 5 m.
  - Otherwise (HTTP 1xx, 3xx or 4xx other than 429, SMTP 5xx, bad config, or attempts used up): `status = 'failed'`. Provider redirects are not followed, so a 3xx is final. The maximum is 5 attempts.
  - Each failed attempt is logged at `warn`. A final failure is logged at `error`, naming the channel and alert id.
- **Ordering guarantee.** Because of head-of-line selection, a DOWN that fails and is waiting to retry blocks the later RECOVERED on the same channel until DOWN is sent or finally failed. A test covers this.
- **Expiry:** pending alerts older than 1 h are marked failed with `expired`, preventing stale DOWN floods after a long outage of the monitor host.
- **Isolation:** a panic in an adapter is recovered and treated as a non-retryable failure. Notification errors never affect monitor goroutines.
- **Restart:** pending rows resume at startup.
- **Shutdown:** on the stop signal the dispatcher picks no further alert; the send in progress and its status write run under a context that shutdown does not cancel (bounded by the 15 s send timeout), and `Serve` waits for the dispatcher within the 10 s budget before closing the DB. A send still unfinished at the deadline stays `pending` and is resent on the next start (at-least-once).

### Test notifications

`POST /api/v1/channels/{ref}/test` sends **synchronously** with a single attempt and a 15 s timeout. It records an `alerts` row with `kind = 'test'` and status `sent` or `failed`, and returns `200 {"ok":true}` or `502 {"ok":false,"error":"..."}`.

## Consequences

- A provider down for longer than about 8 minutes (10 s + 30 s + 2 m + 5 m of backoff) makes that alert fail. It is logged and visible in the incident's alert list.
- A failing head-of-line alert delays later alerts on that channel, by design, for at most the retry window or the 1 h expiry.

## Amendments applied

- **A2:** backoff indexed `backoff[attempts-1]` after incrementing; max 5 attempts.
- **A3:** head-of-line-per-channel selection query; ordering test.
- **A4:** reminder bookkeeping in the enqueue transaction.
- **A5:** `Message` gains `Target` and `IncidentID`.
- **N10:** graceful shutdown waits for in-flight sends.

## References

- Research: [analogs.md](../research/analogs.md) (Kuma notification binding)
- Related: [ADR-0005](0005-defaults-state-machine.md), [ADR-0007](0007-providers.md), [ADR-0011](0011-message-format.md)
