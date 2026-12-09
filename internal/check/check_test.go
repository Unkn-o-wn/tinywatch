package check

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"time"

	"healthcheck/internal/model"
)

func sp(s string) *string { return &s }
func bp(b bool) *bool     { return &b }

func httpTarget(addr string, p model.Params) model.Target {
	return model.Target{ID: 7, Name: "t", Type: model.TypeHTTP, Address: addr, Params: p}
}

func TestHTTP(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != UserAgent || r.Header.Get("X-Token") != "abc" {
			w.WriteHeader(400)
			return
		}
		fmt.Fprint(w, `{"status":"UP","checks":{"db":{"status":"DOWN","n":3}}}`)
	})
	mux.HandleFunc("/down", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) })
	mux.HandleFunc("/text", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "all good") })
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) { time.Sleep(500 * time.Millisecond) })
	mux.HandleFunc("/redir", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/text", http.StatusFound) })
	mux.HandleFunc("/loop", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/loop", http.StatusFound) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	hdr := map[string]string{"X-Token": "abc"}

	cases := []struct {
		name   string
		addr   string
		p      model.Params
		ok     bool
		code   int
		cause  string
		within time.Duration
	}{
		{name: "default path ok", addr: srv.URL + "/", p: model.Params{Headers: hdr}, ok: true, code: 200},
		{name: "json ok", addr: srv.URL, p: model.Params{Headers: hdr, JSONPath: "status", JSONValue: "UP"}, ok: true, code: 200},
		{name: "json nested mismatch", addr: srv.URL, p: model.Params{Headers: hdr, JSONPath: "checks.db.status", JSONValue: "UP"}, code: 200, cause: `JSON checks.db.status = "DOWN", expected "UP"`},
		{name: "json number", addr: srv.URL, p: model.Params{Headers: hdr, JSONPath: "checks.db.n", JSONValue: "3"}, ok: true, code: 200},
		{name: "json missing", addr: srv.URL, p: model.Params{Headers: hdr, JSONPath: "nope"}, code: 200, cause: "JSON nope not found"},
		{name: "not json", addr: srv.URL, p: model.Params{Path: sp("/text"), JSONPath: "status"}, code: 200, cause: "response is not valid JSON"},
		{name: "keyword ok", addr: srv.URL, p: model.Params{Path: sp("/text"), Keyword: "good"}, ok: true, code: 200},
		{name: "keyword missing", addr: srv.URL, p: model.Params{Path: sp("/text"), Keyword: "ok"}, code: 200, cause: `keyword "ok" not found`},
		{name: "503", addr: srv.URL, p: model.Params{Path: sp("/down")}, code: 503, cause: "HTTP 503 Service Unavailable"},
		{name: "503 expected", addr: srv.URL, p: model.Params{Path: sp("/down"), ExpectStatus: "5xx"}, ok: true, code: 503},
		{name: "exact url", addr: srv.URL + "/text", p: model.Params{Path: sp("")}, ok: true, code: 200},
		{name: "redirect followed", addr: srv.URL, p: model.Params{Path: sp("/redir")}, ok: true, code: 200},
		{name: "redirect not followed", addr: srv.URL, p: model.Params{Path: sp("/redir"), FollowRedirects: bp(false)}, code: 302, cause: "HTTP 302 Found"},
		{name: "redirect loop", addr: srv.URL, p: model.Params{Path: sp("/loop")}, cause: "stopped after 5 redirects"},
		{name: "timeout", addr: srv.URL, p: model.Params{Path: sp("/slow")}, cause: "timeout after 200ms", within: 400 * time.Millisecond},
		{name: "no scheme", addr: strings.TrimPrefix(srv.URL, "http://"), p: model.Params{Path: sp("/text")}, ok: true, code: 200},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			start := time.Now()
			r := Run(context.Background(), httpTarget(c.addr, c.p), 200*time.Millisecond)
			if r.OK != c.ok || r.StatusCode != c.code || !strings.Contains(r.Error, c.cause) || (c.cause == "" && r.Error != "") {
				t.Fatalf("got ok=%v code=%d err=%q", r.OK, r.StatusCode, r.Error)
			}
			if r.TargetID != 7 || r.TS.IsZero() {
				t.Fatal("Run must stamp TS and TargetID")
			}
			if c.within > 0 && time.Since(start) > c.within {
				t.Fatalf("took %v", time.Since(start))
			}
		})
	}
}

func TestHTTPConnectionRefusedAndDNS(t *testing.T) {
	addr := closedAddr(t)
	r := Run(context.Background(), httpTarget("http://"+addr, model.Params{}), time.Second)
	if r.OK || r.Error != "connection refused" {
		t.Fatalf("got %q", r.Error)
	}
	r = Run(context.Background(), httpTarget("http://does-not-exist.invalid", model.Params{}), 2*time.Second)
	if r.Error != "DNS lookup failed: does-not-exist.invalid" && !strings.HasPrefix(r.Error, "timeout") {
		t.Fatalf("got %q", r.Error)
	}
}

func closedAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	return addr
}

func TestTCP(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	tg := model.Target{Type: model.TypeTCP, Address: l.Addr().String()}
	if r := Run(context.Background(), tg, time.Second); !r.OK || r.Error != "" {
		t.Fatalf("open port: %+v", r)
	}
	tg.Address = closedAddr(t)
	if r := Run(context.Background(), tg, time.Second); r.OK || r.Error != "connection refused" {
		t.Fatalf("closed port: %+v", r)
	}
}

func selfSigned(t *testing.T, notAfter time.Time) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: notAfter,
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: cert}, cert
}

func tlsServer(t *testing.T, cert tls.Certificate) string {
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

func TestTLS(t *testing.T) {
	notAfter := time.Now().Add(5*24*time.Hour + time.Hour)
	cert, leaf := selfSigned(t, notAfter)
	addr := tlsServer(t, cert)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	tg := model.Target{Type: model.TypeTLS, Address: addr}

	// Trusted, expires in 5 days < default 14.
	r := TLS{RootCAs: pool}.Check(context.Background(), tg, time.Second)
	want := fmt.Sprintf("certificate expires in 5 days (%s)", notAfter.UTC().Format("2006-01-02"))
	if r.OK || r.Error != want {
		t.Fatalf("got %q want %q", r.Error, want)
	}
	// expiry_days 3 → healthy.
	three := 3
	tg.Params.ExpiryDays = &three
	if r := (TLS{RootCAs: pool}).Check(context.Background(), tg, time.Second); !r.OK {
		t.Fatalf("expected ok: %q", r.Error)
	}
	// System roots: self-signed fails verification.
	r = Run(context.Background(), tg, time.Second)
	if r.OK || !strings.HasPrefix(r.Error, "TLS error: ") {
		t.Fatalf("expected TLS error, got %q", r.Error)
	}
	// insecure_skip_verify bypasses verification.
	tg.Params.InsecureSkipVerify = true
	if r := Run(context.Background(), tg, time.Second); !r.OK {
		t.Fatalf("insecure: %q", r.Error)
	}
	// Plain TCP server: handshake fails.
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	defer l.Close()
	go func() {
		c, err := l.Accept()
		if err == nil {
			c.Write([]byte("HTTP/1.0 400 Bad Request\r\n\r\n"))
			c.Close()
		}
	}()
	r = Run(context.Background(), model.Target{Type: model.TypeTLS, Address: l.Addr().String()}, time.Second)
	if !strings.HasPrefix(r.Error, "TLS error: ") {
		t.Fatalf("handshake: %q", r.Error)
	}
}

func TestICMPMapping(t *testing.T) {
	tg := model.Target{Name: "p", Type: model.TypeICMP, Address: "10.0.0.1"}
	ok := NewICMP(func(_ context.Context, host string, n int, _ time.Duration, _ bool) (PingStats, error) {
		if host != "10.0.0.1" || n != 3 {
			t.Errorf("host=%s n=%d", host, n)
		}
		return PingStats{Sent: 3, Recv: 2, AvgRTT: 12 * time.Millisecond}, nil
	})
	if r := ok.Check(context.Background(), tg, time.Second); !r.OK || r.LatencyMS != 12 {
		t.Fatalf("%+v", r)
	}
	none := NewICMP(func(context.Context, string, int, time.Duration, bool) (PingStats, error) {
		return PingStats{Sent: 3}, nil
	})
	if r := none.Check(context.Background(), tg, time.Second); r.OK || r.Error != "no ICMP reply (0/3)" {
		t.Fatalf("%+v", r)
	}
	dns := NewICMP(func(context.Context, string, int, time.Duration, bool) (PingStats, error) {
		return PingStats{}, &net.DNSError{Err: "no such host", Name: "nohost", IsNotFound: true}
	})
	if r := dns.Check(context.Background(), tg, time.Second); r.Error != "DNS lookup failed: nohost" {
		t.Fatalf("%+v", r)
	}
}

func TestICMPPrivilegeFallback(t *testing.T) {
	tg := model.Target{Name: "p", Type: model.TypeICMP, Address: "h"}
	perm := &net.OpError{Op: "listen", Err: syscall.EPERM}
	var calls []bool
	c := NewICMP(func(_ context.Context, _ string, _ int, _ time.Duration, priv bool) (PingStats, error) {
		calls = append(calls, priv)
		if !priv {
			return PingStats{}, perm
		}
		return PingStats{Sent: 3, Recv: 3, AvgRTT: time.Millisecond}, nil
	})
	c.euid = func() int { return 0 }
	if r := c.Check(context.Background(), tg, time.Second); !r.OK || len(calls) != 2 || !calls[1] {
		t.Fatalf("root fallback: %+v calls=%v", r, calls)
	}
	calls = nil
	c.euid = func() int { return 1000 }
	r := c.Check(context.Background(), tg, time.Second)
	if r.OK || r.Error != notPermitted || len(calls) != 1 {
		t.Fatalf("non-root: %+v calls=%v", r, calls)
	}
	c.Check(context.Background(), tg, time.Second)
	if _, ok := c.warned.Load("p"); !ok {
		t.Fatal("warning not recorded")
	}
}

func TestCause(t *testing.T) {
	cases := map[string]error{
		"timeout after 10s":                  context.DeadlineExceeded,
		"timeout after 1.5s":                 fmt.Errorf("x: %w", context.DeadlineExceeded),
		"connection refused":                 &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED},
		"DNS lookup failed: example.invalid": &net.DNSError{Name: "example.invalid", Err: "no such host"},
		strings.Repeat("x", 200):             errors.New(strings.Repeat("x", 300)),
	}
	for want, err := range cases {
		timeout := 10 * time.Second
		if strings.Contains(want, "1.5s") {
			timeout = 1500 * time.Millisecond
		}
		if got := Cause(err, timeout); got != want {
			t.Errorf("Cause(%v) = %q, want %q", err, got, want)
		}
	}
	// L2: the request URL (with its query token) never reaches the cause.
	ue := &url.Error{Op: "Get", URL: "https://h/x?token=SECRET", Err: errors.New("EOF")}
	if got := Cause(fmt.Errorf("wrapped: %w", ue), time.Second); got != "EOF" {
		t.Errorf("url.Error cause %q", got)
	}
	if _, err := For("dns"); err == nil {
		t.Fatal("For(dns) should fail")
	}
	if r := Run(context.Background(), model.Target{Type: "dns"}, time.Second); r.OK || r.Error == "" {
		t.Fatal("unknown type must fail")
	}
}

// L2 end to end: a broken response from a URL with a token in the query.
func TestHTTPCauseHidesURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, _, _ := w.(http.Hijacker).Hijack()
		c.Close()
	}))
	defer srv.Close()
	r := Run(context.Background(), httpTarget(srv.URL+"/x?token=SECRET", model.Params{Path: sp("")}), 2*time.Second)
	if r.OK || r.Error == "" || strings.Contains(r.Error, "SECRET") || strings.Contains(r.Error, srv.URL) {
		t.Fatalf("cause %q", r.Error)
	}
}

// ICMP name resolution honours the probe context (timeout).
func TestProBingResolveHonoursContext(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	start := time.Now()
	_, err := proBing(ctx, "health-check-test.example.com", 1, time.Second, false)
	if err == nil || time.Since(start) > time.Second {
		t.Fatalf("err=%v after %v", err, time.Since(start))
	}
	if got := Cause(err, time.Second); got != "timeout after 1s" && !strings.HasPrefix(got, "DNS lookup failed") {
		t.Fatalf("cause %q", got)
	}
}
