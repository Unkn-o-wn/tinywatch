package cli

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"healthcheck/internal/notify"
)

// table starts a tabwriter, optionally with a header row.
func table(w io.Writer, header ...string) *tabwriter.Writer {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if len(header) > 0 {
		fmt.Fprintln(tw, strings.Join(header, "\t"))
	}
	return tw
}

func row(tw *tabwriter.Writer, cells ...any) {
	parts := make([]string, len(cells))
	for i, c := range cells {
		parts[i] = fmt.Sprint(c)
	}
	fmt.Fprintln(tw, strings.Join(parts, "\t"))
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// ago renders the time since t ("-" for a zero time).
func ago(now, t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return notify.FormatDuration(now.Sub(t)) + " ago"
}

// since renders the duration since t ("-" for a zero time).
func since(now, t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return notify.FormatDuration(now.Sub(t))
}

// stamp renders t in the CLI's local time zone with its label, e.g.
// "2026-12-09 14:03:12 EET" ("-" for a zero time).
func stamp(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04:05 MST")
}
