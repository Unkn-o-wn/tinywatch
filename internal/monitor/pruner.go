package monitor

import (
	"context"
	"log/slog"
	"time"

	"healthcheck/internal/store"
)

// Pruner applies retention at startup and then every Interval (default 1h).
type Pruner struct {
	DB       *store.DB
	Log      *slog.Logger
	Clock    func() time.Time
	Interval time.Duration
}

// NewPruner returns a pruner with production defaults.
func NewPruner(db *store.DB, log *slog.Logger) *Pruner {
	if log == nil {
		log = slog.Default()
	}
	return &Pruner{DB: db, Log: log, Clock: time.Now, Interval: time.Hour}
}

// Run prunes immediately and then periodically until ctx is cancelled.
func (p *Pruner) Run(ctx context.Context) {
	t := time.NewTicker(p.Interval)
	defer t.Stop()
	for {
		if err := p.Once(ctx); err != nil && ctx.Err() == nil {
			p.Log.Error("prune", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Once runs a single prune pass with the current settings.
func (p *Pruner) Once(ctx context.Context) error {
	s, err := store.GetSettings(ctx, p.DB)
	if err != nil {
		return err
	}
	st, err := store.Prune(ctx, p.DB, p.Clock(), s)
	if err == nil && st != (store.PruneStats{}) {
		p.Log.Info("pruned old data", "results", st.Results, "incidents", st.Incidents, "test_alerts", st.TestAlerts)
	}
	return err
}
