package web

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"healthcheck/internal/model"
)

// ---- target form (A9) ----

// targetForm mirrors the target form fields as strings so invalid input can
// be re-rendered as typed. Param inputs are namespaced by type group:
// http.*, tls.*, icmp.* (tcp has no params).
type targetForm struct {
	ID                                                      int64
	Name, Type, Address                                     string
	Path, ExpectStatus, Keyword, JSONPath, JSONValue        string
	Headers                                                 string
	Insecure, Follow                                        bool
	Packets                                                 string
	ExpiryDays, ServerName                                  string
	TLSInsecure                                             bool
	IntervalS, TimeoutS, FailureThreshold, SuccessThreshold string
	ReminderM                                               string
	Enabled                                                 bool
	Channels                                                map[string]bool
}

func itoa(p *int) string {
	if p == nil {
		return ""
	}
	return strconv.Itoa(*p)
}

func headerText(h map[string]string) string {
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s: %s\n", k, h[k])
	}
	return b.String()
}

func formFromTarget(t model.Target) targetForm {
	f := targetForm{
		ID: t.ID, Name: t.Name, Type: t.Type, Address: t.Address,
		Path: t.Params.HTTPPath(), ExpectStatus: t.Params.ExpectStatus, Keyword: t.Params.Keyword,
		JSONPath: t.Params.JSONPath, JSONValue: t.Params.JSONValue, Headers: headerText(t.Params.Headers),
		Follow: t.Params.Follow(), ServerName: t.Params.ServerName,
		IntervalS: itoa(t.IntervalS), TimeoutS: itoa(t.TimeoutS), FailureThreshold: itoa(t.FailureThreshold),
		SuccessThreshold: itoa(t.SuccessThreshold), ReminderM: itoa(t.ReminderM),
		Enabled: t.Enabled, Channels: map[string]bool{},
	}
	switch t.Type {
	case model.TypeHTTP:
		f.Insecure = t.Params.InsecureSkipVerify
	case model.TypeTLS:
		f.TLSInsecure = t.Params.InsecureSkipVerify
	}
	if t.Params.Packets > 0 {
		f.Packets = strconv.Itoa(t.Params.Packets)
	}
	f.ExpiryDays = itoa(t.Params.ExpiryDays)
	for _, c := range t.Channels {
		f.Channels[c] = true
	}
	return f
}

func parseTargetForm(v url.Values) targetForm {
	g := func(k string) string { return strings.TrimSpace(v.Get(k)) }
	f := targetForm{
		Name: g("name"), Type: g("type"), Address: g("address"),
		Path: g("http.path"), ExpectStatus: g("http.expect_status"), Keyword: v.Get("http.keyword"),
		JSONPath: g("http.json_path"), JSONValue: v.Get("http.json_value"), Headers: v.Get("http.headers"),
		Insecure: v.Get("http.insecure") != "", Follow: v.Get("http.follow_redirects") != "",
		Packets:    g("icmp.packets"),
		ExpiryDays: g("tls.expiry_days"), ServerName: g("tls.server_name"), TLSInsecure: v.Get("tls.insecure_skip_verify") != "",
		IntervalS: g("interval_s"), TimeoutS: g("timeout_s"), FailureThreshold: g("failure_threshold"),
		SuccessThreshold: g("success_threshold"), ReminderM: g("reminder_m"),
		Enabled: v.Get("enabled") != "", Channels: map[string]bool{},
	}
	for _, c := range v["channels"] {
		f.Channels[c] = true
	}
	return f
}

func optInt(name, s string) (*int, error) {
	if s == "" {
		return nil, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return nil, model.ValidationError(name + " must be a whole number")
	}
	return &n, nil
}

// parseHeaders reads "Key: Value" lines.
func parseHeaders(s string) (map[string]string, error) {
	h := map[string]string{}
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		k, val, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, model.ValidationError(fmt.Sprintf("header line %q must be Key: Value", line))
		}
		h[strings.TrimSpace(k)] = strings.TrimSpace(val)
	}
	return h, nil
}

// target builds the model target from the form; only the selected type's
// param group is read.
func (f targetForm) target() (model.Target, error) {
	t := model.Target{ID: f.ID, Name: f.Name, Type: f.Type, Address: f.Address, Enabled: f.Enabled, Channels: []string{}}
	for c := range f.Channels {
		t.Channels = append(t.Channels, c)
	}
	sort.Strings(t.Channels)
	var err error
	switch f.Type {
	case model.TypeHTTP:
		path := f.Path
		t.Params.Path = &path
		t.Params.ExpectStatus, t.Params.Keyword = f.ExpectStatus, f.Keyword
		t.Params.JSONPath, t.Params.JSONValue = f.JSONPath, f.JSONValue
		t.Params.InsecureSkipVerify = f.Insecure
		if !f.Follow {
			no := false
			t.Params.FollowRedirects = &no
		}
		h, err := parseHeaders(f.Headers)
		if err != nil {
			return t, err
		}
		if len(h) > 0 {
			t.Params.Headers = h
		}
	case model.TypeTLS:
		if t.Params.ExpiryDays, err = optInt("expiry_days", f.ExpiryDays); err != nil {
			return t, err
		}
		t.Params.ServerName, t.Params.InsecureSkipVerify = f.ServerName, f.TLSInsecure
	case model.TypeICMP:
		p, err := optInt("packets", f.Packets)
		if err != nil {
			return t, err
		}
		if p != nil {
			if *p < 1 {
				return t, model.ValidationError("packets must be between 1 and 10")
			}
			t.Params.Packets = *p
		}
	}
	for _, o := range []struct {
		dst  **int
		name string
		val  string
	}{
		{&t.IntervalS, "interval_s", f.IntervalS}, {&t.TimeoutS, "timeout_s", f.TimeoutS},
		{&t.FailureThreshold, "failure_threshold", f.FailureThreshold},
		{&t.SuccessThreshold, "success_threshold", f.SuccessThreshold}, {&t.ReminderM, "reminder_m", f.ReminderM},
	} {
		if *o.dst, err = optInt(o.name, o.val); err != nil {
			return t, err
		}
	}
	return t, nil
}

// ---- channel form (A8) ----

type fieldSpec struct {
	Key, Label, Kind, Hint string // Kind: text, number, email, url, secret, select, headers
	Options                []string
}

type groupSpec struct {
	Name, Legend, Type, Provider, Hint string
	Fields                             []fieldSpec
}

var apiBase = func(def string) fieldSpec {
	return fieldSpec{Key: "api_base", Label: "API base URL", Kind: "url", Hint: "Optional; default " + def}
}

var turbosmsFields = []fieldSpec{
	{Key: "token", Label: "API token", Kind: "secret"},
	{Key: "sender", Label: "Sender", Kind: "text", Hint: "Registered sender name (max 28)"},
	{Key: "recipients", Label: "Recipients", Kind: "text", Hint: "Comma-separated phones, international format without +"},
	apiBase("https://api.turbosms.ua"),
}

// channelGroups are the namespaced field groups of the channel form; input
// names are "<group>.<config key>".
var channelGroups = []groupSpec{
	{Name: "telegram", Legend: "Telegram", Type: model.ChannelTelegram, Fields: []fieldSpec{
		{Key: "bot_token", Label: "Bot token", Kind: "secret"},
		{Key: "chat_id", Label: "Chat ID", Kind: "text"},
		apiBase("https://api.telegram.org"),
	}},
	{Name: "email", Legend: "Email (SMTP)", Type: model.ChannelEmail, Fields: []fieldSpec{
		{Key: "host", Label: "SMTP host", Kind: "text"},
		{Key: "port", Label: "Port", Kind: "number", Hint: "Default 587"},
		{Key: "username", Label: "Username", Kind: "text", Hint: "Optional; enables AUTH PLAIN"},
		{Key: "password", Label: "Password", Kind: "secret"},
		{Key: "from", Label: "From", Kind: "email"},
		{Key: "to", Label: "To", Kind: "text", Hint: "Comma-separated"},
		{Key: "tls_mode", Label: "TLS mode", Kind: "select", Options: []string{"starttls", "tls", "none"}, Hint: "tls = implicit TLS (port 465)"},
	}},
	{Name: "viber_bot", Legend: "Viber bot", Type: model.ChannelViber, Provider: "bot", Fields: []fieldSpec{
		{Key: "auth_token", Label: "Auth token", Kind: "secret"},
		{Key: "receiver", Label: "Receiver ID", Kind: "text"},
		{Key: "sender_name", Label: "Sender name", Kind: "text", Hint: "Default Health Check (max 28)"},
		apiBase("https://chatapi.viber.com"),
	}},
	{Name: "viber_turbosms", Legend: "Viber via TurboSMS", Type: model.ChannelViber, Provider: "turbosms", Fields: turbosmsFields},
	{Name: "sms_turbosms", Legend: "SMS via TurboSMS", Type: model.ChannelSMS, Provider: "turbosms", Fields: turbosmsFields},
	{Name: "sms_twilio", Legend: "SMS via Twilio", Type: model.ChannelSMS, Provider: "twilio", Fields: []fieldSpec{
		{Key: "account_sid", Label: "Account SID", Kind: "text"},
		{Key: "auth_token", Label: "Auth token", Kind: "secret"},
		{Key: "from", Label: "From number", Kind: "text", Hint: "E.164, e.g. +15005550006"},
		{Key: "to", Label: "To numbers", Kind: "text", Hint: "Comma-separated, E.164 with +"},
		apiBase("https://api.twilio.com"),
	}},
	{Name: "webhook", Legend: "Webhook", Type: model.ChannelWebhook, Fields: []fieldSpec{
		{Key: "url", Label: "URL", Kind: "url"},
		{Key: "headers", Label: "Headers", Kind: "headers", Hint: "One Key: Value per line. Values are secret: ******** keeps the stored value."},
	}},
	{Name: "log", Legend: "Log", Type: model.ChannelLog, Hint: "Writes notifications to the server log. No settings."},
}

// groupName returns the A8 group of a type/provider: viber_bot, sms_twilio...
func groupName(typ, provider string) string {
	if typ == model.ChannelViber || typ == model.ChannelSMS {
		if provider == "" {
			provider = "turbosms"
		}
		return typ + "_" + provider
	}
	return typ
}

func findGroup(name string) (groupSpec, bool) {
	for _, g := range channelGroups {
		if g.Name == name {
			return g, true
		}
	}
	return groupSpec{}, false
}

type channelForm struct {
	ID                 int64
	Name, Type         string
	Provider           string
	Enabled, IsDefault bool
	Values             map[string]string // "<group>.<key>" -> value (never secrets)
	SecretSet          map[string]bool   // "<group>.<key>" -> a value is stored
}

// Val returns a field's value for rendering.
func (f channelForm) Val(group, key string) string { return f.Values[group+"."+key] }

// IsSet reports whether a secret has a stored value.
func (f channelForm) IsSet(group, key string) bool { return f.SecretSet[group+"."+key] }

// Group is the active field group.
func (f channelForm) Group() string { return groupName(f.Type, f.Provider) }

// formFromChannel renders a masked channel; secrets are only flagged as set.
func formFromChannel(c model.Channel) channelForm {
	f := channelForm{ID: c.ID, Name: c.Name, Type: c.Type, Provider: c.Config.Str("provider"), Enabled: c.Enabled,
		IsDefault: c.IsDefault, Values: map[string]string{}, SecretSet: map[string]bool{}}
	if f.Type == model.ChannelViber || f.Type == model.ChannelSMS {
		f.Provider = c.Provider()
	}
	g, ok := findGroup(f.Group())
	if !ok {
		return f
	}
	for _, fs := range g.Fields {
		name := g.Name + "." + fs.Key
		switch fs.Kind {
		case "secret":
			f.SecretSet[name] = c.Config.Str(fs.Key) != ""
		case "headers":
			f.Values[name] = headerText(c.Config.Headers())
		default:
			f.Values[name] = c.Config.Str(fs.Key)
		}
	}
	return f
}

// parseChannelForm reads the common fields and every group's non-secret
// values (for re-rendering); secretSet carries the stored-secret flags.
func parseChannelForm(v url.Values, secretSet map[string]bool) channelForm {
	f := channelForm{Name: strings.TrimSpace(v.Get("name")), Type: strings.TrimSpace(v.Get("type")),
		Enabled: v.Get("enabled") != "", IsDefault: v.Get("is_default") != "", Values: map[string]string{}, SecretSet: secretSet}
	if f.Type == model.ChannelViber || f.Type == model.ChannelSMS {
		f.Provider = strings.TrimSpace(v.Get("provider"))
	}
	if f.SecretSet == nil {
		f.SecretSet = map[string]bool{}
	}
	for _, g := range channelGroups {
		for _, fs := range g.Fields {
			if fs.Kind != "secret" {
				f.Values[g.Name+"."+fs.Key] = v.Get(g.Name + "." + fs.Key)
			}
		}
	}
	return f
}

// config builds the channel config from the selected group only (A8).
// Secrets: blank = absent (keep stored value), clear.<group>.<key> = "" (clear).
func channelConfig(f channelForm, v url.Values) (model.ChannelConfig, error) {
	cfg := model.ChannelConfig{}
	if f.Provider != "" {
		cfg["provider"] = f.Provider
	}
	g, ok := findGroup(f.Group())
	if !ok {
		return cfg, nil // unknown type: validation reports it
	}
	for _, fs := range g.Fields {
		name := g.Name + "." + fs.Key
		val := strings.TrimSpace(v.Get(name))
		switch fs.Kind {
		case "secret":
			if v.Get("clear."+name) != "" {
				cfg[fs.Key] = ""
			} else if val != "" {
				cfg[fs.Key] = val
			}
		case "headers":
			h, err := parseHeaders(v.Get(name))
			if err != nil {
				return nil, err
			}
			cfg["headers"] = h
		default:
			if val != "" {
				cfg[fs.Key] = val
			}
		}
	}
	return cfg, nil
}
