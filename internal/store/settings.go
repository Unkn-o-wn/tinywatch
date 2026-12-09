package store

import (
	"context"
	"strconv"
	"time"

	"healthcheck/internal/model"
)

const seededKey = "seeded_at"

// GetSettings returns stored settings overlaid on the defaults.
func GetSettings(ctx context.Context, q Querier) (model.Settings, error) {
	rows, err := q.QueryContext(ctx, "SELECT key, value FROM settings")
	if err != nil {
		return model.Settings{}, err
	}
	defer rows.Close()
	kv := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return model.Settings{}, err
		}
		kv[k] = v
	}
	return model.SettingsFromKV(kv), rows.Err()
}

// SaveSettings writes every settings key. Validate before calling.
func SaveSettings(ctx context.Context, q Querier, s model.Settings) error {
	for k, v := range s.KV() {
		if err := setKey(ctx, q, k, v); err != nil {
			return err
		}
	}
	return nil
}

func setKey(ctx context.Context, q Querier, k, v string) error {
	_, err := q.ExecContext(ctx, "INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", k, v)
	return err
}

// SeededAt returns when the seed step first ran (A10); ok=false if never.
func SeededAt(ctx context.Context, q Querier) (t time.Time, ok bool, err error) {
	var v string
	err = q.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", seededKey).Scan(&v)
	if err != nil {
		return time.Time{}, false, notFoundOK(err)
	}
	n, _ := strconv.ParseInt(v, 10, 64)
	return time.UnixMilli(n).UTC(), true, nil
}

// SetSeededAt records the seed marker.
func SetSeededAt(ctx context.Context, q Querier, t time.Time) error {
	return setKey(ctx, q, seededKey, strconv.FormatInt(t.UnixMilli(), 10))
}

// IsEmpty reports whether there are no targets and no channels.
func IsEmpty(ctx context.Context, q Querier) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT (SELECT COUNT(*) FROM targets) + (SELECT COUNT(*) FROM channels)").Scan(&n)
	return n == 0, err
}

// CountTargets returns the number of targets (for /health).
func CountTargets(ctx context.Context, q Querier) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM targets").Scan(&n)
	return n, err
}

func notFoundOK(err error) error {
	if notFound(err) == ErrNotFound {
		return nil
	}
	return err
}
