package notify

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"healthcheck/internal/model"
)

type fakeReq struct {
	method, path string
	header       http.Header
	body         []byte
}

type fakeResp struct {
	status int
	body   string
}

// fakeProvider replies with resps in order (the last one repeats) and records requests.
func fakeProvider(t *testing.T, resps ...fakeResp) (*httptest.Server, func() []fakeReq) {
	t.Helper()
	var mu sync.Mutex
	var reqs []fakeReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		i := len(reqs)
		reqs = append(reqs, fakeReq{r.Method, r.URL.Path, r.Header.Clone(), b})
		mu.Unlock()
		resp := resps[min(i, len(resps)-1)]
		w.WriteHeader(resp.status)
		io.WriteString(w, resp.body)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []fakeReq { mu.Lock(); defer mu.Unlock(); return append([]fakeReq(nil), reqs...) }
}

var msg = Message{Kind: "down", Subject: "[health_check] DOWN: api", Body: "🔴 DOWN: api\nhttp://x/health", SMSBody: "DOWN api", Target: "api", IncidentID: 9}

func newNotifier(t *testing.T, ch model.Channel) Notifier {
	t.Helper()
	ch.Name = "c"
	n, err := New(ch, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func decodeJSON(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("body %q: %v", b, err)
	}
	return m
}

type adapterCase struct {
	name   string
	ch     func(base string) model.Channel
	ok     string
	verify func(t *testing.T, r fakeReq)
}

var adapterCases = []adapterCase{
	{
		name: "telegram",
		ch: func(base string) model.Channel {
			return model.Channel{Type: "telegram", Config: model.ChannelConfig{"bot_token": "123:abc", "chat_id": "-42", "api_base": base}}
		},
		ok: `{"ok":true,"result":{}}`,
		verify: func(t *testing.T, r fakeReq) {
			b := decodeJSON(t, r.body)
			if r.method != "POST" || r.path != "/bot123:abc/sendMessage" || b["chat_id"] != "-42" || b["text"] != msg.Body ||
				b["disable_web_page_preview"] != true || b["parse_mode"] != nil {
				t.Fatalf("%s %s %v", r.method, r.path, b)
			}
		},
	},
	{
		name: "viber-bot",
		ch: func(base string) model.Channel {
			return model.Channel{Type: "viber", Config: model.ChannelConfig{"provider": "bot", "auth_token": "vtok", "receiver": "u1", "api_base": base}}
		},
		ok: `{"status":0,"status_message":"ok"}`,
		verify: func(t *testing.T, r fakeReq) {
			b := decodeJSON(t, r.body)
			sender, _ := b["sender"].(map[string]any)
			if r.path != "/pa/send_message" || r.header.Get("X-Viber-Auth-Token") != "vtok" || b["receiver"] != "u1" ||
				b["type"] != "text" || b["text"] != msg.Body || sender["name"] != "Health Check" {
				t.Fatalf("%s %v %v", r.path, r.header, b)
			}
		},
	},
	{
		name: "viber-turbosms",
		ch: func(base string) model.Channel {
			return model.Channel{Type: "viber", Config: model.ChannelConfig{"token": "ttok", "sender": "Brand", "recipients": "380671234567, 380501112233", "api_base": base}}
		},
		ok: `{"response_code":800,"response_status":"SUCCESS_MESSAGE_ACCEPTED","response_result":[]}`,
		verify: func(t *testing.T, r fakeReq) {
			b := decodeJSON(t, r.body)
			v, _ := b["viber"].(map[string]any)
			rc, _ := b["recipients"].([]any)
			if r.path != "/message/send.json" || r.header.Get("Authorization") != "Bearer ttok" || len(rc) != 2 || rc[1] != "380501112233" ||
				v["sender"] != "Brand" || v["text"] != msg.Body || b["sms"] != nil {
				t.Fatalf("%s %v %v", r.path, r.header, b)
			}
		},
	},
	{
		name: "sms-turbosms",
		ch: func(base string) model.Channel {
			return model.Channel{Type: "sms", Config: model.ChannelConfig{"token": "ttok", "sender": "Brand", "recipients": "380671234567", "api_base": base}}
		},
		ok: `{"response_code":0,"response_status":"OK","response_result":[]}`,
		verify: func(t *testing.T, r fakeReq) {
			b := decodeJSON(t, r.body)
			s, _ := b["sms"].(map[string]any)
			if r.path != "/message/send.json" || r.header.Get("Authorization") != "Bearer ttok" || s["text"] != msg.SMSBody || s["sender"] != "Brand" {
				t.Fatalf("%s %v", r.path, b)
			}
		},
	},
	{
		name: "sms-twilio",
		ch: func(base string) model.Channel {
			return model.Channel{Type: "sms", Config: model.ChannelConfig{"provider": "twilio", "account_sid": "AC1", "auth_token": "tw", "from": "+15550000", "to": "+380671234567", "api_base": base}}
		},
		ok: `{"sid":"SM1"}`,
		verify: func(t *testing.T, r fakeReq) {
			form, _ := url.ParseQuery(string(r.body))
			req := &http.Request{Header: r.header}
			u, p, _ := req.BasicAuth()
			if r.path != "/2010-04-01/Accounts/AC1/Messages.json" || u != "AC1" || p != "tw" || form.Get("To") != "+380671234567" ||
				form.Get("From") != "+15550000" || form.Get("Body") != msg.SMSBody || !strings.HasPrefix(r.header.Get("Content-Type"), "application/x-www-form-urlencoded") {
				t.Fatalf("%s %v %v", r.path, r.header, form)
			}
		},
	},
	{
		name: "webhook",
		ch: func(base string) model.Channel {
			return model.Channel{Type: "webhook", Config: model.ChannelConfig{"url": base + "/hook", "headers": map[string]any{"X-Key": "k1"}}}
		},
		ok: ``,
		verify: func(t *testing.T, r fakeReq) {
			b := decodeJSON(t, r.body)
			if r.path != "/hook" || r.header.Get("X-Key") != "k1" || b["kind"] != "down" || b["subject"] != msg.Subject || b["text"] != msg.Body ||
				b["sms_text"] != msg.SMSBody || b["target"] != "api" || b["incident_id"] != float64(9) {
				t.Fatalf("%s %v %v", r.path, r.header, b)
			}
		},
	},
}

func TestAdaptersRequestAndClassification(t *testing.T) {
	for _, c := range adapterCases {
		t.Run(c.name, func(t *testing.T) {
			srv, reqs := fakeProvider(t, fakeResp{200, c.ok})
			if err := newNotifier(t, c.ch(srv.URL)).Send(context.Background(), msg); err != nil {
				t.Fatalf("success case: %v", err)
			}
			c.verify(t, reqs()[0])

			for _, st := range []struct {
				status    int
				permanent bool
			}{{429, false}, {500, false}, {503, false}, {401, true}, {400, true}, {302, true}, {304, true}} {
				srv, _ := fakeProvider(t, fakeResp{st.status, `{"ok":false,"error_code":` + itoa(st.status) + `,"description":"x"}`})
				err := newNotifier(t, c.ch(srv.URL)).Send(context.Background(), msg)
				if err == nil || IsPermanent(err) != st.permanent {
					t.Errorf("status %d: err=%v permanent=%v", st.status, err, IsPermanent(err))
				}
			}
			// Network error is retryable and never leaks the token in the URL.
			dead := httptest.NewServer(http.NotFoundHandler())
			dead.Close()
			err := newNotifier(t, c.ch(dead.URL)).Send(context.Background(), msg)
			if err == nil || IsPermanent(err) || strings.Contains(err.Error(), "123:abc") {
				t.Errorf("network error: %v", err)
			}
		})
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestTelegramOKFalse(t *testing.T) {
	srv, _ := fakeProvider(t, fakeResp{200, `{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked"}`})
	err := newNotifier(t, adapterCases[0].ch(srv.URL)).Send(context.Background(), msg)
	if !IsPermanent(err) || !strings.Contains(err.Error(), "403") {
		t.Fatal(err)
	}
}

func TestViberBotStatus(t *testing.T) {
	ch := adapterCases[1].ch
	srv, _ := fakeProvider(t, fakeResp{200, `{"status":12,"status_message":"tooManyRequests"}`})
	if err := newNotifier(t, ch(srv.URL)).Send(context.Background(), msg); err == nil || IsPermanent(err) {
		t.Fatalf("rate limit should be retryable: %v", err)
	}
	srv, _ = fakeProvider(t, fakeResp{200, `{"status":2,"status_message":"invalidAuthToken"}`})
	if err := newNotifier(t, ch(srv.URL)).Send(context.Background(), msg); !IsPermanent(err) {
		t.Fatalf("bad token should be permanent: %v", err)
	}
}

func TestTurboSMSResponseCodes(t *testing.T) {
	ch := adapterCases[3].ch
	cases := []struct {
		body      string
		ok, perm  bool
		errSubstr string
	}{
		{`{"response_code":800,"response_status":"SUCCESS_MESSAGE_ACCEPTED"}`, true, false, ""},
		{`{"response_code":802,"response_status":"SUCCESS_MESSAGE_PARTIAL_ACCEPTED","response_result":[{"response_code":406}]}`, true, false, ""},
		{`{"response_code":105,"response_status":"INVALID_TOKEN"}`, false, true, "TurboSMS response_code=105 INVALID_TOKEN"},
		{`<html>gateway</html>`, false, false, "non-JSON"},
	}
	for _, c := range cases {
		srv, _ := fakeProvider(t, fakeResp{200, c.body})
		err := newNotifier(t, ch(srv.URL)).Send(context.Background(), msg)
		if (err == nil) != c.ok || IsPermanent(err) != c.perm || (err != nil && !strings.Contains(err.Error(), c.errSubstr)) {
			t.Errorf("%s: %v", c.body, err)
		}
	}
}

func TestTwilioPerRecipient(t *testing.T) {
	srv, reqs := fakeProvider(t, fakeResp{201, `{"sid":"SM1"}`})
	ch := model.Channel{Type: "sms", Config: model.ChannelConfig{"provider": "twilio", "account_sid": "AC1", "auth_token": "tw", "from": "+1", "to": "+2, +3", "api_base": srv.URL}}
	if err := newNotifier(t, ch).Send(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if r := reqs(); len(r) != 2 {
		t.Fatalf("want 2 requests, got %d", len(r))
	}
}

func TestLogNotifier(t *testing.T) {
	var buf strings.Builder
	n, err := New(model.Channel{Name: "console", Type: "log"}, nil, slog.New(slog.NewTextHandler(&buf, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Send(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if out := buf.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, "msg=notification") || !strings.Contains(out, "kind=down") {
		t.Fatal(out)
	}
}

func TestNewInvalidConfig(t *testing.T) {
	_, err := New(model.Channel{Name: "t", Type: "telegram", Config: model.ChannelConfig{"chat_id": "1"}}, nil, nil)
	if !IsPermanent(err) {
		t.Fatal(err)
	}
}

func emailChannel(addr, mode string) model.Channel {
	host, port, _ := net.SplitHostPort(addr)
	return model.Channel{Name: "mail", Type: "email", Config: model.ChannelConfig{
		"host": host, "port": port, "username": "user", "password": "pw", "from": "hc@example.com",
		"to": "a@example.com, b@example.com", "tls_mode": mode,
	}}
}

func sendEmail(t *testing.T, ch model.Channel, pool any) error {
	t.Helper()
	n := newNotifier(t, ch)
	if pool != nil {
		n.(*email).tlsConfig = pool.(*tls.Config)
	}
	return n.Send(context.Background(), msg)
}

func TestEmail(t *testing.T) {
	cert, pool := testCert(t)
	tlsConf := &tls.Config{Certificates: []tls.Certificate{cert}}
	clientTLS := &tls.Config{RootCAs: pool}

	for _, mode := range []string{"none", "tls", "starttls"} {
		t.Run(mode, func(t *testing.T) {
			f := &fakeSMTP{tlsConf: tlsConf, starttls: mode == "starttls"}
			startSMTP(t, f, mode == "tls")
			if err := sendEmail(t, emailChannel(f.addr, mode), clientTLS); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.authUser != "user" || f.authPass != "pw" || !strings.Contains(f.from, "hc@example.com") || len(f.rcpts) != 2 {
				t.Fatalf("envelope: %+v", f)
			}
			if f.usedTLS != (mode != "none") {
				t.Fatalf("usedTLS=%v", f.usedTLS)
			}
			head, body, _ := strings.Cut(f.data, "\n\n") // DotReader yields LF line endings
			var subj string
			for _, line := range strings.Split(head, "\n") {
				if v, ok := strings.CutPrefix(line, "Subject: "); ok {
					subj, _ = new(mime.WordDecoder).DecodeHeader(v)
				}
			}
			for _, h := range []string{"From: hc@example.com", "To: a@example.com, b@example.com", "Date: ", "Content-Type: text/plain; charset=UTF-8"} {
				if !strings.Contains(head, h) {
					t.Errorf("missing header %q in %q", h, head)
				}
			}
			decoded, _ := io.ReadAll(quotedprintable.NewReader(strings.NewReader(body)))
			if subj != msg.Subject || strings.TrimSpace(strings.ReplaceAll(string(decoded), "\r\n", "\n")) != msg.Body {
				t.Fatalf("subject %q body %q", subj, decoded)
			}
		})
	}

	t.Run("utf8 subject is Q-encoded", func(t *testing.T) {
		e := newEmail(emailChannel("127.0.0.1:25", "none").Config)
		raw := string(e.compose(Message{Subject: "✅ RECOVERED", Body: "x"}))
		if !strings.Contains(raw, "Subject: =?utf-8?q?") {
			t.Fatal(raw)
		}
	})

	t.Run("starttls required but not offered", func(t *testing.T) {
		f := &fakeSMTP{tlsConf: tlsConf}
		startSMTP(t, f, false)
		if err := sendEmail(t, emailChannel(f.addr, "starttls"), clientTLS); !IsPermanent(err) {
			t.Fatalf("want permanent, got %v", err)
		}
	})

	t.Run("smtp 5xx permanent, 4xx retryable", func(t *testing.T) {
		for code, perm := range map[int]bool{550: true, 451: false} {
			f := &fakeSMTP{tlsConf: tlsConf, rcptCode: code}
			startSMTP(t, f, false)
			err := sendEmail(t, emailChannel(f.addr, "none"), nil)
			if err == nil || IsPermanent(err) != perm {
				t.Errorf("rcpt %d: %v", code, err)
			}
		}
	})

	t.Run("connection refused retryable", func(t *testing.T) {
		l, _ := net.Listen("tcp", "127.0.0.1:0")
		addr := l.Addr().String()
		l.Close()
		if err := sendEmail(t, emailChannel(addr, "none"), nil); err == nil || IsPermanent(err) {
			t.Fatal(err)
		}
	})
}

// L4: provider redirects are not followed (the request and its token stay
// with the named host); the 3xx is a permanent error.
func TestProviderRedirectNotFollowed(t *testing.T) {
	other, otherReqs := fakeProvider(t, fakeResp{200, "ok"})
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	}))
	t.Cleanup(redir.Close)
	n, err := New(model.Channel{Name: "w", Type: model.ChannelWebhook, Config: model.ChannelConfig{"url": redir.URL + "/hook"}},
		NewHTTPClient(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	err = n.Send(context.Background(), msg)
	if err == nil || !IsPermanent(err) || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("redirect: %v", err)
	}
	if len(otherReqs()) != 0 {
		t.Fatal("redirect was followed")
	}
}
