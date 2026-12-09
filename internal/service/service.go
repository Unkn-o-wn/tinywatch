// Package service holds every use case of health_check (D13 "app.Service"):
// target, channel and settings CRUD with validation, check-now, test
// notifications, status, incidents, export/import and seeding. The REST API,
// the web UI and the server wiring (internal/app) all call it, so UI, API and
// CLI behave the same. It is a separate package from internal/app only to
// avoid an import cycle (app wires api and web, which both need the service);
// internal/app re-exports it as app.Service.
package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"healthcheck/internal/check"
	"healthcheck/internal/model"
	"healthcheck/internal/monitor"
	"healthcheck/internal/notify"
	"healthcheck/internal/store"
)

// Service implements the use cases on top of the store and the scheduler.
type Service struct {
	DB    *store.DB
	Sched *monitor.Scheduler // nil: changes are not pushed to a scheduler
	Log   *slog.Logger
	HTTP  *http.Client // provider client for test notifications
	Clock func() time.Time
	// Check runs a probe for "check now"; default check.Run.
	Check   func(ctx context.Context, t model.Target, timeout time.Duration) model.Result
	Version string
	Started time.Time
}

// New returns a service with production defaults. sched may be nil.
func New(db *store.DB, sched *monitor.Scheduler, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{DB: db, Sched: sched, Log: log, HTTP: notify.NewHTTPClient(), Clock: time.Now,
		Check: check.Run, Version: "dev", Started: time.Now()}
}

// ProblemsError is the A19 rejection: a change would make existing targets
// invalid. The API renders it as 400 {"error":Msg,"targets":[...]}.
type ProblemsError struct {
	Msg     string
	Targets []model.TargetProblem
}

func (e *ProblemsError) Error() string {
	parts := make([]string, len(e.Targets))
	for i, p := range e.Targets {
		parts[i] = p.Name + ": " + p.Error
	}
	return e.Msg + ": " + strings.Join(parts, "; ")
}

// SendError wraps a failed test notification (API 502).
type SendError struct{ Err error }

func (e *SendError) Error() string { return e.Err.Error() }
func (e *SendError) Unwrap() error { return e.Err }

// TargetView is a target with its resolved effective configuration.
type TargetView struct {
	model.Target
	Effective model.Effective `json:"effective"`
}

func (s *Service) now() time.Time { return s.Clock().UTC() }

func (s *Service) reload(id int64) {
	if s.Sched == nil {
		return
	}
	if err := s.Sched.Reload(id); err != nil {
		s.Log.Error("scheduler reload", "target_id", id, "error", err)
	}
}

func (s *Service) reloadAll() {
	if s.Sched == nil {
		return
	}
	if err := s.Sched.ReloadAll(); err != nil {
		s.Log.Error("scheduler reload all", "error", err)
	}
}

func notFound(kind, ref string, err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%s %q: %w", kind, ref, store.ErrNotFound)
	}
	return err
}

func dup(kind, name string, err error) error {
	if errors.Is(err, store.ErrDuplicate) {
		return fmt.Errorf("%s %q: %w", kind, name, store.ErrDuplicate)
	}
	return err
}

// ---- Targets ----

// view masks params.headers (secrets, D10) and adds the effective config.
func (s *Service) view(t model.Target, set model.Settings) TargetView {
	return TargetView{Target: t.Masked(), Effective: t.Effective(set)}
}

// ListTargets returns every target with its effective config.
func (s *Service) ListTargets(ctx context.Context) ([]TargetView, error) {
	set, err := store.GetSettings(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	ts, err := store.ListTargets(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	out := make([]TargetView, 0, len(ts))
	for _, t := range ts {
		out = append(out, s.view(t, set))
	}
	return out, nil
}

// GetTarget resolves a ref (id or name).
func (s *Service) GetTarget(ctx context.Context, ref string) (TargetView, error) {
	t, err := store.FindTarget(ctx, s.DB, ref)
	if err != nil {
		return TargetView{}, notFound("target", ref, err)
	}
	set, err := store.GetSettings(ctx, s.DB)
	if err != nil {
		return TargetView{}, err
	}
	return s.view(t, set), nil
}

// NewTarget returns the defaults for a target being created (type http, enabled).
func NewTarget() model.Target {
	return model.Target{Type: model.TypeHTTP, Enabled: true, Channels: []string{}}
}

func normalizeTarget(t *model.Target) {
	t.Name = strings.TrimSpace(t.Name)
	t.Address = strings.TrimSpace(t.Address)
	t.Type = strings.ToLower(strings.TrimSpace(t.Type))
	if t.Type == "" {
		t.Type = model.TypeHTTP
	}
	if t.Channels == nil {
		t.Channels = []string{}
	}
}

func resolveChannels(ctx context.Context, q store.Querier, refs []string) ([]int64, error) {
	ids := make([]int64, 0, len(refs))
	for _, ref := range refs {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			continue
		}
		c, err := store.FindChannel(ctx, q, ref)
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.ValidationError(fmt.Sprintf("unknown channel %q", ref))
		}
		if err != nil {
			return nil, err
		}
		ids = append(ids, c.ID)
	}
	return ids, nil
}

// paramsEqual compares the probe-relevant params with defaults filled in, so
// a UI form that sends path "/health" equals an API target without a path.
func paramsEqual(typ string, a, b model.Params) bool {
	x, _ := json.Marshal(a.Normalized(typ))
	y, _ := json.Marshal(b.Normalized(typ))
	return string(x) == string(y)
}

// saveTarget writes t inside tx. prev is nil for a new target. On update it
// applies D5/A12: disabling closes the open incident (disabled) and resets the
// state; changing address, type or params does the same with reason edited.
func saveTarget(ctx context.Context, tx *sql.Tx, prev, t *model.Target, now time.Time) error {
	ids, err := resolveChannels(ctx, tx, t.Channels)
	if err != nil {
		return err
	}
	if prev == nil {
		if err := store.CreateTarget(ctx, tx, t); err != nil {
			return dup("target", t.Name, err)
		}
	} else {
		if err := store.UpdateTarget(ctx, tx, t); err != nil {
			return dup("target", t.Name, err)
		}
		switch {
		case prev.Enabled && !t.Enabled:
			err = store.ResetTarget(ctx, tx, t.ID, now, model.CloseDisabled)
		case prev.Address != t.Address || prev.Type != t.Type || !paramsEqual(t.Type, prev.Params, t.Params):
			err = store.ResetTarget(ctx, tx, t.ID, now, model.CloseEdited)
		}
		if err != nil {
			return err
		}
	}
	return store.SetTargetChannels(ctx, tx, t.ID, ids)
}

// CreateTarget validates and stores a new target. t.Channels holds channel
// refs (names or ids); empty means the default channels.
func (s *Service) CreateTarget(ctx context.Context, t model.Target) (TargetView, error) {
	normalizeTarget(&t)
	t.Params.Headers = model.MergeHeaders(nil, t.Params.Headers)
	set, err := store.GetSettings(ctx, s.DB)
	if err != nil {
		return TargetView{}, err
	}
	if err := model.ValidateTarget(t, set); err != nil {
		return TargetView{}, err
	}
	t.ID = 0
	err = s.DB.Tx(ctx, func(tx *sql.Tx) error { return saveTarget(ctx, tx, nil, &t, s.now()) })
	if err != nil {
		return TargetView{}, err
	}
	s.reload(t.ID)
	return s.GetTarget(ctx, strconv.FormatInt(t.ID, 10))
}

func cloneTarget(t model.Target) model.Target {
	var c model.Target
	b, _ := json.Marshal(t)
	_ = json.Unmarshal(b, &c)
	c.ID, c.CreatedAt, c.UpdatedAt = t.ID, t.CreatedAt, t.UpdatedAt
	return c
}

// UpdateTarget loads the target, lets apply modify a deep copy (partial JSON
// patch or a full form), validates and stores it, then reloads its goroutine.
// A "********" header value keeps the stored value (D10).
func (s *Service) UpdateTarget(ctx context.Context, ref string, apply func(*model.Target) error) (TargetView, error) {
	prev, err := store.FindTarget(ctx, s.DB, ref)
	if err != nil {
		return TargetView{}, notFound("target", ref, err)
	}
	t := cloneTarget(prev)
	if err := apply(&t); err != nil {
		return TargetView{}, err
	}
	t.Params.Headers = model.MergeHeaders(prev.Params.Headers, t.Params.Headers)
	t.ID, t.CreatedAt, t.UpdatedAt = prev.ID, prev.CreatedAt, prev.UpdatedAt
	normalizeTarget(&t)
	set, err := store.GetSettings(ctx, s.DB)
	if err != nil {
		return TargetView{}, err
	}
	if err := model.ValidateTarget(t, set); err != nil {
		return TargetView{}, err
	}
	if err := s.DB.Tx(ctx, func(tx *sql.Tx) error { return saveTarget(ctx, tx, &prev, &t, s.now()) }); err != nil {
		return TargetView{}, err
	}
	s.reload(t.ID)
	return s.GetTarget(ctx, strconv.FormatInt(t.ID, 10))
}

// SetTargetEnabled enables or disables (pauses) a target.
func (s *Service) SetTargetEnabled(ctx context.Context, ref string, enabled bool) (TargetView, error) {
	return s.UpdateTarget(ctx, ref, func(t *model.Target) error { t.Enabled = enabled; return nil })
}

// DeleteTarget removes a target and its history.
func (s *Service) DeleteTarget(ctx context.Context, ref string) error {
	t, err := store.FindTarget(ctx, s.DB, ref)
	if err != nil {
		return notFound("target", ref, err)
	}
	if err := s.DB.Tx(ctx, func(tx *sql.Tx) error { return store.DeleteTarget(ctx, tx, t.ID) }); err != nil {
		return err
	}
	s.reload(t.ID)
	return nil
}

// CheckNow probes the target once with its effective timeout. The result is
// not stored and does not affect the state (D13).
func (s *Service) CheckNow(ctx context.Context, ref string) (model.Result, error) {
	t, err := store.FindTarget(ctx, s.DB, ref)
	if err != nil {
		return model.Result{}, notFound("target", ref, err)
	}
	set, err := store.GetSettings(ctx, s.DB)
	if err != nil {
		return model.Result{}, err
	}
	timeout := time.Duration(t.Effective(set).TimeoutS) * time.Second
	return s.Check(ctx, t, timeout), nil
}

// TargetStatus returns the status row of one target.
func (s *Service) TargetStatus(ctx context.Context, ref string) (model.TargetStatus, error) {
	t, err := store.FindTarget(ctx, s.DB, ref)
	if err != nil {
		return model.TargetStatus{}, notFound("target", ref, err)
	}
	st, err := store.TargetStatusOf(ctx, s.DB, t, s.now())
	st.Target = st.Target.Masked()
	return st, err
}

// Results returns recent results of a target, newest first (limit 1..1000, default 100).
func (s *Service) Results(ctx context.Context, ref string, limit int) ([]model.Result, error) {
	t, err := store.FindTarget(ctx, s.DB, ref)
	if err != nil {
		return nil, notFound("target", ref, err)
	}
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 1000)
	rs, err := store.RecentResults(ctx, s.DB, t.ID, limit)
	if rs == nil {
		rs = []model.Result{}
	}
	return rs, err
}

// Status lists every target with state, 24h uptime/latency and open incident.
func (s *Service) Status(ctx context.Context) ([]model.TargetStatus, error) {
	st, err := store.ListStatus(ctx, s.DB, s.now())
	for i := range st {
		st[i].Target = st[i].Target.Masked()
	}
	return st, err
}

// IncidentQuery filters Incidents.
type IncidentQuery struct {
	Target   string // ref; "" = all
	OpenOnly bool
	Limit    int // default 50, max 1000
}

// Incidents lists incidents (open first, newest first) with their alerts.
func (s *Service) Incidents(ctx context.Context, q IncidentQuery) ([]model.Incident, error) {
	f := store.IncidentFilter{OpenOnly: q.OpenOnly, Limit: min(q.Limit, 1000)}
	if q.Target != "" {
		t, err := store.FindTarget(ctx, s.DB, q.Target)
		if err != nil {
			return nil, notFound("target", q.Target, err)
		}
		f.TargetID = t.ID
	}
	return store.ListIncidents(ctx, s.DB, f)
}

// ---- Channels ----

// NewChannel returns the defaults for a channel being created (enabled, not default).
func NewChannel() model.Channel { return model.Channel{Enabled: true, Config: model.ChannelConfig{}} }

// ListChannels returns every channel with secrets masked.
func (s *Service) ListChannels(ctx context.Context) ([]model.Channel, error) {
	cs, err := store.ListChannels(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	out := make([]model.Channel, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.Masked())
	}
	return out, nil
}

// GetChannel resolves a ref; secrets are masked.
func (s *Service) GetChannel(ctx context.Context, ref string) (model.Channel, error) {
	c, err := store.FindChannel(ctx, s.DB, ref)
	if err != nil {
		return model.Channel{}, notFound("channel", ref, err)
	}
	return c.Masked(), nil
}

func normalizeChannel(c *model.Channel) {
	c.Name = strings.TrimSpace(c.Name)
	c.Type = strings.ToLower(strings.TrimSpace(c.Type))
	if c.Config == nil {
		c.Config = model.ChannelConfig{}
	}
}

func validateChannel(c model.Channel) error {
	err := model.ValidateChannel(c)
	if err != nil && model.IsValidation(err) && !strings.HasPrefix(err.Error(), "channel ") && !strings.HasPrefix(err.Error(), "invalid name") {
		return model.ValidationError(fmt.Sprintf("channel %q: %s", c.Name, err.Error()))
	}
	return err
}

// CreateChannel validates and stores a new channel. A "********" secret counts
// as empty (N4).
func (s *Service) CreateChannel(ctx context.Context, c model.Channel) (model.Channel, error) {
	normalizeChannel(&c)
	c.Config = model.MergeSecrets(nil, c.Config)
	if err := validateChannel(c); err != nil {
		return model.Channel{}, err
	}
	c.ID = 0
	if err := s.DB.Tx(ctx, func(tx *sql.Tx) error { return dup("channel", c.Name, store.CreateChannel(ctx, tx, &c)) }); err != nil {
		return model.Channel{}, err
	}
	return s.GetChannel(ctx, strconv.FormatInt(c.ID, 10))
}

// UpdateChannel loads the channel, lets apply modify a copy whose Config is the
// masked stored config, merges secrets per D10 against the stored config
// (absent or "********" keeps, "" clears) and stores it. When the type,
// provider or a destination field (api_base, host, port, url) changes,
// secrets are not carried over and must be entered again.
func (s *Service) UpdateChannel(ctx context.Context, ref string, apply func(*model.Channel) error) (model.Channel, error) {
	prev, err := store.FindChannel(ctx, s.DB, ref)
	if err != nil {
		return model.Channel{}, notFound("channel", ref, err)
	}
	c := prev.Masked()
	if err := apply(&c); err != nil {
		return model.Channel{}, err
	}
	c.ID, c.CreatedAt, c.UpdatedAt = prev.ID, prev.CreatedAt, prev.UpdatedAt
	normalizeChannel(&c)
	base := prev.Config
	if c.Type != prev.Type || c.Provider() != prev.Provider() {
		base = nil
	}
	c.Config = model.MergeSecrets(base, c.Config)
	if err := validateChannel(c); err != nil {
		return model.Channel{}, err
	}
	if err := s.DB.Tx(ctx, func(tx *sql.Tx) error { return dup("channel", c.Name, store.UpdateChannel(ctx, tx, &c)) }); err != nil {
		return model.Channel{}, err
	}
	return s.GetChannel(ctx, strconv.FormatInt(c.ID, 10))
}

// DeleteChannel removes a channel (its target links and alerts cascade).
func (s *Service) DeleteChannel(ctx context.Context, ref string) error {
	c, err := store.FindChannel(ctx, s.DB, ref)
	if err != nil {
		return notFound("channel", ref, err)
	}
	return s.DB.Tx(ctx, func(tx *sql.Tx) error { return store.DeleteChannel(ctx, tx, c.ID) })
}

// TestChannel sends a test notification synchronously (D6). A delivery
// failure is returned as *SendError.
func (s *Service) TestChannel(ctx context.Context, ref string) error {
	c, err := store.FindChannel(ctx, s.DB, ref)
	if err != nil {
		return notFound("channel", ref, err)
	}
	set, err := store.GetSettings(ctx, s.DB)
	if err != nil {
		return err
	}
	if err := notify.SendTest(ctx, s.DB, c, set, s.HTTP, s.Log, s.now()); err != nil {
		return &SendError{Err: err}
	}
	return nil
}

// ---- Settings ----

// GetSettings returns the current settings.
func (s *Service) GetSettings(ctx context.Context) (model.Settings, error) {
	return store.GetSettings(ctx, s.DB)
}

// UpdateSettings applies key=value pairs (A19: validate, never clamp). If the
// new settings would make any target's effective config invalid it returns
// *ProblemsError and writes nothing. Then every target is reloaded.
func (s *Service) UpdateSettings(ctx context.Context, kv map[string]string) (model.Settings, error) {
	set, err := store.GetSettings(ctx, s.DB)
	if err != nil {
		return set, err
	}
	if err := applyKV(&set, kv); err != nil {
		return set, err
	}
	err = s.DB.Tx(ctx, func(tx *sql.Tx) error {
		ts, err := store.ListTargets(ctx, tx)
		if err != nil {
			return err
		}
		if p := model.EffectiveProblems(ts, set); len(p) > 0 {
			return &ProblemsError{Msg: "settings would make targets invalid", Targets: p}
		}
		return store.SaveSettings(ctx, tx, set)
	})
	if err != nil {
		return set, err
	}
	s.reloadAll()
	return set, nil
}

func applyKV(set *model.Settings, kv map[string]string) error {
	for _, k := range slices.Sorted(maps.Keys(kv)) { // sorted: deterministic errors
		if err := set.Set(k, strings.TrimSpace(kv[k])); err != nil {
			return err
		}
	}
	return set.Validate()
}

// ---- Health ----

// HealthInfo is the GET /health body.
type HealthInfo struct {
	Status  string `json:"status"`
	Version string `json:"version"`
	DB      string `json:"db"`
	Targets int    `json:"targets"`
	UptimeS int64  `json:"uptime_s"`
}

// Health reports service self-health; OK is false when the DB is unusable.
func (s *Service) Health(ctx context.Context) (HealthInfo, bool) {
	h := HealthInfo{Status: "ok", Version: s.Version, DB: "ok", UptimeS: int64(time.Since(s.Started).Seconds())}
	n, err := store.CountTargets(ctx, s.DB)
	if err == nil {
		err = s.DB.Ping(ctx)
	}
	if err != nil {
		h.Status, h.DB = "error", "error"
		return h, false
	}
	h.Targets = n
	return h, true
}
