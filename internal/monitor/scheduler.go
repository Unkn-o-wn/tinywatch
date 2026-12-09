package monitor

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"math/rand/v2"
	"sort"
	"sync"
	"time"

	"healthcheck/internal/check"
	"healthcheck/internal/model"
	"healthcheck/internal/notify"
	"healthcheck/internal/store"
)

// MaxConcurrentChecks bounds checks running at once (D5).
const MaxConcurrentChecks = 32

// Scheduler runs one goroutine per enabled target.
type Scheduler struct {
	DB    *store.DB
	Log   *slog.Logger
	Clock func() time.Time
	// Unit scales interval_s/timeout_s (and reminder minutes ×60); default
	// time.Second. Tests use time.Millisecond.
	Unit time.Duration
	// Check performs a probe; default check.Run.
	Check func(ctx context.Context, t model.Target, timeout time.Duration) model.Result
	// Jitter returns the first-check delay in [0, max); default random.
	Jitter func(max time.Duration) time.Duration

	sem  chan struct{}
	mu   sync.Mutex
	ctx  context.Context
	runs map[int64]*run
}

type run struct {
	cancel context.CancelFunc // stops scheduling further checks
	abort  context.CancelFunc // cancels the in-flight check
	done   chan struct{}
}

// NewScheduler returns a scheduler with production defaults.
func NewScheduler(db *store.DB, log *slog.Logger) *Scheduler {
	if log == nil {
		log = slog.Default()
	}
	return &Scheduler{
		DB: db, Log: log, Clock: time.Now, Unit: time.Second, Check: check.Run,
		Jitter: func(max time.Duration) time.Duration {
			if max <= 0 {
				return 0
			}
			return rand.N(max)
		},
	}
}

// Start launches goroutines for all enabled targets. They stop when ctx is
// cancelled or Stop is called.
func (s *Scheduler) Start(ctx context.Context) error {
	s.mu.Lock()
	s.ctx, s.runs, s.sem = ctx, map[int64]*run{}, make(chan struct{}, MaxConcurrentChecks)
	s.mu.Unlock()
	return s.ReloadAll()
}

// Reload restarts the goroutine of one target after a change (A12): it
// cancels and waits for the old one, then starts a new one if the target
// still exists and is enabled.
func (s *Scheduler) Reload(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx == nil {
		return nil
	}
	s.stopLocked(id)
	t, err := store.GetTarget(s.ctx, s.DB, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	s.startLocked(t)
	return nil
}

// ReloadAll restarts every target goroutine (after settings changes or import).
func (s *Scheduler) ReloadAll() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx == nil {
		return nil
	}
	for id := range s.runs {
		s.stopLocked(id)
	}
	ts, err := store.ListTargets(s.ctx, s.DB)
	if err != nil {
		return err
	}
	for _, t := range ts {
		s.startLocked(t)
	}
	return nil
}

// Stop cancels every goroutine and its in-flight check and waits for them.
func (s *Scheduler) Stop() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.Shutdown(ctx)
}

// Shutdown stops scheduling new checks and waits for in-flight checks to
// finish and be stored (N10). Checks still running when ctx ends are
// cancelled and their results discarded.
func (s *Scheduler) Shutdown(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.runs {
		r.cancel()
	}
	for id, r := range s.runs {
		select {
		case <-r.done:
		case <-ctx.Done():
			r.abort()
			<-r.done
		}
		delete(s.runs, id)
	}
	s.ctx = nil
}

// Running returns the ids of targets with a running goroutine.
func (s *Scheduler) Running() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]int64, 0, len(s.runs))
	for id := range s.runs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func (s *Scheduler) stopLocked(id int64) {
	if r, ok := s.runs[id]; ok {
		r.cancel()
		r.abort()
		<-r.done
		delete(s.runs, id)
	}
}

func (s *Scheduler) startLocked(t model.Target) {
	if !t.Enabled || s.ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	checkCtx, abort := context.WithCancel(context.WithoutCancel(s.ctx))
	r := &run{cancel: cancel, abort: abort, done: make(chan struct{})}
	s.runs[t.ID] = r
	go s.loop(ctx, checkCtx, t, r.done)
}

// loop runs the checks of one target until ctx ends. Checks run under
// checkCtx, which only Reload or an expired Shutdown cancel, so a shutdown
// lets the in-flight check finish.
func (s *Scheduler) loop(ctx, checkCtx context.Context, t model.Target, done chan struct{}) {
	defer close(done)
	settings, err := store.GetSettings(ctx, s.DB)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Error("scheduler: load settings", "target", t.Name, "error", err)
		}
		return
	}
	eff := t.Effective(settings)
	interval := time.Duration(eff.IntervalS) * s.Unit
	timeout := time.Duration(eff.TimeoutS) * s.Unit
	th := Thresholds{Failure: eff.FailureThreshold, Success: eff.SuccessThreshold, Reminder: time.Duration(eff.ReminderM) * 60 * s.Unit}

	first := time.NewTimer(s.Jitter(min(interval, 10*time.Second)))
	defer first.Stop()
	select {
	case <-ctx.Done():
		return
	case <-first.C:
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		s.runOnce(ctx, checkCtx, t, timeout, th)
		if ctx.Err() != nil { // stopped during the check: no further check even if a tick is due
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s *Scheduler) runOnce(ctx, checkCtx context.Context, t model.Target, timeout time.Duration, th Thresholds) {
	select {
	case s.sem <- struct{}{}:
	case <-ctx.Done():
		return
	}
	if ctx.Err() != nil { // select picks randomly when both are ready
		<-s.sem
		return
	}
	res := s.Check(checkCtx, t, timeout)
	<-s.sem
	if checkCtx.Err() != nil {
		return // aborted mid-check: the result is meaningless
	}
	// The check finished: persist it even if a reload/shutdown starts now.
	if err := s.Process(context.WithoutCancel(checkCtx), t, res, th); err != nil {
		s.Log.Error("scheduler: process result", "target", t.Name, "error", err)
	}
}

// Process stores one result in a single transaction: insert the result,
// run the state machine, open/resolve incidents, record reminders and enqueue
// alerts (D2, D6). The result is dropped if the target was deleted, disabled
// or updated since t was loaded (A12).
func (s *Scheduler) Process(ctx context.Context, t model.Target, res model.Result, th Thresholds) error {
	return s.DB.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := store.GetTarget(ctx, tx, t.ID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if !cur.Enabled || !cur.UpdatedAt.Equal(t.UpdatedAt) {
			return nil
		}
		res.TargetID = t.ID
		if err := store.InsertResult(ctx, tx, &res); err != nil {
			return err
		}
		ts, err := store.GetState(ctx, tx, t.ID)
		if err != nil {
			return err
		}
		st := State{TargetState: ts}
		if open, err := store.GetOpenIncident(ctx, tx, t.ID); err != nil {
			return err
		} else if open != nil {
			st.Open = &Incident{ID: open.ID, StartedAt: open.StartedAt, Cause: open.Cause, LastReminderAt: open.LastReminderAt}
		}
		settings, err := store.GetSettings(ctx, tx)
		if err != nil {
			return err
		}
		now := s.Clock()
		next, events := Evaluate(st, th, res, now)
		for _, ev := range events {
			var m notify.Message
			var incID int64
			switch e := ev.(type) {
			case OpenIncident:
				if incID, err = store.OpenIncident(ctx, tx, t.ID, e.StartedAt, e.Cause); err != nil {
					return err
				}
				next.Open.ID = incID
				m = notify.Down(cur, e.Cause, e.StartedAt, settings)
			case ResolveIncident:
				if st.Open == nil {
					continue
				}
				incID = st.Open.ID
				if err := store.ResolveIncident(ctx, tx, incID, e.ResolvedAt, model.CloseRecovered); err != nil {
					return err
				}
				m = notify.Recovered(cur, st.Open.Cause, st.Open.StartedAt, e.ResolvedAt, settings)
			case Reminder:
				incID = next.Open.ID
				if err := store.MarkReminder(ctx, tx, incID, now); err != nil {
					return err
				}
				m = notify.Reminder(cur, res.Error, next.Open.StartedAt, now, settings)
			}
			if err := s.enqueue(ctx, tx, cur, incID, m, now); err != nil {
				return err
			}
		}
		next.TargetID = t.ID
		return store.SaveState(ctx, tx, next.TargetState)
	})
}

func (s *Scheduler) enqueue(ctx context.Context, tx *sql.Tx, t model.Target, incID int64, m notify.Message, now time.Time) error {
	chs, err := store.RouteChannels(ctx, tx, t.ID)
	if err != nil {
		return err
	}
	if len(chs) == 0 {
		s.Log.Warn(`no notification channels for target "` + t.Name + `"`)
		return nil
	}
	for _, ch := range chs {
		a := model.Alert{IncidentID: incID, ChannelID: ch.ID, Kind: m.Kind, Subject: m.Subject, Body: m.Body, SMSBody: m.SMSBody}
		if err := store.InsertAlert(ctx, tx, &a, now); err != nil {
			return err
		}
	}
	return nil
}
