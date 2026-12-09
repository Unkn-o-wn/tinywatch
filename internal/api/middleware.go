package api

import (
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// CSP is the Content-Security-Policy sent on every response (D10).
const CSP = "default-src 'self'; style-src 'self'; script-src 'self'"

// Hosts is the Host/Origin allowlist (A6, A7): localhost, *.localhost, any IP
// literal and the extra names from HC_ALLOWED_HOSTS.
type Hosts struct{ extra map[string]bool }

// NewHosts builds the allowlist from HC_ALLOWED_HOSTS entries (ports are ignored).
func NewHosts(extra []string) Hosts {
	h := Hosts{extra: map[string]bool{}}
	for _, e := range extra {
		if e = hostOnly(e); e != "" {
			h.extra[e] = true
		}
	}
	return h
}

// hostOnly lowercases a host[:port] and strips the port and IPv6 brackets.
func hostOnly(hostport string) string {
	hp := strings.ToLower(strings.TrimSpace(hostport))
	if h, _, err := net.SplitHostPort(hp); err == nil {
		hp = h
	}
	return strings.TrimSuffix(strings.Trim(hp, "[]"), ".")
}

// Allowed reports whether a Host header value (host[:port]) is acceptable.
func (h Hosts) Allowed(hostport string) bool {
	host := hostOnly(hostport)
	switch {
	case host == "":
		return false
	case host == "localhost" || strings.HasSuffix(host, ".localhost"):
		return true
	case net.ParseIP(host) != nil:
		return true
	}
	return h.extra[host]
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// crossSite applies the D10/A7 rules to a state-changing request.
func (h Hosts) crossSite(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin":
		// Set by the browser and not forgeable by page scripts. Chrome sends
		// "Origin: null" on same-origin form posts under some referrer
		// policies, so a same-origin fetch is trusted here; DNS rebinding is
		// handled by the Host allowlist.
		return false
	case "", "none":
	default:
		return true
	}
	o := r.Header.Get("Origin")
	if o == "" {
		return false
	}
	u, err := url.Parse(o)
	if err != nil || u.Host == "" {
		return true
	}
	return !strings.EqualFold(u.Host, r.Host) && !h.extra[hostOnly(u.Host)]
}

// browserSignal reports whether a request carries a browser-set Origin or
// Sec-Fetch-Site header. UI form posts must: a request with neither cannot
// be told apart from an old browser that would not send them cross-site.
func browserSignal(r *http.Request) bool {
	return r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != ""
}

// Middleware wraps the whole handler (API, UI, /health and static files):
// security headers, Host allowlist on every request (A6), Origin and
// Sec-Fetch-Site checks on non-GET requests (A7), a browser signal on non-GET
// UI requests, JSON Content-Type on /api/v1 non-GET requests (D10) and
// request logging.
func Middleware(next http.Handler, hosts Hosts, log *slog.Logger) http.Handler {
	if log == nil {
		log = slog.Default()
	}
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		start := time.Now()
		w := &statusWriter{ResponseWriter: rw}
		hd := w.Header()
		hd.Set("X-Frame-Options", "DENY")
		hd.Set("Content-Security-Policy", CSP)
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Referrer-Policy", "same-origin")
		defer func() {
			log.Debug("http request", "method", r.Method, "path", r.URL.Path, "status", w.status,
				"duration_ms", time.Since(start).Milliseconds())
		}()
		switch {
		case !hosts.Allowed(r.Host):
			log.Warn("rejected request: host not allowed", "host", r.Host, "path", r.URL.Path)
			writeError(w, http.StatusForbidden, "host not allowed; add it to HC_ALLOWED_HOSTS")
			return
		case !safeMethod(r.Method) && hosts.crossSite(r):
			log.Warn("rejected cross-site request", "origin", r.Header.Get("Origin"),
				"sec_fetch_site", r.Header.Get("Sec-Fetch-Site"), "path", r.URL.Path)
			writeError(w, http.StatusForbidden, "cross-site request rejected")
			return
		case !safeMethod(r.Method) && !strings.HasPrefix(r.URL.Path, "/api/") && !browserSignal(r):
			log.Warn("rejected form post without Origin or Sec-Fetch-Site", "path", r.URL.Path)
			writeError(w, http.StatusForbidden, "request rejected: browser did not send Origin or Sec-Fetch-Site")
			return
		case !safeMethod(r.Method) && strings.HasPrefix(r.URL.Path, "/api/") && !isJSON(r):
			writeError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isJSON(r *http.Request) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mt == "application/json"
}
