package cli

import (
	"flag"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// targetFlags are the D9 target flags shared by `target add`, `target edit`
// and `check`.
type targetFlags struct {
	typ, path, expect, keyword, jsonPath, jsonValue, serverName string
	headers                                                     multiFlag
	insecure, noFollow, disabled                                bool
	packets, expiryDays                                         int
	interval, timeout, reminder, failures, successes, channels  string
}

func (f *targetFlags) register(fs *flag.FlagSet, server bool) {
	fs.StringVar(&f.typ, "type", "http", "check type: http|tcp|icmp|tls")
	fs.StringVar(&f.path, "path", "/health", "http: path appended to the address (\"\" = use the address as is)")
	fs.StringVar(&f.expect, "expect", "2xx", "http: accepted status codes, e.g. 200,204 or 200-399 or 2xx,3xx")
	fs.StringVar(&f.keyword, "keyword", "", "http: body must contain this text")
	fs.StringVar(&f.jsonPath, "json-path", "", "http: dot path of a JSON field, e.g. status or checks.db.status")
	fs.StringVar(&f.jsonValue, "json-value", "", "http: expected value of --json-path")
	fs.Var(&f.headers, "header", "http: extra request header K:V (repeatable); on edit adds or replaces, K: (empty) removes")
	fs.BoolVar(&f.insecure, "insecure", false, "http/tls: skip TLS certificate verification")
	fs.BoolVar(&f.noFollow, "no-follow", false, "http: do not follow redirects")
	fs.IntVar(&f.packets, "packets", 3, "icmp: number of echo requests")
	fs.IntVar(&f.expiryDays, "expiry-days", 14, "tls: fail when the certificate expires within N days")
	fs.StringVar(&f.serverName, "server-name", "", "tls: SNI / verification name (default: the host)")
	if !server {
		fs.StringVar(&f.timeout, "timeout", "10s", "probe timeout, Go duration")
		return
	}
	fs.StringVar(&f.timeout, "timeout", "", "probe timeout, Go duration, e.g. 5s (default and \"inherit\": global setting)")
	fs.StringVar(&f.interval, "interval", "", "check interval, Go duration, e.g. 30s (default and \"inherit\": global setting)")
	fs.StringVar(&f.failures, "failures", "", "consecutive failures before DOWN (default and \"inherit\": global setting)")
	fs.StringVar(&f.successes, "successes", "", "consecutive successes before UP (default and \"inherit\": global setting)")
	fs.StringVar(&f.reminder, "reminder", "", "repeat DOWN reminders, e.g. 30m; 0 = off (default and \"inherit\": global setting)")
	fs.StringVar(&f.channels, "channels", "", "comma list of channel names (\"\" = default channels)")
	fs.BoolVar(&f.disabled, "disabled", false, "create/keep the target paused")
}

// params applies the given flags to a params object (copied from base).
func (f *targetFlags) params(set map[string]bool, base map[string]any) (map[string]any, error) {
	p := map[string]any{}
	for k, v := range base {
		p[k] = v
	}
	str := func(flagName, key, val string) {
		if set[flagName] {
			p[key] = val
		}
	}
	str("path", "path", f.path)
	str("expect", "expect_status", f.expect)
	str("keyword", "keyword", f.keyword)
	str("json-path", "json_path", f.jsonPath)
	str("json-value", "json_value", f.jsonValue)
	str("server-name", "server_name", f.serverName)
	if set["header"] {
		// The server replaces the headers map: send the current headers
		// (masked values keep the stored ones) with the given changes.
		h := map[string]any{}
		if cur, ok := base["headers"].(map[string]any); ok {
			for k, v := range cur {
				h[k] = v
			}
		}
		for _, kv := range f.headers {
			k, v, ok := strings.Cut(kv, ":")
			if k = strings.TrimSpace(k); !ok || k == "" {
				return nil, fmt.Errorf("--header %q: want K:V", kv)
			}
			if v = strings.TrimSpace(v); v == "" {
				delete(h, k)
			} else {
				h[k] = v
			}
		}
		p["headers"] = h
	}
	if set["insecure"] {
		p["insecure_skip_verify"] = f.insecure
	}
	if set["no-follow"] {
		p["follow_redirects"] = !f.noFollow
	}
	if set["packets"] {
		p["packets"] = f.packets
	}
	if set["expiry-days"] {
		p["expiry_days"] = f.expiryDays
	}
	return p, nil
}

// overrides returns the per-target override fields of the given flags.
// "inherit" maps to null (use the global setting).
func (f *targetFlags) overrides(set map[string]bool) (map[string]any, error) {
	out := map[string]any{}
	dur := func(flagName, key, val string, unit time.Duration) error {
		if !set[flagName] {
			return nil
		}
		if val == "inherit" {
			out[key] = nil
			return nil
		}
		d, err := time.ParseDuration(val)
		if err != nil || d < 0 || d%unit != 0 {
			return fmt.Errorf("--%s %q: want a whole number of %s, e.g. %s, or \"inherit\"", flagName, val, unitName(unit), example(unit))
		}
		out[key] = int(d / unit)
		return nil
	}
	num := func(flagName, key, val string) error {
		if !set[flagName] {
			return nil
		}
		if val == "inherit" {
			out[key] = nil
			return nil
		}
		n, err := strconv.Atoi(val)
		if err != nil {
			return fmt.Errorf("--%s %q: want an integer or \"inherit\"", flagName, val)
		}
		out[key] = n
		return nil
	}
	for _, err := range []error{
		dur("interval", "interval_s", f.interval, time.Second),
		dur("timeout", "timeout_s", f.timeout, time.Second),
		dur("reminder", "reminder_m", f.reminder, time.Minute),
		num("failures", "failure_threshold", f.failures),
		num("successes", "success_threshold", f.successes),
	} {
		if err != nil {
			return nil, err
		}
	}
	if set["channels"] {
		out["channels"] = splitList(f.channels)
	}
	if set["disabled"] {
		out["enabled"] = !f.disabled
	}
	return out, nil
}

func unitName(u time.Duration) string {
	if u == time.Minute {
		return "minutes"
	}
	return "seconds"
}

func example(u time.Duration) string {
	if u == time.Minute {
		return "30m"
	}
	return "30s"
}

// splitList splits a comma list into trimmed non-empty items (never nil).
func splitList(s string) []string {
	out := []string{}
	for _, item := range strings.Split(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}
