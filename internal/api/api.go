// Package api serves the REST API under /api/v1 plus GET /health (D13).
// Handlers only translate HTTP to service calls; all rules live in
// internal/service.
package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"

	"healthcheck/internal/model"
	"healthcheck/internal/service"
	"healthcheck/internal/store"
)

// MaxBody bounds request bodies (imports included).
const MaxBody = 4 << 20

type api struct {
	svc *service.Service
	log *slog.Logger
}

// Register mounts GET /health and every /api/v1 route on mux.
func Register(mux *http.ServeMux, svc *service.Service) {
	a := &api{svc: svc, log: svc.Log}
	mux.HandleFunc("GET /health", a.health)
	mux.HandleFunc("GET /api/v1/status", a.status)

	mux.HandleFunc("GET /api/v1/targets", a.listTargets)
	mux.HandleFunc("POST /api/v1/targets", a.createTarget)
	mux.HandleFunc("GET /api/v1/targets/{ref}", a.getTarget)
	mux.HandleFunc("PATCH /api/v1/targets/{ref}", a.patchTarget)
	mux.HandleFunc("DELETE /api/v1/targets/{ref}", a.deleteTarget)
	mux.HandleFunc("POST /api/v1/targets/{ref}/check", a.checkTarget)
	mux.HandleFunc("GET /api/v1/targets/{ref}/results", a.targetResults)
	mux.HandleFunc("GET /api/v1/targets/{ref}/incidents", a.targetIncidents)

	mux.HandleFunc("GET /api/v1/channels", a.listChannels)
	mux.HandleFunc("POST /api/v1/channels", a.createChannel)
	mux.HandleFunc("GET /api/v1/channels/{ref}", a.getChannel)
	mux.HandleFunc("PATCH /api/v1/channels/{ref}", a.patchChannel)
	mux.HandleFunc("DELETE /api/v1/channels/{ref}", a.deleteChannel)
	mux.HandleFunc("POST /api/v1/channels/{ref}/test", a.testChannel)

	mux.HandleFunc("GET /api/v1/incidents", a.incidents)
	mux.HandleFunc("GET /api/v1/settings", a.getSettings)
	mux.HandleFunc("PATCH /api/v1/settings", a.patchSettings)
	mux.HandleFunc("GET /api/v1/export", a.export)
	mux.HandleFunc("POST /api/v1/import", a.importConfig)

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "no such API endpoint: "+r.Method+" "+r.URL.Path)
	})
}

// ---- JSON helpers ----

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

type errorBody struct {
	Error   string                `json:"error"`
	Targets []model.TargetProblem `json:"targets,omitempty"`
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, errorBody{Error: msg})
}

// fail maps service errors to the D13 error shapes.
func (a *api) fail(w http.ResponseWriter, r *http.Request, err error) {
	var pe *service.ProblemsError
	var se *service.SendError
	var mbe *http.MaxBytesError
	switch {
	case errors.As(err, &pe):
		writeJSON(w, http.StatusBadRequest, errorBody{Error: pe.Msg, Targets: pe.Targets})
	case errors.As(err, &se):
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": se.Error()})
	case errors.As(err, &mbe):
		writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
	case model.IsValidation(err):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, store.ErrDuplicate):
		writeError(w, http.StatusConflict, err.Error())
	default:
		a.log.Error("api error", "method", r.Method, "path", r.URL.Path, "error", err)
		writeError(w, http.StatusInternalServerError, "internal error: "+err.Error())
	}
}

func readBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	return io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBody))
}

func intQuery(r *http.Request, key string, def int) (int, error) {
	v := r.URL.Query().Get(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, model.ValidationError(key + " must be a positive integer")
	}
	return n, nil
}

func boolQuery(r *http.Request, key string) (bool, error) {
	v := r.URL.Query().Get(key)
	if v == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, model.ValidationError(key + " must be true or false")
	}
	return b, nil
}

// ---- handlers ----

func (a *api) health(w http.ResponseWriter, r *http.Request) {
	h, ok := a.svc.Health(r.Context())
	status := http.StatusOK
	if !ok {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, h)
}

func (a *api) status(w http.ResponseWriter, r *http.Request) {
	st, err := a.svc.Status(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (a *api) listTargets(w http.ResponseWriter, r *http.Request) {
	ts, err := a.svc.ListTargets(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, ts)
}

func (a *api) createTarget(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(w, r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	t := service.NewTarget()
	if err := service.DecodeTarget(body, &t); err != nil {
		a.fail(w, r, err)
		return
	}
	v, err := a.svc.CreateTarget(r.Context(), t)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

func (a *api) getTarget(w http.ResponseWriter, r *http.Request) {
	v, err := a.svc.GetTarget(r.Context(), r.PathValue("ref"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (a *api) patchTarget(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(w, r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	v, err := a.svc.UpdateTarget(r.Context(), r.PathValue("ref"), func(t *model.Target) error {
		return service.DecodeTarget(body, t)
	})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (a *api) deleteTarget(w http.ResponseWriter, r *http.Request) {
	if err := a.svc.DeleteTarget(r.Context(), r.PathValue("ref")); err != nil {
		a.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *api) checkTarget(w http.ResponseWriter, r *http.Request) {
	res, err := a.svc.CheckNow(r.Context(), r.PathValue("ref"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *api) targetResults(w http.ResponseWriter, r *http.Request) {
	limit, err := intQuery(r, "limit", 100)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	rs, err := a.svc.Results(r.Context(), r.PathValue("ref"), limit)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, rs)
}

func (a *api) targetIncidents(w http.ResponseWriter, r *http.Request) {
	a.listIncidents(w, r, r.PathValue("ref"))
}

func (a *api) incidents(w http.ResponseWriter, r *http.Request) {
	a.listIncidents(w, r, r.URL.Query().Get("target"))
}

func (a *api) listIncidents(w http.ResponseWriter, r *http.Request, target string) {
	limit, err := intQuery(r, "limit", 50)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	open, err := boolQuery(r, "open")
	if err != nil {
		a.fail(w, r, err)
		return
	}
	ins, err := a.svc.Incidents(r.Context(), service.IncidentQuery{Target: target, OpenOnly: open, Limit: limit})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, ins)
}

func (a *api) listChannels(w http.ResponseWriter, r *http.Request) {
	cs, err := a.svc.ListChannels(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, cs)
}

func (a *api) getChannel(w http.ResponseWriter, r *http.Request) {
	c, err := a.svc.GetChannel(r.Context(), r.PathValue("ref"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (a *api) createChannel(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(w, r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	c := service.NewChannel()
	if err := service.DecodeStrict(body, &c); err != nil {
		a.fail(w, r, err)
		return
	}
	out, err := a.svc.CreateChannel(r.Context(), c)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

// channelPatch is the PATCH body: absent fields keep their value. config is
// merged key by key into the stored config; secrets follow D10 ("********"
// keeps, "" clears).
type channelPatch struct {
	ID        json.RawMessage     `json:"id"`
	Name      *string             `json:"name"`
	Type      *string             `json:"type"`
	Config    model.ChannelConfig `json:"config"`
	IsDefault *bool               `json:"is_default"`
	Enabled   *bool               `json:"enabled"`
	CreatedAt json.RawMessage     `json:"created_at"`
	UpdatedAt json.RawMessage     `json:"updated_at"`
}

func (a *api) patchChannel(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(w, r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	var p channelPatch
	if err := service.DecodeStrict(body, &p); err != nil {
		a.fail(w, r, err)
		return
	}
	out, err := a.svc.UpdateChannel(r.Context(), r.PathValue("ref"), func(c *model.Channel) error {
		if p.Name != nil {
			c.Name = *p.Name
		}
		if p.Type != nil {
			c.Type = *p.Type
		}
		if p.IsDefault != nil {
			c.IsDefault = *p.IsDefault
		}
		if p.Enabled != nil {
			c.Enabled = *p.Enabled
		}
		for k, v := range p.Config {
			c.Config[k] = v
		}
		return nil
	})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *api) deleteChannel(w http.ResponseWriter, r *http.Request) {
	if err := a.svc.DeleteChannel(r.Context(), r.PathValue("ref")); err != nil {
		a.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *api) testChannel(w http.ResponseWriter, r *http.Request) {
	if err := a.svc.TestChannel(r.Context(), r.PathValue("ref")); err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *api) getSettings(w http.ResponseWriter, r *http.Request) {
	s, err := a.svc.GetSettings(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s)
}

func (a *api) patchSettings(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(w, r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	var raw map[string]json.RawMessage
	if err := service.DecodeStrict(body, &raw); err != nil {
		a.fail(w, r, err)
		return
	}
	kv, err := service.SettingsKV(raw)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	s, err := a.svc.UpdateSettings(r.Context(), kv)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s)
}

func (a *api) export(w http.ResponseWriter, r *http.Request) {
	secrets, err := boolQuery(r, "secrets")
	if err != nil {
		a.fail(w, r, err)
		return
	}
	ex, err := a.svc.Export(r.Context(), secrets)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, ex)
}

func (a *api) importConfig(w http.ResponseWriter, r *http.Request) {
	if m := r.URL.Query().Get("mode"); m != "" && m != "merge" {
		writeError(w, http.StatusBadRequest, "unsupported import mode "+strconv.Quote(m)+": only merge is supported")
		return
	}
	body, err := readBody(w, r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	res, err := a.svc.Import(r.Context(), body)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
