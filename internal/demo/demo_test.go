package demo

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func do(t *testing.T, h http.Handler, method, path string, form bool) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	if form {
		body = strings.NewReader(url.Values{}.Encode())
	}
	req := httptest.NewRequest(method, path, body)
	if form {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func wantHealth(t *testing.T, h http.Handler, code int, body string) {
	t.Helper()
	rec := do(t, h, "GET", "/health", false)
	if rec.Code != code || strings.TrimSpace(rec.Body.String()) != body {
		t.Fatalf("GET /health = %d %q, want %d %q", rec.Code, rec.Body.String(), code, body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q", ct)
	}
}

func TestToggle(t *testing.T) {
	h := New().Handler()
	wantHealth(t, h, 200, `{"status":"UP"}`)

	rec := do(t, h, "POST", "/down", false)
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"status":"DOWN"}` {
		t.Fatalf("POST /down = %d %q", rec.Code, rec.Body.String())
	}
	wantHealth(t, h, 503, `{"status":"DOWN"}`)

	do(t, h, "POST", "/down", false) // idempotent
	wantHealth(t, h, 503, `{"status":"DOWN"}`)

	do(t, h, "POST", "/up", false)
	wantHealth(t, h, 200, `{"status":"UP"}`)

	do(t, h, "POST", "/toggle", false)
	wantHealth(t, h, 503, `{"status":"DOWN"}`)
	do(t, h, "POST", "/toggle", false)
	wantHealth(t, h, 200, `{"status":"UP"}`)
}

func TestFormPostRedirects(t *testing.T) {
	h := New().Handler()
	rec := do(t, h, "POST", "/down", true)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("form POST /down = %d Location %q", rec.Code, rec.Header().Get("Location"))
	}
	wantHealth(t, h, 503, `{"status":"DOWN"}`)
}

func TestIndexPage(t *testing.T) {
	s := New()
	h := s.Handler()
	rec := do(t, h, "GET", "/", false)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "Demo target is UP") {
		t.Fatalf("GET / = %d %q", rec.Code, body)
	}
	for _, want := range []string{`action="/up"`, `action="/down"`, `action="/toggle"`, `method="post"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %s", want)
		}
	}
	for _, bad := range []string{"<script", "onclick", "style="} {
		if strings.Contains(body, bad) {
			t.Errorf("page contains %s", bad)
		}
	}
	do(t, h, "POST", "/down", false)
	if body := do(t, h, "GET", "/", false).Body.String(); !strings.Contains(body, "Demo target is DOWN") {
		t.Fatalf("page after down: %q", body)
	}
}

func TestMethodsAndUnknownPaths(t *testing.T) {
	h := New().Handler()
	if rec := do(t, h, "GET", "/down", false); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /down = %d, want 405", rec.Code)
	}
	if rec := do(t, h, "GET", "/nope", false); rec.Code != http.StatusNotFound {
		t.Errorf("GET /nope = %d, want 404", rec.Code)
	}
}

func TestServeAndShutdown(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, ln) }()

	resp, err := http.Get("http://" + ln.Addr().String() + "/health")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not stop")
	}
}
