# ADR-0002: Storage

**Status:** Accepted (2026-12-09)

## Context

The tool stores targets, channels, check results, incidents and an alert outbox. It needs indexed history queries (24 h uptime, incident history), atomic multi-row updates (state change plus alerts) and a static binary with no external service. Uptime Kuma uses SQLite. `modernc.org/sqlite` is pure Go, supports cross-compile, and writes about 1.1-5x slower than mattn, which is irrelevant below 100 writes per second. mattn needs CGO and gcc.

## Options considered

| Option | Pros | Cons |
|---|---|---|
| **(a) SQLite via modernc (pure Go)** | Static binary. Relational queries and indexes. Atomic transactions. One file to back up | Slower writes than mattn |
| (b) JSON/YAML files | No driver | No indexed history queries. Atomic updates must be built by hand |
| (c) Optional Postgres | Scales out | Second code path and external dependency; against the embedded constraint |
| (d) mattn/go-sqlite3 | Fastest | Needs CGO; breaks static cross-builds |

## Decision

Embedded SQLite through `modernc.org/sqlite`. One DB file.

### Connection

- DSN: `file:<HC_DB>?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)`
- `db.SetMaxOpenConns(1)`. One serialized connection is enough at this scale and rules out `SQLITE_BUSY`.
- Default `HC_DB`: `./data/hc.db` on bare metal, `/data/hc.db` in Docker.
- On startup the directory is created with mode `0700` and the file with mode `0600`.

### Connection discipline (single-connection safety)

- Store functions take a `querier` interface (`ExecContext`, `QueryContext`, `QueryRowContext`) satisfied by both `*sql.DB` and `*sql.Tx`.
- Rows are fully read and closed before the next statement runs, so one connection cannot deadlock itself.
- No network I/O happens inside a transaction. A check runs first, then a short transaction records it, and the dispatcher sends later.

### Migrations

- Ordered SQL strings embedded in `internal/store/migrations.go`.
- Schema version lives in `PRAGMA user_version`. Migrations run in a transaction at startup.

### Timestamps

All timestamps are `INTEGER` Unix milliseconds in UTC.

### Schema (migration 1)

```sql
CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);

CREATE TABLE targets (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  type TEXT NOT NULL CHECK (type IN ('http','tcp','icmp','tls')),
  address TEXT NOT NULL,
  params TEXT NOT NULL DEFAULT '{}',          -- JSON, type-specific (ADR-0004)
  interval_s INTEGER, timeout_s INTEGER,      -- NULL = inherit global setting
  failure_threshold INTEGER, success_threshold INTEGER, reminder_m INTEGER,
  enabled INTEGER NOT NULL DEFAULT 1,
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);

CREATE TABLE target_state (
  target_id INTEGER PRIMARY KEY REFERENCES targets(id) ON DELETE CASCADE,
  state TEXT NOT NULL DEFAULT 'unknown' CHECK (state IN ('unknown','up','down')),
  consecutive_failures INTEGER NOT NULL DEFAULT 0,
  consecutive_successes INTEGER NOT NULL DEFAULT 0,
  first_failure_at INTEGER,         -- start of current failure streak
  first_success_at INTEGER,         -- start of current success streak
  last_checked_at INTEGER, last_ok INTEGER, last_latency_ms INTEGER, last_error TEXT,
  state_changed_at INTEGER
);

CREATE TABLE channels (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  type TEXT NOT NULL CHECK (type IN ('telegram','email','viber','sms','webhook','log')),
  config TEXT NOT NULL DEFAULT '{}',          -- JSON incl. secrets (plaintext, ADR-0010)
  is_default INTEGER NOT NULL DEFAULT 0,
  enabled INTEGER NOT NULL DEFAULT 1,
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);

CREATE TABLE target_channels (
  target_id INTEGER NOT NULL REFERENCES targets(id) ON DELETE CASCADE,
  channel_id INTEGER NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
  PRIMARY KEY (target_id, channel_id)
);

CREATE TABLE check_results (
  id INTEGER PRIMARY KEY,
  target_id INTEGER NOT NULL REFERENCES targets(id) ON DELETE CASCADE,
  ts INTEGER NOT NULL, ok INTEGER NOT NULL, latency_ms INTEGER,
  status_code INTEGER, error TEXT
);
CREATE INDEX idx_results_target_ts ON check_results(target_id, ts);
CREATE INDEX idx_results_ts ON check_results(ts);

CREATE TABLE incidents (
  id INTEGER PRIMARY KEY,
  target_id INTEGER NOT NULL REFERENCES targets(id) ON DELETE CASCADE,
  started_at INTEGER NOT NULL, resolved_at INTEGER,
  cause TEXT NOT NULL,
  close_reason TEXT CHECK (close_reason IN ('recovered','disabled','edited')),
  last_reminder_at INTEGER, reminder_count INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX idx_incidents_target ON incidents(target_id, started_at);
CREATE INDEX idx_incidents_open ON incidents(resolved_at);

CREATE TABLE alerts (
  id INTEGER PRIMARY KEY,
  incident_id INTEGER REFERENCES incidents(id) ON DELETE CASCADE,  -- NULL for TEST
  channel_id INTEGER NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
  kind TEXT NOT NULL CHECK (kind IN ('down','recovered','reminder','test')),
  status TEXT NOT NULL CHECK (status IN ('pending','sent','failed')),
  subject TEXT NOT NULL, body TEXT NOT NULL, sms_body TEXT NOT NULL,
  attempts INTEGER NOT NULL DEFAULT 0, next_attempt_at INTEGER NOT NULL,
  last_error TEXT, created_at INTEGER NOT NULL, sent_at INTEGER
);
CREATE INDEX idx_alerts_pending ON alerts(status, next_attempt_at);
```

### Writes

Each check runs one transaction. It inserts the result, updates `target_state`, opens or closes the incident if needed, and enqueues alerts (ADR-0006). The state change and its alerts are therefore atomic.

## Consequences

- Backup is a file copy. Docs state `sqlite3 hc.db ".backup x"`, or stop the container and copy the file.
- Secrets are stored in this file, so its permissions matter (ADR-0010).
- Single connection plus the querier discipline above prevents in-process deadlocks.

## Amendments applied

- **A11:** store functions take a querier; rows are read and closed before the next statement; no network I/O inside a transaction.

## References

- Research: [analogs.md](../research/analogs.md) (Uptime Kuma storage)
- Related: [ADR-0005](0005-defaults-state-machine.md) (pruning), [ADR-0006](0006-notification-routing.md) (outbox)
