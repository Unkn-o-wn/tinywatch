package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeAPI serves canned responses keyed by "METHOD /escaped/path" and
// records every request.
type fakeAPI struct {
	mu     sync.Mutex
	routes map[string]canned
	reqs   []recorded
	srv    *httptest.Server
}

type canned struct {
	status int
	body   string
}

type recorded struct {
	method, path, query, ctype, body string
}

func newFake(t *testing.T, routes map[string]canned) *fakeAPI {
	t.Helper()
	f := &fakeAPI{routes: routes}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		key := r.Method + " " + r.URL.EscapedPath()
		f.mu.Lock()
		f.reqs = append(f.reqs, recorded{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, r.Header.Get("Content-Type"), string(b)})
		c, ok := f.routes[key]
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(404)
			io.WriteString(w, `{"error":"no route `+key+`"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(c.status)
		io.WriteString(w, c.body)
	}))
	t.Cleanup(f.srv.Close)
	t.Setenv("HC_URL", f.srv.URL)
	return f
}

func (f *fakeAPI) set(key string, c canned) {
	f.mu.Lock()
	f.routes[key] = c
	f.mu.Unlock()
}

func (f *fakeAPI) requests() []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recorded(nil), f.reqs...)
}

// last returns the last request with the given method.
func (f *fakeAPI) last(t *testing.T, method string) recorded {
	t.Helper()
	reqs := f.requests()
	for i := len(reqs) - 1; i >= 0; i-- {
		if reqs[i].method == method {
			return reqs[i]
		}
	}
	t.Fatalf("no %s request; got %+v", method, reqs)
	return recorded{}
}

var fixedNow = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

// run executes hc with args the way main does and returns the exit code,
// stdout and stderr.
func run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	g, rest, err := ExtractGlobals(args)
	if err != nil {
		return ExitUsage, "", err.Error()
	}
	a := New(g, &out, &errb)
	a.Now = func() time.Time { return fixedNow }
	code := a.Run(rest)
	return code, out.String(), errb.String()
}

func bodyJSON(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("request body %q: %v", s, err)
	}
	return m
}

func wantCode(t *testing.T, got, want int, stdout, stderr string) {
	t.Helper()
	if got != want {
		t.Fatalf("exit code %d, want %d\nstdout: %s\nstderr: %s", got, want, stdout, stderr)
	}
}

func TestExtractGlobals(t *testing.T) {
	t.Setenv("HC_URL", "http://env:1/")
	cases := []struct {
		args     []string
		url      string
		json     bool
		rest     []string
		wantFail bool
	}{
		{[]string{"status"}, "http://env:1", false, []string{"status"}, false},
		{[]string{"--url", "http://a:1", "status"}, "http://a:1", false, []string{"status"}, false},
		{[]string{"status", "--url=http://b:2/", "--json"}, "http://b:2", true, []string{"status"}, false},
		{[]string{"target", "--json", "show", "api", "--url", "http://c:3"}, "http://c:3", true, []string{"target", "show", "api"}, false},
		{[]string{"target", "add", "x", "y", "--json-path", "status", "--json-value", "UP"}, "http://env:1", false,
			[]string{"target", "add", "x", "y", "--json-path", "status", "--json-value", "UP"}, false},
		{[]string{"check", "a", "--", "--json"}, "http://env:1", false, []string{"check", "a", "--", "--json"}, false},
		{[]string{"status", "--url"}, "", false, nil, true},
	}
	for _, c := range cases {
		g, rest, err := ExtractGlobals(c.args)
		if c.wantFail {
			if err == nil {
				t.Errorf("%v: want error", c.args)
			}
			continue
		}
		if err != nil || g.URL != c.url || g.JSON != c.json || !reflect.DeepEqual(rest, c.rest) {
			t.Errorf("%v: got %+v %v %v", c.args, g, rest, err)
		}
	}
	t.Setenv("HC_URL", "")
	if g, _, _ := ExtractGlobals(nil); g.URL != DefaultURL {
		t.Errorf("default URL %q", g.URL)
	}
}

const statusJSON = `[
 {"target":{"id":1,"name":"api","type":"http","address":"http://x","params":{},"enabled":true,"channels":[]},
  "state":{"state":"up","last_checked_at":"2026-12-09T11:59:50Z","last_ok":true,"last_latency_ms":42,"state_changed_at":"2026-12-09T10:00:00Z"},
  "uptime_24h":99.5,"avg_latency_24h_ms":40},
 {"target":{"id":2,"name":"db","type":"tcp","address":"10.0.0.5:5432","params":{},"enabled":true,"channels":[]},
  "state":{"state":"down","last_checked_at":"2026-12-09T11:59:00Z","last_ok":false,"last_latency_ms":10000,"state_changed_at":"2026-12-09T11:55:00Z"},
  "uptime_24h":50,"avg_latency_24h_ms":null,
  "open_incident":{"id":7,"target_id":2,"target":"db","started_at":"2026-12-09T11:54:00Z","cause":"connection refused","reminder_count":0}},
 {"target":{"id":3,"name":"old","type":"icmp","address":"10.0.0.9","params":{},"enabled":false,"channels":[]},
  "state":{"state":"unknown","last_ok":false,"last_latency_ms":0},"uptime_24h":null,"avg_latency_24h_ms":null}
]`

func TestStatusTable(t *testing.T) {
	f := newFake(t, map[string]canned{"GET /api/v1/status": {200, statusJSON}})
	code, out, errs := run(t, "status")
	wantCode(t, code, 0, out, errs)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 {
		t.Fatalf("want 4 lines, got:\n%s", out)
	}
	for i, want := range [][]string{
		{"NAME", "STATE", "LATENCY", "UPTIME24H", "LAST-CHECK", "SINCE"},
		{"api", "UP", "42ms", "99.5%", "10s", "ago", "2h"},
		{"db", "DOWN", "10000ms", "50.0%", "1m", "ago", "6m"},
		{"old", "PAUSED", "-", "-", "-", "-"},
	} {
		if got := strings.Fields(lines[i]); !reflect.DeepEqual(got, want) {
			t.Errorf("line %d = %q, want %q", i, got, want)
		}
	}
	if r := f.last(t, "GET"); r.path != "/api/v1/status" {
		t.Errorf("path %q", r.path)
	}
}

func TestJSONFlagPrintsRawResponse(t *testing.T) {
	newFake(t, map[string]canned{"GET /api/v1/status": {200, statusJSON}})
	for _, args := range [][]string{{"--json", "status"}, {"status", "--json"}} {
		code, out, errs := run(t, args...)
		wantCode(t, code, 0, out, errs)
		if out != statusJSON+"\n" {
			t.Errorf("%v: output is not the raw body:\n%s", args, out)
		}
	}
}

func TestURLFlagOverridesEnv(t *testing.T) {
	f := newFake(t, map[string]canned{"GET /api/v1/status": {200, `[]`}})
	t.Setenv("HC_URL", "http://127.0.0.1:1")
	code, out, errs := run(t, "status", "--url", f.srv.URL)
	wantCode(t, code, 0, out, errs)
	if len(f.requests()) != 1 {
		t.Fatal("request did not reach --url server")
	}
}

const targetJSON = `{"id":5,"name":"api","type":"http","address":"https://api.example.com",
 "params":{"path":"/healthz","expect_status":"2xx","headers":{"X-A":"1"}},
 "interval_s":30,"timeout_s":null,"failure_threshold":null,"success_threshold":null,"reminder_m":null,
 "enabled":true,"channels":["ops"],
 "effective":{"interval_s":30,"timeout_s":10,"failure_threshold":3,"success_threshold":1,"reminder_m":0}}`

func TestTargetAddFlagPositions(t *testing.T) {
	for _, args := range [][]string{
		{"target", "add", "api", "https://api.example.com", "--json-path", "status", "--json-value", "UP", "--interval", "30s", "--reminder", "1h", "--failures", "2", "--channels", "ops, sms", "--header", "X-Token: abc"},
		{"target", "add", "--json-path", "status", "api", "--json-value=UP", "https://api.example.com", "--interval", "30s", "--reminder", "1h", "--failures", "2", "--channels", "ops, sms", "--header", "X-Token: abc"},
	} {
		f := newFake(t, map[string]canned{"POST /api/v1/targets": {201, targetJSON}})
		code, out, errs := run(t, args...)
		wantCode(t, code, 0, out, errs)
		if want := `created target "api" (id 5, https://api.example.com/healthz, enabled)`; strings.TrimSpace(out) != want {
			t.Errorf("output %q", out)
		}
		r := f.last(t, "POST")
		if r.path != "/api/v1/targets" || r.ctype != "application/json" {
			t.Errorf("request %+v", r)
		}
		b := bodyJSON(t, r.body)
		want := map[string]any{
			"name": "api", "address": "https://api.example.com", "type": "http", "enabled": true,
			"interval_s": 30.0, "reminder_m": 60.0, "failure_threshold": 2.0,
			"channels": []any{"ops", "sms"},
			"params":   map[string]any{"json_path": "status", "json_value": "UP", "headers": map[string]any{"X-Token": "abc"}},
		}
		if !reflect.DeepEqual(b, want) {
			t.Errorf("%v:\nbody %v\nwant %v", args, b, want)
		}
	}
}

func TestTargetAddUsageErrors(t *testing.T) {
	f := newFake(t, nil)
	for _, args := range [][]string{
		{"target", "add", "api"},
		{"target", "add", "api", "x", "extra"},
		{"target", "add", "api", "x", "--interval", "10"},
		{"target", "add", "api", "x", "--interval", "1500ms"},
		{"target", "add", "api", "x", "--failures", "many"},
		{"target", "add", "api", "x", "--header", "novalue"},
		{"target", "add", "api", "x", "--bogus"},
	} {
		code, out, errs := run(t, args...)
		wantCode(t, code, ExitUsage, out, errs)
		if !strings.Contains(errs, "hc target add --help") {
			t.Errorf("%v: stderr %q", args, errs)
		}
	}
	if n := len(f.requests()); n != 0 {
		t.Errorf("usage errors sent %d requests", n)
	}
}

func TestTargetEditMergesParams(t *testing.T) {
	f := newFake(t, map[string]canned{
		"GET /api/v1/targets/api":   {200, targetJSON},
		"PATCH /api/v1/targets/api": {200, targetJSON},
	})
	code, out, errs := run(t, "target", "edit", "api", "--keyword", "ok", "--timeout", "inherit", "--no-follow", "--disabled")
	wantCode(t, code, 0, out, errs)
	b := bodyJSON(t, f.last(t, "PATCH").body)
	want := map[string]any{
		"timeout_s": nil, "enabled": false,
		"params": map[string]any{"path": "/healthz", "expect_status": "2xx", "headers": map[string]any{"X-A": "1"}, "keyword": "ok", "follow_redirects": false},
	}
	if !reflect.DeepEqual(b, want) {
		t.Errorf("body %v\nwant %v", b, want)
	}
}

// --header adds or replaces on top of the current (masked) headers and
// "K:" removes a key; the whole map is sent because the server replaces it.
func TestTargetEditHeaders(t *testing.T) {
	f := newFake(t, map[string]canned{
		"GET /api/v1/targets/api": {200, `{"id":5,"name":"api","type":"http","address":"https://a",
			"params":{"headers":{"Authorization":"********","X-A":"1"}},"enabled":true,"channels":[]}`},
		"PATCH /api/v1/targets/api": {200, targetJSON},
	})
	code, out, errs := run(t, "target", "edit", "api", "--header", "X-A:", "--header", "X-B: 2")
	wantCode(t, code, 0, out, errs)
	b := bodyJSON(t, f.last(t, "PATCH").body)
	want := map[string]any{"params": map[string]any{"headers": map[string]any{"Authorization": "********", "X-B": "2"}}}
	if !reflect.DeepEqual(b, want) {
		t.Errorf("body %v\nwant %v", b, want)
	}
}

func TestTargetEditWithoutParamsSkipsGet(t *testing.T) {
	f := newFake(t, map[string]canned{"PATCH /api/v1/targets/api": {200, targetJSON}})
	code, out, errs := run(t, "target", "edit", "api", "--interval", "2m", "--channels", "")
	wantCode(t, code, 0, out, errs)
	if reqs := f.requests(); len(reqs) != 1 {
		t.Fatalf("requests %+v", reqs)
	}
	b := bodyJSON(t, f.last(t, "PATCH").body)
	if !reflect.DeepEqual(b, map[string]any{"interval_s": 120.0, "channels": []any{}}) {
		t.Errorf("body %v", b)
	}
}

func TestTargetEditTypeChangeResetsParams(t *testing.T) {
	f := newFake(t, map[string]canned{
		"GET /api/v1/targets/api":   {200, targetJSON},
		"PATCH /api/v1/targets/api": {200, targetJSON},
	})
	code, out, errs := run(t, "target", "edit", "api", "--type", "tcp", "--address", "10.0.0.5:5432")
	wantCode(t, code, 0, out, errs)
	b := bodyJSON(t, f.last(t, "PATCH").body)
	wantParams := map[string]any{
		"path": nil, "expect_status": "", "keyword": "", "json_path": "", "json_value": "",
		"headers": nil, "insecure_skip_verify": false, "follow_redirects": nil,
		"packets": 0.0, "expiry_days": nil, "server_name": "",
	}
	if !reflect.DeepEqual(b, map[string]any{"type": "tcp", "address": "10.0.0.5:5432", "params": wantParams}) {
		t.Errorf("body %v", b)
	}
	if code, _, _ := run(t, "target", "edit", "api"); code != ExitUsage {
		t.Errorf("edit without flags: exit %d", code)
	}
}

func TestTargetShowEscapesRef(t *testing.T) {
	f := newFake(t, map[string]canned{"GET /api/v1/targets/a%2Fb%20c": {200, targetJSON}})
	code, out, errs := run(t, "target", "show", "a/b c")
	wantCode(t, code, 0, out, errs)
	for _, want := range []string{"https://api.example.com/healthz", "30s", "10s (global)", "off (global)", "ops", `"expect_status":"2xx"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if p := f.last(t, "GET").path; p != "/api/v1/targets/a%2Fb%20c" {
		t.Errorf("path %q", p)
	}
}

func TestTargetListRmEnableDisable(t *testing.T) {
	f := newFake(t, map[string]canned{
		"GET /api/v1/targets":       {200, "[" + targetJSON + "]"},
		"DELETE /api/v1/targets/7":  {204, ""},
		"PATCH /api/v1/targets/api": {200, targetJSON},
	})
	code, out, errs := run(t, "target", "list")
	wantCode(t, code, 0, out, errs)
	if f := strings.Fields(strings.Split(out, "\n")[1]); !reflect.DeepEqual(f, []string{"5", "api", "http", "https://api.example.com", "30s", "yes", "ops"}) {
		t.Errorf("row %q", f)
	}

	code, out, errs = run(t, "target", "rm", "7")
	wantCode(t, code, 0, out, errs)
	if r := f.last(t, "DELETE"); r.path != "/api/v1/targets/7" || r.ctype != "application/json" {
		t.Errorf("delete %+v", r)
	}

	for cmd, want := range map[string]bool{"enable": true, "disable": false} {
		code, out, errs = run(t, "target", cmd, "api")
		wantCode(t, code, 0, out, errs)
		if b := bodyJSON(t, f.last(t, "PATCH").body); !reflect.DeepEqual(b, map[string]any{"enabled": want}) {
			t.Errorf("%s body %v", cmd, b)
		}
	}
}

func TestTargetCheckExitCodes(t *testing.T) {
	newFake(t, map[string]canned{
		"POST /api/v1/targets/good/check": {200, `{"ts":"2026-12-09T12:00:00Z","ok":true,"latency_ms":12,"status_code":200}`},
		"POST /api/v1/targets/bad/check":  {200, `{"ts":"2026-12-09T12:00:00Z","ok":false,"latency_ms":3,"error":"connection refused"}`},
	})
	code, out, errs := run(t, "target", "check", "good")
	wantCode(t, code, 0, out, errs)
	if strings.TrimSpace(out) != "OK good 12ms HTTP 200" {
		t.Errorf("output %q", out)
	}
	code, out, errs = run(t, "target", "check", "bad")
	wantCode(t, code, ExitFail, out, errs)
	if strings.TrimSpace(out) != "FAIL bad 3ms: connection refused" {
		t.Errorf("output %q", out)
	}
}

func TestAPIErrors(t *testing.T) {
	newFake(t, map[string]canned{
		"GET /api/v1/targets/nope":  {404, `{"error":"target \"nope\" not found"}`},
		"POST /api/v1/targets":      {409, `{"error":"target name \"api\" already exists"}`},
		"GET /api/v1/channels/boom": {500, `internal failure`},
	})
	code, out, errs := run(t, "target", "show", "nope")
	wantCode(t, code, ExitAPI, out, errs)
	if !strings.Contains(errs, `target "nope" not found`) || out != "" {
		t.Errorf("stderr %q stdout %q", errs, out)
	}
	code, _, errs = run(t, "target", "add", "api", "http://x")
	wantCode(t, code, ExitAPI, "", errs)
	if !strings.Contains(errs, "already exists") {
		t.Errorf("stderr %q", errs)
	}
	code, _, errs = run(t, "channel", "show", "boom")
	wantCode(t, code, ExitAPI, "", errs)
	if !strings.Contains(errs, "HTTP 500: internal failure") {
		t.Errorf("stderr %q", errs)
	}
}

func TestServerUnreachable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	code, out, errs := run(t, "--url", "http://"+addr, "target", "list")
	wantCode(t, code, ExitAPI, out, errs)
	if !strings.Contains(errs, "cannot reach server") {
		t.Errorf("stderr %q", errs)
	}
	code, out, errs = run(t, "health", "--url", "http://"+addr)
	wantCode(t, code, ExitFail, out, errs)
}

func TestHealth(t *testing.T) {
	f := newFake(t, map[string]canned{"GET /health": {200, `{"status":"ok","db":"ok"}`}})
	code, out, errs := run(t, "health")
	wantCode(t, code, 0, out, errs)
	if strings.TrimSpace(out) != "ok" {
		t.Errorf("output %q", out)
	}
	code, out, _ = run(t, "health", "--json")
	if code != 0 || strings.TrimSpace(out) != `{"status":"ok","db":"ok"}` {
		t.Errorf("--json: %d %q", code, out)
	}
	f.set("GET /health", canned{503, `{"status":"error","db":"error"}`})
	code, out, errs = run(t, "health")
	wantCode(t, code, ExitFail, out, errs)
	if !strings.Contains(errs, "HTTP 503") {
		t.Errorf("stderr %q", errs)
	}
}

const channelJSON = `{"id":3,"name":"ops","type":"telegram","config":{"bot_token":"********","chat_id":"42"},"is_default":true,"enabled":true}`

func TestChannelAddWithEnvSecret(t *testing.T) {
	f := newFake(t, map[string]canned{"POST /api/v1/channels": {201, channelJSON}})
	t.Setenv("HC_TEST_TG_TOKEN", "123:secret")
	t.Setenv("HC_TEST_HOOK", "Bearer xyz")
	code, out, errs := run(t, "channel", "add", "ops", "telegram", "--set", "bot_token=@env:HC_TEST_TG_TOKEN", "--set", "chat_id=-100123", "--default", "--set", "headers.Authorization=@env:HC_TEST_HOOK")
	wantCode(t, code, 0, out, errs)
	if strings.TrimSpace(out) != `created channel "ops" (id 3, telegram)` {
		t.Errorf("output %q", out)
	}
	b := bodyJSON(t, f.last(t, "POST").body)
	want := map[string]any{
		"name": "ops", "type": "telegram", "is_default": true, "enabled": true,
		"config": map[string]any{"bot_token": "123:secret", "chat_id": "-100123", "headers": map[string]any{"Authorization": "Bearer xyz"}},
	}
	if !reflect.DeepEqual(b, want) {
		t.Errorf("body %v\nwant %v", b, want)
	}
	if strings.Contains(out+errs, "123:secret") {
		t.Error("secret echoed")
	}
}

func TestChannelAddProviderAndErrors(t *testing.T) {
	f := newFake(t, map[string]canned{"POST /api/v1/channels": {201, channelJSON}})
	code, out, errs := run(t, "channel", "add", "sms", "sms", "--provider", "twilio", "--disabled", "--set", "to=+1555")
	wantCode(t, code, 0, out, errs)
	b := bodyJSON(t, f.last(t, "POST").body)
	if b["enabled"] != false || !reflect.DeepEqual(b["config"], map[string]any{"provider": "twilio", "to": "+1555"}) {
		t.Errorf("body %v", b)
	}
	n := len(f.requests())
	os.Unsetenv("HC_TEST_MISSING_VAR")
	for _, args := range [][]string{
		{"channel", "add", "x", "telegram", "--set", "bot_token=@env:HC_TEST_MISSING_VAR"},
		{"channel", "add", "x", "telegram", "--set", "novalue"},
		{"channel", "add", "x"},
	} {
		code, out, errs := run(t, args...)
		wantCode(t, code, ExitUsage, out, errs)
	}
	if len(f.requests()) != n {
		t.Error("usage errors sent requests")
	}
}

func TestChannelEditMergesConfig(t *testing.T) {
	f := newFake(t, map[string]canned{
		"GET /api/v1/channels/ops":   {200, channelJSON},
		"PATCH /api/v1/channels/ops": {200, channelJSON},
	})
	code, out, errs := run(t, "channel", "edit", "ops", "--set", "chat_id=7", "--enabled=false")
	wantCode(t, code, 0, out, errs)
	b := bodyJSON(t, f.last(t, "PATCH").body)
	want := map[string]any{"enabled": false, "config": map[string]any{"bot_token": "********", "chat_id": "7"}}
	if !reflect.DeepEqual(b, want) {
		t.Errorf("body %v", b)
	}
	code, out, errs = run(t, "channel", "edit", "ops", "--default=false")
	wantCode(t, code, 0, out, errs)
	if b := bodyJSON(t, f.last(t, "PATCH").body); !reflect.DeepEqual(b, map[string]any{"is_default": false}) {
		t.Errorf("body %v", b)
	}
}

func TestChannelListShowRm(t *testing.T) {
	f := newFake(t, map[string]canned{
		"GET /api/v1/channels":        {200, `[` + channelJSON + `,{"id":4,"name":"sms","type":"sms","config":{},"is_default":false,"enabled":false}]`},
		"GET /api/v1/channels/ops":    {200, channelJSON},
		"DELETE /api/v1/channels/ops": {204, ""},
	})
	code, out, errs := run(t, "channel", "list")
	wantCode(t, code, 0, out, errs)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if got := strings.Fields(lines[2]); !reflect.DeepEqual(got, []string{"4", "sms", "sms", "turbosms", "no", "no"}) {
		t.Errorf("row %q", got)
	}
	code, out, errs = run(t, "channel", "show", "ops")
	wantCode(t, code, 0, out, errs)
	if !strings.Contains(out, "bot_token:") || !strings.Contains(out, "********") {
		t.Errorf("show output %q", out)
	}
	code, out, errs = run(t, "channel", "rm", "ops")
	wantCode(t, code, 0, out, errs)
	if f.last(t, "DELETE").path != "/api/v1/channels/ops" {
		t.Error("wrong delete path")
	}
}

func TestChannelTest(t *testing.T) {
	newFake(t, map[string]canned{
		"POST /api/v1/channels/ok/test":   {200, `{"ok":true}`},
		"POST /api/v1/channels/bad/test":  {502, `{"ok":false,"error":"HTTP 401: Unauthorized"}`},
		"POST /api/v1/channels/gone/test": {404, `{"error":"channel not found"}`},
	})
	code, out, errs := run(t, "channel", "test", "ok")
	wantCode(t, code, 0, out, errs)
	code, out, errs = run(t, "channel", "test", "bad")
	wantCode(t, code, ExitFail, out, errs)
	if !strings.Contains(errs, "HTTP 401: Unauthorized") {
		t.Errorf("stderr %q", errs)
	}
	code, out, errs = run(t, "channel", "test", "gone")
	wantCode(t, code, ExitAPI, out, errs)
}

func TestIncidents(t *testing.T) {
	f := newFake(t, map[string]canned{"GET /api/v1/incidents": {200, `[
	 {"id":2,"target_id":1,"target":"demo","started_at":"2026-12-09T11:50:00Z","cause":"HTTP 503 Service Unavailable","reminder_count":0,
	  "alerts":[{"id":1,"channel_id":1,"channel":"console","kind":"down","status":"sent","subject":"","body":"","sms_body":"","attempts":1,"created_at":"2026-12-09T11:50:20Z"}]},
	 {"id":1,"target_id":1,"target":"demo","started_at":"2026-12-09T10:00:00Z","resolved_at":"2026-12-09T10:03:12Z","cause":"connection refused","close_reason":"recovered","reminder_count":0}]`}})
	code, out, errs := run(t, "incidents", "--open", "--target", "demo", "--limit", "5")
	wantCode(t, code, 0, out, errs)
	if q := f.last(t, "GET").query; q != "limit=5&open=true&target=demo" {
		t.Errorf("query %q", q)
	}
	started := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC).Local().Format("2006-01-02 15:04:05 MST") // zone label shown
	for _, want := range []string{"open", "10m", "down>console:sent", "3m 12s", "connection refused", started} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	run(t, "incidents")
	if q := f.last(t, "GET").query; q != "limit=50" {
		t.Errorf("default query %q", q)
	}
}

func TestSettings(t *testing.T) {
	f := newFake(t, map[string]canned{
		"GET /api/v1/settings":   {200, `{"instance_name":"","timezone":"UTC","default_interval_s":60,"default_timeout_s":10}`},
		"PATCH /api/v1/settings": {200, `{}`},
	})
	code, out, errs := run(t, "settings", "show")
	wantCode(t, code, 0, out, errs)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 5 || !strings.HasPrefix(lines[1], "default_interval_s") || !strings.Contains(lines[4], `""`) {
		t.Errorf("output:\n%s", out)
	}

	code, out, errs = run(t, "settings", "set", "default_interval_s=30", "timezone=Europe/Kyiv", "instance_name=42")
	wantCode(t, code, 0, out, errs)
	b := bodyJSON(t, f.last(t, "PATCH").body)
	if !reflect.DeepEqual(b, map[string]any{"default_interval_s": 30.0, "timezone": "Europe/Kyiv", "instance_name": "42"}) {
		t.Errorf("body %v", b)
	}

	n := len(f.requests())
	for _, args := range [][]string{{"settings", "set"}, {"settings", "set", "nokey"}, {"settings", "set", "bogus=1"}, {"settings", "set", "retention_days=x"}} {
		code, out, errs := run(t, args...)
		wantCode(t, code, ExitUsage, out, errs)
	}
	if len(f.requests()) != n {
		t.Error("usage errors sent requests")
	}

	f.set("PATCH /api/v1/settings", canned{400, `{"error":"settings would make targets invalid","targets":[{"name":"x","error":"timeout 10s must be less than interval 10s"}]}`})
	code, out, errs = run(t, "settings", "set", "default_interval_s=10")
	wantCode(t, code, ExitAPI, out, errs)
	if !strings.Contains(errs, "settings would make targets invalid") || !strings.Contains(errs, "x: timeout 10s must be less than interval 10s") {
		t.Errorf("stderr %q", errs)
	}
}

func TestConfigExportImport(t *testing.T) {
	export := `{"settings":{},"channels":[],"targets":[]}`
	f := newFake(t, map[string]canned{
		"GET /api/v1/export":  {200, export},
		"POST /api/v1/import": {200, `{"targets":1,"channels":2}`},
	})
	dir := t.TempDir()
	file := filepath.Join(dir, "out.json")
	os.WriteFile(file, []byte("old content that is longer than the export"), 0o644) // pre-existing, world-readable
	code, out, errs := run(t, "config", "export", "--include-secrets", "-o", file)
	wantCode(t, code, 0, out, errs)
	if q := f.last(t, "GET").query; q != "secrets=true" {
		t.Errorf("query %q", q)
	}
	st, err := os.Stat(file)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("export file: %v %v", st, err)
	}
	data, _ := os.ReadFile(file)
	if string(data) != export+"\n" {
		t.Errorf("file %q", data)
	}

	code, out, _ = run(t, "config", "export")
	if code != 0 || out != export+"\n" || f.last(t, "GET").query != "" {
		t.Errorf("stdout export: %d %q", code, out)
	}

	in := filepath.Join(dir, "in.json")
	os.WriteFile(in, []byte(`{"targets":[{"name":"a","address":"http://x"}]}`), 0o600)
	code, out, errs = run(t, "config", "import", in)
	wantCode(t, code, 0, out, errs)
	r := f.last(t, "POST")
	if r.body != `{"targets":[{"name":"a","address":"http://x"}]}` || r.ctype != "application/json" {
		t.Errorf("import request %+v", r)
	}
	if !strings.Contains(out, "channels=2") || !strings.Contains(out, "targets=1") {
		t.Errorf("output %q", out)
	}

	bad := filepath.Join(dir, "bad.json")
	os.WriteFile(bad, []byte(`{nope`), 0o600)
	for _, args := range [][]string{{"config", "import", bad}, {"config", "import", filepath.Join(dir, "missing.json")}, {"config", "import", in, "--replace"}} {
		code, out, errs := run(t, args...)
		wantCode(t, code, ExitUsage, out, errs)
	}
}

func TestHelpAndUsage(t *testing.T) {
	code, out, _ := run(t, "--help")
	if code != 0 || !strings.Contains(out, "Global flags") || !strings.Contains(out, "Examples:") {
		t.Errorf("hc --help: %d %q", code, out)
	}
	for _, args := range [][]string{
		{"target", "add", "--help"}, {"target", "add", "x", "y", "-h"}, {"help", "channel", "add"},
		{"check", "--help"}, {"incidents", "--help"}, {"target", "--help"}, {"settings", "set", "--help"},
	} {
		code, out, errs := run(t, args...)
		wantCode(t, code, 0, out, errs)
		if !strings.Contains(out, "Usage:") || !strings.Contains(out, "Global flags") || !strings.Contains(out, "Examples:") {
			t.Errorf("%v help:\n%s", args, out)
		}
	}
	_, out, _ = run(t, "target", "add", "--help")
	for _, flagName := range []string{"-json-path", "-interval", "-channels", "-header", "-reminder"} {
		if !strings.Contains(out, flagName) {
			t.Errorf("target add help lacks %s", flagName)
		}
	}
	for _, args := range [][]string{{}, {"bogus"}, {"target"}, {"target", "bogus"}, {"status", "extra"}} {
		code, out, errs := run(t, args...)
		wantCode(t, code, ExitUsage, out, errs)
		if errs == "" {
			t.Errorf("%v: empty stderr", args)
		}
	}
}

func TestLocalCheckHTTP(t *testing.T) {
	var mu sync.Mutex
	up := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			w.WriteHeader(404)
			return
		}
		mu.Lock()
		ok := up
		mu.Unlock()
		if ok {
			io.WriteString(w, `{"status":"UP"}`)
			return
		}
		w.WriteHeader(503)
		io.WriteString(w, `{"status":"DOWN"}`)
	}))
	defer srv.Close()

	code, out, errs := run(t, "check", srv.URL, "--json-path", "status", "--json-value", "UP")
	wantCode(t, code, 0, out, errs)
	if !strings.HasPrefix(out, "OK "+srv.URL+"/health ") || !strings.Contains(out, "HTTP 200") {
		t.Errorf("output %q", out)
	}

	code, out, errs = run(t, "check", "--timeout", "2s", srv.URL, "--json")
	wantCode(t, code, 0, out, errs)
	var r struct {
		OK         bool `json:"ok"`
		StatusCode int  `json:"status_code"`
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil || !r.OK || r.StatusCode != 200 {
		t.Errorf("--json output %q: %v", out, err)
	}

	mu.Lock()
	up = false
	mu.Unlock()
	code, out, errs = run(t, "check", srv.URL)
	wantCode(t, code, ExitFail, out, errs)
	if !strings.Contains(out, "FAIL") || !strings.Contains(out, "HTTP 503") {
		t.Errorf("output %q", out)
	}

	code, out, errs = run(t, "check", srv.URL+"/other", "--path", "")
	wantCode(t, code, ExitFail, out, errs)
	if !strings.Contains(out, "HTTP 404") {
		t.Errorf("output %q", out)
	}
}

func TestLocalCheckTCPAndErrors(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	open := ln.Addr().String()
	code, out, errs := run(t, "check", open, "--type", "tcp")
	wantCode(t, code, 0, out, errs)
	ln.Close()
	code, out, errs = run(t, "check", "--type=tcp", open)
	wantCode(t, code, ExitFail, out, errs)
	if !strings.Contains(out, "connection refused") {
		t.Errorf("output %q", out)
	}
	for _, args := range [][]string{{"check"}, {"check", "x", "--type", "dns"}, {"check", "x", "--timeout", "soon"}} {
		code, out, errs := run(t, args...)
		wantCode(t, code, ExitUsage, out, errs)
	}
}
