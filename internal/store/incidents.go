package store

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"healthcheck/internal/model"
)

const incidentCols = `i.id, i.target_id, t.name, i.started_at, i.resolved_at, i.cause, i.close_reason,
 i.last_reminder_at, i.reminder_count`

func queryIncidents(ctx context.Context, q Querier, where string, args ...any) ([]model.Incident, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+incidentCols+" FROM incidents i JOIN targets t ON t.id = i.target_id "+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Incident{}
	for rows.Next() {
		var in model.Incident
		var started int64
		var resolved, lastRem sql.NullInt64
		var reason sql.NullString
		if err := rows.Scan(&in.ID, &in.TargetID, &in.TargetName, &started, &resolved, &in.Cause, &reason, &lastRem, &in.ReminderCount); err != nil {
			return nil, err
		}
		in.StartedAt, in.ResolvedAt, in.LastReminderAt = time.UnixMilli(started).UTC(), fromMS(resolved), fromMS(lastRem)
		in.CloseReason = reason.String
		out = append(out, in)
	}
	return out, rows.Err()
}

// OpenIncident inserts a new open incident and returns its id.
func OpenIncident(ctx context.Context, q Querier, targetID int64, startedAt time.Time, cause string) (int64, error) {
	res, err := q.ExecContext(ctx, "INSERT INTO incidents (target_id, started_at, cause) VALUES (?,?,?)",
		targetID, startedAt.UnixMilli(), cause)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ResolveIncident closes an incident with a reason (recovered, disabled, edited).
func ResolveIncident(ctx context.Context, q Querier, id int64, resolvedAt time.Time, reason string) error {
	return affected(q.ExecContext(ctx, "UPDATE incidents SET resolved_at=?, close_reason=? WHERE id=? AND resolved_at IS NULL",
		resolvedAt.UnixMilli(), reason, id))
}

// MarkReminder records a reminder: last_reminder_at=at, reminder_count+=1 (A4).
func MarkReminder(ctx context.Context, q Querier, id int64, at time.Time) error {
	return affected(q.ExecContext(ctx, "UPDATE incidents SET last_reminder_at=?, reminder_count=reminder_count+1 WHERE id=?",
		at.UnixMilli(), id))
}

// GetOpenIncident returns the target's open incident, or nil.
func GetOpenIncident(ctx context.Context, q Querier, targetID int64) (*model.Incident, error) {
	ins, err := queryIncidents(ctx, q, "WHERE i.target_id = ? AND i.resolved_at IS NULL ORDER BY i.id DESC LIMIT 1", targetID)
	if err != nil || len(ins) == 0 {
		return nil, err
	}
	return &ins[0], nil
}

// GetIncident loads one incident with its alerts.
func GetIncident(ctx context.Context, q Querier, id int64) (model.Incident, error) {
	ins, err := queryIncidents(ctx, q, "WHERE i.id = ?", id)
	if err != nil {
		return model.Incident{}, err
	}
	if len(ins) == 0 {
		return model.Incident{}, ErrNotFound
	}
	if err := attachAlerts(ctx, q, ins); err != nil {
		return model.Incident{}, err
	}
	return ins[0], nil
}

// IncidentFilter selects incidents for ListIncidents.
type IncidentFilter struct {
	TargetID int64 // 0 = all targets
	OpenOnly bool
	Limit    int // <=0 means 50
}

// ListIncidents returns incidents (open ones first, then newest) with their alerts.
func ListIncidents(ctx context.Context, q Querier, f IncidentFilter) ([]model.Incident, error) {
	var conds []string
	var args []any
	if f.TargetID != 0 {
		conds, args = append(conds, "i.target_id = ?"), append(args, f.TargetID)
	}
	if f.OpenOnly {
		conds = append(conds, "i.resolved_at IS NULL")
	}
	where := ""
	if len(conds) > 0 {
		where = "WHERE " + strings.Join(conds, " AND ")
	}
	if f.Limit <= 0 {
		f.Limit = 50
	}
	ins, err := queryIncidents(ctx, q, where+" ORDER BY (i.resolved_at IS NULL) DESC, i.started_at DESC, i.id DESC LIMIT ?", append(args, f.Limit)...)
	if err != nil {
		return nil, err
	}
	return ins, attachAlerts(ctx, q, ins)
}

func attachAlerts(ctx context.Context, q Querier, ins []model.Incident) error {
	if len(ins) == 0 {
		return nil
	}
	idx := map[int64]int{}
	ph := make([]string, len(ins))
	args := make([]any, len(ins))
	for i, in := range ins {
		idx[in.ID], ph[i], args[i] = i, "?", in.ID
	}
	alerts, err := queryAlerts(ctx, q, "WHERE a.incident_id IN ("+strings.Join(ph, ",")+") ORDER BY a.id", args...)
	if err != nil {
		return err
	}
	for _, a := range alerts {
		i := idx[a.IncidentID]
		ins[i].Alerts = append(ins[i].Alerts, a)
	}
	return nil
}
