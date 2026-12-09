// Package web serves the server-rendered UI (D8): html/template pages and
// plain HTML forms with POST-redirect-GET, embedded with embed.FS. Handlers
// call internal/service only; no business logic lives here.
package web

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"healthcheck/internal/model"
	"healthcheck/internal/notify"
	"healthcheck/internal/service"
	"healthcheck/internal/store"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

var pageFiles = []string{"status", "target", "channels", "channel", "incidents", "settings", "error"}

type ui struct {
	svc   *service.Service
	log   *slog.Logger
	pages map[string]*template.Template
}

// Register mounts the UI routes and /static/ on mux.
func Register(mux *http.ServeMux, svc *service.Service) {
	u := &ui{svc: svc, log: svc.Log, pages: map[string]*template.Template{}}
	for _, p := range pageFiles {
		u.pages[p] = template.Must(template.New("").Funcs(funcs).ParseFS(templateFS,
			"templates/layout.html", "templates/"+p+".html"))
	}
	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))

	mux.HandleFunc("GET /{$}", u.status)
	mux.HandleFunc("GET /targets/new", u.newTarget)
	mux.HandleFunc("POST /targets", u.createTarget)
	mux.HandleFunc("GET /targets/{id}", u.target)
	mux.HandleFunc("POST /targets/{id}", u.updateTarget)
	mux.HandleFunc("POST /targets/{id}/delete", u.deleteTarget)
	mux.HandleFunc("POST /targets/{id}/check", u.checkTarget)
	mux.HandleFunc("GET /channels", u.channels)
	mux.HandleFunc("GET /channels/new", u.newChannel)
	mux.HandleFunc("POST /channels", u.createChannel)
	mux.HandleFunc("GET /channels/{id}", u.channel)
	mux.HandleFunc("POST /channels/{id}", u.updateChannel)
	mux.HandleFunc("POST /channels/{id}/delete", u.deleteChannel)
	mux.HandleFunc("POST /channels/{id}/test", u.testChannel)
	mux.HandleFunc("GET /incidents", u.incidents)
	mux.HandleFunc("GET /settings", u.settings)
	mux.HandleFunc("POST /settings", u.saveSettings)
}

var funcs = template.FuncMap{
	"lower": strings.ToLower,
	"upper": strings.ToUpper,
	"join":  strings.Join,
	"stateLabel": func(enabled bool, state string) string {
		if !enabled {
			return "PAUSED"
		}
		return strings.ToUpper(state)
	},
}

// page is the data of every template. Page-specific fields are left zero
// where unused.
type page struct {
	Title, Nav, Brand, TZ, Version string
	Refresh                        bool
	Flash                          string
	FlashErr                       bool
	Error                          string
	Problems                       []model.TargetProblem

	loc *time.Location
	now time.Time

	Statuses  []model.TargetStatus
	Summary   string
	Target    service.TargetView
	Status    model.TargetStatus
	Results   []model.Result
	Incidents []model.Incident
	TForm     targetForm
	CForm     channelForm
	Channels  []model.Channel
	Groups    []groupSpec
	Settings  map[string]string
	DefaultsS model.Settings
}

// Ago is a relative time: "12s ago", "never".
func (p *page) Ago(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := p.now.Sub(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", max(int(d.Seconds()), 0))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

// Time formats a timestamp in the configured time zone.
func (p *page) Time(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.In(p.loc).Format("2006-01-02 15:04:05")
}

// Clock formats a time of day in the configured time zone.
func (p *page) Clock(t time.Time) string { return t.In(p.loc).Format("15:04:05") }

// Dur is an incident's duration (so far, if open).
func (p *page) Dur(in model.Incident) string { return notify.FormatDuration(in.Duration(p.now)) }

// Pct formats an optional percentage.
func (p *page) Pct(v *float64) string {
	if v == nil {
		return "—"
	}
	return fmt.Sprintf("%.2f%%", *v)
}

func (u *ui) newPage(r *http.Request, title, nav string) *page {
	s, err := u.svc.GetSettings(r.Context())
	if err != nil {
		s = model.DefaultSettings()
	}
	brand := s.InstanceName
	if brand == "" {
		brand = "health_check"
	}
	p := &page{Title: title, Nav: nav, Brand: brand, TZ: s.Timezone, Version: u.svc.Version,
		loc: s.Location(), now: u.svc.Clock(), DefaultsS: s, Groups: channelGroups}
	q := r.URL.Query()
	if m := q.Get("msg"); m != "" {
		p.Flash, p.FlashErr = m, q.Get("e") != ""
	}
	return p
}

func (u *ui) render(w http.ResponseWriter, status int, name string, p *page) {
	var buf bytes.Buffer
	if err := u.pages[name].ExecuteTemplate(&buf, "layout", p); err != nil {
		u.log.Error("render template", "page", name, "error", err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// fail renders the error page for lookup and internal errors.
func (u *ui) fail(w http.ResponseWriter, r *http.Request, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, store.ErrNotFound):
		status = http.StatusNotFound
	case model.IsValidation(err):
		status = http.StatusBadRequest
	default:
		u.log.Error("ui error", "method", r.Method, "path", r.URL.Path, "error", err)
	}
	p := u.newPage(r, http.StatusText(status), "")
	p.Error = err.Error()
	u.render(w, status, "error", p)
}

// redirect implements PRG with a ?msg= flash (and e=1 for failures).
func redirect(w http.ResponseWriter, r *http.Request, path, msg string, isErr bool) {
	q := url.Values{}
	if msg != "" {
		q.Set("msg", msg)
	}
	if isErr {
		q.Set("e", "1")
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	http.Redirect(w, r, path, http.StatusSeeOther)
}

// formError puts a save error on the page: the A19 list or a single message.
// It reports false for errors that are not the user's fault.
func formError(p *page, what string, err error) bool {
	var pe *service.ProblemsError
	switch {
	case errors.As(err, &pe):
		p.Error, p.Problems = "Could not save "+what+": "+pe.Msg+". Nothing was saved.", pe.Targets
	case model.IsValidation(err), errors.Is(err, store.ErrDuplicate), errors.Is(err, store.ErrNotFound):
		p.Error = "Could not save " + what + ": " + err.Error()
	default:
		return false
	}
	return true
}

// ---- status ----

func (u *ui) status(w http.ResponseWriter, r *http.Request) {
	st, err := u.svc.Status(r.Context())
	if err != nil {
		u.fail(w, r, err)
		return
	}
	p := u.newPage(r, "Status", "status")
	p.Refresh, p.Statuses = true, st
	active, down := 0, 0
	for _, s := range st {
		if s.Target.Enabled {
			active++
			if s.State.State == model.StateDown {
				down++
			}
		}
	}
	p.Summary = fmt.Sprintf("%d of %d active, %d down", active, len(st), down)
	u.render(w, http.StatusOK, "status", p)
}

// ---- targets ----

func (u *ui) targetPage(w http.ResponseWriter, r *http.Request, status int, ref string, form *targetForm, p *page) {
	ctx := r.Context()
	chs, err := u.svc.ListChannels(ctx)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	p.Channels = chs
	if ref == "" {
		p.TForm = *form
		u.render(w, status, "target", p)
		return
	}
	if p.Target, err = u.svc.GetTarget(ctx, ref); err != nil {
		u.fail(w, r, err)
		return
	}
	if p.Status, err = u.svc.TargetStatus(ctx, ref); err != nil {
		u.fail(w, r, err)
		return
	}
	if p.Results, err = u.svc.Results(ctx, ref, 50); err != nil {
		u.fail(w, r, err)
		return
	}
	if p.Incidents, err = u.svc.Incidents(ctx, service.IncidentQuery{Target: ref, Limit: 20}); err != nil {
		u.fail(w, r, err)
		return
	}
	p.Title = p.Target.Name
	if form == nil {
		f := formFromTarget(p.Target.Target)
		form = &f
	}
	form.ID = p.Target.ID
	p.TForm = *form
	u.render(w, status, "target", p)
}

func (u *ui) newTarget(w http.ResponseWriter, r *http.Request) {
	f := formFromTarget(service.NewTarget())
	u.targetPage(w, r, http.StatusOK, "", &f, u.newPage(r, "Add target", "status"))
}

func (u *ui) createTarget(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		u.fail(w, r, model.ValidationError(err.Error()))
		return
	}
	f := parseTargetForm(r.PostForm)
	t, err := f.target()
	var v service.TargetView
	if err == nil {
		v, err = u.svc.CreateTarget(r.Context(), t)
	}
	if err != nil {
		p := u.newPage(r, "Add target", "status")
		if !formError(p, "target", err) {
			u.fail(w, r, err)
			return
		}
		u.targetPage(w, r, http.StatusBadRequest, "", &f, p)
		return
	}
	redirect(w, r, "/targets/"+strconv.FormatInt(v.ID, 10), fmt.Sprintf("Target %q created.", v.Name), false)
}

func (u *ui) target(w http.ResponseWriter, r *http.Request) {
	u.targetPage(w, r, http.StatusOK, r.PathValue("id"), nil, u.newPage(r, "Target", "status"))
}

func (u *ui) updateTarget(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		u.fail(w, r, model.ValidationError(err.Error()))
		return
	}
	ref := r.PathValue("id")
	f := parseTargetForm(r.PostForm)
	v, err := u.svc.UpdateTarget(r.Context(), ref, func(t *model.Target) error {
		nt, err := f.target()
		if err != nil {
			return err
		}
		*t = nt
		return nil
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			u.fail(w, r, err)
			return
		}
		p := u.newPage(r, "Target", "status")
		if !formError(p, "target", err) {
			u.fail(w, r, err)
			return
		}
		u.targetPage(w, r, http.StatusBadRequest, ref, &f, p)
		return
	}
	redirect(w, r, "/targets/"+strconv.FormatInt(v.ID, 10), "Saved.", false)
}

func (u *ui) deleteTarget(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("id")
	t, err := u.svc.GetTarget(r.Context(), ref)
	if err == nil {
		err = u.svc.DeleteTarget(r.Context(), ref)
	}
	if err != nil {
		u.fail(w, r, err)
		return
	}
	redirect(w, r, "/", fmt.Sprintf("Target %q deleted.", t.Name), false)
}

func (u *ui) checkTarget(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("id")
	res, err := u.svc.CheckNow(r.Context(), ref)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	back := "/targets/" + url.PathEscape(ref)
	if !res.OK {
		redirect(w, r, back, "Check failed: "+res.Error, true)
		return
	}
	msg := fmt.Sprintf("Check OK: %d ms", res.LatencyMS)
	if res.StatusCode != 0 {
		msg += fmt.Sprintf(" (HTTP %d)", res.StatusCode)
	}
	redirect(w, r, back, msg, false)
}

// ---- channels ----

func (u *ui) channels(w http.ResponseWriter, r *http.Request) {
	chs, err := u.svc.ListChannels(r.Context())
	if err != nil {
		u.fail(w, r, err)
		return
	}
	p := u.newPage(r, "Channels", "channels")
	p.Channels = chs
	u.render(w, http.StatusOK, "channels", p)
}

func (u *ui) newChannel(w http.ResponseWriter, r *http.Request) {
	p := u.newPage(r, "Add channel", "channels")
	p.CForm = formFromChannel(model.Channel{Type: model.ChannelTelegram, Enabled: true, Config: model.ChannelConfig{}})
	u.render(w, http.StatusOK, "channel", p)
}

func (u *ui) createChannel(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		u.fail(w, r, model.ValidationError(err.Error()))
		return
	}
	f := parseChannelForm(r.PostForm, nil)
	cfg, err := channelConfig(f, r.PostForm)
	var c model.Channel
	if err == nil {
		c, err = u.svc.CreateChannel(r.Context(), model.Channel{Name: f.Name, Type: f.Type, Config: cfg,
			Enabled: f.Enabled, IsDefault: f.IsDefault})
	}
	if err != nil {
		p := u.newPage(r, "Add channel", "channels")
		if !formError(p, "channel", err) {
			u.fail(w, r, err)
			return
		}
		p.CForm = f
		u.render(w, http.StatusBadRequest, "channel", p)
		return
	}
	redirect(w, r, "/channels/"+strconv.FormatInt(c.ID, 10), fmt.Sprintf("Channel %q created.", c.Name), false)
}

func (u *ui) channel(w http.ResponseWriter, r *http.Request) {
	c, err := u.svc.GetChannel(r.Context(), r.PathValue("id"))
	if err != nil {
		u.fail(w, r, err)
		return
	}
	p := u.newPage(r, c.Name, "channels")
	p.CForm = formFromChannel(c)
	u.render(w, http.StatusOK, "channel", p)
}

func (u *ui) updateChannel(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		u.fail(w, r, model.ValidationError(err.Error()))
		return
	}
	ref := r.PathValue("id")
	prev, err := u.svc.GetChannel(r.Context(), ref)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	f := parseChannelForm(r.PostForm, formFromChannel(prev).SecretSet)
	f.ID = prev.ID
	c, err := u.svc.UpdateChannel(r.Context(), ref, func(c *model.Channel) error {
		cfg, err := channelConfig(f, r.PostForm)
		if err != nil {
			return err
		}
		c.Name, c.Type, c.Enabled, c.IsDefault, c.Config = f.Name, f.Type, f.Enabled, f.IsDefault, cfg
		return nil
	})
	if err != nil {
		p := u.newPage(r, prev.Name, "channels")
		if !formError(p, "channel", err) {
			u.fail(w, r, err)
			return
		}
		p.CForm = f
		u.render(w, http.StatusBadRequest, "channel", p)
		return
	}
	redirect(w, r, "/channels/"+strconv.FormatInt(c.ID, 10), "Saved.", false)
}

func (u *ui) deleteChannel(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("id")
	c, err := u.svc.GetChannel(r.Context(), ref)
	if err == nil {
		err = u.svc.DeleteChannel(r.Context(), ref)
	}
	if err != nil {
		u.fail(w, r, err)
		return
	}
	redirect(w, r, "/channels", fmt.Sprintf("Channel %q deleted.", c.Name), false)
}

func (u *ui) testChannel(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("id")
	c, err := u.svc.GetChannel(r.Context(), ref)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	back := "/channels"
	if r.FormValue("back") == "channel" {
		back = "/channels/" + strconv.FormatInt(c.ID, 10)
	}
	var se *service.SendError
	switch err := u.svc.TestChannel(r.Context(), ref); {
	case err == nil:
		redirect(w, r, back, fmt.Sprintf("Test sent to %q.", c.Name), false)
	case errors.As(err, &se):
		redirect(w, r, back, "Test failed: "+se.Error(), true)
	default:
		u.fail(w, r, err)
	}
}

// ---- incidents ----

func (u *ui) incidents(w http.ResponseWriter, r *http.Request) {
	ins, err := u.svc.Incidents(r.Context(), service.IncidentQuery{Limit: 100})
	if err != nil {
		u.fail(w, r, err)
		return
	}
	p := u.newPage(r, "Incidents", "incidents")
	p.Incidents = ins
	u.render(w, http.StatusOK, "incidents", p)
}

// ---- settings ----

func (u *ui) settings(w http.ResponseWriter, r *http.Request) {
	p := u.newPage(r, "Settings", "settings")
	p.Settings = p.DefaultsS.KV()
	u.render(w, http.StatusOK, "settings", p)
}

func (u *ui) saveSettings(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		u.fail(w, r, model.ValidationError(err.Error()))
		return
	}
	kv := map[string]string{}
	for _, k := range model.SettingKeys {
		if vals, ok := r.PostForm[k]; ok && len(vals) > 0 {
			kv[k] = vals[0]
		}
	}
	if _, err := u.svc.UpdateSettings(r.Context(), kv); err != nil {
		p := u.newPage(r, "Settings", "settings")
		if !formError(p, "settings", err) {
			u.fail(w, r, err)
			return
		}
		p.Settings = p.DefaultsS.KV()
		for k, v := range kv {
			p.Settings[k] = v
		}
		u.render(w, http.StatusBadRequest, "settings", p)
		return
	}
	redirect(w, r, "/settings", "Settings saved.", false)
}
