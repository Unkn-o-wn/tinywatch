package store

import (
	"context"
	"time"

	"healthcheck/internal/model"
)

// PruneStats counts deleted rows.
type PruneStats struct {
	Results, Incidents, TestAlerts int64
}

// Prune applies retention (D5): old check results, resolved incidents (their
// alerts cascade) and old test alerts, then runs PRAGMA optimize.
func Prune(ctx context.Context, q Querier, now time.Time, s model.Settings) (PruneStats, error) {
	var st PruneStats
	resCut := now.Add(-time.Duration(s.RetentionDays) * 24 * time.Hour).UnixMilli()
	incCut := now.Add(-time.Duration(s.IncidentRetentionDays) * 24 * time.Hour).UnixMilli()
	steps := []struct {
		n   *int64
		sql string
		arg int64
	}{
		{&st.Results, "DELETE FROM check_results WHERE ts < ?", resCut},
		{&st.Incidents, "DELETE FROM incidents WHERE resolved_at IS NOT NULL AND resolved_at < ?", incCut},
		{&st.TestAlerts, "DELETE FROM alerts WHERE kind = 'test' AND created_at < ?", incCut},
	}
	for _, step := range steps {
		res, err := q.ExecContext(ctx, step.sql, step.arg)
		if err != nil {
			return st, err
		}
		*step.n, _ = res.RowsAffected()
	}
	_, err := q.ExecContext(ctx, "PRAGMA optimize")
	return st, err
}
