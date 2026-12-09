package service

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"healthcheck/internal/model"
	"healthcheck/internal/store"
)

// Export is the D3 config document: {"settings":{...},"channels":[...],"targets":[...]}.
// Targets refer to channels by name. ids and timestamps are ignored on import.
type Export struct {
	Settings model.Settings  `json:"settings"`
	Channels []model.Channel `json:"channels"`
	Targets  []model.Target  `json:"targets"`
}

// ImportResult counts what an import changed.
type ImportResult struct {
	ChannelsCreated int `json:"channels_created"`
	ChannelsUpdated int `json:"channels_updated"`
	TargetsCreated  int `json:"targets_created"`
	TargetsUpdated  int `json:"targets_updated"`
}

// Export returns the whole config. Secrets are masked unless secrets is true.
func (s *Service) Export(ctx context.Context, secrets bool) (Export, error) {
	var ex Export
	var err error
	if ex.Settings, err = store.GetSettings(ctx, s.DB); err != nil {
		return ex, err
	}
	cs, err := store.ListChannels(ctx, s.DB)
	if err != nil {
		return ex, err
	}
	ex.Channels = make([]model.Channel, 0, len(cs))
	for _, c := range cs {
		if !secrets {
			c = c.Masked()
		}
		c.ID, c.CreatedAt, c.UpdatedAt = 0, time.Time{}, time.Time{}
		ex.Channels = append(ex.Channels, c)
	}
	ts, err := store.ListTargets(ctx, s.DB)
	if err != nil {
		return ex, err
	}
	ex.Targets = make([]model.Target, 0, len(ts))
	for _, t := range ts {
		if !secrets {
			t = t.Masked()
		}
		t.ID, t.CreatedAt, t.UpdatedAt = 0, time.Time{}, time.Time{}
		ex.Targets = append(ex.Targets, t)
	}
	return ex, nil
}

// targetDoc is the JSON form of a target accepted on input: a model.Target
// plus the read-only "effective" field, so a GET body can be sent back.
type targetDoc struct {
	model.Target
	Effective json.RawMessage `json:"effective,omitempty"`
}

// DecodeStrict decodes one JSON value, rejecting unknown fields and trailing
// data. Errors are model.ValidationError.
func DecodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return model.ValidationError("invalid JSON: " + err.Error())
	}
	if dec.More() {
		return model.ValidationError("invalid JSON: trailing data")
	}
	return nil
}

// DecodeTarget decodes a target JSON body over t (absent fields keep their
// value, so it serves both create and PATCH). A present params.headers
// replaces the stored map instead of merging into it, so headers can be
// removed. The read-only "effective" field is accepted and ignored.
func DecodeTarget(data []byte, t *model.Target) error {
	doc := targetDoc{Target: *t}
	var peek struct {
		Params struct {
			Headers json.RawMessage `json:"headers"`
		} `json:"params"`
	}
	if json.Unmarshal(data, &peek) == nil && peek.Params.Headers != nil {
		doc.Params.Headers = nil
	}
	if err := DecodeStrict(data, &doc); err != nil {
		return err
	}
	*t = doc.Target
	return nil
}

// SettingsKV converts a JSON object of settings (numbers or strings) to the
// key=value form used by UpdateSettings.
func SettingsKV(raw map[string]json.RawMessage) (map[string]string, error) {
	kv := make(map[string]string, len(raw))
	for k, v := range raw {
		var str string
		switch {
		case json.Unmarshal(v, &str) == nil:
			kv[k] = str
		case len(v) > 0 && (v[0] == '-' || (v[0] >= '0' && v[0] <= '9')):
			kv[k] = string(v)
		default:
			return nil, model.ValidationError(fmt.Sprintf("setting %s: value must be a number or string", k))
		}
	}
	return kv, nil
}

type importDoc struct {
	Settings map[string]json.RawMessage `json:"settings"`
	Channels []json.RawMessage          `json:"channels"`
	Targets  []json.RawMessage          `json:"targets"`
}

// Import merges a config document (upsert by name, N5: merge only). Each
// channel or target in the document replaces the stored object of that name
// as a whole: omitted fields get their defaults, not the stored values.
// Masked secrets ("********") keep the stored value unless the channel's
// type, provider or destination changed. It is
// atomic: settings, channels and targets go through the same validation as
// the API (A1, A14, A19, N4) and nothing is written if anything is invalid.
// Every target is reloaded afterwards.
func (s *Service) Import(ctx context.Context, data []byte) (ImportResult, error) {
	var res ImportResult
	var doc importDoc
	if err := DecodeStrict(data, &doc); err != nil {
		return res, err
	}
	channels := make([]model.Channel, 0, len(doc.Channels))
	for i, raw := range doc.Channels {
		c := NewChannel()
		if err := DecodeStrict(raw, &c); err != nil {
			return res, model.ValidationError(fmt.Sprintf("channels[%d]: %s", i, err))
		}
		normalizeChannel(&c)
		if err := model.ValidateName(c.Name); err != nil {
			return res, model.ValidationError(fmt.Sprintf("channels[%d]: %s", i, err))
		}
		channels = append(channels, c)
	}
	targets := make([]model.Target, 0, len(doc.Targets))
	for i, raw := range doc.Targets {
		t := NewTarget()
		if err := DecodeTarget(raw, &t); err != nil {
			return res, model.ValidationError(fmt.Sprintf("targets[%d]: %s", i, err))
		}
		normalizeTarget(&t)
		targets = append(targets, t)
	}
	kv, err := SettingsKV(doc.Settings)
	if err != nil {
		return res, err
	}
	now := s.now()
	err = s.DB.Tx(ctx, func(tx *sql.Tx) error {
		set, err := store.GetSettings(ctx, tx)
		if err != nil {
			return err
		}
		if err := applyKV(&set, kv); err != nil {
			return err
		}
		if err := store.SaveSettings(ctx, tx, set); err != nil {
			return err
		}
		for _, c := range channels {
			prev, err := store.FindChannel(ctx, tx, c.Name)
			switch {
			case errors.Is(err, store.ErrNotFound):
				c.ID = 0
				c.Config = model.MergeSecrets(nil, c.Config)
				if err := validateChannel(c); err != nil {
					return err
				}
				if err := store.CreateChannel(ctx, tx, &c); err != nil {
					return err
				}
				res.ChannelsCreated++
			case err != nil:
				return err
			default:
				c.ID, c.CreatedAt, c.UpdatedAt = prev.ID, prev.CreatedAt, prev.UpdatedAt
				base := prev.Config
				if c.Type != prev.Type || c.Provider() != prev.Provider() {
					base = nil
				}
				c.Config = model.MergeSecrets(base, c.Config)
				if err := validateChannel(c); err != nil {
					return err
				}
				if err := store.UpdateChannel(ctx, tx, &c); err != nil {
					return err
				}
				res.ChannelsUpdated++
			}
		}
		for _, t := range targets {
			if err := model.ValidateTarget(t, set); err != nil {
				return model.ValidationError(fmt.Sprintf("target %q: %s", t.Name, err))
			}
			prev, err := store.FindTarget(ctx, tx, t.Name)
			switch {
			case errors.Is(err, store.ErrNotFound):
				t.ID = 0
				t.Params.Headers = model.MergeHeaders(nil, t.Params.Headers)
				if err := saveTarget(ctx, tx, nil, &t, now); err != nil {
					return importErr(t.Name, err)
				}
				res.TargetsCreated++
			case err != nil:
				return err
			default:
				t.ID, t.CreatedAt, t.UpdatedAt = prev.ID, prev.CreatedAt, prev.UpdatedAt
				t.Params.Headers = model.MergeHeaders(prev.Params.Headers, t.Params.Headers)
				if err := saveTarget(ctx, tx, &prev, &t, now); err != nil {
					return importErr(t.Name, err)
				}
				res.TargetsUpdated++
			}
		}
		all, err := store.ListTargets(ctx, tx)
		if err != nil {
			return err
		}
		if p := model.EffectiveProblems(all, set); len(p) > 0 {
			return &ProblemsError{Msg: "settings would make targets invalid", Targets: p}
		}
		return nil
	})
	if err != nil {
		return ImportResult{}, err
	}
	s.reloadAll()
	return res, nil
}

func importErr(name string, err error) error {
	if model.IsValidation(err) {
		return model.ValidationError(fmt.Sprintf("target %q: %s", name, err))
	}
	return err
}

// Seed runs the one-time seed (A10): if seeded_at is not set and there are no
// targets and no channels, the JSON file at path (if any) is imported with
// the normal validation. seeded_at is then written whether or not a file was
// applied, so later starts never seed again. It must run before the scheduler
// starts.
func (s *Service) Seed(ctx context.Context, path string) (applied bool, err error) {
	_, seeded, err := store.SeededAt(ctx, s.DB)
	if err != nil || seeded {
		return false, err
	}
	empty, err := store.IsEmpty(ctx, s.DB)
	if err != nil {
		return false, err
	}
	if empty && strings.TrimSpace(path) != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return false, fmt.Errorf("seed file: %w", err)
		}
		if _, err := s.Import(ctx, data); err != nil {
			return false, fmt.Errorf("seed file %s: %w", path, err)
		}
		applied = true
	}
	return applied, store.SetSeededAt(ctx, s.DB, s.now())
}
