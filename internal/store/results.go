package store

import (
	"context"
	"database/sql"
	"time"

	"healthcheck/internal/model"
)

// InsertResult stores one check result and sets r.ID.
func InsertResult(ctx context.Context, q Querier, r *model.Result) error {
	var code any
	if r.StatusCode != 0 {
		code = r.StatusCode
	}
	res, err := q.ExecContext(ctx, "INSERT INTO check_results (target_id, ts, ok, latency_ms, status_code, error) VALUES (?,?,?,?,?,?)",
		r.TargetID, r.TS.UnixMilli(), b2i(r.OK), r.LatencyMS, code, nullStr(r.Error))
	if err != nil {
		return err
	}
	r.ID, _ = res.LastInsertId()
	return nil
}

// RecentResults returns up to limit results of a target, newest first.
func RecentResults(ctx context.Context, q Querier, targetID int64, limit int) ([]model.Result, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, target_id, ts, ok, latency_ms, status_code, error FROM check_results
		WHERE target_id = ? ORDER BY ts DESC, id DESC LIMIT ?`, targetID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Result{}
	for rows.Next() {
		var r model.Result
		var ts int64
		var ok int
		var lat, code sql.NullInt64
		var e sql.NullString
		if err := rows.Scan(&r.ID, &r.TargetID, &ts, &ok, &lat, &code, &e); err != nil {
			return nil, err
		}
		r.TS, r.OK, r.LatencyMS, r.StatusCode, r.Error = time.UnixMilli(ts).UTC(), ok != 0, lat.Int64, int(code.Int64), e.String
		out = append(out, r)
	}
	return out, rows.Err()
}

// Uptime24h returns the percentage of OK checks in the last 24h and the
// average latency of OK checks; both nil when there is no data.
func Uptime24h(ctx context.Context, q Querier, targetID int64, now time.Time) (uptime, avgLatency *float64, err error) {
	var n int
	var okSum sql.NullInt64
	var avg sql.NullFloat64
	err = q.QueryRowContext(ctx, `SELECT COUNT(*), SUM(ok), AVG(CASE WHEN ok = 1 THEN latency_ms END)
		FROM check_results WHERE target_id = ? AND ts >= ?`, targetID, now.Add(-24*time.Hour).UnixMilli()).Scan(&n, &okSum, &avg)
	if err != nil || n == 0 {
		return nil, nil, err
	}
	u := float64(okSum.Int64) * 100 / float64(n)
	uptime = &u
	if avg.Valid {
		a := avg.Float64
		avgLatency = &a
	}
	return uptime, avgLatency, nil
}
