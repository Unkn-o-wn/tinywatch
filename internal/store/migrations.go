package store

// migrations are applied in order; PRAGMA user_version records how many ran.
var migrations = []string{
	`
CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);

CREATE TABLE targets (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  type TEXT NOT NULL CHECK (type IN ('http','tcp','icmp','tls')),
  address TEXT NOT NULL,
  params TEXT NOT NULL DEFAULT '{}',
  interval_s INTEGER, timeout_s INTEGER,
  failure_threshold INTEGER, success_threshold INTEGER, reminder_m INTEGER,
  enabled INTEGER NOT NULL DEFAULT 1,
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);

CREATE TABLE target_state (
  target_id INTEGER PRIMARY KEY REFERENCES targets(id) ON DELETE CASCADE,
  state TEXT NOT NULL DEFAULT 'unknown' CHECK (state IN ('unknown','up','down')),
  consecutive_failures INTEGER NOT NULL DEFAULT 0,
  consecutive_successes INTEGER NOT NULL DEFAULT 0,
  first_failure_at INTEGER,
  first_success_at INTEGER,
  last_checked_at INTEGER, last_ok INTEGER, last_latency_ms INTEGER, last_error TEXT,
  state_changed_at INTEGER
);

CREATE TABLE channels (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  type TEXT NOT NULL CHECK (type IN ('telegram','email','viber','sms','webhook','log')),
  config TEXT NOT NULL DEFAULT '{}',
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
  incident_id INTEGER REFERENCES incidents(id) ON DELETE CASCADE,
  channel_id INTEGER NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
  kind TEXT NOT NULL CHECK (kind IN ('down','recovered','reminder','test')),
  status TEXT NOT NULL CHECK (status IN ('pending','sent','failed')),
  subject TEXT NOT NULL, body TEXT NOT NULL, sms_body TEXT NOT NULL,
  attempts INTEGER NOT NULL DEFAULT 0, next_attempt_at INTEGER NOT NULL,
  last_error TEXT, created_at INTEGER NOT NULL, sent_at INTEGER
);
CREATE INDEX idx_alerts_pending ON alerts(status, next_attempt_at);
CREATE INDEX idx_alerts_incident ON alerts(incident_id);
`,
}
