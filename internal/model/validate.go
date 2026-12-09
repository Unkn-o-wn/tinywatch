package model

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
var digitsRe = regexp.MustCompile(`^[0-9]+$`)

// ValidateName enforces A14: ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$ and not all digits.
func ValidateName(name string) error {
	if !nameRe.MatchString(name) {
		return ValidationError(fmt.Sprintf("invalid name %q: use 1-64 letters, digits, '.', '_' or '-', starting with a letter or digit", name))
	}
	if digitsRe.MatchString(name) {
		return ValidationError(fmt.Sprintf("invalid name %q: must not be all digits", name))
	}
	return nil
}

// IsID reports whether a ref is a numeric id (names can never be all digits).
func IsID(ref string) bool { return digitsRe.MatchString(ref) }

// StatusRange is an inclusive range of HTTP status codes.
type StatusRange struct{ Lo, Hi int }

// ParseStatusSpec parses expect_status: "200,204", "200-399", "2xx,3xx".
func ParseStatusSpec(spec string) ([]StatusRange, error) {
	if strings.TrimSpace(spec) == "" {
		spec = "2xx"
	}
	var out []StatusRange
	for _, part := range strings.Split(spec, ",") {
		p := strings.ToLower(strings.TrimSpace(part))
		bad := ValidationError(fmt.Sprintf("invalid expect_status %q", spec))
		switch {
		case len(p) == 3 && strings.HasSuffix(p, "xx") && p[0] >= '1' && p[0] <= '5':
			d := int(p[0]-'0') * 100
			out = append(out, StatusRange{d, d + 99})
		case strings.Contains(p, "-"):
			a, b, _ := strings.Cut(p, "-")
			lo, err1 := strconv.Atoi(strings.TrimSpace(a))
			hi, err2 := strconv.Atoi(strings.TrimSpace(b))
			if err1 != nil || err2 != nil || lo < 100 || hi > 599 || lo > hi {
				return nil, bad
			}
			out = append(out, StatusRange{lo, hi})
		default:
			n, err := strconv.Atoi(p)
			if err != nil || n < 100 || n > 599 {
				return nil, bad
			}
			out = append(out, StatusRange{n, n})
		}
	}
	return out, nil
}

// MatchStatus reports whether code is within any range.
func MatchStatus(rs []StatusRange, code int) bool {
	for _, r := range rs {
		if code >= r.Lo && code <= r.Hi {
			return true
		}
	}
	return false
}

func optRange(name string, p *int, lo, hi int) error {
	if p == nil {
		return nil
	}
	return rangeErr(name, *p, lo, hi)
}

// ValidateTarget checks a target's name, type, address, params, overrides and
// the effective-config rule (timeout < interval) against the given settings.
func ValidateTarget(t Target, s Settings) error {
	if err := ValidateName(t.Name); err != nil {
		return err
	}
	if err := validateAddress(t); err != nil {
		return err
	}
	if t.Type == TypeHTTP {
		if _, err := ParseStatusSpec(t.Params.ExpectStatus); err != nil {
			return err
		}
		if t.Params.JSONValue != "" && t.Params.JSONPath == "" {
			return ValidationError("json_value requires json_path")
		}
	}
	if t.Params.Packets < 0 || t.Params.Packets > 10 {
		return ValidationError("packets must be between 1 and 10")
	}
	if p := t.Params.ExpiryDays; p != nil && (*p < 0 || *p > 3650) {
		return ValidationError("expiry_days must be between 0 and 3650")
	}
	for _, err := range []error{
		optRange("interval_s", t.IntervalS, MinIntervalS, MaxIntervalS),
		optRange("timeout_s", t.TimeoutS, MinTimeoutS, MaxTimeoutS),
		optRange("failure_threshold", t.FailureThreshold, MinThreshold, MaxThreshold),
		optRange("success_threshold", t.SuccessThreshold, MinThreshold, MaxThreshold),
	} {
		if err != nil {
			return err
		}
	}
	if t.ReminderM != nil {
		if err := reminderErr("reminder_m", *t.ReminderM); err != nil {
			return err
		}
	}
	return CheckEffective(t, s)
}

// CheckEffective enforces A1: effective timeout strictly less than effective interval.
func CheckEffective(t Target, s Settings) error {
	e := t.Effective(s)
	if e.TimeoutS >= e.IntervalS {
		return ValidationError(fmt.Sprintf("timeout %ds must be less than interval %ds", e.TimeoutS, e.IntervalS))
	}
	return nil
}

// TargetProblem names a target that would become invalid (A19).
type TargetProblem struct {
	Name  string `json:"name"`
	Error string `json:"error"`
}

// EffectiveProblems lists targets whose effective config is invalid under s.
func EffectiveProblems(ts []Target, s Settings) []TargetProblem {
	var out []TargetProblem
	for _, t := range ts {
		if err := CheckEffective(t, s); err != nil {
			out = append(out, TargetProblem{Name: t.Name, Error: err.Error()})
		}
	}
	return out
}

func validateAddress(t Target) error {
	addr := strings.TrimSpace(t.Address)
	if addr == "" {
		return ValidationError("address is required")
	}
	if strings.ContainsAny(addr, " \t\r\n") {
		return ValidationError("address must not contain whitespace")
	}
	switch t.Type {
	case TypeHTTP:
		u, err := url.Parse(t.HTTPURL())
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			return ValidationError(fmt.Sprintf("invalid http address %q", addr))
		}
		if t.Params.HTTPPath() != "" && strings.ContainsAny(addr, "?#") {
			return ValidationError("address must not contain '?' or '#' when path is set; set path to \"\" to use the address as is")
		}
		if p := t.Params.HTTPPath(); p != "" && !strings.HasPrefix(p, "/") {
			return ValidationError("path must start with '/'")
		}
	case TypeTCP:
		host, port, err := net.SplitHostPort(addr)
		if err != nil || host == "" {
			return ValidationError(fmt.Sprintf("tcp address %q must be host:port", addr))
		}
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return ValidationError(fmt.Sprintf("invalid port in %q", addr))
		}
	case TypeTLS:
		if strings.Contains(addr, "/") {
			return ValidationError(fmt.Sprintf("tls address %q must be host[:port]", addr))
		}
		host, port, err := net.SplitHostPort(TLSAddress(addr))
		if err != nil || host == "" {
			return ValidationError(fmt.Sprintf("tls address %q must be host[:port]", addr))
		}
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return ValidationError(fmt.Sprintf("invalid port in %q", addr))
		}
	case TypeICMP:
		if strings.ContainsAny(addr, "/[]") || strings.Count(addr, ":") == 1 {
			return ValidationError(fmt.Sprintf("icmp address %q must be a host or IP", addr))
		}
	default:
		return ValidationError(fmt.Sprintf("invalid type %q (want http, tcp, icmp or tls)", t.Type))
	}
	return nil
}
