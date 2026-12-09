package model

import (
	"strings"
	"testing"
)

func ip(n int) *int       { return &n }
func sp(s string) *string { return &s }

func TestValidateName(t *testing.T) {
	for _, n := range []string{"api", "a", "A1.b_c-d", strings.Repeat("x", 64), "1a"} {
		if err := ValidateName(n); err != nil {
			t.Errorf("%q: %v", n, err)
		}
	}
	for _, n := range []string{"", "-a", ".a", "a b", "a/b", "123", strings.Repeat("x", 65), "é"} {
		if err := ValidateName(n); !IsValidation(err) {
			t.Errorf("%q: expected validation error", n)
		}
	}
}

func TestEffectiveAndURL(t *testing.T) {
	s := DefaultSettings()
	tg := Target{Name: "a", Type: TypeHTTP, Address: "example.com/", TimeoutS: ip(5), ReminderM: ip(30)}
	e := tg.Effective(s)
	if e != (Effective{IntervalS: 60, TimeoutS: 5, FailureThreshold: 3, SuccessThreshold: 1, ReminderM: 30}) {
		t.Fatalf("%+v", e)
	}
	if u := tg.ProbeAddress(); u != "http://example.com/health" {
		t.Fatal(u)
	}
	tg.Params.Path = sp("")
	tg.Address = "https://h:8443/x?y=1"
	if u := tg.ProbeAddress(); u != "https://h:8443/x?y=1" {
		t.Fatal(u)
	}
	if a := (Target{Type: TypeTLS, Address: "example.com"}).ProbeAddress(); a != "example.com:443" {
		t.Fatal(a)
	}
	if a := (Target{Type: TypeTLS, Address: "[::1]"}).ProbeAddress(); a != "[::1]:443" {
		t.Fatal(a)
	}
}

func TestValidateTarget(t *testing.T) {
	s := DefaultSettings()
	ok := []Target{
		{Name: "a", Type: TypeHTTP, Address: "10.0.0.1:8080"},
		{Name: "a", Type: TypeHTTP, Address: "https://x/y?z=1", Params: Params{Path: sp("")}},
		{Name: "a", Type: TypeHTTP, Address: "x", Params: Params{ExpectStatus: "200,204, 300-399,5xx"}},
		{Name: "a", Type: TypeTCP, Address: "db:5432"},
		{Name: "a", Type: TypeTLS, Address: "example.com"},
		{Name: "a", Type: TypeICMP, Address: "10.0.0.1"},
		{Name: "a", Type: TypeICMP, Address: "::1"},
	}
	for _, tg := range ok {
		if err := ValidateTarget(tg, s); err != nil {
			t.Errorf("%+v: %v", tg, err)
		}
	}
	bad := map[string]Target{
		"type":     {Name: "a", Type: "dns", Address: "x"},
		"tcp port": {Name: "a", Type: TypeTCP, Address: "db"},
		"N7":       {Name: "a", Type: TypeHTTP, Address: "https://x/?a=1"},
		"expect":   {Name: "a", Type: TypeHTTP, Address: "x", Params: Params{ExpectStatus: "9xx"}},
		"interval": {Name: "a", Type: TypeHTTP, Address: "x", IntervalS: ip(5)},
		"reminder": {Name: "a", Type: TypeHTTP, Address: "x", ReminderM: ip(3)},
		"A1":       {Name: "a", Type: TypeHTTP, Address: "x", IntervalS: ip(10)},
		"icmp":     {Name: "a", Type: TypeICMP, Address: "host:80"},
		"empty":    {Name: "a", Type: TypeHTTP},
	}
	for name, tg := range bad {
		if err := ValidateTarget(tg, s); !IsValidation(err) {
			t.Errorf("%s: expected validation error, got %v", name, err)
		}
	}
	err := ValidateTarget(bad["A1"], s)
	if err.Error() != "timeout 10s must be less than interval 10s" {
		t.Fatal(err)
	}
}

func TestStatusSpec(t *testing.T) {
	rs, err := ParseStatusSpec("200,204,300-302,5xx")
	if err != nil {
		t.Fatal(err)
	}
	for code, want := range map[int]bool{200: true, 201: false, 204: true, 301: true, 303: false, 503: true} {
		if MatchStatus(rs, code) != want {
			t.Errorf("%d", code)
		}
	}
	def, _ := ParseStatusSpec("")
	if !MatchStatus(def, 299) || MatchStatus(def, 300) {
		t.Fatal("default 2xx")
	}
}

func TestSettings(t *testing.T) {
	s := DefaultSettings()
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	kv := s.KV()
	kv["default_interval_s"] = "120"
	got := SettingsFromKV(kv)
	if got.DefaultIntervalS != 120 || got.Timezone != "UTC" {
		t.Fatalf("%+v", got)
	}
	for _, mut := range []func(*Settings){
		func(s *Settings) { s.DefaultIntervalS = 5 },
		func(s *Settings) { s.DefaultTimeoutS = 60 },
		func(s *Settings) { s.DefaultReminderM = 2 },
		func(s *Settings) { s.Timezone = "Mars/Base" },
		func(s *Settings) { s.InstanceName = strings.Repeat("x", 41) },
		func(s *Settings) { s.IncidentRetentionDays = 1 },
	} {
		c := DefaultSettings()
		mut(&c)
		if err := c.Validate(); !IsValidation(err) {
			t.Errorf("expected validation error for %+v", c)
		}
	}
	if err := s.Set("nope", "1"); err == nil {
		t.Fatal("unknown key accepted")
	}
	// A19: raising the default timeout makes an inheriting target invalid.
	s.DefaultTimeoutS = 30
	probs := EffectiveProblems([]Target{{Name: "x", IntervalS: ip(30)}, {Name: "y"}}, s)
	if len(probs) != 1 || probs[0].Name != "x" || probs[0].Error != "timeout 30s must be less than interval 30s" {
		t.Fatalf("%+v", probs)
	}
}

func TestMaskAndMerge(t *testing.T) {
	c := Channel{Name: "w", Type: ChannelWebhook, Config: ChannelConfig{
		"url": "https://h", "token": "s3cret", "password": "", "headers": map[string]any{"Authorization": "Bearer x"},
	}}
	m := c.Masked()
	if m.Config["token"] != Mask || m.Config["password"] != "" || m.Config.Headers()["Authorization"] != Mask || m.Config["url"] != "https://h/"+Mask {
		t.Fatalf("masked %+v", m.Config)
	}
	if c.Config["token"] != "s3cret" || c.Config.Headers()["Authorization"] != "Bearer x" {
		t.Fatal("Masked mutated original")
	}
	merged := MergeSecrets(c.Config, m.Config)
	if merged.Str("token") != "s3cret" || merged.Headers()["Authorization"] != "Bearer x" || merged.Str("url") != "https://h" {
		t.Fatalf("merge round trip %+v", merged)
	}
	merged = MergeSecrets(c.Config, ChannelConfig{"url": "https://h", "token": ""})
	if merged.Str("token") != "" || merged.Headers()["Authorization"] != "Bearer x" {
		t.Fatalf("clear/absent %+v", merged)
	}
	if n := MergeSecrets(nil, ChannelConfig{"token": Mask, "url": "https://h/" + Mask}); n.Str("token") != "" || n.Str("url") != "" {
		t.Fatal("N4: mask on new channel must become empty")
	}
}

// M2: the webhook URL is a secret; a masked URL keeps the stored one only
// when it is the masked form of that URL.
func TestWebhookURLMasking(t *testing.T) {
	prev := ChannelConfig{"url": "https://hooks.example.com/T0/B1/s3cret?k=v"}
	m := Channel{Type: ChannelWebhook, Config: prev}.Masked()
	if got := m.Config.Str("url"); got != "https://hooks.example.com/********" {
		t.Fatalf("masked url %q", got)
	}
	if got := MergeSecrets(prev, ChannelConfig{"url": m.Config.Str("url")}).Str("url"); got != prev.Str("url") {
		t.Fatalf("masked url not kept: %q", got)
	}
	if got := MergeSecrets(prev, ChannelConfig{}).Str("url"); got != prev.Str("url") {
		t.Fatalf("absent url not kept: %q", got)
	}
	if got := MergeSecrets(prev, ChannelConfig{"url": "https://other.example/********"}).Str("url"); got != "" {
		t.Fatalf("foreign masked url kept: %q", got)
	}
	if got := MergeSecrets(prev, ChannelConfig{"url": "https://new.example/x"}).Str("url"); got != "https://new.example/x" {
		t.Fatalf("new url %q", got)
	}
}

// M3: changing where a channel delivers drops the stored secrets.
func TestMergeSecretsDestinationChange(t *testing.T) {
	tg := ChannelConfig{"bot_token": "123:ABC", "chat_id": "1"}
	moved := MergeSecrets(tg, ChannelConfig{"bot_token": Mask, "chat_id": "1", "api_base": "https://evil.example"})
	if moved.Str("bot_token") != "" {
		t.Fatalf("telegram api_base change carried the token: %v", moved)
	}
	c := Channel{Name: "t", Type: ChannelTelegram, Config: moved}
	if err := ValidateChannel(c); err == nil || !strings.Contains(err.Error(), "bot_token is required") {
		t.Fatalf("want bot_token is required, got %v", err)
	}
	if kept := MergeSecrets(tg, ChannelConfig{"bot_token": Mask, "chat_id": "2"}); kept.Str("bot_token") != "123:ABC" {
		t.Fatalf("unchanged destination lost the token: %v", kept)
	}
	em := ChannelConfig{"host": "smtp.a", "from": "a@b", "to": "c@d", "password": "pw"}
	if m := MergeSecrets(em, ChannelConfig{"host": "smtp.evil", "from": "a@b", "to": "c@d"}); m.Str("password") != "" {
		t.Fatalf("email host change carried the password: %v", m)
	}
	wh := ChannelConfig{"url": "https://a/x", "headers": map[string]any{"Authorization": "Bearer s"}}
	if m := MergeSecrets(wh, ChannelConfig{"url": "https://b/x", "headers": map[string]any{"Authorization": Mask}}); m.Headers()["Authorization"] != "" {
		t.Fatalf("webhook url change carried headers: %v", m)
	}
}

func TestTargetDisplayAndHeaders(t *testing.T) {
	tg := Target{Type: TypeHTTP, Address: "https://user:pw@h.example/api?token=s3cret", Params: Params{Path: sp("")}}
	if got := tg.DisplayAddress(); got != "https://h.example/api?…" {
		t.Fatalf("display %q", got)
	}
	plain := Target{Type: TypeHTTP, Address: "https://h.example"}
	if got := plain.DisplayAddress(); got != plain.ProbeAddress() {
		t.Fatalf("plain display %q", got)
	}
	if got := (Target{Type: TypeTCP, Address: "db:5432"}).DisplayAddress(); got != "db:5432" {
		t.Fatal(got)
	}
	tg.Params.Headers = map[string]string{"Authorization": "Bearer x", "X-Empty": ""}
	m := tg.Masked()
	if m.Params.Headers["Authorization"] != Mask || m.Params.Headers["X-Empty"] != "" || tg.Params.Headers["Authorization"] != "Bearer x" {
		t.Fatalf("masked %v / %v", m.Params.Headers, tg.Params.Headers)
	}
	h := MergeHeaders(tg.Params.Headers, map[string]string{"Authorization": Mask, "X-New": "1"})
	if len(h) != 2 || h["Authorization"] != "Bearer x" || h["X-New"] != "1" {
		t.Fatalf("merged %v", h)
	}
}

func TestParamsNormalized(t *testing.T) {
	no, yes := false, true
	api := Params{}
	ui := Params{Path: sp("/health"), ExpectStatus: "2xx", FollowRedirects: &yes, Headers: map[string]string{}}
	eq := func(a, b Params, typ string) bool {
		x, y := a.Normalized(typ), b.Normalized(typ)
		return *x.Path == *y.Path && x.ExpectStatus == y.ExpectStatus && *x.FollowRedirects == *y.FollowRedirects && len(x.Headers) == len(y.Headers)
	}
	if !eq(api, ui, TypeHTTP) {
		t.Fatalf("defaults differ: %+v %+v", api.Normalized(TypeHTTP), ui.Normalized(TypeHTTP))
	}
	if eq(api, Params{FollowRedirects: &no}, TypeHTTP) || eq(api, Params{Path: sp("")}, TypeHTTP) {
		t.Fatal("real changes must differ")
	}
	if n := (Params{Packets: 3}).Normalized(TypeICMP); n.Packets != 3 || (Params{}).Normalized(TypeICMP).Packets != 3 {
		t.Fatal("icmp packets default")
	}
	if n := (Params{}).Normalized(TypeTLS); *n.ExpiryDays != 14 {
		t.Fatal("tls expiry default")
	}
}

func TestValidateChannel(t *testing.T) {
	ok := []Channel{
		{Name: "t", Type: ChannelTelegram, Config: ChannelConfig{"bot_token": "x", "chat_id": "1"}},
		{Name: "e", Type: ChannelEmail, Config: ChannelConfig{"host": "h", "from": "a@b", "to": "c@d", "port": float64(465), "tls_mode": "tls"}},
		{Name: "v", Type: ChannelViber, Config: ChannelConfig{"token": "x", "sender": "S", "recipients": "380"}},
		{Name: "vb", Type: ChannelViber, Config: ChannelConfig{"provider": "bot", "auth_token": "x", "receiver": "r"}},
		{Name: "s", Type: ChannelSMS, Config: ChannelConfig{"provider": "twilio", "account_sid": "AC", "auth_token": "x", "from": "+1", "to": "+2"}},
		{Name: "w", Type: ChannelWebhook, Config: ChannelConfig{"url": "http://x"}},
		{Name: "l", Type: ChannelLog},
	}
	for _, c := range ok {
		if err := ValidateChannel(c); err != nil {
			t.Errorf("%s: %v", c.Name, err)
		}
	}
	bad := []Channel{
		{Name: "t", Type: ChannelTelegram, Config: ChannelConfig{"chat_id": "1"}},
		{Name: "x", Type: "pager"},
		{Name: "s", Type: ChannelSMS, Config: ChannelConfig{"provider": "nexmo"}},
		{Name: "v", Type: ChannelViber, Config: ChannelConfig{"token": "x", "sender": strings.Repeat("s", 29), "recipients": "1"}},
		{Name: "w", Type: ChannelWebhook, Config: ChannelConfig{"url": "ftp://x"}},
		{Name: "e", Type: ChannelEmail, Config: ChannelConfig{"host": "h", "from": "a@b", "to": "c@d", "tls_mode": "ssl"}},
		{Name: "e", Type: ChannelEmail, Config: ChannelConfig{"host": "h", "from": "not an address", "to": "c@d"}},
		{Name: "e", Type: ChannelEmail, Config: ChannelConfig{"host": "h", "from": "a@b", "to": "c@d, bogus"}},
	}
	for _, c := range bad {
		if err := ValidateChannel(c); !IsValidation(err) {
			t.Errorf("%s/%v: expected validation error, got %v", c.Name, c.Config, err)
		}
	}
}
