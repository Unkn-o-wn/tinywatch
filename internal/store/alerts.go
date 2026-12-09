package store

import (
	"context"
	"database/sql"
	"time"

	"healthcheck/internal/model"
)

const alertCols = `a.id, a.incident_id, a.channel_id, COALESCE(c.name, ''), COALESCE(t.name, ''), a.kind, a.status,
 a.subject, a.body, a.sms_body, a.attempts, a.next_attempt_at, a.last_error, a.created_at, a.sent_at`

const alertFrom = ` FROM alerts a LEFT JOIN channels c ON c.id = a.channel_id
 LEFT JOIN incidents i ON i.id = a.incident_id LEFT JOIN targets t ON t.id = i.target_id `

func queryAlerts(ctx context.Context, q Querier, where string, args ...any) ([]model.Alert, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+alertCols+alertFrom+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Alert
	for rows.Next() {
		var a model.Alert
		var inc, sent sql.NullInt64
		var next, created int64
		var le sql.NullString
		if err := rows.Scan(&a.ID, &inc, &a.ChannelID, &a.ChannelName, &a.TargetName, &a.Kind, &a.Status,
			&a.Subject, &a.Body, &a.SMSBody, &a.Attempts, &next, &le, &created, &sent); err != nil {
			return nil, err
		}
		a.IncidentID, a.LastError = inc.Int64, le.String
		a.NextAttemptAt, a.CreatedAt, a.SentAt = time.UnixMilli(next).UTC(), time.UnixMilli(created).UTC(), fromMS(sent)
		out = append(out, a)
	}
	return out, rows.Err()
}

// InsertAlert stores an alert row (pending outbox entry or a recorded test)
// and sets a.ID. Zero NextAttemptAt/CreatedAt default to now.
func InsertAlert(ctx context.Context, q Querier, a *model.Alert, now time.Time) error {
	if a.CreatedAt.IsZero() {
		a.CreatedAt = now
	}
	if a.NextAttemptAt.IsZero() {
		a.NextAttemptAt = now
	}
	if a.Status == "" {
		a.Status = model.AlertPending
	}
	var inc any
	if a.IncidentID != 0 {
		inc = a.IncidentID
	}
	res, err := q.ExecContext(ctx, `INSERT INTO alerts (incident_id, channel_id, kind, status, subject, body, sms_body,
		attempts, next_attempt_at, last_error, created_at, sent_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		inc, a.ChannelID, a.Kind, a.Status, a.Subject, a.Body, a.SMSBody, a.Attempts, a.NextAttemptAt.UnixMilli(),
		nullStr(a.LastError), a.CreatedAt.UnixMilli(), ms(a.SentAt))
	if err != nil {
		return err
	}
	a.ID, _ = res.LastInsertId()
	return nil
}

// PendingAlerts selects due alerts with the A3 query: only the oldest pending
// alert per channel is eligible, so DOWN is always settled before RECOVERED.
func PendingAlerts(ctx context.Context, q Querier, now time.Time, limit int) ([]model.Alert, error) {
	return queryAlerts(ctx, q, `WHERE a.status = 'pending' AND a.next_attempt_at <= ?
		AND NOT EXISTS (SELECT 1 FROM alerts b WHERE b.channel_id = a.channel_id AND b.status = 'pending' AND b.id < a.id)
		ORDER BY a.id LIMIT ?`, now.UnixMilli(), limit)
}

// GetAlert loads one alert.
func GetAlert(ctx context.Context, q Querier, id int64) (model.Alert, error) {
	as, err := queryAlerts(ctx, q, "WHERE a.id = ?", id)
	if err != nil {
		return model.Alert{}, err
	}
	if len(as) == 0 {
		return model.Alert{}, ErrNotFound
	}
	return as[0], nil
}

// MarkAlertSent sets status=sent.
func MarkAlertSent(ctx context.Context, q Querier, id int64, attempts int, at time.Time) error {
	return affected(q.ExecContext(ctx, "UPDATE alerts SET status='sent', attempts=?, sent_at=?, last_error=NULL WHERE id=?",
		attempts, at.UnixMilli(), id))
}

// MarkAlertRetry keeps the alert pending until next.
func MarkAlertRetry(ctx context.Context, q Querier, id int64, attempts int, next time.Time, lastErr string) error {
	return affected(q.ExecContext(ctx, "UPDATE alerts SET attempts=?, next_attempt_at=?, last_error=? WHERE id=?",
		attempts, next.UnixMilli(), lastErr, id))
}

// MarkAlertFailed sets status=failed.
func MarkAlertFailed(ctx context.Context, q Querier, id int64, attempts int, lastErr string) error {
	return affected(q.ExecContext(ctx, "UPDATE alerts SET status='failed', attempts=?, last_error=? WHERE id=?",
		attempts, lastErr, id))
}

// ExpireAlerts marks pending alerts created before cutoff as failed ("expired")
// and returns how many were expired.
func ExpireAlerts(ctx context.Context, q Querier, cutoff time.Time) (int64, error) {
	res, err := q.ExecContext(ctx, "UPDATE alerts SET status='failed', last_error='expired' WHERE status='pending' AND created_at < ?",
		cutoff.UnixMilli())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
