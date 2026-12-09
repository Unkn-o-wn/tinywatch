package web_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"healthcheck/internal/app"
	"healthcheck/internal/model"
	"healthcheck/internal/store"
)

const origin = "http://127.0.0.1:8080"

var bg = context.Background()

type env struct {
	t   *testing.T
	db  *store.DB
	svc *app.Service
	h   http.Handler
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "hc.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	svc := app.NewService(db, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return &env{t: t, db: db, svc: svc, h: app.Handler(svc, nil)}
}

func (e *env) get(path string) *httptest.ResponseRecorder {
	e.t.Helper()
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, httptest.NewRequest("GET", origin+path, nil))
	return rec
}

// post submits a same-origin HTML form, as a browser would.
func (e *env) post(path string, form url.Values) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest("POST", origin+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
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

func (e *env) redirectTo(rec *httptest.ResponseRecorder, prefix string) string {
	e.t.Helper()
	e.want(rec, http.StatusSeeOther)
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, prefix) {
		e.t.Fatalf("redirect to %q, want prefix %q", loc, prefix)
	}
	return loc
}

func (e *env) seed() {
	e.t.Helper()
	ctx := bg
	if _, err := e.svc.CreateChannel(ctx, model.Channel{Name: "console", Type: "log", IsDefault: true, Enabled: true}); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.svc.CreateChannel(ctx, model.Channel{Name: "tg", Type: "telegram", Enabled: true,
		Config: model.ChannelConfig{"bot_token": "SECRET", "chat_id": "42"}}); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.svc.CreateTarget(ctx, model.Target{Name: "api", Type: "http", Address: "http://127.0.0.1:1", Enabled: true}); err != nil {
		e.t.Fatal(err)
	}
}

var inlineCode = regexp.MustCompile(`(?i)<script>|<script [^>]*>[^<]|\sstyle=|\son[a-z]+=|<style`)

func TestPagesRender(t *testing.T) {
	e := newEnv(t)
	e.seed()
	for _, p := range []string{"/", "/targets/new", "/targets/1", "/targets/api", "/channels", "/channels/new", "/channels/1", "/channels/tg", "/incidents", "/settings"} {
		rec := e.get(p)
		e.want(rec, 200)
		body := rec.Body.String()
		if !strings.Contains(body, `<link rel="stylesheet" href="/static/style.css">`) || !strings.Contains(body, `<script src="/static/app.js" defer></script>`) {
			t.Errorf("%s: missing static assets", p)
		}
		if inlineCode.MatchString(body) {
			t.Errorf("%s: inline script/style/handler (A18): %q", p, inlineCode.FindString(body))
		}
		if strings.Contains(body, "csrf") || strings.Contains(body, "SECRET") {
			t.Errorf("%s: csrf placeholder or secret in page", p)
		}
		refresh := strings.Contains(body, `<meta http-equiv="refresh" content="15">`)
		if refresh != (p == "/") {
			t.Errorf("%s: meta refresh = %v", p, refresh)
		}
	}
	if body := e.get("/").Body.String(); !strings.Contains(body, `badge-unknown`) || !strings.Contains(body, `href="/targets/1"`) ||
		!strings.Contains(body, "1 of 1 active, 0 down") {
		t.Errorf("status page content: %s", body)
	}
	tp := e.get("/targets/1").Body.String()
	for _, want := range []string{`data-group="tls"`, `name="tls.expiry_days"`, `name="tls.server_name"`, `name="channels" value="tg"`, "Check now", `data-confirm="Delete target api and its history?"`} {
		if !strings.Contains(tp, want) {
			t.Errorf("target page lacks %q", want)
		}
	}
	cp := e.get("/channels/tg").Body.String()
	for _, want := range []string{`name="telegram.bot_token" value="" placeholder="•••••• (set — leave blank to keep)"`, `name="clear.telegram.bot_token"`,
		`value="42"`, `data-group="viber_turbosms"`, `name="webhook.headers"`, "Send test"} {
		if !strings.Contains(cp, want) {
			t.Errorf("channel page lacks %q", want)
		}
	}
	rec := e.get("/static/style.css")
	e.want(rec, 200)
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/css") {
		t.Errorf("style.css content type %q", ct)
	}
	e.want(e.get("/static/app.js"), 200)
	e.want(e.get("/targets/999"), 404)
	e.want(e.get("/channels/nope"), 404)
	if msg := e.get("/?msg=Saved.").Body.String(); !strings.Contains(msg, `<div class="flash" role="status">Saved.</div>`) {
		t.Errorf("flash not rendered")
	}
	if msg := e.get("/?msg=%3Cb%3Ex&e=1").Body.String(); !strings.Contains(msg, `flash flash-error`) || strings.Contains(msg, "<b>x") {
		t.Errorf("error flash not rendered or not escaped")
	}
}

func targetForm(kv ...string) url.Values {
	v := url.Values{"enabled": {"1"}, "http.follow_redirects": {"1"}}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Add(kv[i], kv[i+1])
	}
	return v
}

func TestTargetForms(t *testing.T) {
	e := newEnv(t)
	e.seed()
	rec := e.post("/targets", targetForm("name", "web", "type", "http", "address", "https://example.com",
		"http.path", "/healthz", "http.expect_status", "200,204", "http.headers", "X-A: 1\nX-B: two",
		"interval_s", "30", "timeout_s", "", "channels", "tg",
		// Fields of other groups are submitted too but ignored (A8/A9).
		"icmp.packets", "7", "tls.server_name", "ignored"))
	loc := e.redirectTo(rec, "/targets/")
	if !strings.Contains(loc, "msg=") {
		t.Fatalf("no flash in %q", loc)
	}
	tg, err := e.svc.GetTarget(bg, "web")
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := store.FindTarget(bg, e.db, "web")
	if tg.Params.HTTPPath() != "/healthz" || tg.Params.ExpectStatus != "200,204" || tg.Params.Headers["X-B"] != model.Mask ||
		stored.Params.Headers["X-B"] != "two" ||
		*tg.IntervalS != 30 || tg.TimeoutS != nil || !tg.Enabled || len(tg.Channels) != 1 || tg.Channels[0] != "tg" ||
		tg.Params.Packets != 0 || tg.Params.ServerName != "" || !tg.Params.Follow() {
		t.Fatalf("created %+v", tg)
	}
	page := e.get(loc).Body.String()
	if !strings.Contains(page, "created") || !strings.Contains(page, `value="/healthz"`) {
		t.Fatalf("target page after create: %s", page)
	}

	// TLS target with its own params group.
	e.redirectTo(e.post("/targets", targetForm("name", "cert", "type", "tls", "address", "example.com",
		"tls.expiry_days", "21", "tls.server_name", "www.example.com", "tls.insecure_skip_verify", "1")), "/targets/")
	tl, _ := e.svc.GetTarget(bg, "cert")
	if *tl.Params.ExpiryDays != 21 || tl.Params.ServerName != "www.example.com" || !tl.Params.InsecureSkipVerify {
		t.Fatalf("tls params %+v", tl.Params)
	}

	// Update: disable, switch to tcp, drop channels (→ defaults).
	e.redirectTo(e.post("/targets/web", url.Values{"name": {"web"}, "type": {"tcp"}, "address": {"example.com:443"}}), "/targets/")
	tg, _ = e.svc.GetTarget(bg, "web")
	if tg.Enabled || tg.Type != "tcp" || len(tg.Channels) != 0 || tg.Params.Path != nil || tg.IntervalS != nil {
		t.Fatalf("updated %+v", tg)
	}

	// Validation errors re-render the form with the typed values and 400.
	rec = e.post("/targets", targetForm("name", "bad name", "type", "http", "address", "http://x"))
	e.want(rec, 400)
	if b := rec.Body.String(); !strings.Contains(b, `class="error-box"`) || !strings.Contains(b, `value="bad name"`) || !strings.Contains(b, "invalid name") {
		t.Fatalf("error re-render: %s", b)
	}
	rec = e.post("/targets", targetForm("name", "web", "type", "http", "address", "http://x"))
	e.want(rec, 400)
	if !strings.Contains(rec.Body.String(), "already exists") {
		t.Fatal("duplicate not reported")
	}
	rec = e.post("/targets/api", targetForm("name", "api", "type", "http", "address", "http://x", "interval_s", "abc"))
	e.want(rec, 400)
	if !strings.Contains(rec.Body.String(), "interval_s must be a whole number") || !strings.Contains(rec.Body.String(), "Recent results") {
		t.Fatal("edit error re-render")
	}

	// Check now (target on a closed port) → redirect with an error flash; nothing persisted.
	loc = e.redirectTo(e.post("/targets/api/check", nil), "/targets/api?")
	if !strings.Contains(loc, "e=1") || !strings.Contains(loc, "Check+failed") {
		t.Fatalf("check redirect %q", loc)
	}
	if rs, _ := e.svc.Results(bg, "api", 10); len(rs) != 0 {
		t.Fatal("check now persisted a result")
	}

	e.redirectTo(e.post("/targets/web/delete", nil), "/?msg=")
	if _, err := e.svc.GetTarget(bg, "web"); err == nil {
		t.Fatal("not deleted")
	}
}

func TestChannelForms(t *testing.T) {
	e := newEnv(t)
	// Create a telegram channel through the UI; other groups' fields are ignored.
	rec := e.post("/channels", url.Values{"name": {"ops"}, "type": {"telegram"}, "provider": {"turbosms"}, "enabled": {"1"},
		"is_default": {"1"}, "telegram.bot_token": {"T0KEN"}, "telegram.chat_id": {"-100"}, "email.host": {"smtp.x"}})
	e.redirectTo(rec, "/channels/")
	c, err := store.FindChannel(bg, e.db, "ops")
	if err != nil {
		t.Fatal(err)
	}
	if c.Config.Str("bot_token") != "T0KEN" || c.Config.Str("chat_id") != "-100" || c.Config.Str("host") != "" || !c.IsDefault || !c.Enabled {
		t.Fatalf("created %+v", c)
	}

	// Blank secret keeps the stored value.
	e.redirectTo(e.post("/channels/ops", url.Values{"name": {"ops"}, "type": {"telegram"}, "enabled": {"1"},
		"telegram.bot_token": {""}, "telegram.chat_id": {"-200"}}), "/channels/")
	c, _ = store.FindChannel(bg, e.db, "ops")
	if c.Config.Str("bot_token") != "T0KEN" || c.Config.Str("chat_id") != "-200" || c.IsDefault {
		t.Fatalf("after blank secret %+v", c)
	}
	// Clearing a required secret is a validation error, re-rendered.
	rec = e.post("/channels/ops", url.Values{"name": {"ops"}, "type": {"telegram"}, "telegram.chat_id": {"-200"}, "clear.telegram.bot_token": {"1"}})
	e.want(rec, 400)
	if !strings.Contains(rec.Body.String(), "bot_token is required") {
		t.Fatalf("clear error: %s", rec.Body.String())
	}

	// Email: optional password can be cleared with the checkbox.
	e.redirectTo(e.post("/channels", url.Values{"name": {"mail"}, "type": {"email"}, "enabled": {"1"}, "email.host": {"smtp.example.com"},
		"email.port": {"465"}, "email.password": {"pw"}, "email.from": {"a@x"}, "email.to": {"b@x"}, "email.tls_mode": {"tls"}}), "/channels/")
	e.redirectTo(e.post("/channels/mail", url.Values{"name": {"mail"}, "type": {"email"}, "email.host": {"smtp.example.com"},
		"email.from": {"a@x"}, "email.to": {"b@x"}, "email.password": {""}, "clear.email.password": {"1"}}), "/channels/")
	c, _ = store.FindChannel(bg, e.db, "mail")
	if c.Config.Str("password") != "" || c.Config.Str("host") != "smtp.example.com" || c.Enabled {
		t.Fatalf("after clear %+v", c)
	}

	// SMS via Twilio: provider selects the group.
	e.redirectTo(e.post("/channels", url.Values{"name": {"sms"}, "type": {"sms"}, "provider": {"twilio"}, "enabled": {"1"},
		"sms_twilio.account_sid": {"AC1"}, "sms_twilio.auth_token": {"tw"}, "sms_twilio.from": {"+1"}, "sms_twilio.to": {"+2,+3"},
		"sms_turbosms.token": {"ignored"}}), "/channels/")
	c, _ = store.FindChannel(bg, e.db, "sms")
	if c.Provider() != "twilio" || c.Config.Str("auth_token") != "tw" || c.Config.Str("token") != "" {
		t.Fatalf("twilio %+v", c)
	}

	// Webhook headers: "K: V" lines, masked on render, "********" keeps.
	e.redirectTo(e.post("/channels", url.Values{"name": {"hook"}, "type": {"webhook"}, "enabled": {"1"},
		"webhook.url": {"https://h.example/x"}, "webhook.headers": {"Authorization: Bearer abc\nX-Env: prod"}}), "/channels/")
	page := e.get("/channels/hook").Body.String()
	if strings.Contains(page, "Bearer abc") || !strings.Contains(page, "Authorization: ********") {
		t.Fatalf("headers not masked: %s", page)
	}
	e.redirectTo(e.post("/channels/hook", url.Values{"name": {"hook"}, "type": {"webhook"}, "enabled": {"1"},
		"webhook.url": {"https://h.example/x"}, "webhook.headers": {"Authorization: ********\nX-Env: stage"}}), "/channels/")
	c, _ = store.FindChannel(bg, e.db, "hook")
	if h := c.Config.Headers(); h["Authorization"] != "Bearer abc" || h["X-Env"] != "stage" {
		t.Fatalf("headers %v", h)
	}

	// Validation error on create re-renders with typed values.
	rec = e.post("/channels", url.Values{"name": {"x"}, "type": {"telegram"}, "telegram.chat_id": {"777"}})
	e.want(rec, 400)
	if !strings.Contains(rec.Body.String(), `value="777"`) || !strings.Contains(rec.Body.String(), "bot_token is required") {
		t.Fatalf("re-render: %s", rec.Body.String())
	}

	// Send test (log channel) → flash; failing channel → error flash.
	e.redirectTo(e.post("/channels", url.Values{"name": {"console"}, "type": {"log"}, "enabled": {"1"}}), "/channels/")
	loc := e.redirectTo(e.post("/channels/console/test", nil), "/channels?msg=Test+sent")
	if strings.Contains(loc, "e=1") {
		t.Fatalf("test flash %q", loc)
	}
	loc = e.redirectTo(e.post("/channels/hook/test", url.Values{"back": {"channel"}}), "/channels/")
	if !strings.Contains(loc, "e=1") || !strings.Contains(loc, "Test+failed") {
		t.Fatalf("failed test flash %q", loc)
	}

	e.redirectTo(e.post("/channels/console/delete", nil), "/channels?msg=")
}

func TestSettingsForm(t *testing.T) {
	e := newEnv(t)
	interval := 20
	if _, err := e.svc.CreateTarget(bg, model.Target{Name: "fast", Type: "http", Address: "http://x", Enabled: true, IntervalS: &interval}); err != nil {
		t.Fatal(err)
	}
	form := url.Values{}
	for k, v := range model.DefaultSettings().KV() {
		form.Set(k, v)
	}
	form.Set("default_timeout_s", "25")
	rec := e.post("/settings", form)
	e.want(rec, 400)
	b := rec.Body.String()
	if !strings.Contains(b, "settings would make targets invalid") || !strings.Contains(b, "<strong>fast</strong>: timeout 25s must be less than interval 20s") ||
		!strings.Contains(b, `value="25"`) {
		t.Fatalf("A19 page: %s", b)
	}
	form.Set("default_timeout_s", "15")
	form.Set("instance_name", "prod-vpc")
	e.redirectTo(e.post("/settings", form), "/settings?msg=")
	s, _ := e.svc.GetSettings(bg)
	if s.DefaultTimeoutS != 15 || s.InstanceName != "prod-vpc" {
		t.Fatalf("settings %+v", s)
	}
	if !strings.Contains(e.get("/").Body.String(), `<a class="brand" href="/">prod-vpc</a>`) {
		t.Fatal("instance name not in header")
	}
}

func TestCrossSiteFormRejected(t *testing.T) {
	e := newEnv(t)
	req := httptest.NewRequest("POST", origin+"/targets", strings.NewReader("name=x&type=http&address=http://x"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	e.want(rec, 403)
	if ts, _ := e.svc.ListTargets(bg); len(ts) != 0 {
		t.Fatal("cross-site form created a target")
	}
	req = httptest.NewRequest("GET", "http://evil.example/", nil)
	rec = httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	e.want(rec, 403)
}

// L1: a UI post with neither Origin nor Sec-Fetch-Site (old browser, script)
// is rejected; the API keeps accepting such requests (the CLI sends neither).
func TestFormPostWithoutBrowserSignalRejected(t *testing.T) {
	e := newEnv(t)
	req := httptest.NewRequest("POST", origin+"/targets", strings.NewReader("name=x&type=http&address=http://x"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	e.want(rec, 403)
	if ts, _ := e.svc.ListTargets(bg); len(ts) != 0 {
		t.Fatal("form post without browser signal created a target")
	}
	req = httptest.NewRequest("POST", origin+"/api/v1/targets", strings.NewReader(`{"name":"x","address":"http://x"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	e.want(rec, 201)
}

// Regression: saving the edit form unchanged except the interval must not
// reset a DOWN target created via the API without explicit defaults (path,
// expect_status, follow_redirects) nor drop its masked secret header.
func TestUnchangedFormSaveKeepsState(t *testing.T) {
	e := newEnv(t)
	e.seed()
	tg, err := e.svc.CreateTarget(bg, model.Target{Name: "web", Type: "http", Address: "https://user:pw@example.com", Enabled: true,
		Params: model.Params{Headers: map[string]string{"Authorization": "Bearer s3cret"}}})
	if err != nil {
		t.Fatal(err)
	}
	now := e.svc.Clock().UTC()
	incID, err := store.OpenIncident(bg, e.db, tg.ID, now, "HTTP 503")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveState(bg, e.db, model.TargetState{TargetID: tg.ID, State: model.StateDown, ConsecutiveFailures: 3, StateChangedAt: now}); err != nil {
		t.Fatal(err)
	}
	page := e.get("/targets/web").Body.String()
	if strings.Contains(page, "s3cret") || !strings.Contains(page, "Authorization: ********") || strings.Contains(e.get("/").Body.String(), "user:pw") {
		t.Fatalf("secret header or query token shown in UI")
	}
	// What the browser submits for the rendered form, with only the interval changed.
	e.redirectTo(e.post("/targets/web", targetForm("name", "web", "type", "http", "address", tg.Address,
		"http.path", "/health", "http.expect_status", "", "http.headers", "Authorization: ********\n", "interval_s", "120")), "/targets/")
	in, err := store.GetIncident(bg, e.db, incID)
	if err != nil || !in.Open() {
		t.Fatalf("incident closed by an unchanged save: %+v %v", in, err)
	}
	st, _ := store.GetState(bg, e.db, tg.ID)
	var alerts int
	e.db.QueryRow("SELECT COUNT(*) FROM alerts").Scan(&alerts)
	stored, _ := store.FindTarget(bg, e.db, "web")
	if st.State != model.StateDown || alerts != 0 || *stored.IntervalS != 120 || stored.Params.Headers["Authorization"] != "Bearer s3cret" {
		t.Fatalf("state %s, alerts %d, stored %+v", st.State, alerts, stored)
	}
	// Removing the header line removes the header.
	e.redirectTo(e.post("/targets/web", targetForm("name", "web", "type", "http", "address", tg.Address,
		"http.path", "/health", "interval_s", "120")), "/targets/")
	if stored, _ = store.FindTarget(bg, e.db, "web"); len(stored.Params.Headers) != 0 {
		t.Fatalf("header not removed: %v", stored.Params.Headers)
	}
}
