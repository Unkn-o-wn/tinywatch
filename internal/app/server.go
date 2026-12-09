// Package app wires health_check together (D13): it opens the DB, seeds it,
// starts the scheduler, dispatcher and pruner, and serves the REST API and
// the UI over HTTP with graceful shutdown. The use cases live in
// internal/service and are re-exported here as app.Service.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"healthcheck/internal/api"
	"healthcheck/internal/check"
	"healthcheck/internal/monitor"
	"healthcheck/internal/notify"
	"healthcheck/internal/service"
	"healthcheck/internal/store"
	"healthcheck/internal/web"
)

// Service is the use-case layer shared by the API, the UI and the CLI server.
type Service = service.Service

// NewService builds a Service over an open DB; sched may be nil.
func NewService(db *store.DB, sched *monitor.Scheduler, log *slog.Logger) *Service {
	return service.New(db, sched, log)
}

// ShutdownTimeout is the graceful shutdown budget (D13, N10).
const ShutdownTimeout = 10 * time.Second

// Config is the server configuration (D3 environment variables).
type Config struct {
	Listen       string   // HC_LISTEN, default 127.0.0.1:8080
	DB           string   // HC_DB, default ./data/hc.db
	SeedFile     string   // HC_SEED_FILE, default empty
	LogLevel     string   // HC_LOG_LEVEL: debug, info (default), warn, error
	LogFormat    string   // HC_LOG_FORMAT: text (default) or json
	AllowedHosts []string // HC_ALLOWED_HOSTS, comma-separated extra Host/Origin names (A6, A7)
	InContainer  bool     // HC_IN_CONTAINER=1 (N9)
	Version      string   // build version, shown in /health and the UI
	// Logger overrides the logger built from LogLevel/LogFormat (optional).
	Logger *slog.Logger
	// LogOutput is where the built logger writes; default os.Stderr.
	LogOutput io.Writer
}

// ConfigFromEnv reads the HC_* environment variables with their defaults.
// Version is left empty; main sets it.
func ConfigFromEnv() Config {
	get := func(k, def string) string {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
		return def
	}
	var hosts []string
	for _, h := range strings.Split(os.Getenv("HC_ALLOWED_HOSTS"), ",") {
		if h = strings.TrimSpace(h); h != "" {
			hosts = append(hosts, h)
		}
	}
	ic := strings.ToLower(get("HC_IN_CONTAINER", ""))
	return Config{
		Listen:       get("HC_LISTEN", "127.0.0.1:8080"),
		DB:           get("HC_DB", "./data/hc.db"),
		SeedFile:     get("HC_SEED_FILE", ""),
		LogLevel:     get("HC_LOG_LEVEL", "info"),
		LogFormat:    get("HC_LOG_FORMAT", "text"),
		AllowedHosts: hosts,
		InContainer:  ic == "1" || ic == "true" || ic == "yes",
	}
}

// NewLogger builds the slog logger for a config.
func NewLogger(cfg Config) (*slog.Logger, error) {
	if cfg.Logger != nil {
		return cfg.Logger, nil
	}
	var lvl slog.Level
	switch strings.ToLower(cfg.LogLevel) {
	case "debug":
		lvl = slog.LevelDebug
	case "", "info":
		lvl = slog.LevelInfo
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		return nil, fmt.Errorf("HC_LOG_LEVEL %q: want debug, info, warn or error", cfg.LogLevel)
	}
	out := cfg.LogOutput
	if out == nil {
		out = os.Stderr
	}
	opts := &slog.HandlerOptions{Level: lvl}
	switch strings.ToLower(cfg.LogFormat) {
	case "", "text":
		return slog.New(slog.NewTextHandler(out, opts)), nil
	case "json":
		return slog.New(slog.NewJSONHandler(out, opts)), nil
	}
	return nil, fmt.Errorf("HC_LOG_FORMAT %q: want text or json", cfg.LogFormat)
}

// Handler returns the full HTTP handler: GET /health, the REST API under
// /api/v1, the UI and /static/, wrapped in the security middleware (host
// allowlist, cross-site checks, JSON content type, headers, logging).
func Handler(svc *Service, allowedHosts []string) http.Handler {
	mux := http.NewServeMux()
	api.Register(mux, svc)
	web.Register(mux, svc)
	return api.Middleware(mux, api.NewHosts(allowedHosts), svc.Log)
}

func isLoopback(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		host = listen
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// Serve runs the server until ctx is cancelled: open and migrate the DB,
// seed it once (A10), start the scheduler, dispatcher, pruner and HTTP
// server. On cancellation it shuts down within ShutdownTimeout: HTTP
// Shutdown, then the scheduler stops scheduling and waits for in-flight
// checks, the dispatcher stops picking alerts and finishes the send in
// progress, the pruner stops; only then is the DB closed (N10). Work still
// running when the budget ends is cancelled (checks) or left pending
// (alerts, resent on the next start).
func Serve(ctx context.Context, cfg Config) error {
	log, err := NewLogger(cfg)
	if err != nil {
		return err
	}
	slog.SetDefault(log)
	restrictUmask()
	if cfg.Listen == "" {
		cfg.Listen = "127.0.0.1:8080"
	}
	if cfg.DB == "" {
		cfg.DB = "./data/hc.db"
	}
	version := cfg.Version
	if version == "" {
		version = "dev"
	}
	check.UserAgent = "health_check/" + version

	db, err := store.Open(cfg.DB)
	if err != nil {
		return fmt.Errorf("open database %s: %w", cfg.DB, err)
	}
	defer db.Close()
	if err := os.Chmod(cfg.DB, 0o600); err != nil {
		log.Warn("chmod database", "path", cfg.DB, "error", err)
	}
	if fi, err := os.Stat(filepath.Dir(cfg.DB)); err == nil && fi.Mode().Perm()&0o077 != 0 {
		log.Warn("database directory is accessible by group or others; chmod 700 it",
			"dir", filepath.Dir(cfg.DB), "mode", fi.Mode().Perm().String())
	}

	sched := monitor.NewScheduler(db, log)
	svc := service.New(db, sched, log)
	svc.Version = version
	applied, err := svc.Seed(ctx, cfg.SeedFile)
	if err != nil {
		return err
	}
	if applied {
		log.Info("applied seed file", "path", cfg.SeedFile)
	}

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen %s: %w", cfg.Listen, err)
	}
	switch {
	case isLoopback(cfg.Listen):
	case cfg.InContainer:
		log.Info("listening on " + cfg.Listen + " inside container; publish the port only on 127.0.0.1 or a private interface")
	default:
		log.Warn("listening on non-loopback address "+cfg.Listen+" without authentication; anyone who can reach it has full control",
			"hint", "bind 127.0.0.1, use an SSH tunnel or a reverse proxy with auth (set HC_ALLOWED_HOSTS)")
	}

	workCtx, stopWork := context.WithCancel(context.WithoutCancel(ctx))
	defer stopWork()
	if err := sched.Start(workCtx); err != nil {
		ln.Close()
		return fmt.Errorf("start scheduler: %w", err)
	}
	hc := notify.NewHTTPClient()
	svc.HTTP = hc
	disp := notify.NewDispatcher(db, hc, log)
	pruner := monitor.NewPruner(db, log)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); disp.Run(workCtx) }()
	go func() { defer wg.Done(); pruner.Run(workCtx) }()

	srv := &http.Server{
		Handler:           Handler(svc, cfg.AllowedHosts),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      75 * time.Second, // > max check timeout (60s)
		IdleTimeout:       120 * time.Second,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	srvErr := make(chan error, 1)
	go func() { srvErr <- srv.Serve(ln) }()
	log.Info("health_check started", "version", version, "listen", ln.Addr().String(), "db", cfg.DB)

	var runErr error
	select {
	case <-ctx.Done():
	case err := <-srvErr:
		if !errors.Is(err, http.ErrServerClosed) {
			runErr = fmt.Errorf("http server: %w", err)
		}
	}

	log.Info("shutting down")
	deadline := time.Now().Add(ShutdownTimeout)
	sctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		log.Warn("http shutdown", "error", err)
	}
	done := make(chan struct{})
	go func() {
		sched.Shutdown(sctx) // waits for in-flight checks within the budget
		stopWork()           // dispatcher finishes its current send; pruner stops
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Until(deadline)):
		log.Warn("shutdown budget exceeded; closing database with work still running")
	}
	log.Info("stopped")
	return runErr
}
