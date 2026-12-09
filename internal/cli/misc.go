package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"healthcheck/internal/check"
	"healthcheck/internal/model"
	"healthcheck/internal/notify"
)

// health calls GET {url}/health with a 3 s timeout: exit 0 on 200, else 1.
// Used as the Docker healthcheck, so it never exits 3.
func (a *App) health(args []string) error {
	fs := flagSet("health")
	if _, err := a.parse("health", fs, args, 0, 0); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL+"/health", nil)
	if err != nil {
		return failErr("hc health: %v", err)
	}
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return failErr("hc health: %s unreachable: %v", a.URL, err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	buf.ReadFrom(io.LimitReader(resp.Body, 1<<20))
	if a.JSON {
		a.raw(buf.Bytes())
	} else if resp.StatusCode == http.StatusOK {
		fmt.Fprintln(a.Out, "ok")
	}
	if resp.StatusCode != http.StatusOK {
		return failErr("hc health: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(buf.String()))
	}
	return nil
}

func (a *App) status(args []string) error {
	fs := flagSet("status")
	if _, err := a.parse("status", fs, args, 0, 0); err != nil {
		return err
	}
	var rows []model.TargetStatus
	if printed, err := a.get("/api/v1/status", nil, &rows); err != nil || printed {
		return err
	}
	now := a.Now()
	tw := table(a.Out, "NAME", "STATE", "LATENCY", "UPTIME24H", "LAST-CHECK", "SINCE")
	for _, r := range rows {
		state := strings.ToUpper(r.State.State)
		if state == "" {
			state = "UNKNOWN"
		}
		if !r.Target.Enabled {
			state = "PAUSED"
		}
		latency := "-"
		if !r.State.LastCheckedAt.IsZero() {
			latency = fmt.Sprintf("%dms", r.State.LastLatencyMS)
		}
		uptime := "-"
		if r.Uptime24h != nil {
			uptime = fmt.Sprintf("%.1f%%", *r.Uptime24h)
		}
		sinceAt := r.State.StateChangedAt
		if r.OpenIncident != nil {
			sinceAt = r.OpenIncident.StartedAt
		}
		row(tw, r.Target.Name, state, latency, uptime, ago(now, r.State.LastCheckedAt), since(now, sinceAt))
	}
	return tw.Flush()
}

func (a *App) incidents(args []string) error {
	fs := flagSet("incidents")
	open := fs.Bool("open", false, "only open incidents")
	target := fs.String("target", "", "only incidents of this target (id or name)")
	limit := fs.Int("limit", 50, "maximum number of incidents")
	if _, err := a.parse("incidents", fs, args, 0, 0); err != nil {
		return err
	}
	q := url.Values{"limit": {strconv.Itoa(*limit)}}
	if *open {
		q.Set("open", "true")
	}
	if *target != "" {
		q.Set("target", *target)
	}
	var list []model.Incident
	if printed, err := a.get("/api/v1/incidents", q, &list); err != nil || printed {
		return err
	}
	now := a.Now()
	tw := table(a.Out, "ID", "TARGET", "STARTED", "RESOLVED", "DURATION", "CAUSE", "ALERTS")
	for _, in := range list {
		resolved := "open"
		if !in.Open() {
			resolved = stamp(in.ResolvedAt)
			if in.CloseReason != "" && in.CloseReason != model.CloseRecovered {
				resolved += " (" + in.CloseReason + ")"
			}
		}
		var alerts []string
		for _, al := range in.Alerts {
			alerts = append(alerts, fmt.Sprintf("%s>%s:%s", al.Kind, al.ChannelName, al.Status))
		}
		al := strings.Join(alerts, " ")
		if al == "" {
			al = "-"
		}
		row(tw, in.ID, in.TargetName, stamp(in.StartedAt), resolved, notify.FormatDuration(in.Duration(now)), in.Cause, al)
	}
	return tw.Flush()
}

func (a *App) settingsShow(args []string) error {
	fs := flagSet("settings show")
	if _, err := a.parse("settings show", fs, args, 0, 0); err != nil {
		return err
	}
	var s map[string]json.RawMessage
	if printed, err := a.get("/api/v1/settings", nil, &s); err != nil || printed {
		return err
	}
	keys := append([]string(nil), model.SettingKeys...)
	var extra []string
	for k := range s {
		if !contains(keys, k) {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	tw := table(a.Out, "KEY", "VALUE")
	for _, k := range append(keys, extra...) {
		v, ok := s[k]
		if !ok {
			continue
		}
		var str string
		if json.Unmarshal(v, &str) != nil {
			str = string(v)
		}
		if str == "" {
			str = `""`
		}
		row(tw, k, str)
	}
	return tw.Flush()
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func (a *App) settingsSet(args []string) error {
	const cmd = "settings set"
	fs := flagSet(cmd)
	pos, err := a.parse(cmd, fs, args, 1, -1)
	if err != nil {
		return err
	}
	body := map[string]any{}
	probe := model.DefaultSettings()
	for _, kv := range pos {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return usageErr(cmd, "%q: want key=value", kv)
		}
		if err := probe.Set(k, v); err != nil {
			return usageErr(cmd, "%v", err)
		}
		if n, err := strconv.Atoi(v); err == nil && k != "timezone" && k != "instance_name" {
			body[k] = n
		} else {
			body[k] = v
		}
	}
	data, err := a.call(http.MethodPatch, "/api/v1/settings", nil, body)
	if err != nil {
		return err
	}
	if a.JSON {
		a.raw(data)
		return nil
	}
	fmt.Fprintln(a.Out, "settings saved")
	return nil
}

func (a *App) configExport(args []string) error {
	fs := flagSet("config export")
	secrets := fs.Bool("include-secrets", false, "include secret values (otherwise they read ********)")
	out := fs.String("o", "", "write to this file (mode 0600) instead of stdout")
	if _, err := a.parse("config export", fs, args, 0, 0); err != nil {
		return err
	}
	var q url.Values
	if *secrets {
		q = url.Values{"secrets": {"true"}}
	}
	data, err := a.call(http.MethodGet, "/api/v1/export", q, nil)
	if err != nil {
		return err
	}
	if *out == "" {
		a.raw(data)
		return nil
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(data, '\n')
	}
	if err := writePrivate(*out, data); err != nil {
		return failErr("hc config export: %v", err)
	}
	fmt.Fprintf(a.Err, "exported to %s\n", *out)
	return nil
}

// writePrivate writes data to path with mode 0600, also when the file
// already existed with a wider mode.
func writePrivate(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func (a *App) configImport(args []string) error {
	fs := flagSet("config import")
	pos, err := a.parse("config import", fs, args, 1, 1)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(pos[0])
	if err != nil {
		return usageErr("config import", "%v", err)
	}
	if !json.Valid(data) {
		return usageErr("config import", "%s is not valid JSON", pos[0])
	}
	resp, err := a.call(http.MethodPost, "/api/v1/import", nil, data)
	if err != nil {
		return err
	}
	if a.JSON {
		a.raw(resp)
		return nil
	}
	var summary map[string]any
	if json.Unmarshal(resp, &summary) != nil || len(summary) == 0 {
		fmt.Fprintf(a.Out, "imported %s\n", pos[0])
		return nil
	}
	keys := make([]string, 0, len(summary))
	for k := range summary {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		b, _ := json.Marshal(summary[k])
		parts = append(parts, k+"="+string(b))
	}
	fmt.Fprintf(a.Out, "imported %s: %s\n", pos[0], strings.Join(parts, " "))
	return nil
}

// localCheck runs one probe from this host with no server and no DB:
// exit 0 if it succeeds, 1 if it fails.
func (a *App) localCheck(args []string) error {
	const cmd = "check"
	fs := flagSet(cmd)
	var f targetFlags
	f.register(fs, false)
	pos, err := a.parse(cmd, fs, args, 1, 1)
	if err != nil {
		return err
	}
	set := setFlags(fs)
	params, err := f.params(set, nil)
	if err != nil {
		return usageErr(cmd, "%v", err)
	}
	timeout, err := time.ParseDuration(f.timeout)
	if err != nil || timeout <= 0 {
		return usageErr(cmd, "--timeout %q: want a positive Go duration, e.g. 5s", f.timeout)
	}
	raw, _ := json.Marshal(map[string]any{"name": "check", "type": f.typ, "address": pos[0], "params": params, "enabled": true})
	var t model.Target
	if err := json.Unmarshal(raw, &t); err != nil {
		return usageErr(cmd, "%v", err)
	}
	switch t.Type {
	case model.TypeHTTP, model.TypeTCP, model.TypeICMP, model.TypeTLS:
	default:
		return usageErr(cmd, "--type %q: want http, tcp, icmp or tls", t.Type)
	}
	r := check.Run(context.Background(), t, timeout)
	if a.JSON {
		b, _ := json.Marshal(r)
		a.raw(b)
	} else {
		fmt.Fprintln(a.Out, resultLine(t.ProbeAddress(), r))
	}
	if !r.OK {
		return errSilentFail
	}
	return nil
}
