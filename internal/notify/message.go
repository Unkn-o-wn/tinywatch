package notify

import (
	"fmt"
	"strings"
	"time"

	"healthcheck/internal/model"
)

// Message templates (D11). Golden tests pin the exact strings.

const timeLayout = "2006-01-02 15:04:05 MST"

func inst(s model.Settings) string {
	if s.InstanceName == "" {
		return ""
	}
	return " [" + s.InstanceName + "]"
}

func subject(s model.Settings, rest string) string {
	if s.InstanceName == "" {
		return "[health_check] " + rest
	}
	return "[health_check " + s.InstanceName + "] " + rest
}

func ts(t time.Time, s model.Settings) string   { return t.In(s.Location()).Format(timeLayout) }
func hhmm(t time.Time, s model.Settings) string { return t.In(s.Location()).Format("15:04") }

// Down renders the DOWN message.
func Down(t model.Target, cause string, startedAt time.Time, s model.Settings) Message {
	url := t.DisplayAddress()
	return Message{
		Kind:    model.KindDown,
		Target:  t.Name,
		Subject: subject(s, "DOWN: "+t.Name),
		Body:    fmt.Sprintf("🔴 DOWN: %s%s\n%s\nCause: %s\nSince: %s", t.Name, inst(s), url, cause, ts(startedAt, s)),
		SMSBody: SMS(fmt.Sprintf("DOWN %s: %s (%s) since %s", t.Name, cause, url, hhmm(startedAt, s))),
	}
}

// Recovered renders the RECOVERED message; downtime = resolvedAt − startedAt.
func Recovered(t model.Target, cause string, startedAt, resolvedAt time.Time, s model.Settings) Message {
	url, d := t.DisplayAddress(), FormatDuration(resolvedAt.Sub(startedAt))
	return Message{
		Kind:    model.KindRecovered,
		Target:  t.Name,
		Subject: subject(s, fmt.Sprintf("RECOVERED: %s (down %s)", t.Name, d)),
		Body:    fmt.Sprintf("✅ RECOVERED: %s%s\n%s\nDowntime: %s\nCause was: %s\nRecovered: %s", t.Name, inst(s), url, d, cause, ts(resolvedAt, s)),
		SMSBody: SMS(fmt.Sprintf("RECOVERED %s after %s (%s)", t.Name, d, url)),
	}
}

// Reminder renders the STILL DOWN message.
func Reminder(t model.Target, lastError string, startedAt, now time.Time, s model.Settings) Message {
	url, d := t.DisplayAddress(), FormatDuration(now.Sub(startedAt))
	return Message{
		Kind:    model.KindReminder,
		Target:  t.Name,
		Subject: subject(s, fmt.Sprintf("STILL DOWN: %s (%s)", t.Name, d)),
		Body:    fmt.Sprintf("🔴 STILL DOWN: %s%s\n%s\nDown for: %s (since %s)\nLast error: %s", t.Name, inst(s), url, d, ts(startedAt, s), lastError),
		SMSBody: SMS(fmt.Sprintf("STILL DOWN %s for %s: %s", t.Name, d, lastError)),
	}
}

// Test renders the test notification for a channel.
func Test(ch model.Channel, now time.Time, s model.Settings) Message {
	return Message{
		Kind:    model.KindTest,
		Subject: subject(s, "Test notification"),
		Body:    fmt.Sprintf("🧪 TEST: health_check notification%s\nChannel: %s (%s)\nSent: %s\nIf you see this, the channel works.", inst(s), ch.Name, ch.Type, ts(now, s)),
		SMSBody: SMS(fmt.Sprintf("TEST health_check: channel %s OK", ch.Name)),
	}
}

// SMS makes text single-line ASCII (non-ASCII → '?') and truncates it to 160
// characters ending in "...".
func SMS(s string) string {
	var b strings.Builder
	for _, r := range strings.Join(strings.Fields(s), " ") {
		if r > 126 || r < 32 {
			r = '?'
		}
		b.WriteRune(r)
	}
	out := b.String()
	if len(out) > 160 {
		out = out[:157] + "..."
	}
	return out
}

// FormatDuration prints the largest nonzero unit and up to two following
// nonzero units: 45s, 3m 12s, 1h 2m 3s, 2d 4h 10m.
func FormatDuration(d time.Duration) string {
	if d < time.Second {
		return "0s"
	}
	n := int64(d / time.Second)
	units := []struct {
		size int64
		name string
	}{{86400, "d"}, {3600, "h"}, {60, "m"}, {1, "s"}}
	var parts []string
	first := -1
	for i, u := range units {
		v := n / u.size
		n %= u.size
		if v == 0 {
			continue
		}
		if first < 0 {
			first = i
		}
		if i-first < 3 {
			parts = append(parts, fmt.Sprintf("%d%s", v, u.name))
		}
	}
	return strings.Join(parts, " ")
}
