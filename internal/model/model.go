// Package model holds the domain types shared by every layer: targets,
// channels, results, incidents, alerts and settings, plus validation and
// effective-config resolution.
package model

import (
	"errors"
	"maps"
	"net"
	"net/url"
	"strings"
	"time"
)

// Check types.
const (
	TypeHTTP = "http"
	TypeTCP  = "tcp"
	TypeICMP = "icmp"
	TypeTLS  = "tls"
)

// Target states.
const (
	StateUnknown = "unknown"
	StateUp      = "up"
	StateDown    = "down"
)

// Alert kinds and statuses.
const (
	KindDown      = "down"
	KindRecovered = "recovered"
	KindReminder  = "reminder"
	KindTest      = "test"

	AlertPending = "pending"
	AlertSent    = "sent"
	AlertFailed  = "failed"
)

// Incident close reasons.
const (
	CloseRecovered = "recovered"
	CloseDisabled  = "disabled"
	CloseEdited    = "edited"
)

// DefaultHTTPPath is the path appended to http targets when params.path is absent.
const DefaultHTTPPath = "/health"

// Params are type-specific target options (D4). Pointer fields distinguish
// "absent" (use default) from an explicit zero value.
type Params struct {
	Path               *string           `json:"path,omitempty"`
	ExpectStatus       string            `json:"expect_status,omitempty"`
	Keyword            string            `json:"keyword,omitempty"`
	JSONPath           string            `json:"json_path,omitempty"`
	JSONValue          string            `json:"json_value,omitempty"`
	Headers            map[string]string `json:"headers,omitempty"`
	InsecureSkipVerify bool              `json:"insecure_skip_verify,omitempty"`
	FollowRedirects    *bool             `json:"follow_redirects,omitempty"`
	Packets            int               `json:"packets,omitempty"`
	ExpiryDays         *int              `json:"expiry_days,omitempty"`
	ServerName         string            `json:"server_name,omitempty"`
}

// HTTPPath returns params.path or the "/health" default.
func (p Params) HTTPPath() string {
	if p.Path == nil {
		return DefaultHTTPPath
	}
	return *p.Path
}

// ExpectStatusOrDefault returns expect_status or "2xx".
func (p Params) ExpectStatusOrDefault() string {
	if strings.TrimSpace(p.ExpectStatus) == "" {
		return "2xx"
	}
	return p.ExpectStatus
}

// Follow reports whether redirects are followed (default true).
func (p Params) Follow() bool { return p.FollowRedirects == nil || *p.FollowRedirects }

// PacketCount returns packets or the default 3.
func (p Params) PacketCount() int {
	if p.Packets <= 0 {
		return 3
	}
	return p.Packets
}

// ExpiryDaysOrDefault returns expiry_days or the default 14.
func (p Params) ExpiryDaysOrDefault() int {
	if p.ExpiryDays == nil {
		return 14
	}
	return *p.ExpiryDays
}

// Normalized returns the params that matter for a check type, with defaults
// filled in, so equal probes compare equal however they were entered (UI
// forms send defaults explicitly, the API and CLI may omit them).
func (p Params) Normalized(typ string) Params {
	var n Params
	switch typ {
	case TypeHTTP, "":
		path, follow := p.HTTPPath(), p.Follow()
		n = Params{Path: &path, ExpectStatus: strings.TrimSpace(p.ExpectStatusOrDefault()), Keyword: p.Keyword,
			JSONPath: p.JSONPath, JSONValue: p.JSONValue, InsecureSkipVerify: p.InsecureSkipVerify, FollowRedirects: &follow}
		if len(p.Headers) > 0 {
			n.Headers = maps.Clone(p.Headers)
		}
	case TypeICMP:
		n.Packets = p.PacketCount()
	case TypeTLS:
		days := p.ExpiryDaysOrDefault()
		n.ExpiryDays, n.ServerName, n.InsecureSkipVerify = &days, p.ServerName, p.InsecureSkipVerify
	}
	return n
}

// MaskHeaders returns a copy of h whose set values read "********" (target
// request headers are secrets, D10).
func MaskHeaders(h map[string]string) map[string]string {
	if h == nil {
		return nil
	}
	out := make(map[string]string, len(h))
	for k, v := range h {
		out[k] = maskValue(v)
	}
	return out
}

// MergeHeaders applies D10 to submitted headers: a "********" value keeps
// prev's value for that header (or "" when prev has none). Headers absent
// from next are removed.
func MergeHeaders(prev, next map[string]string) map[string]string {
	if next == nil {
		return nil
	}
	out := make(map[string]string, len(next))
	for k, v := range next {
		if v == Mask {
			v = prev[k]
		}
		out[k] = v
	}
	return out
}

// Target is a monitored endpoint. Nil override fields inherit the global setting.
type Target struct {
	ID               int64     `json:"id"`
	Name             string    `json:"name"`
	Type             string    `json:"type"`
	Address          string    `json:"address"`
	Params           Params    `json:"params"`
	IntervalS        *int      `json:"interval_s"`
	TimeoutS         *int      `json:"timeout_s"`
	FailureThreshold *int      `json:"failure_threshold"`
	SuccessThreshold *int      `json:"success_threshold"`
	ReminderM        *int      `json:"reminder_m"`
	Enabled          bool      `json:"enabled"`
	Channels         []string  `json:"channels"`
	CreatedAt        time.Time `json:"created_at,omitzero"`
	UpdatedAt        time.Time `json:"updated_at,omitzero"`
}

// Effective is a target's resolved configuration.
type Effective struct {
	IntervalS        int `json:"interval_s"`
	TimeoutS         int `json:"timeout_s"`
	FailureThreshold int `json:"failure_threshold"`
	SuccessThreshold int `json:"success_threshold"`
	ReminderM        int `json:"reminder_m"`
}

func or(p *int, def int) int {
	if p != nil {
		return *p
	}
	return def
}

// Effective resolves per-target overrides against global settings.
func (t Target) Effective(s Settings) Effective {
	return Effective{
		IntervalS:        or(t.IntervalS, s.DefaultIntervalS),
		TimeoutS:         or(t.TimeoutS, s.DefaultTimeoutS),
		FailureThreshold: or(t.FailureThreshold, s.DefaultFailureThreshold),
		SuccessThreshold: or(t.SuccessThreshold, s.DefaultSuccessThreshold),
		ReminderM:        or(t.ReminderM, s.DefaultReminderM),
	}
}

// HTTPURL returns the final probe URL of an http target:
// TrimRight(address with default scheme, "/") + params.path.
func (t Target) HTTPURL() string {
	addr := strings.TrimSpace(t.Address)
	if !strings.Contains(addr, "://") {
		addr = "http://" + addr
	}
	return strings.TrimRight(addr, "/") + t.Params.HTTPPath()
}

// ProbeAddress is the human-readable probe address used in messages: the final
// URL for http, host:port for tcp and tls (port 443 default), the host for icmp.
func (t Target) ProbeAddress() string {
	switch t.Type {
	case TypeHTTP, "":
		return t.HTTPURL()
	case TypeTLS:
		return TLSAddress(t.Address)
	default:
		return strings.TrimSpace(t.Address)
	}
}

// Masked returns a copy whose params.headers values read "********".
func (t Target) Masked() Target {
	t.Params.Headers = MaskHeaders(t.Params.Headers)
	return t
}

// DisplayAddress is ProbeAddress safe to show in notifications, UI lists and
// logs: URL userinfo is removed and a query string is replaced by "…".
func (t Target) DisplayAddress() string {
	a := t.ProbeAddress()
	if t.Type != TypeHTTP && t.Type != "" {
		return a
	}
	u, err := url.Parse(a)
	if err != nil {
		return "(invalid URL)"
	}
	u.User = nil
	if u.RawQuery != "" || u.ForceQuery {
		u.RawQuery, u.ForceQuery = "…", false
	}
	return u.String()
}

// TLSAddress adds the default port 443 when the address has none.
func TLSAddress(addr string) string {
	addr = strings.TrimSpace(addr)
	if _, _, err := net.SplitHostPort(addr); err == nil {
		return addr
	}
	return net.JoinHostPort(strings.Trim(addr, "[]"), "443")
}

// TargetState is the persisted state-machine row of a target. Zero times mean NULL.
type TargetState struct {
	TargetID             int64     `json:"-"`
	State                string    `json:"state"`
	ConsecutiveFailures  int       `json:"consecutive_failures"`
	ConsecutiveSuccesses int       `json:"consecutive_successes"`
	FirstFailureAt       time.Time `json:"first_failure_at,omitzero"`
	FirstSuccessAt       time.Time `json:"first_success_at,omitzero"`
	LastCheckedAt        time.Time `json:"last_checked_at,omitzero"`
	LastOK               bool      `json:"last_ok"`
	LastLatencyMS        int64     `json:"last_latency_ms"`
	LastError            string    `json:"last_error,omitempty"`
	StateChangedAt       time.Time `json:"state_changed_at,omitzero"`
}

// Result is the outcome of one probe.
type Result struct {
	ID         int64     `json:"id,omitempty"`
	TargetID   int64     `json:"target_id,omitempty"`
	TS         time.Time `json:"ts"`
	OK         bool      `json:"ok"`
	LatencyMS  int64     `json:"latency_ms"`
	StatusCode int       `json:"status_code,omitempty"`
	Error      string    `json:"error,omitempty"`
}

// Incident is one DOWN period of a target.
type Incident struct {
	ID             int64     `json:"id"`
	TargetID       int64     `json:"target_id"`
	TargetName     string    `json:"target"`
	StartedAt      time.Time `json:"started_at"`
	ResolvedAt     time.Time `json:"resolved_at,omitzero"`
	Cause          string    `json:"cause"`
	CloseReason    string    `json:"close_reason,omitempty"`
	LastReminderAt time.Time `json:"last_reminder_at,omitzero"`
	ReminderCount  int       `json:"reminder_count"`
	Alerts         []Alert   `json:"alerts,omitempty"`
}

// Open reports whether the incident is unresolved.
func (i Incident) Open() bool { return i.ResolvedAt.IsZero() }

// Duration is resolved_at − started_at, or now − started_at while open.
func (i Incident) Duration(now time.Time) time.Duration {
	if i.Open() {
		return now.Sub(i.StartedAt)
	}
	return i.ResolvedAt.Sub(i.StartedAt)
}

// Alert is one outbox row: a message for one channel.
type Alert struct {
	ID            int64     `json:"id"`
	IncidentID    int64     `json:"incident_id,omitempty"`
	ChannelID     int64     `json:"channel_id"`
	ChannelName   string    `json:"channel,omitempty"`
	TargetName    string    `json:"target,omitempty"`
	Kind          string    `json:"kind"`
	Status        string    `json:"status"`
	Subject       string    `json:"subject"`
	Body          string    `json:"body"`
	SMSBody       string    `json:"sms_body"`
	Attempts      int       `json:"attempts"`
	NextAttemptAt time.Time `json:"next_attempt_at,omitzero"`
	LastError     string    `json:"last_error,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	SentAt        time.Time `json:"sent_at,omitzero"`
}

// TargetStatus is one row of the status list.
type TargetStatus struct {
	Target          Target      `json:"target"`
	State           TargetState `json:"state"`
	Uptime24h       *float64    `json:"uptime_24h"`         // percent 0..100, nil = no data
	AvgLatency24hMS *float64    `json:"avg_latency_24h_ms"` // over successful checks
	OpenIncident    *Incident   `json:"open_incident,omitempty"`
}

// ValidationError marks user-input errors (HTTP 400).
type ValidationError string

func (e ValidationError) Error() string { return string(e) }

// IsValidation reports whether err is (or wraps) a ValidationError.
func IsValidation(err error) bool {
	var v ValidationError
	return errors.As(err, &v)
}
