package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"time"

	"healthcheck/internal/model"
)

const targetCols = `id, name, type, address, params, interval_s, timeout_s, failure_threshold,
 success_threshold, reminder_m, enabled, created_at, updated_at`

func scanTarget(sc interface{ Scan(...any) error }) (model.Target, error) {
	var t model.Target
	var params string
	var iv, to, ft, st, rm sql.NullInt64
	var en int
	var ca, ua int64
	if err := sc.Scan(&t.ID, &t.Name, &t.Type, &t.Address, &params, &iv, &to, &ft, &st, &rm, &en, &ca, &ua); err != nil {
		return t, err
	}
	_ = json.Unmarshal([]byte(params), &t.Params)
	t.IntervalS, t.TimeoutS, t.FailureThreshold, t.SuccessThreshold, t.ReminderM = intPtr(iv), intPtr(to), intPtr(ft), intPtr(st), intPtr(rm)
	t.Enabled = en != 0
	t.CreatedAt, t.UpdatedAt = time.UnixMilli(ca).UTC(), time.UnixMilli(ua).UTC()
	t.Channels = []string{}
	return t, nil
}

func queryTargets(ctx context.Context, q Querier, where string, args ...any) ([]model.Target, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+targetCols+" FROM targets "+where, args...)
	if err != nil {
		return nil, err
	}
	var out []model.Target
	for rows.Next() {
		t, err := scanTarget(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Attach channel names after the target rows are closed.
	links, err := q.QueryContext(ctx, `SELECT tc.target_id, c.name FROM target_channels tc
		JOIN channels c ON c.id = tc.channel_id ORDER BY c.name`)
	if err != nil {
		return nil, err
	}
	names := map[int64][]string{}
	for links.Next() {
		var id int64
		var n string
		if err := links.Scan(&id, &n); err != nil {
			links.Close()
			return nil, err
		}
		names[id] = append(names[id], n)
	}
	links.Close()
	for i := range out {
		if n := names[out[i].ID]; n != nil {
			out[i].Channels = n
		}
	}
	return out, links.Err()
}

// ListTargets returns all targets ordered by name, with channel names.
func ListTargets(ctx context.Context, q Querier) ([]model.Target, error) {
	return queryTargets(ctx, q, "ORDER BY name")
}

// GetTarget loads a target by id.
func GetTarget(ctx context.Context, q Querier, id int64) (model.Target, error) {
	ts, err := queryTargets(ctx, q, "WHERE id = ?", id)
	if err != nil {
		return model.Target{}, err
	}
	if len(ts) == 0 {
		return model.Target{}, ErrNotFound
	}
	return ts[0], nil
}

// FindTarget resolves a ref: a numeric id or a name.
func FindTarget(ctx context.Context, q Querier, ref string) (model.Target, error) {
	if model.IsID(ref) {
		id, _ := strconv.ParseInt(ref, 10, 64)
		return GetTarget(ctx, q, id)
	}
	ts, err := queryTargets(ctx, q, "WHERE name = ?", ref)
	if err != nil {
		return model.Target{}, err
	}
	if len(ts) == 0 {
		return model.Target{}, ErrNotFound
	}
	return ts[0], nil
}

// CreateTarget inserts t (setting ID and timestamps) and its unknown state row.
// Channel links are not touched; use SetTargetChannels.
func CreateTarget(ctx context.Context, q Querier, t *model.Target) error {
	params, _ := json.Marshal(t.Params)
	now := time.Now().UTC().Truncate(time.Millisecond)
	res, err := q.ExecContext(ctx, `INSERT INTO targets (name, type, address, params, interval_s, timeout_s,
		failure_threshold, success_threshold, reminder_m, enabled, created_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		t.Name, t.Type, t.Address, string(params), nullInt(t.IntervalS), nullInt(t.TimeoutS),
		nullInt(t.FailureThreshold), nullInt(t.SuccessThreshold), nullInt(t.ReminderM), b2i(t.Enabled),
		now.UnixMilli(), now.UnixMilli())
	if err != nil {
		return dupErr(err)
	}
	t.ID, _ = res.LastInsertId()
	t.CreatedAt, t.UpdatedAt = now, now
	_, err = q.ExecContext(ctx, "INSERT INTO target_state (target_id) VALUES (?)", t.ID)
	return err
}

// UpdateTarget writes all columns of t and bumps updated_at (A12 uses it to
// drop stale results).
func UpdateTarget(ctx context.Context, q Querier, t *model.Target) error {
	params, _ := json.Marshal(t.Params)
	now := time.Now().UTC().Truncate(time.Millisecond)
	if !now.After(t.UpdatedAt) {
		now = t.UpdatedAt.Add(time.Millisecond)
	}
	err := affected(q.ExecContext(ctx, `UPDATE targets SET name=?, type=?, address=?, params=?, interval_s=?,
		timeout_s=?, failure_threshold=?, success_threshold=?, reminder_m=?, enabled=?, updated_at=? WHERE id=?`,
		t.Name, t.Type, t.Address, string(params), nullInt(t.IntervalS), nullInt(t.TimeoutS),
		nullInt(t.FailureThreshold), nullInt(t.SuccessThreshold), nullInt(t.ReminderM), b2i(t.Enabled),
		now.UnixMilli(), t.ID))
	if err == nil {
		t.UpdatedAt = now
	}
	return err
}

// DeleteTarget removes a target; results, incidents, alerts and links cascade.
func DeleteTarget(ctx context.Context, q Querier, id int64) error {
	return affected(q.ExecContext(ctx, "DELETE FROM targets WHERE id = ?", id))
}

// SetTargetChannels replaces the target's explicit channel list (empty = defaults).
func SetTargetChannels(ctx context.Context, q Querier, targetID int64, channelIDs []int64) error {
	if _, err := q.ExecContext(ctx, "DELETE FROM target_channels WHERE target_id = ?", targetID); err != nil {
		return err
	}
	for _, cid := range channelIDs {
		if _, err := q.ExecContext(ctx, "INSERT OR IGNORE INTO target_channels (target_id, channel_id) VALUES (?, ?)", targetID, cid); err != nil {
			return err
		}
	}
	return nil
}

// GetState loads a target's state row (unknown defaults when missing).
func GetState(ctx context.Context, q Querier, targetID int64) (model.TargetState, error) {
	s := model.TargetState{TargetID: targetID, State: model.StateUnknown}
	var ff, fs, lc, lat, sc sql.NullInt64
	var ok sql.NullInt64
	var le sql.NullString
	err := q.QueryRowContext(ctx, `SELECT state, consecutive_failures, consecutive_successes, first_failure_at,
		first_success_at, last_checked_at, last_ok, last_latency_ms, last_error, state_changed_at
		FROM target_state WHERE target_id = ?`, targetID).
		Scan(&s.State, &s.ConsecutiveFailures, &s.ConsecutiveSuccesses, &ff, &fs, &lc, &ok, &lat, &le, &sc)
	if err == sql.ErrNoRows {
		return s, nil
	}
	s.FirstFailureAt, s.FirstSuccessAt, s.LastCheckedAt, s.StateChangedAt = fromMS(ff), fromMS(fs), fromMS(lc), fromMS(sc)
	s.LastOK, s.LastLatencyMS, s.LastError = ok.Int64 != 0, lat.Int64, le.String
	return s, err
}

// SaveState upserts a target's state row.
func SaveState(ctx context.Context, q Querier, s model.TargetState) error {
	var lastOK any
	if !s.LastCheckedAt.IsZero() {
		lastOK = b2i(s.LastOK)
	}
	_, err := q.ExecContext(ctx, `INSERT INTO target_state (target_id, state, consecutive_failures, consecutive_successes,
		first_failure_at, first_success_at, last_checked_at, last_ok, last_latency_ms, last_error, state_changed_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(target_id) DO UPDATE SET state=excluded.state, consecutive_failures=excluded.consecutive_failures,
		consecutive_successes=excluded.consecutive_successes, first_failure_at=excluded.first_failure_at,
		first_success_at=excluded.first_success_at, last_checked_at=excluded.last_checked_at, last_ok=excluded.last_ok,
		last_latency_ms=excluded.last_latency_ms, last_error=excluded.last_error, state_changed_at=excluded.state_changed_at`,
		s.TargetID, s.State, s.ConsecutiveFailures, s.ConsecutiveSuccesses, ms(s.FirstFailureAt), ms(s.FirstSuccessAt),
		ms(s.LastCheckedAt), lastOK, s.LastLatencyMS, nullStr(s.LastError), ms(s.StateChangedAt))
	return err
}

// ResetTarget closes the target's open incident (if any) with reason
// (model.CloseDisabled or model.CloseEdited, no message is sent) and resets the
// state to unknown with zeroed counters. Use it when a target is disabled or
// its address/type/params change (D5, A12).
func ResetTarget(ctx context.Context, q Querier, targetID int64, now time.Time, reason string) error {
	if _, err := q.ExecContext(ctx, `UPDATE incidents SET resolved_at=?, close_reason=? WHERE target_id=? AND resolved_at IS NULL`,
		now.UnixMilli(), reason, targetID); err != nil {
		return err
	}
	return SaveState(ctx, q, model.TargetState{TargetID: targetID, State: model.StateUnknown, StateChangedAt: now})
}

// ListStatus returns every target with its state, 24h uptime/latency and open incident.
func ListStatus(ctx context.Context, q Querier, now time.Time) ([]model.TargetStatus, error) {
	ts, err := ListTargets(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make([]model.TargetStatus, 0, len(ts))
	for _, t := range ts {
		st, err := TargetStatusOf(ctx, q, t, now)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

// TargetStatusOf builds the status row of one target.
func TargetStatusOf(ctx context.Context, q Querier, t model.Target, now time.Time) (model.TargetStatus, error) {
	st := model.TargetStatus{Target: t}
	var err error
	if st.State, err = GetState(ctx, q, t.ID); err != nil {
		return st, err
	}
	if st.Uptime24h, st.AvgLatency24hMS, err = Uptime24h(ctx, q, t.ID, now); err != nil {
		return st, err
	}
	st.OpenIncident, err = GetOpenIncident(ctx, q, t.ID)
	return st, err
}
