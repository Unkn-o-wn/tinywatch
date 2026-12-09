package monitor

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"healthcheck/internal/model"
	"healthcheck/internal/store"
)

var bg = context.Background()

func ip(n int) *int { return &n }

func testDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "hc.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func alertKinds(t *testing.T, db *store.DB) map[string]int {
	t.Helper()
	rows, err := db.Query("SELECT kind, COUNT(*) FROM alerts GROUP BY kind")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		rows.Scan(&k, &n)
		out[k] = n
	}
	return out
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// End-to-end-ish: real scheduler at millisecond scale against an httptest
// server toggled down and up.
func TestSchedulerDownAndRecovery(t *testing.T) {
	db := testDB(t)
	var healthy atomic.Bool
	healthy.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" || !healthy.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, `{"status":"UP"}`)
	}))
	defer srv.Close()

	ch := model.Channel{Name: "console", Type: model.ChannelLog, IsDefault: true, Enabled: true, Config: model.ChannelConfig{}}
	store.CreateChannel(bg, db, &ch)
	tg := model.Target{Name: "demo", Type: model.TypeHTTP, Address: srv.URL, Enabled: true,
		IntervalS: ip(30), TimeoutS: ip(25), FailureThreshold: ip(2), SuccessThreshold: ip(1),
		Params: model.Params{JSONPath: "status", JSONValue: "UP"}}
	if err := store.CreateTarget(bg, db, &tg); err != nil {
		t.Fatal(err)
	}

	s := NewScheduler(db, quietLog())
	s.Unit = time.Millisecond
	s.Jitter = func(time.Duration) time.Duration { return 0 }
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()

	state := func() string { st, _ := store.GetState(bg, db, tg.ID); return st.State }
	waitFor(t, "up", func() bool { return state() == model.StateUp })
	if k := alertKinds(t, db); len(k) != 0 {
		t.Fatalf("unknown→up must be silent: %v", k)
	}

	healthy.Store(false)
	waitFor(t, "down", func() bool { return state() == model.StateDown })
	// Keep failing for several more intervals: still exactly one DOWN.
	before, _ := store.RecentResults(bg, db, tg.ID, 1000)
	waitFor(t, "more failures", func() bool { r, _ := store.RecentResults(bg, db, tg.ID, 1000); return len(r) >= len(before)+4 })

	healthy.Store(true)
	waitFor(t, "recovered", func() bool { return state() == model.StateUp })
	s.Stop()

	if k := alertKinds(t, db); k[model.KindDown] != 1 || k[model.KindRecovered] != 1 || len(k) != 2 {
		t.Fatalf("alerts %v", k)
	}
	ins, _ := store.ListIncidents(bg, db, store.IncidentFilter{})
	if len(ins) != 1 {
		t.Fatalf("incidents %d", len(ins))
	}
	in := ins[0]
	if in.Open() || in.CloseReason != model.CloseRecovered || in.Duration(time.Now()) <= 0 || in.Cause != "HTTP 503 Service Unavailable" {
		t.Fatalf("incident %+v", in)
	}
	if len(in.Alerts) != 2 || in.Alerts[0].Kind != model.KindDown || in.Alerts[1].Kind != model.KindRecovered ||
		in.Alerts[0].Status != model.AlertPending || in.Alerts[0].Body[:len("🔴 DOWN: demo")] != "🔴 DOWN: demo" {
		t.Fatalf("incident alerts %+v", in.Alerts)
	}
}

func TestSchedulerReloadAndDisable(t *testing.T) {
	db := testDB(t)
	var calls atomic.Int64
	tg := model.Target{Name: "a", Type: model.TypeTCP, Address: "x:1", Enabled: true, IntervalS: ip(20), TimeoutS: ip(10)}
	store.CreateTarget(bg, db, &tg)
	off := model.Target{Name: "off", Type: model.TypeTCP, Address: "x:1", Enabled: false}
	store.CreateTarget(bg, db, &off)

	s := NewScheduler(db, quietLog())
	s.Unit, s.Jitter = time.Millisecond, func(time.Duration) time.Duration { return 0 }
	s.Check = func(context.Context, model.Target, time.Duration) model.Result {
		calls.Add(1)
		return model.Result{TS: time.Now(), OK: true}
	}
	if err := s.Start(bg); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if r := s.Running(); len(r) != 1 || r[0] != tg.ID {
		t.Fatalf("running %v", r)
	}
	waitFor(t, "checks", func() bool { return calls.Load() >= 3 })

	tg, _ = store.GetTarget(bg, db, tg.ID)
	tg.Enabled = false
	store.UpdateTarget(bg, db, &tg)
	if err := s.Reload(tg.ID); err != nil {
		t.Fatal(err)
	}
	if r := s.Running(); len(r) != 0 {
		t.Fatalf("running after disable %v", r)
	}
	n := calls.Load()
	time.Sleep(60 * time.Millisecond)
	if calls.Load() != n {
		t.Fatal("disabled target still checked")
	}

	store.DeleteTarget(bg, db, tg.ID)
	if err := s.Reload(tg.ID); err != nil {
		t.Fatal(err)
	}
	off.Enabled = true
	store.UpdateTarget(bg, db, &off)
	if err := s.ReloadAll(); err != nil {
		t.Fatal(err)
	}
	if r := s.Running(); len(r) != 1 || r[0] != off.ID {
		t.Fatalf("running after ReloadAll %v", r)
	}
}

// Process with an injected clock: DOWN, reminder, RECOVERED, stale drop, routing.
func TestProcessLifecycle(t *testing.T) {
	db := testDB(t)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	s := NewScheduler(db, quietLog())
	s.Clock = func() time.Time { return now }

	def := model.Channel{Name: "def", Type: model.ChannelLog, IsDefault: true, Enabled: true, Config: model.ChannelConfig{}}
	store.CreateChannel(bg, db, &def)
	tg := model.Target{Name: "api", Type: model.TypeHTTP, Address: "http://api", Enabled: true}
	store.CreateTarget(bg, db, &tg)
	th := Thresholds{Failure: 2, Success: 1, Reminder: 5 * time.Minute}

	step := func(ok bool, cause string) {
		t.Helper()
		if err := s.Process(bg, tg, model.Result{TS: now, OK: ok, Error: cause, LatencyMS: 5}, th); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
	}
	start := now
	step(false, "timeout after 10s")
	step(false, "connection refused")
	if k := alertKinds(t, db); k[model.KindDown] != 1 {
		t.Fatalf("after 2 failures %v", k)
	}
	for range 5 {
		step(false, "connection refused")
	}
	// Down at t+1m; reminder due at t+6m.
	if k := alertKinds(t, db); k[model.KindReminder] != 1 {
		t.Fatalf("reminders %v", k)
	}
	open, _ := store.GetOpenIncident(bg, db, tg.ID)
	if open == nil || open.ReminderCount != 1 || !open.StartedAt.Equal(start) || open.Cause != "connection refused" {
		t.Fatalf("open incident %+v", open)
	}
	step(true, "")
	ins, _ := store.ListIncidents(bg, db, store.IncidentFilter{TargetID: tg.ID})
	if ins[0].Open() || ins[0].Duration(now) != 7*time.Minute {
		t.Fatalf("incident %+v", ins[0])
	}
	var rec model.Alert
	for _, a := range ins[0].Alerts {
		if a.Kind == model.KindRecovered {
			rec = a
		}
	}
	if rec.Subject != "[health_check] RECOVERED: api (down 7m)" {
		t.Fatalf("recovered alert %+v", rec)
	}

	// A12: a result for a stale target version is dropped.
	stale := tg
	tg.Address = "http://api2"
	store.UpdateTarget(bg, db, &tg)
	before, _ := store.RecentResults(bg, db, tg.ID, 100)
	s.Process(bg, stale, model.Result{TS: now, OK: false, Error: "x"}, th)
	after, _ := store.RecentResults(bg, db, tg.ID, 100)
	if len(after) != len(before) {
		t.Fatal("stale result was stored")
	}

	// Explicit channel list overrides defaults; no channels → warning only.
	other := model.Channel{Name: "other", Type: model.ChannelLog, Enabled: false, Config: model.ChannelConfig{}}
	store.CreateChannel(bg, db, &other)
	store.SetTargetChannels(bg, db, tg.ID, []int64{other.ID})
	total := func() (n int) { db.QueryRow("SELECT COUNT(*) FROM alerts").Scan(&n); return }
	n := total()
	step(false, "a")
	step(false, "b")
	if total() != n {
		t.Fatal("alerts enqueued for a target whose only channel is disabled")
	}
}

func TestPruner(t *testing.T) {
	db := testDB(t)
	tg := model.Target{Name: "a", Type: model.TypeTCP, Address: "x:1", Enabled: true}
	store.CreateTarget(bg, db, &tg)
	now := time.Now()
	r := model.Result{TargetID: tg.ID, TS: now.Add(-40 * 24 * time.Hour)}
	store.InsertResult(bg, db, &r)
	p := NewPruner(db, quietLog())
	p.Clock = func() time.Time { return now }
	if err := p.Once(bg); err != nil {
		t.Fatal(err)
	}
	if rs, _ := store.RecentResults(bg, db, tg.ID, 10); len(rs) != 0 {
		t.Fatal("old result not pruned")
	}
}

// N10: Shutdown stops scheduling but lets the in-flight check finish and be
// stored; when the budget ends first, the check is cancelled and dropped.
func TestSchedulerShutdownWaitsForInFlightCheck(t *testing.T) {
	for _, expired := range []bool{false, true} {
		db := testDB(t)
		tg := model.Target{Name: "a", Type: model.TypeTCP, Address: "x:1", Enabled: true, IntervalS: ip(20), TimeoutS: ip(10)}
		store.CreateTarget(bg, db, &tg)
		started, release := make(chan struct{}), make(chan struct{})
		var calls atomic.Int64
		var sawCancel atomic.Bool
		s := NewScheduler(db, quietLog())
		s.Unit, s.Jitter = time.Millisecond, func(time.Duration) time.Duration { return 0 }
		s.Check = func(ctx context.Context, _ model.Target, _ time.Duration) model.Result {
			if calls.Add(1) == 1 {
				close(started)
			}
			select {
			case <-release:
			case <-ctx.Done():
				sawCancel.Store(true)
			}
			return model.Result{TS: time.Now(), OK: true}
		}
		if err := s.Start(bg); err != nil {
			t.Fatal(err)
		}
		<-started
		sctx, cancel := context.WithCancel(bg)
		if expired {
			cancel()
		}
		done := make(chan struct{})
		go func() { s.Shutdown(sctx); close(done) }()
		if !expired {
			select {
			case <-done:
				t.Fatal("Shutdown returned before the in-flight check finished")
			case <-time.After(50 * time.Millisecond):
			}
			close(release)
		}
		<-done
		cancel()
		rs, _ := store.RecentResults(bg, db, tg.ID, 10)
		if expired != sawCancel.Load() || (expired && len(rs) != 0) || (!expired && len(rs) != 1) || calls.Load() != 1 {
			t.Fatalf("expired=%v: cancelled=%v results=%d calls=%d", expired, sawCancel.Load(), len(rs), calls.Load())
		}
		if r := s.Running(); len(r) != 0 {
			t.Fatalf("running after shutdown: %v", r)
		}
	}
}
