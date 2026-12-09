package api_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"healthcheck/internal/app"
	"healthcheck/internal/model"
	"healthcheck/internal/store"
)

const origin = "http://127.0.0.1:8080"

type env struct {
	t   *testing.T
	db  *store.DB
	svc *app.Service
	h   http.Handler
}

func newEnv(t *testing.T, allowed ...string) *env {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "hc.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	svc := app.NewService(db, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return &env{t: t, db: db, svc: svc, h: app.Handler(svc, allowed)}
}

// do sends a same-origin JSON request to the handler as 127.0.0.1:8080.
func (e *env) do(method, path, body string, hdr ...string) *httptest.ResponseRecorder {
	e.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, origin+path, rd)
	if method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		if hdr[i] == "Host" {
			req.Host = hdr[i+1]
			continue
		}
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func (e *env) want(rec *httptest.ResponseRecorder, status int) {
	e.t.Helper()
	if rec.Code != status {
		e.t.Fatalf("status %d, want %d; body: %s", rec.Code, status, rec.Body.String())
	}
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return v
}

type targetJSON struct {
	model.Target
	Effective model.Effective `json:"effective"`
}

type errJSON struct {
	Error   string                `json:"error"`
	Targets []model.TargetProblem `json:"targets"`
}

func TestHealth(t *testing.T) {
	e := newEnv(t)
	rec := e.do("GET", "/health", "")
	e.want(rec, 200)
	h := decode[map[string]any](t, rec)
	if h["status"] != "ok" || h["db"] != "ok" || h["targets"] != float64(0) || h["version"] != "dev" {
		t.Fatalf("health %v", h)
	}
	if _, ok := h["uptime_s"]; !ok {
		t.Fatalf("no uptime_s: %v", h)
	}
}

func TestTargetCRUD(t *testing.T) {
	e := newEnv(t)
	rec := e.do("POST", "/api/v1/targets", `{"name":"api","address":"https://api.example.com"}`)
	e.want(rec, 201)
	tg := decode[targetJSON](t, rec)
	if tg.ID == 0 || tg.Type != "http" || !tg.Enabled || tg.IntervalS != nil || tg.Effective.IntervalS != 60 ||
		tg.Effective.TimeoutS != 10 || len(tg.Channels) != 0 {
		t.Fatalf("created %+v", tg)
	}
	if !strings.Contains(rec.Body.String(), `"interval_s": null`) || !strings.Contains(rec.Body.String(), `"channels": []`) {
		t.Fatalf("null overrides / empty channels expected: %s", rec.Body.String())
	}

	e.want(e.do("GET", "/api/v1/targets/api", ""), 200)
	e.want(e.do("GET", "/api/v1/targets/1", ""), 200)

	rec = e.do("PATCH", "/api/v1/targets/api", `{"interval_s":30,"params":{"keyword":"ok"},"effective":{"interval_s":1}}`)
	e.want(rec, 200)
	tg = decode[targetJSON](t, rec)
	if *tg.IntervalS != 30 || tg.Effective.IntervalS != 30 || tg.Params.Keyword != "ok" || tg.Params.HTTPPath() != "/health" ||
		tg.Address != "https://api.example.com" {
		t.Fatalf("patched %+v", tg)
	}
	rec = e.do("PATCH", "/api/v1/targets/1", `{"interval_s":null,"enabled":false}`)
	e.want(rec, 200)
	tg = decode[targetJSON](t, rec)
	if tg.IntervalS != nil || tg.Enabled || tg.Params.Keyword != "ok" {
		t.Fatalf("patched %+v", tg)
	}

	rec = e.do("GET", "/api/v1/targets", "")
	e.want(rec, 200)
	if list := decode[[]targetJSON](t, rec); len(list) != 1 || list[0].Name != "api" {
		t.Fatalf("list %+v", list)
	}

	e.want(e.do("DELETE", "/api/v1/targets/api", ""), 204)
	rec = e.do("GET", "/api/v1/targets/api", "")
	e.want(rec, 404)
	if er := decode[errJSON](t, rec); !strings.Contains(er.Error, "not found") {
		t.Fatalf("404 body %+v", er)
	}
}

func TestTargetValidation(t *testing.T) {
	e := newEnv(t)
	e.want(e.do("POST", "/api/v1/targets", `{"name":"db","type":"tcp","address":"db:5432"}`), 201)
	rec := e.do("POST", "/api/v1/targets", `{"name":"db","type":"tcp","address":"db:5433"}`)
	e.want(rec, 409)
	if er := decode[errJSON](t, rec); !strings.Contains(er.Error, "already exists") {
		t.Fatalf("409 body %+v", er)
	}
	for name, body := range map[string]string{
		"space in name":    `{"name":"api gateway","address":"http://x"}`,
		"all digits":       `{"name":"123","address":"http://x"}`,
		"leading dot":      `{"name":".x","address":"http://x"}`,
		"unknown field":    `{"name":"x","address":"http://x","intervall":5}`,
		"A1 timeout":       `{"name":"x","address":"http://x","timeout_s":60}`,
		"bad type":         `{"name":"x","type":"dns","address":"x"}`,
		"tcp no port":      `{"name":"x","type":"tcp","address":"db"}`,
		"N7 query":         `{"name":"x","address":"http://x/?a=1"}`,
		"unknown channel":  `{"name":"x","address":"http://x","channels":["nope"]}`,
		"interval too low": `{"name":"x","address":"http://x","interval_s":5,"timeout_s":1}`,
		"not json":         `name=x`,
	} {
		rec := e.do("POST", "/api/v1/targets", body)
		if rec.Code != 400 || decode[errJSON](t, rec).Error == "" {
			t.Errorf("%s: status %d body %s", name, rec.Code, rec.Body.String())
		}
	}
	// N7: path "" allows a query string.
	e.want(e.do("POST", "/api/v1/targets", `{"name":"q","address":"http://x/?a=1","params":{"path":""}}`), 201)
}

func TestSettingsA19(t *testing.T) {
	e := newEnv(t)
	e.want(e.do("POST", "/api/v1/targets", `{"name":"fast","address":"http://x","interval_s":20}`), 201)

	rec := e.do("PATCH", "/api/v1/settings", `{"default_timeout_s":30}`)
	e.want(rec, 400)
	er := decode[errJSON](t, rec)
	if er.Error != "settings would make targets invalid" || len(er.Targets) != 1 || er.Targets[0].Name != "fast" ||
		er.Targets[0].Error != "timeout 30s must be less than interval 20s" {
		t.Fatalf("A19 body %s", rec.Body.String())
	}
	rec = e.do("GET", "/api/v1/settings", "")
	e.want(rec, 200)
	if s := decode[model.Settings](t, rec); s.DefaultTimeoutS != 10 {
		t.Fatalf("settings written despite A19: %+v", s)
	}

	rec = e.do("PATCH", "/api/v1/settings", `{"default_timeout_s":"15","instance_name":"prod","timezone":"Europe/Kyiv"}`)
	e.want(rec, 200)
	if s := decode[model.Settings](t, rec); s.DefaultTimeoutS != 15 || s.InstanceName != "prod" || s.Timezone != "Europe/Kyiv" {
		t.Fatalf("settings %+v", s)
	}
	for _, body := range []string{`{"nope":1}`, `{"default_interval_s":5}`, `{"timezone":"Mars/Base"}`, `{"default_interval_s":true}`} {
		if rec := e.do("PATCH", "/api/v1/settings", body); rec.Code != 400 {
			t.Errorf("%s: status %d", body, rec.Code)
		}
	}
}

func secretOf(t *testing.T, db *store.DB, name, key string) string {
	t.Helper()
	c, err := store.FindChannel(context.Background(), db, name)
	if err != nil {
		t.Fatal(err)
	}
	return c.Config.Str(key)
}

func TestChannelMaskingRoundTrip(t *testing.T) {
	e := newEnv(t)
	rec := e.do("POST", "/api/v1/channels", `{"name":"tg","type":"telegram","config":{"bot_token":"SECRET","chat_id":"1"}}`)
	e.want(rec, 201)
	ch := decode[model.Channel](t, rec)
	if ch.Config["bot_token"] != model.Mask || !ch.Enabled || ch.IsDefault {
		t.Fatalf("created %+v", ch)
	}
	if strings.Contains(rec.Body.String(), "SECRET") {
		t.Fatal("secret leaked in create response")
	}

	// Round trip: send the masked GET body back with one change.
	rec = e.do("GET", "/api/v1/channels/tg", "")
	e.want(rec, 200)
	got := decode[model.Channel](t, rec)
	got.Config["chat_id"] = "2"
	body, _ := json.Marshal(got)
	rec = e.do("PATCH", "/api/v1/channels/tg", string(body))
	e.want(rec, 200)
	if s := secretOf(t, e.db, "tg", "bot_token"); s != "SECRET" {
		t.Fatalf("masked round trip changed the secret to %q", s)
	}
	if c := secretOf(t, e.db, "tg", "chat_id"); c != "2" {
		t.Fatalf("chat_id %q", c)
	}
	// Absent keeps, new value replaces, "" clears (then required → 400).
	e.want(e.do("PATCH", "/api/v1/channels/tg", `{"is_default":true}`), 200)
	if s := secretOf(t, e.db, "tg", "bot_token"); s != "SECRET" {
		t.Fatalf("absent secret changed to %q", s)
	}
	e.want(e.do("PATCH", "/api/v1/channels/tg", `{"config":{"bot_token":"NEW"}}`), 200)
	if s := secretOf(t, e.db, "tg", "bot_token"); s != "NEW" {
		t.Fatalf("secret %q", s)
	}
	e.want(e.do("PATCH", "/api/v1/channels/tg", `{"config":{"bot_token":""}}`), 400)

	// N4: a masked secret on create counts as empty.
	e.want(e.do("POST", "/api/v1/channels", `{"name":"tg2","type":"telegram","config":{"bot_token":"********","chat_id":"1"}}`), 400)
	e.want(e.do("POST", "/api/v1/channels", `{"name":"tg","type":"log"}`), 409)
	e.want(e.do("POST", "/api/v1/channels", `{"name":"x","type":"pager"}`), 400)

	rec = e.do("GET", "/api/v1/channels", "")
	e.want(rec, 200)
	if strings.Contains(rec.Body.String(), "NEW") {
		t.Fatal("secret leaked in list")
	}

	// Webhook headers are secret too.
	e.want(e.do("POST", "/api/v1/channels", `{"name":"wh","type":"webhook","config":{"url":"http://h/x","headers":{"Authorization":"Bearer T"}}}`), 201)
	rec = e.do("GET", "/api/v1/channels/wh", "")
	if strings.Contains(rec.Body.String(), "Bearer T") || !strings.Contains(rec.Body.String(), model.Mask) {
		t.Fatalf("header not masked: %s", rec.Body.String())
	}
	e.want(e.do("PATCH", "/api/v1/channels/wh", `{"config":{"headers":{"Authorization":"********","X-New":"1"}}}`), 200)
	c, _ := store.FindChannel(context.Background(), e.db, "wh")
	if h := c.Config.Headers(); h["Authorization"] != "Bearer T" || h["X-New"] != "1" {
		t.Fatalf("headers %v", h)
	}

	e.want(e.do("DELETE", "/api/v1/channels/wh", ""), 204)
	e.want(e.do("DELETE", "/api/v1/channels/wh", ""), 404)
}

func TestCrossSiteAndContentType(t *testing.T) {
	e := newEnv(t)
	body := `{"name":"x","address":"http://x"}`
	rec := e.do("POST", "/api/v1/targets", body, "Origin", "http://evil.example")
	e.want(rec, 403)
	if er := decode[errJSON](t, rec); er.Error == "" {
		t.Fatal("403 without error body")
	}
	e.want(e.do("POST", "/api/v1/targets", body, "Sec-Fetch-Site", "cross-site"), 403)
	e.want(e.do("DELETE", "/api/v1/targets/x", "", "Origin", "null"), 403)
	e.want(e.do("POST", "/api/v1/targets", body, "Origin", "null", "Sec-Fetch-Site", "cross-site"), 403)
	// Regression: Chrome sends "Origin: null" with "Sec-Fetch-Site: same-origin"
	// on same-origin form posts; that must be accepted.
	e.want(e.do("POST", "/api/v1/targets", `{"name":"nullorigin","address":"http://x"}`, "Origin", "null", "Sec-Fetch-Site", "same-origin"), 201)
	e.want(e.do("POST", "/api/v1/targets", body, "Content-Type", "text/plain"), 415)
	e.want(e.do("POST", "/api/v1/targets", body, "Content-Type", "application/x-www-form-urlencoded"), 415)
	e.want(e.do("POST", "/api/v1/targets", body, "Origin", origin, "Sec-Fetch-Site", "same-origin"), 201)
	e.want(e.do("PATCH", "/api/v1/targets/x", `{"enabled":false}`, "Sec-Fetch-Site", "none"), 200)
	// GET is never subject to the origin check.
	e.want(e.do("GET", "/api/v1/targets", "", "Origin", "http://evil.example", "Sec-Fetch-Site", "cross-site"), 200)
	// A UI form post from another site is rejected too.
	req := httptest.NewRequest("POST", origin+"/targets/1/delete", nil)
	req.Header.Set("Origin", "http://evil.example")
	rr := httptest.NewRecorder()
	e.h.ServeHTTP(rr, req)
	e.want(rr, 403)
}

func TestHostAllowlist(t *testing.T) {
	e := newEnv(t)
	rec := e.do("GET", "/api/v1/export", "", "Host", "evil.example")
	e.want(rec, 403)
	if er := decode[errJSON](t, rec); er.Error != "host not allowed; add it to HC_ALLOWED_HOSTS" {
		t.Fatalf("body %+v", er)
	}
	e.want(e.do("GET", "/health", "", "Host", "evil.example:8080"), 403)
	for _, host := range []string{"127.0.0.1:8080", "[::1]:8080", "localhost:8080", "LOCALHOST", "hc.localhost:8080", "10.1.2.3"} {
		e.want(e.do("GET", "/api/v1/export", "", "Host", host), 200)
	}
	e2 := newEnv(t, "hc.example.com", "Other.Example:443")
	e2.want(e2.do("GET", "/health", "", "Host", "hc.example.com"), 200)
	e2.want(e2.do("GET", "/health", "", "Host", "other.example"), 200)
	e2.want(e2.do("GET", "/health", "", "Host", "evil.example"), 403)
	// A7: an Origin naming an allowed host passes even behind a proxy that rewrites Host.
	e2.want(e2.do("POST", "/api/v1/targets", `{"name":"x","address":"http://x"}`, "Origin", "https://hc.example.com"), 201)
}

func TestSecurityHeaders(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/health", "/", "/api/v1/status", "/static/app.js"} {
		rec := e.do("GET", path, "")
		e.want(rec, 200)
		h := rec.Header()
		if h.Get("X-Frame-Options") != "DENY" || h.Get("X-Content-Type-Options") != "nosniff" ||
			h.Get("Referrer-Policy") != "same-origin" ||
			h.Get("Content-Security-Policy") != "default-src 'self'; style-src 'self'; script-src 'self'" {
			t.Fatalf("%s headers %v", path, h)
		}
	}
	rec := e.do("GET", "/api/v1/nope", "")
	e.want(rec, 404)
	if decode[errJSON](t, rec).Error == "" {
		t.Fatal("API 404 must be JSON")
	}
}

func TestExportImport(t *testing.T) {
	e := newEnv(t)
	e.want(e.do("POST", "/api/v1/channels", `{"name":"tg","type":"telegram","is_default":true,"config":{"bot_token":"SECRET","chat_id":"1"}}`), 201)
	e.want(e.do("POST", "/api/v1/targets", `{"name":"api","address":"http://x","channels":["tg"]}`), 201)

	rec := e.do("GET", "/api/v1/export", "")
	e.want(rec, 200)
	masked := rec.Body.String()
	if strings.Contains(masked, "SECRET") || !strings.Contains(masked, model.Mask) {
		t.Fatalf("export not masked: %s", masked)
	}
	ex := decode[struct {
		Settings model.Settings
		Channels []model.Channel
		Targets  []model.Target
	}](t, rec)
	if len(ex.Channels) != 1 || len(ex.Targets) != 1 || ex.Targets[0].Channels[0] != "tg" || ex.Settings.DefaultIntervalS != 60 {
		t.Fatalf("export %+v", ex)
	}
	rec = e.do("GET", "/api/v1/export?secrets=true", "")
	e.want(rec, 200)
	if !strings.Contains(rec.Body.String(), "SECRET") {
		t.Fatal("secrets=true must include secrets")
	}

	// Importing the masked export back keeps the stored secret (merge by name).
	rec = e.do("POST", "/api/v1/import", masked)
	e.want(rec, 200)
	if r := decode[map[string]int](t, rec); r["channels_updated"] != 1 || r["targets_updated"] != 1 || r["targets_created"] != 0 {
		t.Fatalf("import result %v", r)
	}
	if s := secretOf(t, e.db, "tg", "bot_token"); s != "SECRET" {
		t.Fatalf("secret after masked import %q", s)
	}

	// Merge: new target + settings change; existing items untouched.
	rec = e.do("POST", "/api/v1/import?mode=merge", `{"settings":{"default_interval_s":120},
		"targets":[{"name":"db","type":"tcp","address":"db:5432"}]}`)
	e.want(rec, 200)
	if r := decode[map[string]int](t, rec); r["targets_created"] != 1 {
		t.Fatalf("import result %v", r)
	}
	rec = e.do("GET", "/api/v1/targets", "")
	if list := decode[[]targetJSON](t, rec); len(list) != 2 || list[0].Effective.IntervalS != 120 {
		t.Fatalf("after merge %+v", list)
	}

	// Atomic: one bad item rejects everything.
	e.want(e.do("POST", "/api/v1/targets", `{"name":"fast","address":"http://f","interval_s":30}`), 201)
	before := e.do("GET", "/api/v1/export?secrets=true", "").Body.String()
	for name, doc := range map[string]string{
		"bad target":     `{"settings":{"instance_name":"x"},"targets":[{"name":"ok1","address":"http://a"},{"name":"bad","address":"http://b","timeout_s":200}]}`,
		"masked new":     `{"channels":[{"name":"tg-new","type":"telegram","config":{"bot_token":"********","chat_id":"1"}}]}`,
		"A19":            `{"settings":{"default_timeout_s":50,"default_interval_s":110}}`,
		"unknown field":  `{"settings":{},"extra":1}`,
		"unknown chan":   `{"targets":[{"name":"z","address":"http://z","channels":["missing"]}]}`,
		"bad setting":    `{"settings":{"retention_days":0}}`,
		"invalid name":   `{"channels":[{"name":"a b","type":"log"}]}`,
		"replace denied": ``,
	} {
		path := "/api/v1/import"
		if name == "replace denied" {
			path, doc = "/api/v1/import?mode=replace", `{}`
		}
		rec := e.do("POST", path, doc)
		if rec.Code != 400 {
			t.Errorf("%s: status %d body %s", name, rec.Code, rec.Body.String())
		}
		if name == "masked new" && !strings.Contains(rec.Body.String(), "tg-new") {
			t.Errorf("N4 error must name the channel: %s", rec.Body.String())
		}
		if name == "A19" && len(decode[errJSON](t, rec).Targets) == 0 {
			t.Errorf("A19 import must list targets: %s", rec.Body.String())
		}
	}
	if after := e.do("GET", "/api/v1/export?secrets=true", "").Body.String(); after != before {
		t.Fatalf("failed imports changed the config:\n%s\n---\n%s", before, after)
	}

	// The masked export cannot seed an empty DB: the required secret is missing (N4).
	fresh := newEnv(t)
	rec = fresh.do("POST", "/api/v1/import", masked)
	e.want(rec, 400)
	if !strings.Contains(rec.Body.String(), `channel \"tg\"`) {
		t.Fatalf("error must name the channel: %s", rec.Body.String())
	}
}

func TestCheckNowAndResults(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			io.WriteString(w, `{"status":"UP"}`)
			return
		}
		w.WriteHeader(503)
	}))
	defer srv.Close()
	e := newEnv(t)
	e.want(e.do("POST", "/api/v1/targets", `{"name":"svc","address":"`+srv.URL+`","params":{"json_path":"status","json_value":"UP"}}`), 201)
	rec := e.do("POST", "/api/v1/targets/svc/check", "")
	e.want(rec, 200)
	if r := decode[model.Result](t, rec); !r.OK || r.StatusCode != 200 {
		t.Fatalf("check %+v", r)
	}
	e.want(e.do("PATCH", "/api/v1/targets/svc", `{"params":{"path":"/down"}}`), 200)
	rec = e.do("POST", "/api/v1/targets/svc/check", "")
	e.want(rec, 200)
	if r := decode[model.Result](t, rec); r.OK || r.Error != "HTTP 503 Service Unavailable" {
		t.Fatalf("check %+v", r)
	}
	rec = e.do("GET", "/api/v1/targets/svc/results?limit=10", "")
	e.want(rec, 200)
	if strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("check now must not persist: %s", rec.Body.String())
	}
	e.want(e.do("GET", "/api/v1/targets/svc/results?limit=x", ""), 400)
	e.want(e.do("POST", "/api/v1/targets/nope/check", ""), 404)

	rec = e.do("GET", "/api/v1/status", "")
	e.want(rec, 200)
	st := decode[[]model.TargetStatus](t, rec)
	if len(st) != 1 || st[0].Target.Name != "svc" || st[0].State.State != "unknown" || st[0].Uptime24h != nil {
		t.Fatalf("status %+v", st)
	}
	for _, p := range []string{"/api/v1/incidents", "/api/v1/incidents?open=true&target=svc&limit=5", "/api/v1/targets/svc/incidents"} {
		rec = e.do("GET", p, "")
		e.want(rec, 200)
		if strings.TrimSpace(rec.Body.String()) != "[]" {
			t.Fatalf("%s: %s", p, rec.Body.String())
		}
	}
	e.want(e.do("GET", "/api/v1/incidents?target=nope", ""), 404)
	e.want(e.do("GET", "/api/v1/incidents?open=maybe", ""), 400)
}

func TestChannelTest(t *testing.T) {
	fail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }))
	defer fail.Close()
	e := newEnv(t)
	e.want(e.do("POST", "/api/v1/channels", `{"name":"console","type":"log"}`), 201)
	e.want(e.do("POST", "/api/v1/channels", `{"name":"hook","type":"webhook","config":{"url":"`+fail.URL+`"}}`), 201)

	rec := e.do("POST", "/api/v1/channels/console/test", "")
	e.want(rec, 200)
	if strings.TrimSpace(rec.Body.String()) != "{\n  \"ok\": true\n}" {
		t.Fatalf("body %q", rec.Body.String())
	}
	rec = e.do("POST", "/api/v1/channels/hook/test", "")
	e.want(rec, 502)
	r := decode[map[string]any](t, rec)
	if r["ok"] != false || !strings.Contains(r["error"].(string), "401") {
		t.Fatalf("body %v", r)
	}
	e.want(e.do("POST", "/api/v1/channels/nope/test", ""), 404)
	var n int
	e.db.QueryRow("SELECT COUNT(*) FROM alerts WHERE kind='test'").Scan(&n)
	if n != 2 {
		t.Fatalf("test alerts %d", n)
	}
}

func TestSeedOnce(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	seed := filepath.Join(t.TempDir(), "seed.json")
	os.WriteFile(seed, []byte(`{"settings":{"default_interval_s":10,"default_timeout_s":5,"default_failure_threshold":2},
		"channels":[{"name":"console","type":"log","is_default":true},
		 {"name":"demo-mail","type":"email","enabled":false,"config":{"host":"mailpit","port":1025,"tls_mode":"none","from":"hc@demo.local","to":"ops@demo.local"}}],
		"targets":[{"name":"demo","type":"http","address":"http://demo-target:8081","params":{"json_path":"status","json_value":"UP"}},
		 {"name":"self","type":"http","address":"http://127.0.0.1:8080"}]}`), 0o600)

	applied, err := e.svc.Seed(ctx, seed)
	if err != nil || !applied {
		t.Fatalf("seed: %v %v", applied, err)
	}
	if _, ok, _ := store.SeededAt(ctx, e.db); !ok {
		t.Fatal("seeded_at not written")
	}
	rec := e.do("GET", "/api/v1/targets", "")
	if list := decode[[]targetJSON](t, rec); len(list) != 2 || list[0].Effective.IntervalS != 10 || list[0].Effective.FailureThreshold != 2 {
		t.Fatalf("seeded targets %+v", list)
	}
	// Even with the DB emptied, the seed never runs again (A10).
	e.want(e.do("DELETE", "/api/v1/targets/demo", ""), 204)
	e.want(e.do("DELETE", "/api/v1/targets/self", ""), 204)
	e.want(e.do("DELETE", "/api/v1/channels/console", ""), 204)
	e.want(e.do("DELETE", "/api/v1/channels/demo-mail", ""), 204)
	if applied, err := e.svc.Seed(ctx, seed); err != nil || applied {
		t.Fatalf("second seed: %v %v", applied, err)
	}

	// No seed file: seeded_at is still written on first start.
	e2 := newEnv(t)
	if applied, err := e2.svc.Seed(ctx, ""); err != nil || applied {
		t.Fatalf("empty seed: %v %v", applied, err)
	}
	if _, ok, _ := store.SeededAt(ctx, e2.db); !ok {
		t.Fatal("seeded_at not written without seed file")
	}

	// An invalid seed is a startup error naming the problem; nothing is written.
	e3 := newEnv(t)
	bad := filepath.Join(t.TempDir(), "bad.json")
	os.WriteFile(bad, []byte(`{"targets":[{"name":"demo","address":"http://x","interval_s":10}]}`), 0o600)
	_, err = e3.svc.Seed(ctx, bad)
	if err == nil || !strings.Contains(err.Error(), `target "demo"`) || !strings.Contains(err.Error(), "timeout 10s must be less than interval 10s") {
		t.Fatalf("bad seed error %v", err)
	}
	if empty, _ := store.IsEmpty(ctx, e3.db); !empty {
		t.Fatal("invalid seed wrote data")
	}
}

// Regression: a PATCH that changes only the interval keeps the state and the
// open incident; params.headers present in a PATCH replace the stored map;
// header values are masked like channel secrets.
func TestTargetPatchKeepsStateAndReplacesHeaders(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.want(e.do("POST", "/api/v1/targets", `{"name":"api","address":"https://api.example.com","params":{"headers":{"Authorization":"Bearer S","X-Old":"1"}}}`), 201)
	tg, _ := store.FindTarget(ctx, e.db, "api")
	incID, _ := store.OpenIncident(ctx, e.db, tg.ID, tg.CreatedAt, "HTTP 503")
	store.SaveState(ctx, e.db, model.TargetState{TargetID: tg.ID, State: model.StateDown, ConsecutiveFailures: 3})

	rec := e.do("PATCH", "/api/v1/targets/api", `{"interval_s":120}`)
	e.want(rec, 200)
	if in, _ := store.GetIncident(ctx, e.db, incID); !in.Open() {
		t.Fatal("interval-only PATCH closed the incident")
	}
	if st, _ := store.GetState(ctx, e.db, tg.ID); st.State != model.StateDown {
		t.Fatalf("state %s", st.State)
	}
	if b := rec.Body.String(); strings.Contains(b, "Bearer S") || !strings.Contains(b, `"Authorization": "********"`) {
		t.Fatalf("header not masked: %s", b)
	}
	for _, p := range []string{"/api/v1/targets", "/api/v1/status", "/api/v1/export"} {
		if b := e.do("GET", p, "").Body.String(); strings.Contains(b, "Bearer S") {
			t.Fatalf("%s leaks header: %s", p, b)
		}
	}
	if b := e.do("GET", "/api/v1/export?secrets=true", "").Body.String(); !strings.Contains(b, "Bearer S") {
		t.Fatal("export with secrets must include header values")
	}

	// Masked value keeps, absent key is removed, new key is added.
	e.want(e.do("PATCH", "/api/v1/targets/api", `{"params":{"headers":{"Authorization":"********","X-New":"2"}}}`), 200)
	tg, _ = store.FindTarget(ctx, e.db, "api")
	if h := tg.Params.Headers; len(h) != 2 || h["Authorization"] != "Bearer S" || h["X-New"] != "2" {
		t.Fatalf("headers %v", h)
	}
	e.want(e.do("PATCH", "/api/v1/targets/api", `{"params":{"headers":null}}`), 200)
	if tg, _ = store.FindTarget(ctx, e.db, "api"); len(tg.Params.Headers) != 0 {
		t.Fatalf("headers not cleared: %v", tg.Params.Headers)
	}
}

// Import replaces a channel by name; when its type or provider changes the
// stored secrets are not carried over to the new type.
func TestImportTypeChangeDropsSecrets(t *testing.T) {
	e := newEnv(t)
	e.want(e.do("POST", "/api/v1/channels", `{"name":"n","type":"sms","config":{"provider":"twilio","account_sid":"AC","auth_token":"TOK","from":"+1","to":"+2"}}`), 201)
	rec := e.do("POST", "/api/v1/import", `{"channels":[{"name":"n","type":"viber","config":{"provider":"bot","auth_token":"********","receiver":"r"}}]}`)
	e.want(rec, 400)
	if !strings.Contains(rec.Body.String(), "auth_token is required") {
		t.Fatalf("body %s", rec.Body.String())
	}
	if s := secretOf(t, e.db, "n", "auth_token"); s != "TOK" {
		t.Fatalf("failed import changed the secret: %q", s)
	}
}

// M3 through the API: changing api_base without re-entering the token fails.
func TestChannelDestinationChangeNeedsSecret(t *testing.T) {
	e := newEnv(t)
	e.want(e.do("POST", "/api/v1/channels", `{"name":"tg","type":"telegram","config":{"bot_token":"SECRET","chat_id":"1"}}`), 201)
	rec := e.do("PATCH", "/api/v1/channels/tg", `{"config":{"api_base":"https://collector.example"}}`)
	e.want(rec, 400)
	if !strings.Contains(rec.Body.String(), "bot_token is required") {
		t.Fatalf("body %s", rec.Body.String())
	}
	e.want(e.do("PATCH", "/api/v1/channels/tg", `{"config":{"api_base":"https://proxy.example","bot_token":"NEW"}}`), 200)
	if s := secretOf(t, e.db, "tg", "bot_token"); s != "NEW" {
		t.Fatalf("token %q", s)
	}
	// Webhook URL is masked and kept on a masked round trip.
	e.want(e.do("POST", "/api/v1/channels", `{"name":"wh","type":"webhook","config":{"url":"https://hooks.example/T/s3cret"}}`), 201)
	rec = e.do("GET", "/api/v1/channels/wh", "")
	if b := rec.Body.String(); strings.Contains(b, "s3cret") || !strings.Contains(b, "https://hooks.example/********") {
		t.Fatalf("url not masked: %s", b)
	}
	e.want(e.do("PATCH", "/api/v1/channels/wh", rec.Body.String()), 200)
	if u := secretOf(t, e.db, "wh", "url"); u != "https://hooks.example/T/s3cret" {
		t.Fatalf("url %q", u)
	}
}
