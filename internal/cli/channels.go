package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"

	"healthcheck/internal/model"
)

func (a *App) channelList(args []string) error {
	fs := flagSet("channel list")
	if _, err := a.parse("channel list", fs, args, 0, 0); err != nil {
		return err
	}
	var cs []model.Channel
	if printed, err := a.get("/api/v1/channels", nil, &cs); err != nil || printed {
		return err
	}
	tw := table(a.Out, "ID", "NAME", "TYPE", "PROVIDER", "DEFAULT", "ENABLED")
	for _, c := range cs {
		p := c.Provider()
		if p == "" {
			p = "-"
		}
		row(tw, c.ID, c.Name, c.Type, p, yesNo(c.IsDefault), yesNo(c.Enabled))
	}
	return tw.Flush()
}

func (a *App) channelShow(args []string) error {
	fs := flagSet("channel show")
	pos, err := a.parse("channel show", fs, args, 1, 1)
	if err != nil {
		return err
	}
	var c model.Channel
	if printed, err := a.get(refPath("channels", pos[0]), nil, &c); err != nil || printed {
		return err
	}
	tw := table(a.Out)
	row(tw, "ID:", c.ID)
	row(tw, "Name:", c.Name)
	row(tw, "Type:", c.Type)
	if p := c.Provider(); p != "" {
		row(tw, "Provider:", p)
	}
	row(tw, "Default:", yesNo(c.IsDefault))
	row(tw, "Enabled:", yesNo(c.Enabled))
	keys := make([]string, 0, len(c.Config))
	for k := range c.Config {
		if k != "provider" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := c.Config[k]
		if _, isStr := v.(string); !isStr {
			b, _ := json.Marshal(v)
			v = string(b)
		}
		row(tw, "  "+k+":", v)
	}
	return tw.Flush()
}

// applySets applies --set key=value pairs to cfg. "headers.K=V" sets one
// webhook header; a value "@env:VAR" is read from the environment.
func applySets(cmd string, cfg map[string]any, sets []string) error {
	for _, kv := range sets {
		k, v, ok := strings.Cut(kv, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return usageErr(cmd, "--set %q: want key=value", kv)
		}
		if name, isEnv := strings.CutPrefix(v, "@env:"); isEnv {
			val, found := os.LookupEnv(name)
			if !found || name == "" {
				return usageErr(cmd, "--set %s: environment variable %q is not set", k, name)
			}
			v = val
		}
		if h, isHeader := strings.CutPrefix(k, "headers."); isHeader && h != "" {
			headers, _ := cfg["headers"].(map[string]any)
			if headers == nil {
				headers = map[string]any{}
			}
			headers[h] = v
			cfg["headers"] = headers
			continue
		}
		cfg[k] = v
	}
	return nil
}

func (a *App) channelAdd(args []string) error {
	const cmd = "channel add"
	fs := flagSet(cmd)
	var sets multiFlag
	provider := fs.String("provider", "", "viber: bot|turbosms, sms: turbosms|twilio (default turbosms)")
	fs.Var(&sets, "set", "config key=value (repeatable); value @env:VAR reads $VAR; headers.K=V sets a webhook header")
	isDefault := fs.Bool("default", false, "notify for every target without its own channel list")
	disabled := fs.Bool("disabled", false, "create the channel disabled")
	pos, err := a.parse(cmd, fs, args, 2, 2)
	if err != nil {
		return err
	}
	cfg := map[string]any{}
	if *provider != "" {
		cfg["provider"] = *provider
	}
	if err := applySets(cmd, cfg, sets); err != nil {
		return err
	}
	body := map[string]any{"name": pos[0], "type": pos[1], "config": cfg, "is_default": *isDefault, "enabled": !*disabled}
	return a.writeChannel(http.MethodPost, "/api/v1/channels", body, "created")
}

func (a *App) channelEdit(args []string) error {
	const cmd = "channel edit"
	fs := flagSet(cmd)
	var sets multiFlag
	fs.Var(&sets, "set", "config key=value (repeatable); value @env:VAR reads $VAR; \"\" clears a secret")
	isDefault := fs.Bool("default", false, "make this a default channel (--default=false to unset)")
	enabled := fs.Bool("enabled", true, "enable or disable the channel (--enabled=false)")
	pos, err := a.parse(cmd, fs, args, 1, 1)
	if err != nil {
		return err
	}
	set := setFlags(fs)
	if len(set) == 0 {
		return usageErr(cmd, "no changes given")
	}
	path := refPath("channels", pos[0])
	body := map[string]any{}
	if set["default"] {
		body["is_default"] = *isDefault
	}
	if set["enabled"] {
		body["enabled"] = *enabled
	}
	if len(sets) > 0 {
		// The config is sent whole: start from the current (masked) config;
		// "********" keeps a stored secret (D10).
		data, err := a.call(http.MethodGet, path, nil, nil)
		if err != nil {
			return err
		}
		var cur model.Channel
		if err := decode(data, &cur); err != nil {
			return err
		}
		cfg := map[string]any(cur.Config)
		if cfg == nil {
			cfg = map[string]any{}
		}
		if err := applySets(cmd, cfg, sets); err != nil {
			return err
		}
		body["config"] = cfg
	}
	return a.writeChannel(http.MethodPatch, path, body, "updated")
}

func (a *App) writeChannel(method, path string, body any, verb string) error {
	data, err := a.call(method, path, nil, body)
	if err != nil {
		return err
	}
	if a.JSON {
		a.raw(data)
		return nil
	}
	var c model.Channel
	if err := decode(data, &c); err != nil {
		return err
	}
	fmt.Fprintf(a.Out, "%s channel %q (id %d, %s)\n", verb, c.Name, c.ID, c.Type)
	return nil
}

func (a *App) channelRm(args []string) error {
	fs := flagSet("channel rm")
	pos, err := a.parse("channel rm", fs, args, 1, 1)
	if err != nil {
		return err
	}
	data, err := a.call(http.MethodDelete, refPath("channels", pos[0]), nil, nil)
	if err != nil {
		return err
	}
	if a.JSON {
		a.raw(data)
		return nil
	}
	fmt.Fprintf(a.Out, "deleted channel %q\n", pos[0])
	return nil
}

// channelTest sends a test notification synchronously (D6). A delivery
// failure (502 {"ok":false,"error":...}) exits 1; other errors exit 3.
func (a *App) channelTest(args []string) error {
	fs := flagSet("channel test")
	pos, err := a.parse("channel test", fs, args, 1, 1)
	if err != nil {
		return err
	}
	status, data, err := a.request(http.MethodPost, refPath("channels", pos[0], "test"), nil, nil)
	if err != nil {
		return err
	}
	var res struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if status == http.StatusBadGateway && json.Unmarshal(data, &res) == nil && !res.OK {
		if a.JSON {
			a.raw(data)
			return errSilentFail
		}
		return failErr("test notification via %q failed: %s", pos[0], res.Error)
	}
	if status >= 400 {
		return &exitError{ExitAPI, "hc: " + apiMessage(status, data)}
	}
	if a.JSON {
		a.raw(data)
		return nil
	}
	fmt.Fprintf(a.Out, "test notification sent via %q\n", pos[0])
	return nil
}
