package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"healthcheck/internal/model"
	"healthcheck/internal/monitor"
	"healthcheck/internal/notify"
	"healthcheck/internal/service"
	"healthcheck/internal/store"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func ip(n int) *int { return &n }

// End to end through the service: real scheduler (interval units scaled to
// milliseconds), real dispatcher and log channel, a target toggled down and
// up. Exactly one DOWN and one RECOVERED notification are delivered.
func TestEndToEndDownRecovered(t *testing.T) {
	var healthy atomic.Bool
	healthy.Store(true)
	demo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" || !healthy.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, `{"status":"DOWN"}`)
			return
		}
		io.WriteString(w, `{"status":"UP"}`)
	}))
	defer demo.Close()

	var logs syncBuf
	log := slog.New(slog.NewTextHandler(&logs, nil))
	db, err := store.Open(filepath.Join(t.TempDir(), "hc.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sched := monitor.NewScheduler(db, log)
	sched.Unit = time.Millisecond
	sched.Jitter = func(time.Duration) time.Duration { return 0 }
	if err := sched.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer sched.Stop()
	disp := notify.NewDispatcher(db, nil, log)
	disp.Interval = 20 * time.Millisecond
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); disp.Run(ctx) }()
	defer wg.Wait()
	defer cancel()

	svc := NewService(db, sched, log)
	if _, err := svc.CreateChannel(ctx, model.Channel{Name: "console", Type: model.ChannelLog, IsDefault: true, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	// Service validation applies (interval ≥ 10, timeout < interval); the
	// scheduler's Unit turns these into 30 ms / 25 ms.
	_, err = svc.CreateTarget(ctx, model.Target{Name: "demo", Type: model.TypeHTTP, Address: demo.URL, Enabled: true,
		IntervalS: ip(30), TimeoutS: ip(25), FailureThreshold: ip(2), SuccessThreshold: ip(1),
		Params: model.Params{JSONPath: "status", JSONValue: "UP"}})
	if err != nil {
		t.Fatal(err)
	}
	state := func() string {
		st, _ := svc.TargetStatus(ctx, "demo")
		return st.State.State
	}
	waitFor(t, "up", func() bool { return state() == model.StateUp })

	healthy.Store(false)
	waitFor(t, "down", func() bool { return state() == model.StateDown })
	waitFor(t, "DOWN notification", func() bool { return strings.Contains(logs.String(), "kind=down") })
	// Several more failing checks must not produce a second DOWN.
	n0, _ := svc.Results(ctx, "demo", 1000)
	waitFor(t, "more failures", func() bool { r, _ := svc.Results(ctx, "demo", 1000); return len(r) >= len(n0)+5 })

	healthy.Store(true)
	waitFor(t, "recovered", func() bool { return state() == model.StateUp })
	waitFor(t, "RECOVERED notification", func() bool { return strings.Contains(logs.String(), "kind=recovered") })
	sched.Stop()
	cancel()
	wg.Wait()

	out := logs.String()
	if d, r := strings.Count(out, "kind=down"), strings.Count(out, "kind=recovered"); d != 1 || r != 1 {
		t.Fatalf("notifications: %d DOWN, %d RECOVERED\n%s", d, r, out)
	}
	if !strings.Contains(out, "🔴 DOWN: demo") || !strings.Contains(out, "✅ RECOVERED: demo") {
		t.Fatalf("notification text missing:\n%s", out)
	}
	ins, err := svc.Incidents(context.Background(), service.IncidentQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(ins) != 1 || ins[0].Open() || ins[0].CloseReason != model.CloseRecovered || ins[0].Duration(time.Now()) <= 0 ||
		len(ins[0].Alerts) != 2 || ins[0].Alerts[0].Status != model.AlertSent || ins[0].Alerts[1].Status != model.AlertSent {
		t.Fatalf("incidents %+v", ins)
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

// Serve: seeds once, serves /health and the API, shuts down cleanly on
// cancellation and closes the DB only after the workers stopped.
func TestServeLifecycle(t *testing.T) {
	dir := t.TempDir()
	seed := filepath.Join(dir, "seed.json")
	os.WriteFile(seed, []byte(`{"settings":{"default_interval_s":10,"default_timeout_s":5},
		"channels":[{"name":"console","type":"log","is_default":true}],
		"targets":[{"name":"self","type":"tcp","address":"127.0.0.1:9"}]}`), 0o600)
	var logs syncBuf
	cfg := Config{Listen: freeAddr(t), DB: filepath.Join(dir, "data", "hc.db"), SeedFile: seed, LogLevel: "debug",
		LogFormat: "json", Version: "1.2.3", LogOutput: &logs}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, cfg) }()

	base := "http://" + cfg.Listen
	var body map[string]any
	waitFor(t, "server up", func() bool {
		resp, err := http.Get(base + "/health")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == 200 && json.NewDecoder(resp.Body).Decode(&body) == nil
	})
	if body["version"] != "1.2.3" || body["targets"] != float64(1) || body["db"] != "ok" {
		t.Fatalf("health %v", body)
	}
	resp, err := http.Get(base + "/api/v1/channels/console")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("channel: %v %v", resp, err)
	}
	resp.Body.Close()

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned %v", err)
		}
	case <-time.After(ShutdownTimeout + 2*time.Second):
		t.Fatal("Serve did not shut down")
	}
	if !strings.Contains(logs.String(), `"msg":"stopped"`) || !strings.Contains(logs.String(), "applied seed file") {
		t.Fatalf("logs:\n%s", logs.String())
	}
	if fi, err := os.Stat(filepath.Dir(cfg.DB)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("data dir %v %v", fi, err)
	}

	// Restart: the seed is not applied again even though the file still exists.
	logs = syncBuf{}
	ctx2, cancel2 := context.WithCancel(context.Background())
	go func() { done <- Serve(ctx2, cfg) }()
	waitFor(t, "server up again", func() bool {
		resp, err := http.Get(base + "/health")
		if err == nil {
			resp.Body.Close()
		}
		return err == nil && resp.StatusCode == 200
	})
	cancel2()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), "applied seed file") {
		t.Fatal("seed applied twice")
	}
}

func TestServeErrors(t *testing.T) {
	dir := t.TempDir()
	if err := Serve(context.Background(), Config{LogLevel: "loud"}); err == nil || !strings.Contains(err.Error(), "HC_LOG_LEVEL") {
		t.Fatalf("bad level: %v", err)
	}
	bad := filepath.Join(dir, "bad.json")
	os.WriteFile(bad, []byte(`{"targets":[{"name":"x y","address":"http://x"}]}`), 0o600)
	err := Serve(context.Background(), Config{Listen: freeAddr(t), DB: filepath.Join(dir, "hc.db"), SeedFile: bad, LogOutput: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "invalid name") {
		t.Fatalf("bad seed: %v", err)
	}
}

func TestConfigFromEnv(t *testing.T) {
	for _, k := range []string{"HC_LISTEN", "HC_DB", "HC_SEED_FILE", "HC_LOG_LEVEL", "HC_LOG_FORMAT", "HC_ALLOWED_HOSTS", "HC_IN_CONTAINER"} {
		t.Setenv(k, "")
	}
	c := ConfigFromEnv()
	if c.Listen != "127.0.0.1:8080" || c.DB != "./data/hc.db" || c.SeedFile != "" || c.LogLevel != "info" || c.LogFormat != "text" ||
		len(c.AllowedHosts) != 0 || c.InContainer {
		t.Fatalf("defaults %+v", c)
	}
	t.Setenv("HC_LISTEN", "0.0.0.0:9090")
	t.Setenv("HC_ALLOWED_HOSTS", " hc.example.com, ,other:8443 ")
	t.Setenv("HC_IN_CONTAINER", "1")
	c = ConfigFromEnv()
	if c.Listen != "0.0.0.0:9090" || len(c.AllowedHosts) != 2 || c.AllowedHosts[1] != "other:8443" || !c.InContainer {
		t.Fatalf("env %+v", c)
	}
	if !isLoopback("127.0.0.1:8080") || !isLoopback("[::1]:80") || !isLoopback("localhost:1") || isLoopback("0.0.0.0:8080") || isLoopback(":8080") {
		t.Fatal("isLoopback")
	}
}

// NFR-REL-1: a restart while a target is DOWN resumes the incident from the
// DB: no second DOWN notification and no new incident.
func TestRestartWhileDownNoDuplicateDown(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "hc.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()
	start := func() *monitor.Scheduler {
		s := monitor.NewScheduler(db, log)
		s.Unit, s.Jitter = time.Millisecond, func(time.Duration) time.Duration { return 0 }
		s.Check = func(context.Context, model.Target, time.Duration) model.Result {
			return model.Result{TS: time.Now(), Error: "connection refused"}
		}
		if err := s.Start(ctx); err != nil {
			t.Fatal(err)
		}
		return s
	}
	sched := start()
	svc := NewService(db, sched, log)
	if _, err := svc.CreateChannel(ctx, model.Channel{Name: "console", Type: model.ChannelLog, IsDefault: true, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateTarget(ctx, model.Target{Name: "db", Type: model.TypeTCP, Address: "db:5432", Enabled: true,
		IntervalS: ip(20), TimeoutS: ip(10), FailureThreshold: ip(2), ReminderM: ip(0)}); err != nil {
		t.Fatal(err)
	}
	results := func() int { r, _ := svc.Results(ctx, "db", 1000); return len(r) }
	waitFor(t, "down", func() bool { st, _ := svc.TargetStatus(ctx, "db"); return st.State.State == model.StateDown })
	sched.Shutdown(ctx) // "restart"
	n := results()
	sched = start()
	waitFor(t, "checks after restart", func() bool { return results() >= n+5 })
	sched.Stop()

	ins, err := svc.Incidents(ctx, service.IncidentQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(ins) != 1 || !ins[0].Open() || len(ins[0].Alerts) != 1 || ins[0].Alerts[0].Kind != model.KindDown {
		t.Fatalf("incidents after restart: %+v", ins)
	}
}
