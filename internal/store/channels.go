package store

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"healthcheck/internal/model"
)

const channelCols = "id, name, type, config, is_default, enabled, created_at, updated_at"

func queryChannels(ctx context.Context, q Querier, query string, args ...any) ([]model.Channel, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Channel
	for rows.Next() {
		var c model.Channel
		var cfg string
		var def, en int
		var ca, ua int64
		if err := rows.Scan(&c.ID, &c.Name, &c.Type, &cfg, &def, &en, &ca, &ua); err != nil {
			return nil, err
		}
		c.Config, _ = model.UnmarshalConfig(cfg)
		c.IsDefault, c.Enabled = def != 0, en != 0
		c.CreatedAt, c.UpdatedAt = time.UnixMilli(ca).UTC(), time.UnixMilli(ua).UTC()
		out = append(out, c)
	}
	return out, rows.Err()
}

func oneChannel(cs []model.Channel, err error) (model.Channel, error) {
	if err != nil {
		return model.Channel{}, err
	}
	if len(cs) == 0 {
		return model.Channel{}, ErrNotFound
	}
	return cs[0], nil
}

// ListChannels returns all channels ordered by name (secrets unmasked).
func ListChannels(ctx context.Context, q Querier) ([]model.Channel, error) {
	return queryChannels(ctx, q, "SELECT "+channelCols+" FROM channels ORDER BY name")
}

// GetChannel loads a channel by id.
func GetChannel(ctx context.Context, q Querier, id int64) (model.Channel, error) {
	return oneChannel(queryChannels(ctx, q, "SELECT "+channelCols+" FROM channels WHERE id = ?", id))
}

// FindChannel resolves a ref: a numeric id or a name.
func FindChannel(ctx context.Context, q Querier, ref string) (model.Channel, error) {
	if model.IsID(ref) {
		id, _ := strconv.ParseInt(ref, 10, 64)
		return GetChannel(ctx, q, id)
	}
	return oneChannel(queryChannels(ctx, q, "SELECT "+channelCols+" FROM channels WHERE name = ?", ref))
}

// CreateChannel inserts c, setting ID and timestamps.
func CreateChannel(ctx context.Context, q Querier, c *model.Channel) error {
	cfg, _ := json.Marshal(c.Config)
	now := time.Now().UTC().Truncate(time.Millisecond)
	res, err := q.ExecContext(ctx, `INSERT INTO channels (name, type, config, is_default, enabled, created_at, updated_at)
		VALUES (?,?,?,?,?,?,?)`, c.Name, c.Type, string(cfg), b2i(c.IsDefault), b2i(c.Enabled), now.UnixMilli(), now.UnixMilli())
	if err != nil {
		return dupErr(err)
	}
	c.ID, _ = res.LastInsertId()
	c.CreatedAt, c.UpdatedAt = now, now
	return nil
}

// UpdateChannel writes all columns of c.
func UpdateChannel(ctx context.Context, q Querier, c *model.Channel) error {
	cfg, _ := json.Marshal(c.Config)
	now := time.Now().UTC().Truncate(time.Millisecond)
	err := affected(q.ExecContext(ctx, `UPDATE channels SET name=?, type=?, config=?, is_default=?, enabled=?, updated_at=? WHERE id=?`,
		c.Name, c.Type, string(cfg), b2i(c.IsDefault), b2i(c.Enabled), now.UnixMilli(), c.ID))
	if err == nil {
		c.UpdatedAt = now
	}
	return err
}

// DeleteChannel removes a channel; its links and alerts cascade.
func DeleteChannel(ctx context.Context, q Querier, id int64) error {
	return affected(q.ExecContext(ctx, "DELETE FROM channels WHERE id = ?", id))
}

// RouteChannels implements D6 routing: the target's explicit enabled channels
// if it has any links, otherwise every enabled default channel.
func RouteChannels(ctx context.Context, q Querier, targetID int64) ([]model.Channel, error) {
	var n int
	if err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM target_channels WHERE target_id = ?", targetID).Scan(&n); err != nil {
		return nil, err
	}
	if n > 0 {
		return queryChannels(ctx, q, `SELECT c.id, c.name, c.type, c.config, c.is_default, c.enabled, c.created_at, c.updated_at FROM channels c
			JOIN target_channels tc ON tc.channel_id = c.id WHERE tc.target_id = ? AND c.enabled = 1 ORDER BY c.id`, targetID)
	}
	return queryChannels(ctx, q, "SELECT "+channelCols+" FROM channels WHERE is_default = 1 AND enabled = 1 ORDER BY id")
}
