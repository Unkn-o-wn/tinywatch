package model

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Channel types.
const (
	ChannelTelegram = "telegram"
	ChannelEmail    = "email"
	ChannelViber    = "viber"
	ChannelSMS      = "sms"
	ChannelWebhook  = "webhook"
	ChannelLog      = "log"
)

// Mask is shown in place of a set secret (D10).
const Mask = "********"

// SecretFields are channel config keys holding secrets. Every webhook
// "headers" value is secret too, and the webhook "url" is shown as
// scheme://host/******** (see MaskURL).
var SecretFields = []string{"bot_token", "password", "auth_token", "token"}

// DestinationFields are config keys naming where a channel delivers. When one
// changes on update, stored secrets are not carried over (D10).
var DestinationFields = []string{"api_base", "host", "port", "url"}

// MaskURL is the masked form of a secret URL: scheme://host/********.
func MaskURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return Mask
	}
	return u.Scheme + "://" + u.Host + "/" + Mask
}

// isMaskedURL reports whether s is in the MaskURL form.
func isMaskedURL(s string) bool {
	s = strings.TrimSpace(s)
	return s == Mask || (strings.HasSuffix(s, "/"+Mask) && MaskURL(s) == s)
}

// ChannelConfig is a channel's JSON config. Values are usually strings; "port"
// may be a number and webhook "headers" an object of strings.
type ChannelConfig map[string]any

// Str returns a config value as a trimmed string ("" if absent).
func (c ChannelConfig) Str(key string) string {
	switch v := c[key].(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return strings.TrimSpace(fmt.Sprint(v))
	}
}

// Int returns a numeric config value, or def when absent or invalid.
func (c ChannelConfig) Int(key string, def int) int {
	if n, err := strconv.Atoi(c.Str(key)); err == nil {
		return n
	}
	return def
}

// List splits a comma-separated value into trimmed non-empty items.
func (c ChannelConfig) List(key string) []string {
	var out []string
	for _, s := range strings.Split(c.Str(key), ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Headers returns the "headers" object as a string map.
func (c ChannelConfig) Headers() map[string]string {
	out := map[string]string{}
	switch h := c["headers"].(type) {
	case map[string]string:
		maps.Copy(out, h)
	case map[string]any:
		for k, v := range h {
			out[k] = fmt.Sprint(v)
		}
	}
	return out
}

// Clone deep-copies the config (headers included).
func (c ChannelConfig) Clone() ChannelConfig {
	out := ChannelConfig{}
	for k, v := range c {
		out[k] = v
	}
	if _, ok := c["headers"]; ok {
		out["headers"] = c.Headers()
	}
	return out
}

// Channel is a notification destination.
type Channel struct {
	ID        int64         `json:"id"`
	Name      string        `json:"name"`
	Type      string        `json:"type"`
	Config    ChannelConfig `json:"config"`
	IsDefault bool          `json:"is_default"`
	Enabled   bool          `json:"enabled"`
	CreatedAt time.Time     `json:"created_at,omitzero"`
	UpdatedAt time.Time     `json:"updated_at,omitzero"`
}

// Provider returns the viber/sms provider, defaulting to "turbosms".
func (c Channel) Provider() string {
	if p := c.Config.Str("provider"); p != "" {
		return p
	}
	if c.Type == ChannelViber || c.Type == ChannelSMS {
		return "turbosms"
	}
	return ""
}

// Masked returns a copy whose set secrets read "********" and unset ones "".
func (c Channel) Masked() Channel {
	c.Config = c.Config.Clone()
	for _, k := range SecretFields {
		if _, ok := c.Config[k]; ok {
			c.Config[k] = maskValue(c.Config.Str(k))
		}
	}
	if _, ok := c.Config["headers"]; ok {
		c.Config["headers"] = MaskHeaders(c.Config.Headers())
	}
	if u := c.Config.Str("url"); u != "" {
		c.Config["url"] = MaskURL(u)
	}
	return c
}

func maskValue(v string) string {
	if v == "" {
		return ""
	}
	return Mask
}

// MergeSecrets applies D10 update rules: in next, a secret that is absent or
// equals "********" keeps the value from prev; "" clears it. Webhook headers:
// an absent "headers" keeps prev headers; a "********" header value keeps
// prev's value for that header. The webhook "url" keeps prev's value when
// absent or equal to its masked form. If a destination field (api_base, host,
// port, url) changed, nothing is carried over from prev: secrets must be
// entered again. For new channels pass prev=nil: "********" values then
// become "" (N4).
func MergeSecrets(prev, next ChannelConfig) ChannelConfig {
	out := next.Clone()
	if v, ok := next["url"]; !ok && prev.Str("url") != "" {
		out["url"] = prev.Str("url")
	} else if s, _ := v.(string); ok && isMaskedURL(s) {
		if pu := prev.Str("url"); pu != "" && MaskURL(pu) == strings.TrimSpace(s) {
			out["url"] = pu
		} else {
			out["url"] = ""
		}
	}
	for _, k := range DestinationFields {
		if prev.Str(k) != out.Str(k) {
			prev = nil
			break
		}
	}
	for _, k := range SecretFields {
		v, ok := next[k]
		if !ok || v == Mask {
			if pv := prev.Str(k); pv != "" {
				out[k] = pv
			} else if ok {
				out[k] = ""
			}
		}
	}
	if _, ok := next["headers"]; !ok {
		if _, had := prev["headers"]; had {
			out["headers"] = prev.Headers()
		}
	} else {
		out["headers"] = MergeHeaders(prev.Headers(), out.Headers())
	}
	return out
}

// UnmarshalConfig decodes a stored JSON config.
func UnmarshalConfig(s string) (ChannelConfig, error) {
	c := ChannelConfig{}
	if s == "" {
		return c, nil
	}
	err := json.Unmarshal([]byte(s), &c)
	return c, err
}

// channelSpec lists required config keys per type/provider.
var channelSpec = map[string][]string{
	"telegram":       {"bot_token", "chat_id"},
	"email":          {"host", "from", "to"},
	"viber/bot":      {"auth_token", "receiver"},
	"viber/turbosms": {"token", "sender", "recipients"},
	"sms/turbosms":   {"token", "sender", "recipients"},
	"sms/twilio":     {"account_sid", "auth_token", "from", "to"},
	"webhook":        {"url"},
	"log":            {},
}

// ValidateChannel checks name, type, provider and required config fields
// (secrets included), plus N11 sender length limits.
func ValidateChannel(c Channel) error {
	if err := ValidateName(c.Name); err != nil {
		return err
	}
	key := c.Type
	if p := c.Provider(); p != "" {
		key += "/" + p
	}
	req, ok := channelSpec[key]
	if !ok {
		if _, typeOK := channelSpec[c.Type]; !typeOK && c.Type != ChannelViber && c.Type != ChannelSMS {
			return ValidationError(fmt.Sprintf("invalid channel type %q (want telegram, email, viber, sms, webhook or log)", c.Type))
		}
		return ValidationError(fmt.Sprintf("invalid %s provider %q", c.Type, c.Provider()))
	}
	for _, k := range req {
		if c.Config.Str(k) == "" {
			return ValidationError(fmt.Sprintf("channel %q: %s is required", c.Name, k))
		}
	}
	cfg := c.Config
	switch key {
	case "email":
		for _, a := range append([]string{cfg.Str("from")}, cfg.List("to")...) {
			if _, err := mail.ParseAddress(a); err != nil {
				return ValidationError(fmt.Sprintf("invalid email address %q", a))
			}
		}
		if m := cfg.Str("tls_mode"); m != "" && m != "starttls" && m != "tls" && m != "none" {
			return ValidationError("tls_mode must be starttls, tls or none")
		}
		if p := cfg.Str("port"); p != "" {
			if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
				return ValidationError("port must be between 1 and 65535")
			}
		}
	case "viber/bot":
		if utf8.RuneCountInString(cfg.Str("sender_name")) > 28 {
			return ValidationError("sender_name must be at most 28 characters")
		}
	case "viber/turbosms", "sms/turbosms":
		if utf8.RuneCountInString(cfg.Str("sender")) > 28 {
			return ValidationError("sender must be at most 28 characters")
		}
	}
	for _, k := range []string{"api_base", "url"} {
		if v := cfg.Str(k); v != "" {
			if u, err := url.Parse(v); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return ValidationError(fmt.Sprintf("%s must be an http(s) URL", k))
			}
		}
	}
	return nil
}
