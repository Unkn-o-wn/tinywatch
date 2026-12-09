// Package demo is the toggleable demo target served by `hc demo` (D12).
package demo

import (
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Server holds the in-memory health state; it starts UP.
type Server struct {
	mu   sync.Mutex
	down bool
}

// New returns a demo server in the UP state.
func New() *Server { return &Server{} }

// Up reports whether the server currently reports healthy.
func (s *Server) Up() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.down
}

func (s *Server) set(f func(down bool) bool) {
	s.mu.Lock()
	s.down = f(s.down)
	s.mu.Unlock()
}

func status(up bool) string {
	if up {
		return "UP"
	}
	return "DOWN"
}

// Handler serves GET /health, POST /down, /up, /toggle and GET /.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		up := s.Up()
		code := http.StatusOK
		if !up {
			code = http.StatusServiceUnavailable
		}
		writeJSON(w, code, up)
	})
	change := func(f func(bool) bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			s.set(f)
			// HTML form posts go back to the page; API clients get JSON.
			if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
			writeJSON(w, http.StatusOK, s.Up())
		}
	}
	mux.HandleFunc("POST /down", change(func(bool) bool { return true }))
	mux.HandleFunc("POST /up", change(func(bool) bool { return false }))
	mux.HandleFunc("POST /toggle", change(func(d bool) bool { return !d }))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; form-action 'self'")
		page.Execute(w, status(s.Up()))
	})
	return mux
}

func writeJSON(w http.ResponseWriter, code int, up bool) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"status": status(up)})
}

var page = template.Must(template.New("demo").Parse(`<!DOCTYPE html>
<html lang="en">
<head><meta charset="utf-8"><title>hc demo target: {{.}}</title></head>
<body>
<h1>Demo target is {{.}}</h1>
<p>GET <a href="/health">/health</a> returns {{if eq . "UP"}}200{{else}}503{{end}} {"status":"{{.}}"}.</p>
<form method="post" action="/up"><button type="submit">Up</button></form>
<form method="post" action="/down"><button type="submit">Down</button></form>
<form method="post" action="/toggle"><button type="submit">Toggle</button></form>
</body>
</html>
`))

// ListenAndServe serves the demo on addr until ctx is cancelled.
func ListenAndServe(ctx context.Context, addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return Serve(ctx, ln)
}

// Serve serves the demo on ln until ctx is cancelled.
func Serve(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{Handler: New().Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shut)
	}()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
