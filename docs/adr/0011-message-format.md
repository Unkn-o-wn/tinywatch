# ADR-0011: Message format

**Status:** Accepted (2026-12-09)

## Context

Alerts must carry a status word and emoji, target name, URL, cause, time and duration, and fit on a phone lock screen. Uptime Kuma and Better Stack use short texts. Telegram MarkdownV2 and HTML have escaping pitfalls with names and URLs. Emoji force SMS into UCS-2 (70-character segments).

## Options considered

| Option | Pros | Cons |
|---|---|---|
| **Fixed plain-text templates built in Go, plus a separate SMS body** | No escaping bugs. Easy golden tests. One GSM-7 SMS segment | Not customizable |
| Telegram MarkdownV2 or HTML | Rich formatting | Escaping bugs on names and URLs |
| User-editable templates | Flexible | Scope creep; deferred to future work |

## Decision

Plain-text templates in `internal/notify/message.go` (`Down`, `Recovered`, `Reminder`, `Test`).

### Formatting rules

- **Timestamps** use the `timezone` setting and layout `2006-01-02 15:04:05 MST`.
- **Durations** use the largest nonzero units, no zero-padding, at most 3 units: `45s`, `3m 12s`, `1h 2m 3s`, `2d 4h 10m`.
- **`{url}`** is the human probe address: the final URL for http, `host:port` for tcp and tls, the host for icmp.
- **`{inst}`**, when `instance_name` is set, is appended to the first line as ` [prod-vpc]`; otherwise empty.

### Body (Telegram, email body, Viber, webhook, log)

```
DOWN:
🔴 DOWN: {name}{inst}
{url}
Cause: {cause}
Since: {started_at}

RECOVERED:
✅ RECOVERED: {name}{inst}
{url}
Downtime: {duration}
Cause was: {cause}
Recovered: {resolved_at}

REMINDER:
🔴 STILL DOWN: {name}{inst}
{url}
Down for: {duration_so_far} (since {started_at})
Last error: {last_error}

TEST:
🧪 TEST: health_check notification{inst}
Channel: {channel_name} ({type})
Sent: {now}
If you see this, the channel works.
```

### Email subject

- `[health_check] DOWN: {name}`
- `[health_check] RECOVERED: {name} (down {duration})`
- `[health_check] STILL DOWN: {name} ({duration_so_far})`
- `[health_check] Test notification`

When `instance_name` is set the prefix becomes `[health_check {instance}]`. The subject is Q-encoded on the wire (ADR-0007).

### SMS body

- Single line, no emoji, ASCII only: any non-ASCII character becomes `?`.
- Hard-truncated to 160 characters, ending in `...`.
- Times are `HH:MM` in the configured timezone.

```
DOWN {name}: {cause} ({url}) since {HH:MM}
RECOVERED {name} after {duration} ({url})
STILL DOWN {name} for {duration_so_far}: {last_error}
TEST health_check: channel {channel_name} OK
```

## Consequences

- Golden-text unit tests pin the exact strings for all four kinds across body, subject and SMS, plus a truncation test.
- Changing wording means changing a test, which is intended.
- Templates are not user-editable in v1.

## Amendments applied

None. (Related: A5 adds `Target` and `IncidentID` to `Message` for webhooks; see ADR-0007.)

## References

- Research: [analogs.md](../research/analogs.md) (Kuma and Better Stack brevity)
- Related: [ADR-0006](0006-notification-routing.md), [ADR-0007](0007-providers.md)
