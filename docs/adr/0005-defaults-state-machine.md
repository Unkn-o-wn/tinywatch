# ADR-0005: Defaults and the state machine

**Status:** Accepted (2026-12-09)

## Context

Monitoring tools share common defaults: interval 60 s (Uptime Kuma, Gatus), failure threshold 3 (Gatus, Route 53, Kubernetes), success threshold 1 (Kubernetes) or 2 (Gatus), reminders off (Uptime Kuma). Alerting must avoid noise from single failures, survive restarts without duplicate alerts, and report honest downtime durations.

## Options considered

| Option | Pros | Cons |
|---|---|---|
| **Global defaults, per-target override (NULL = inherit)** | Few knobs, flexible | None significant |
| Separate faster `retry_interval` | Faster confirmation | One more knob; per-target interval covers it |
| Success threshold 2 (Gatus default) | More flap protection | Delays the RECOVERED message; users can raise it |
| Downsampling or rollups | Smaller DB | Unneeded at this retention (30 days at 60 s is about 43k rows per target) |

## Decision

### Defaults and limits

Stored in `settings`; a NULL target column inherits.

| Setting key | Default | Allowed range |
|---|---|---|
| `default_interval_s` | 60 | 10-86400 |
| `default_timeout_s` | 10 | 1-60, and **strictly less than** the effective interval |
| `default_failure_threshold` | 3 | 1-10 |
| `default_success_threshold` | 1 | 1-10 |
| `default_reminder_m` | 0 (off) | 0, or 5-10080 |
| `retention_days` (check_results) | 30 | 1-365 |
| `incident_retention_days` (resolved incidents, their alerts, test alerts) | 180 | 7-3650 |
| `timezone` (IANA, for message timestamps) | `UTC` | valid `time.LoadLocation` |
| `instance_name` | `""` | 0-40 characters |

### Validation of effective config

Validation happens only in the API/service layer (tests may build the scheduler with millisecond intervals). Settings PATCH, target create or update, seed and import all compute the **effective** config of every affected target. On a violation nothing is written and the response is:

```json
{"error":"settings would make targets invalid",
 "targets":[{"name":"x","error":"timeout 10s must be less than interval 10s"}]}
```

with status 400. The UI shows the list. There is no silent clamping.

### Scheduler (`internal/monitor/scheduler.go`)

- One goroutine per enabled target, driven by `time.Ticker`. The first check runs after a random delay in `[0, min(interval, 10s))` so targets do not fire at once.
- At most 32 checks run concurrently (a semaphore).
- Failures retry at the normal interval. There is no separate retry interval.
- With defaults, an outage is detected in 2-3 minutes (detect time = interval x failure_threshold, plus up to one interval of phase).

**Reload semantics.** Any target or settings change calls `scheduler.Reload(targetID)` or `ReloadAll()`:

1. Cancel the target's context (and its in-flight check) and wait for its goroutine to exit (per-target `done` channel).
2. Start a new goroutine.
3. The result transaction re-reads `targets.enabled` and `updated_at`. If the target was disabled, deleted or updated since the check started, the result is dropped.

### State machine (`internal/monitor/statemachine.go`)

Pure function, no I/O:

```go
func Evaluate(s State, th Thresholds, r Result, now time.Time) (State, []Event)
```

- `State` = the `target_state` row plus `Open *OpenIncident{ID, StartedAt, Cause, LastReminderAt}`, loaded inside the check transaction.
- Events: `OpenIncident{StartedAt, Cause}`, `ResolveIncident{ResolvedAt}`, `Reminder`.
- States: `unknown`, `up`, `down`.

**On failure**

- Increment `consecutive_failures`; set `consecutive_successes = 0` and `first_success_at = nil`.
- On the first failure of a streak, set `first_failure_at = r.ts`.
- If the state is `unknown` or `up` and `consecutive_failures >= failure_threshold`: move to `down` and emit `OpenIncident(started_at = first_failure_at, cause = r.cause)`. This applies from `unknown`, so a target already down at first start alerts once.
- If the state is `down`, `reminder_m > 0` and `now - (Open.LastReminderAt ?? state_changed_at) >= reminder_m`: emit `Reminder`.

**On success**

- Increment `consecutive_successes`; set `consecutive_failures = 0` and `first_failure_at = nil`.
- On the first success of a streak, set `first_success_at = r.ts`.
- If `down` and `consecutive_successes >= success_threshold`: move to `up` and emit `ResolveIncident(resolved_at = first_success_at)`.
- If `unknown` and `consecutive_successes >= success_threshold`: move to `up` with no event, so no notification.

**Reminder bookkeeping.** The reminder handler sets `incidents.last_reminder_at = now` and increments `reminder_count` in the same transaction that enqueues the reminder alerts.

**Other rules**

- While down, the incident's `cause` stays the original. New errors only update `target_state.last_error`, which reminders show.
- **Disabling** a target with an open incident resolves it with `resolved_at = now` and `close_reason = 'disabled'`, sends no RECOVERED message, and resets the state to `unknown` with zeroed counters.
- **Editing** the address, type **or params** closes an open incident with `close_reason = 'edited'` (no message) and resets counters and state to `unknown`. Other edits keep the state.
- **Restart:** state is persisted in `target_state`, so a restart never sends a second DOWN.
- **Incident duration** = `resolved_at - started_at`, computed on read.

### Pruner

Runs at startup, then hourly:

- Deletes `check_results` with `ts < now - retention_days`.
- Deletes resolved `incidents` with `resolved_at < now - incident_retention_days` (their alerts go by cascade).
- Deletes `test` alerts older than the same cutoff.
- Runs `PRAGMA optimize`. No VACUUM.

### Uptime and latency queries

- 24 h uptime = `SUM(ok)/COUNT(*)` over `check_results` with `ts >= now - 24h`. No rows gives `null`, shown as a dash.
- The status list shows the last latency and the 24 h average latency.

## Consequences

- A worst-case flapping target (fail, fail, fail, ok, repeat) creates one incident per cycle. Users tune it with `success_threshold`. Tests cover it.
- Raising defaults can invalidate existing targets, hence the up-front validation.

## Amendments applied

- **A1:** `timeout_s` strictly less than the effective interval.
- **A4:** `State` includes `OpenIncident`; reminder base is `LastReminderAt ?? state_changed_at`; reminder bookkeeping in the same transaction.
- **A12:** Reload cancels and waits; stale results dropped; counters reset and incident closed (`edited`) on address, type or params change.
- **A19:** validate (not clamp) effective config on settings, target and import writes.

## References

- Research: [analogs.md](../research/analogs.md) (defaults table)
- Related: [ADR-0002](0002-storage.md), [ADR-0006](0006-notification-routing.md), [ADR-0013](0013-layout-testing.md)
