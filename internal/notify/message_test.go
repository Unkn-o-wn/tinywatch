package notify

import (
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"healthcheck/internal/model"
)

func TestMessagesGolden(t *testing.T) {
	s := model.DefaultSettings()
	s.Timezone, s.InstanceName = "Europe/Kyiv", "prod"
	tg := model.Target{Name: "api", Type: model.TypeHTTP, Address: "https://api.example.com"}
	start := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	cause := "HTTP 503 Service Unavailable"

	cases := []struct {
		name                string
		m                   Message
		subject, body, smsB string
	}{
		{
			name:    "down",
			m:       Down(tg, cause, start, s),
			subject: "[health_check prod] DOWN: api",
			body:    "🔴 DOWN: api [prod]\nhttps://api.example.com/health\nCause: HTTP 503 Service Unavailable\nSince: 2026-12-09 10:00:00 EET",
			smsB:    "DOWN api: HTTP 503 Service Unavailable (https://api.example.com/health) since 10:00",
		},
		{
			name:    "recovered",
			m:       Recovered(tg, cause, start, start.Add(3*time.Minute+12*time.Second), s),
			subject: "[health_check prod] RECOVERED: api (down 3m 12s)",
			body:    "✅ RECOVERED: api [prod]\nhttps://api.example.com/health\nDowntime: 3m 12s\nCause was: HTTP 503 Service Unavailable\nRecovered: 2026-12-09 10:03:12 EET",
			smsB:    "RECOVERED api after 3m 12s (https://api.example.com/health)",
		},
		{
			name:    "reminder",
			m:       Reminder(tg, "timeout after 10s", start, start.Add(time.Hour+2*time.Minute+3*time.Second), s),
			subject: "[health_check prod] STILL DOWN: api (1h 2m 3s)",
			body:    "🔴 STILL DOWN: api [prod]\nhttps://api.example.com/health\nDown for: 1h 2m 3s (since 2026-12-09 10:00:00 EET)\nLast error: timeout after 10s",
			smsB:    "STILL DOWN api for 1h 2m 3s: timeout after 10s",
		},
		{
			name:    "test",
			m:       Test(model.Channel{Name: "ops", Type: model.ChannelTelegram}, start, s),
			subject: "[health_check prod] Test notification",
			body:    "🧪 TEST: health_check notification [prod]\nChannel: ops (telegram)\nSent: 2026-12-09 10:00:00 EET\nIf you see this, the channel works.",
			smsB:    "TEST health_check: channel ops OK",
		},
	}
	for _, c := range cases {
		if c.m.Subject != c.subject {
			t.Errorf("%s subject:\n got %q\nwant %q", c.name, c.m.Subject, c.subject)
		}
		if c.m.Body != c.body {
			t.Errorf("%s body:\n got %q\nwant %q", c.name, c.m.Body, c.body)
		}
		if c.m.SMSBody != c.smsB {
			t.Errorf("%s sms:\n got %q\nwant %q", c.name, c.m.SMSBody, c.smsB)
		}
		if c.m.Kind != c.name {
			t.Errorf("%s kind %q", c.name, c.m.Kind)
		}
	}
}

func TestMessagesNoInstanceUTC(t *testing.T) {
	s := model.DefaultSettings()
	tcp := model.Target{Name: "db", Type: model.TypeTCP, Address: "10.0.0.5:5432"}
	m := Down(tcp, "connection refused", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), s)
	if m.Subject != "[health_check] DOWN: db" || m.Body != "🔴 DOWN: db\n10.0.0.5:5432\nCause: connection refused\nSince: 2026-01-02 03:04:05 UTC" || m.Target != "db" {
		t.Fatalf("%+v", m)
	}
}

func TestSMSTruncationAndASCII(t *testing.T) {
	s := model.DefaultSettings()
	tg := model.Target{Name: "api", Type: model.TypeICMP, Address: "10.0.0.1"}
	m := Down(tg, "Помилка\n"+strings.Repeat("x", 300), time.Now(), s)
	if len(m.SMSBody) != 160 || !strings.HasSuffix(m.SMSBody, "...") || !strings.HasPrefix(m.SMSBody, "DOWN api: ??????? xxx") {
		t.Fatalf("%d %q", len(m.SMSBody), m.SMSBody)
	}
	for _, r := range m.SMSBody {
		if r > 126 || r == '\n' {
			t.Fatalf("non-ASCII or newline in %q", m.SMSBody)
		}
	}
	if got := SMS("short ✅"); got != "short ?" {
		t.Fatal(got)
	}
}

func TestFormatDuration(t *testing.T) {
	cases := map[time.Duration]string{
		0:                              "0s",
		45 * time.Second:               "45s",
		3*time.Minute + 12*time.Second: "3m 12s",
		time.Hour + 2*time.Minute + 3*time.Second:      "1h 2m 3s",
		52*time.Hour + 10*time.Minute + 30*time.Second: "2d 4h 10m",
		time.Hour + 3*time.Second:                      "1h 3s",
		1500 * time.Millisecond:                        "1s",
	}
	for d, want := range cases {
		if got := FormatDuration(d); got != want {
			t.Errorf("%v: got %q want %q", d, got, want)
		}
	}
}

// M1: credentials in the target URL never reach a notification.
func TestMessagesHideURLCredentials(t *testing.T) {
	s := model.DefaultSettings()
	tg := model.Target{Name: "api", Type: model.TypeHTTP, Address: "https://u:pw@api.example.com/s?token=T0K", Params: model.Params{Path: new(string)}}
	start := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	for _, m := range []Message{Down(tg, "x", start, s), Recovered(tg, "x", start, start.Add(time.Minute), s), Reminder(tg, "x", start, start.Add(time.Hour), s)} {
		all := m.Subject + m.Body + m.SMSBody
		if strings.Contains(all, "pw") || strings.Contains(all, "T0K") || !strings.Contains(m.Body, "https://api.example.com/s?…") {
			t.Fatalf("%s leaks or lacks the display URL:\n%s", m.Kind, m.Body)
		}
	}
}
