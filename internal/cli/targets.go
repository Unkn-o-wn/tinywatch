package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"healthcheck/internal/model"
)

// targetView is a target as returned by GET /api/v1/targets/{ref}.
type targetView struct {
	model.Target
	Effective *model.Effective `json:"effective,omitempty"`
}

func (a *App) targetList(args []string) error {
	fs := flagSet("target list")
	if _, err := a.parse("target list", fs, args, 0, 0); err != nil {
		return err
	}
	var ts []targetView
	if printed, err := a.get("/api/v1/targets", nil, &ts); err != nil || printed {
		return err
	}
	tw := table(a.Out, "ID", "NAME", "TYPE", "ADDRESS", "INTERVAL", "ENABLED", "CHANNELS")
	for _, t := range ts {
		interval := "-"
		if t.Effective != nil {
			interval = fmt.Sprintf("%ds", t.Effective.IntervalS)
		} else if t.IntervalS != nil {
			interval = fmt.Sprintf("%ds", *t.IntervalS)
		}
		row(tw, t.ID, t.Name, t.Type, t.Address, interval, yesNo(t.Enabled), channelNames(t.Channels))
	}
	return tw.Flush()
}

func (a *App) targetShow(args []string) error {
	fs := flagSet("target show")
	pos, err := a.parse("target show", fs, args, 1, 1)
	if err != nil {
		return err
	}
	var t targetView
	if printed, err := a.get(refPath("targets", pos[0]), nil, &t); err != nil || printed {
		return err
	}
	params, _ := json.Marshal(t.Params)
	tw := table(a.Out)
	row(tw, "ID:", t.ID)
	row(tw, "Name:", t.Name)
	row(tw, "Type:", t.Type)
	row(tw, "Address:", t.Address)
	row(tw, "Probe:", t.ProbeAddress())
	row(tw, "Params:", string(params))
	row(tw, "Enabled:", yesNo(t.Enabled))
	row(tw, "Channels:", channelNames(t.Channels))
	eff := model.Effective{}
	if t.Effective != nil {
		eff = *t.Effective
	}
	row(tw, "Interval:", override(t.IntervalS, eff.IntervalS, "s"))
	row(tw, "Timeout:", override(t.TimeoutS, eff.TimeoutS, "s"))
	row(tw, "Failure threshold:", override(t.FailureThreshold, eff.FailureThreshold, ""))
	row(tw, "Success threshold:", override(t.SuccessThreshold, eff.SuccessThreshold, ""))
	row(tw, "Reminder:", override(t.ReminderM, eff.ReminderM, "m"))
	return tw.Flush()
}

// override renders an effective value and whether it is inherited.
func override(own *int, eff int, unit string) string {
	if own != nil {
		eff = *own
	}
	v := fmt.Sprintf("%d%s", eff, unit)
	if unit == "m" && eff == 0 {
		v = "off"
	}
	if own == nil {
		return v + " (global)"
	}
	return v
}

func channelNames(names []string) string {
	if len(names) == 0 {
		return "(defaults)"
	}
	return strings.Join(names, ",")
}

func (a *App) targetAdd(args []string) error {
	const cmd = "target add"
	fs := flagSet(cmd)
	var f targetFlags
	f.register(fs, true)
	pos, err := a.parse(cmd, fs, args, 2, 2)
	if err != nil {
		return err
	}
	set := setFlags(fs)
	body, err := f.overrides(set)
	if err != nil {
		return usageErr(cmd, "%v", err)
	}
	params, err := f.params(set, nil)
	if err != nil {
		return usageErr(cmd, "%v", err)
	}
	body["name"], body["address"], body["type"], body["params"] = pos[0], pos[1], f.typ, params
	if _, ok := body["enabled"]; !ok {
		body["enabled"] = true
	}
	return a.writeTarget(http.MethodPost, "/api/v1/targets", body, "created")
}

func (a *App) targetEdit(args []string) error {
	const cmd = "target edit"
	fs := flagSet(cmd)
	var f targetFlags
	f.register(fs, true)
	address := fs.String("address", "", "new address")
	pos, err := a.parse(cmd, fs, args, 1, 1)
	if err != nil {
		return err
	}
	set := setFlags(fs)
	if len(set) == 0 {
		return usageErr(cmd, "no changes given")
	}
	body, err := f.overrides(set)
	if err != nil {
		return usageErr(cmd, "%v", err)
	}
	path := refPath("targets", pos[0])
	if set["type"] {
		body["type"] = f.typ
	}
	if set["address"] {
		body["address"] = *address
	}
	paramFlags := []string{"path", "expect", "keyword", "json-path", "json-value", "header", "insecure", "no-follow", "packets", "expiry-days", "server-name"}
	if anySet(set, paramFlags...) || set["type"] {
		// The server merges params key by key (params.headers is replaced
		// as a whole); send the current ones with the given keys changed.
		// A type change resets every key.
		data, err := a.call(http.MethodGet, path, nil, nil)
		if err != nil {
			return err
		}
		var cur struct {
			Type   string         `json:"type"`
			Params map[string]any `json:"params"`
		}
		if err := decode(data, &cur); err != nil {
			return err
		}
		base := cur.Params
		if set["type"] && f.typ != cur.Type {
			base = resetParams()
		}
		if body["params"], err = f.params(set, base); err != nil {
			return usageErr(cmd, "%v", err)
		}
	}
	return a.writeTarget(http.MethodPatch, path, body, "updated")
}

// resetParams clears every params key under the server's key-by-key merge:
// null resets pointer and map fields, zero values the others.
func resetParams() map[string]any {
	return map[string]any{
		"path": nil, "expect_status": "", "keyword": "", "json_path": "", "json_value": "",
		"headers": nil, "insecure_skip_verify": false, "follow_redirects": nil,
		"packets": 0, "expiry_days": nil, "server_name": "",
	}
}

func anySet(set map[string]bool, names ...string) bool {
	for _, n := range names {
		if set[n] {
			return true
		}
	}
	return false
}

// writeTarget sends a target create/update and reports the result.
func (a *App) writeTarget(method, path string, body any, verb string) error {
	data, err := a.call(method, path, nil, body)
	if err != nil {
		return err
	}
	if a.JSON {
		a.raw(data)
		return nil
	}
	var t targetView
	if err := decode(data, &t); err != nil {
		return err
	}
	state := "enabled"
	if !t.Enabled {
		state = "disabled"
	}
	fmt.Fprintf(a.Out, "%s target %q (id %d, %s, %s)\n", verb, t.Name, t.ID, t.ProbeAddress(), state)
	return nil
}

func (a *App) targetRm(args []string) error {
	fs := flagSet("target rm")
	pos, err := a.parse("target rm", fs, args, 1, 1)
	if err != nil {
		return err
	}
	data, err := a.call(http.MethodDelete, refPath("targets", pos[0]), nil, nil)
	if err != nil {
		return err
	}
	if a.JSON {
		a.raw(data)
		return nil
	}
	fmt.Fprintf(a.Out, "deleted target %q\n", pos[0])
	return nil
}

func (a *App) targetEnable(args []string) error  { return a.setEnabled("target enable", args, true) }
func (a *App) targetDisable(args []string) error { return a.setEnabled("target disable", args, false) }

func (a *App) setEnabled(cmd string, args []string, on bool) error {
	fs := flagSet(cmd)
	pos, err := a.parse(cmd, fs, args, 1, 1)
	if err != nil {
		return err
	}
	verb := "disabled"
	if on {
		verb = "enabled"
	}
	return a.writeTarget(http.MethodPatch, refPath("targets", pos[0]), map[string]any{"enabled": on}, verb)
}

func (a *App) targetCheck(args []string) error {
	fs := flagSet("target check")
	pos, err := a.parse("target check", fs, args, 1, 1)
	if err != nil {
		return err
	}
	data, err := a.call(http.MethodPost, refPath("targets", pos[0], "check"), nil, nil)
	if err != nil {
		return err
	}
	var r model.Result
	if err := decode(data, &r); err != nil {
		return err
	}
	if a.JSON {
		a.raw(data)
	} else {
		fmt.Fprintln(a.Out, resultLine(pos[0], r))
	}
	if !r.OK {
		return errSilentFail
	}
	return nil
}

// resultLine renders one probe result: "OK api 12ms HTTP 200" or
// "FAIL api 10000ms: timeout after 10s".
func resultLine(what string, r model.Result) string {
	s := fmt.Sprintf("%s %s %dms", map[bool]string{true: "OK", false: "FAIL"}[r.OK], what, r.LatencyMS)
	if r.StatusCode != 0 {
		s += fmt.Sprintf(" HTTP %d", r.StatusCode)
	}
	if r.Error != "" {
		s += ": " + r.Error
	}
	return s
}
