package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"healthcheck/internal/model"
)

var ctx = context.Background()

func openTest(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "data", "hc.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func mkTarget(t *testing.T, db *DB, name string) model.Target {
	t.Helper()
	tg := model.Target{Name: name, Type: model.TypeHTTP, Address: "http://example.com", Enabled: true}
	if err := CreateTarget(ctx, db, &tg); err != nil {
		t.Fatal(err)
	}
	return tg
}

func mkChannel(t *testing.T, db *DB, name string, def bool) model.Channel {
	t.Helper()
	c := model.Channel{Name: name, Type: model.ChannelLog, Config: model.ChannelConfig{}, IsDefault: def, Enabled: true}
	if err := CreateChannel(ctx, db, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestOpenPermissionsAndMigrations(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	path := filepath.Join(dir, "hc.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil || v != len(migrations) {
		t.Fatalf("user_version = %d, %v", v, err)
	}
	var fk int
	db.QueryRow("PRAGMA foreign_keys").Scan(&fk)
	if fk != 1 {
		t.Fatal("foreign_keys not enabled")
	}
	db.Close()
	if st, _ := os.Stat(dir); st.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", st.Mode().Perm())
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v", st.Mode().Perm())
	}
	// Reopen: migrations are idempotent.
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
}

func TestTargetCRUD(t *testing.T) {
	db := openTest(t)
	five := 5
	p := ""
	tg := model.Target{Name: "api", Type: model.TypeHTTP, Address: "https://x", TimeoutS: &five, Enabled: true,
		Params: model.Params{Path: &p, Keyword: "ok", Headers: map[string]string{"A": "b"}}}
	if err := CreateTarget(ctx, db, &tg); err != nil {
		t.Fatal(err)
	}
	dup := model.Target{Name: "api", Type: model.TypeTCP, Address: "x:1"}
	if err := CreateTarget(ctx, db, &dup); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("want ErrDuplicate, got %v", err)
	}
	got, err := FindTarget(ctx, db, "api")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != tg.ID || *got.TimeoutS != 5 || got.IntervalS != nil || got.Params.HTTPPath() != "" || got.Params.Headers["A"] != "b" || !got.Enabled {
		t.Fatalf("round trip mismatch: %+v", got)
	}
	if byID, _ := FindTarget(ctx, db, "1"); byID.Name != "api" {
		t.Fatal("find by id failed")
	}
	ch := mkChannel(t, db, "ops", false)
	if err := SetTargetChannels(ctx, db, tg.ID, []int64{ch.ID}); err != nil {
		t.Fatal(err)
	}
	got.Address, got.TimeoutS = "https://y", nil
	before := got.UpdatedAt
	if err := UpdateTarget(ctx, db, &got); err != nil {
		t.Fatal(err)
	}
	got2, _ := GetTarget(ctx, db, tg.ID)
	if got2.Address != "https://y" || got2.TimeoutS != nil || len(got2.Channels) != 1 || got2.Channels[0] != "ops" || !got2.UpdatedAt.After(before) {
		t.Fatalf("update mismatch: %+v", got2)
	}
	if err := DeleteTarget(ctx, db, tg.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := GetTarget(ctx, db, tg.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if err := DeleteTarget(ctx, db, tg.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound on second delete, got %v", err)
	}
}

func TestCascadeDelete(t *testing.T) {
	db := openTest(t)
	tg := mkTarget(t, db, "a")
	ch := mkChannel(t, db, "c", true)
	now := time.Now()
	r := model.Result{TargetID: tg.ID, TS: now, OK: true}
	InsertResult(ctx, db, &r)
	inc, _ := OpenIncident(ctx, db, tg.ID, now, "boom")
	a := model.Alert{IncidentID: inc, ChannelID: ch.ID, Kind: model.KindDown, Subject: "s", Body: "b", SMSBody: "m"}
	if err := InsertAlert(ctx, db, &a, now); err != nil {
		t.Fatal(err)
	}
	if err := DeleteTarget(ctx, db, tg.ID); err != nil {
		t.Fatal(err)
	}
	for _, tbl := range []string{"check_results", "incidents", "alerts", "target_state"} {
		var n int
		db.QueryRow("SELECT COUNT(*) FROM " + tbl).Scan(&n)
		if n != 0 {
			t.Fatalf("%s not cascaded: %d rows", tbl, n)
		}
	}
}

func TestChannelsAndRouting(t *testing.T) {
	db := openTest(t)
	c := model.Channel{Name: "tg", Type: model.ChannelTelegram, Config: model.ChannelConfig{"bot_token": "123:abc", "chat_id": "42"}, Enabled: true, IsDefault: true}
	if err := CreateChannel(ctx, db, &c); err != nil {
		t.Fatal(err)
	}
	if err := CreateChannel(ctx, db, &model.Channel{Name: "tg", Type: model.ChannelLog}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("want dup, got %v", err)
	}
	got, err := FindChannel(ctx, db, "tg")
	if err != nil || got.Config.Str("bot_token") != "123:abc" || !got.IsDefault {
		t.Fatalf("got %+v %v", got, err)
	}
	mkChannel(t, db, "def-off", true)
	off, _ := FindChannel(ctx, db, "def-off")
	off.Enabled = false
	if err := UpdateChannel(ctx, db, &off); err != nil {
		t.Fatal(err)
	}
	explicit := mkChannel(t, db, "explicit", false)
	tg := mkTarget(t, db, "t1")

	rc, _ := RouteChannels(ctx, db, tg.ID)
	if len(rc) != 1 || rc[0].Name != "tg" {
		t.Fatalf("default routing: %+v", rc)
	}
	SetTargetChannels(ctx, db, tg.ID, []int64{explicit.ID, off.ID})
	rc, _ = RouteChannels(ctx, db, tg.ID)
	if len(rc) != 1 || rc[0].Name != "explicit" {
		t.Fatalf("explicit routing: %+v", rc)
	}
	if err := DeleteChannel(ctx, db, explicit.ID); err != nil {
		t.Fatal(err)
	}
	all, _ := ListChannels(ctx, db)
	if len(all) != 2 {
		t.Fatalf("list: %d", len(all))
	}
}

func TestSettingsAndSeed(t *testing.T) {
	db := openTest(t)
	s, err := GetSettings(ctx, db)
	if err != nil || s != model.DefaultSettings() {
		t.Fatalf("defaults: %+v %v", s, err)
	}
	s.DefaultIntervalS, s.InstanceName = 30, "prod"
	if err := SaveSettings(ctx, db, s); err != nil {
		t.Fatal(err)
	}
	if got, _ := GetSettings(ctx, db); got != s {
		t.Fatalf("got %+v", got)
	}
	if _, ok, err := SeededAt(ctx, db); ok || err != nil {
		t.Fatalf("seeded before set: %v %v", ok, err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	SetSeededAt(ctx, db, now)
	if at, ok, _ := SeededAt(ctx, db); !ok || !at.Equal(now) {
		t.Fatalf("seeded_at = %v %v", at, ok)
	}
	if empty, _ := IsEmpty(ctx, db); !empty {
		t.Fatal("expected empty")
	}
	mkTarget(t, db, "x")
	if empty, _ := IsEmpty(ctx, db); empty {
		t.Fatal("expected non-empty")
	}
}

func TestStateAndUptime(t *testing.T) {
	db := openTest(t)
	tg := mkTarget(t, db, "a")
	st, err := GetState(ctx, db, tg.ID)
	if err != nil || st.State != model.StateUnknown {
		t.Fatalf("%+v %v", st, err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	st.State, st.ConsecutiveFailures, st.FirstFailureAt, st.LastCheckedAt, st.LastError = model.StateDown, 3, now, now, "x"
	if err := SaveState(ctx, db, st); err != nil {
		t.Fatal(err)
	}
	got, _ := GetState(ctx, db, tg.ID)
	if got.State != model.StateDown || !got.FirstFailureAt.Equal(now) || got.LastError != "x" || !got.FirstSuccessAt.IsZero() {
		t.Fatalf("got %+v", got)
	}

	if u, l, _ := Uptime24h(ctx, db, tg.ID, now); u != nil || l != nil {
		t.Fatal("expected nil uptime with no data")
	}
	for i, ok := range []bool{true, true, true, false} {
		r := model.Result{TargetID: tg.ID, TS: now.Add(-time.Duration(i) * time.Minute), OK: ok, LatencyMS: int64(10 * (i + 1))}
		InsertResult(ctx, db, &r)
	}
	old := model.Result{TargetID: tg.ID, TS: now.Add(-25 * time.Hour), OK: false}
	InsertResult(ctx, db, &old)
	u, l, err := Uptime24h(ctx, db, tg.ID, now)
	if err != nil || *u != 75 || *l != 20 {
		t.Fatalf("uptime %v latency %v err %v", *u, *l, err)
	}
	rs, _ := RecentResults(ctx, db, tg.ID, 2)
	if len(rs) != 2 || !rs[0].TS.Equal(now) {
		t.Fatalf("recent: %+v", rs)
	}

	inc, _ := OpenIncident(ctx, db, tg.ID, now, "HTTP 503")
	sl, err := ListStatus(ctx, db, now)
	if err != nil || len(sl) != 1 || sl[0].OpenIncident == nil || sl[0].OpenIncident.ID != inc || *sl[0].Uptime24h != 75 {
		t.Fatalf("status: %+v %v", sl, err)
	}

	if err := ResetTarget(ctx, db, tg.ID, now, model.CloseDisabled); err != nil {
		t.Fatal(err)
	}
	got, _ = GetState(ctx, db, tg.ID)
	if got.State != model.StateUnknown || got.ConsecutiveFailures != 0 {
		t.Fatalf("reset state %+v", got)
	}
	in, _ := GetIncident(ctx, db, inc)
	if in.Open() || in.CloseReason != model.CloseDisabled {
		t.Fatalf("reset incident %+v", in)
	}
}

func TestIncidentsAndAlerts(t *testing.T) {
	db := openTest(t)
	tg := mkTarget(t, db, "a")
	c1 := mkChannel(t, db, "c1", true)
	c2 := mkChannel(t, db, "c2", true)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	id, _ := OpenIncident(ctx, db, tg.ID, t0, "timeout after 10s")
	if open, _ := GetOpenIncident(ctx, db, tg.ID); open == nil || open.ID != id || open.TargetName != "a" {
		t.Fatalf("open incident %+v", open)
	}
	MarkReminder(ctx, db, id, t0.Add(time.Minute))
	add := func(ch int64, kind string) model.Alert {
		a := model.Alert{IncidentID: id, ChannelID: ch, Kind: kind, Subject: kind, Body: kind, SMSBody: kind}
		if err := InsertAlert(ctx, db, &a, t0); err != nil {
			t.Fatal(err)
		}
		return a
	}
	down1, down2 := add(c1.ID, model.KindDown), add(c2.ID, model.KindDown)
	rec1 := add(c1.ID, model.KindRecovered)

	// A3: only the oldest pending alert per channel is eligible.
	p, _ := PendingAlerts(ctx, db, t0, 50)
	if len(p) != 2 || p[0].ID != down1.ID || p[1].ID != down2.ID || p[0].TargetName != "a" || p[0].ChannelName != "c1" {
		t.Fatalf("pending %+v", p)
	}
	// Retry scheduled in the future still blocks RECOVERED on the same channel.
	MarkAlertRetry(ctx, db, down1.ID, 1, t0.Add(10*time.Second), "HTTP 500")
	p, _ = PendingAlerts(ctx, db, t0, 50)
	if len(p) != 1 || p[0].ID != down2.ID {
		t.Fatalf("pending after retry %+v", p)
	}
	MarkAlertSent(ctx, db, down1.ID, 2, t0)
	MarkAlertFailed(ctx, db, down2.ID, 1, "HTTP 401")
	p, _ = PendingAlerts(ctx, db, t0, 50)
	if len(p) != 1 || p[0].ID != rec1.ID {
		t.Fatalf("pending after sent %+v", p)
	}

	ResolveIncident(ctx, db, id, t0.Add(5*time.Minute), model.CloseRecovered)
	ins, err := ListIncidents(ctx, db, IncidentFilter{})
	if err != nil || len(ins) != 1 {
		t.Fatal(err)
	}
	in := ins[0]
	if in.Duration(time.Now()) != 5*time.Minute || in.ReminderCount != 1 || len(in.Alerts) != 3 || in.Alerts[0].Status != model.AlertSent || in.Alerts[1].LastError != "HTTP 401" {
		t.Fatalf("incident %+v", in)
	}
	if open, _ := ListIncidents(ctx, db, IncidentFilter{OpenOnly: true}); len(open) != 0 {
		t.Fatal("expected no open incidents")
	}

	n, _ := ExpireAlerts(ctx, db, t0.Add(time.Hour+time.Second))
	if n != 1 {
		t.Fatalf("expired %d", n)
	}
	a, _ := GetAlert(ctx, db, rec1.ID)
	if a.Status != model.AlertFailed || a.LastError != "expired" {
		t.Fatalf("expired alert %+v", a)
	}
}

func TestPrune(t *testing.T) {
	db := openTest(t)
	tg := mkTarget(t, db, "a")
	ch := mkChannel(t, db, "c", true)
	now := time.Now().UTC()
	s := model.DefaultSettings()
	day := 24 * time.Hour
	for _, age := range []time.Duration{31 * day, 29 * day} {
		r := model.Result{TargetID: tg.ID, TS: now.Add(-age), OK: true}
		InsertResult(ctx, db, &r)
	}
	oldInc, _ := OpenIncident(ctx, db, tg.ID, now.Add(-200*day), "x")
	ResolveIncident(ctx, db, oldInc, now.Add(-190*day), model.CloseRecovered)
	InsertAlert(ctx, db, &model.Alert{IncidentID: oldInc, ChannelID: ch.ID, Kind: model.KindDown}, now.Add(-200*day))
	OpenIncident(ctx, db, tg.ID, now.Add(-300*day), "still open")
	InsertAlert(ctx, db, &model.Alert{ChannelID: ch.ID, Kind: model.KindTest, Status: model.AlertSent}, now.Add(-181*day))
	InsertAlert(ctx, db, &model.Alert{ChannelID: ch.ID, Kind: model.KindTest, Status: model.AlertSent}, now)

	st, err := Prune(ctx, db, now, s)
	if err != nil {
		t.Fatal(err)
	}
	if st != (PruneStats{Results: 1, Incidents: 1, TestAlerts: 1}) {
		t.Fatalf("stats %+v", st)
	}
	var n int
	db.QueryRow("SELECT COUNT(*) FROM alerts").Scan(&n)
	if n != 1 {
		t.Fatalf("alerts left %d", n)
	}
}

func TestTxRollback(t *testing.T) {
	db := openTest(t)
	boom := errors.New("boom")
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		tg := model.Target{Name: "a", Type: model.TypeTCP, Address: "x:1"}
		if err := CreateTarget(ctx, tx, &tg); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if ts, _ := ListTargets(ctx, db); len(ts) != 0 {
		t.Fatal("rollback failed")
	}
}

// A panicking fn must not leak the single connection inside an open transaction.
func TestTxPanicReleasesConnection(t *testing.T) {
	db := openTest(t)
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic")
			}
		}()
		_ = db.Tx(ctx, func(tx *sql.Tx) error {
			tg := model.Target{Name: "a", Type: model.TypeTCP, Address: "x:1"}
			if err := CreateTarget(ctx, tx, &tg); err != nil {
				return err
			}
			panic("boom")
		})
	}()
	tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := db.Ping(tctx); err != nil {
		t.Fatalf("DB unusable after panic: %v", err)
	}
	if ts, err := ListTargets(tctx, db); err != nil || len(ts) != 0 {
		t.Fatalf("targets %v %v", ts, err)
	}
}
