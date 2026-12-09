package model

import (
	"fmt"
	"strconv"
	"time"
	"unicode/utf8"
)

// Settings are the global defaults (D5), stored as key/value rows.
type Settings struct {
	DefaultIntervalS        int    `json:"default_interval_s"`
	DefaultTimeoutS         int    `json:"default_timeout_s"`
	DefaultFailureThreshold int    `json:"default_failure_threshold"`
	DefaultSuccessThreshold int    `json:"default_success_threshold"`
	DefaultReminderM        int    `json:"default_reminder_m"`
	RetentionDays           int    `json:"retention_days"`
	IncidentRetentionDays   int    `json:"incident_retention_days"`
	Timezone                string `json:"timezone"`
	InstanceName            string `json:"instance_name"`
}

// DefaultSettings returns the D5 defaults.
func DefaultSettings() Settings {
	return Settings{
		DefaultIntervalS:        60,
		DefaultTimeoutS:         10,
		DefaultFailureThreshold: 3,
		DefaultSuccessThreshold: 1,
		DefaultReminderM:        0,
		RetentionDays:           30,
		IncidentRetentionDays:   180,
		Timezone:                "UTC",
	}
}

// Limits (D5).
const (
	MinIntervalS, MaxIntervalS         = 10, 86400
	MinTimeoutS, MaxTimeoutS           = 1, 60
	MinThreshold, MaxThreshold         = 1, 10
	MinReminderM, MaxReminderM         = 5, 10080
	MinRetentionDays, MaxRetentionDays = 1, 365
	MinIncidentRetDays, MaxIncidentRet = 7, 3650
	MaxInstanceName                    = 40
)

func (s *Settings) intFields() map[string]*int {
	return map[string]*int{
		"default_interval_s":        &s.DefaultIntervalS,
		"default_timeout_s":         &s.DefaultTimeoutS,
		"default_failure_threshold": &s.DefaultFailureThreshold,
		"default_success_threshold": &s.DefaultSuccessThreshold,
		"default_reminder_m":        &s.DefaultReminderM,
		"retention_days":            &s.RetentionDays,
		"incident_retention_days":   &s.IncidentRetentionDays,
	}
}

// SettingKeys lists every settings key.
var SettingKeys = []string{
	"default_interval_s", "default_timeout_s", "default_failure_threshold",
	"default_success_threshold", "default_reminder_m", "retention_days",
	"incident_retention_days", "timezone", "instance_name",
}

// KV encodes settings as key/value strings for storage.
func (s Settings) KV() map[string]string {
	kv := map[string]string{"timezone": s.Timezone, "instance_name": s.InstanceName}
	for k, p := range s.intFields() {
		kv[k] = strconv.Itoa(*p)
	}
	return kv
}

// Set assigns one key from its string form (used by storage and CLI "key=value").
func (s *Settings) Set(key, value string) error {
	switch key {
	case "timezone":
		s.Timezone = value
		return nil
	case "instance_name":
		s.InstanceName = value
		return nil
	}
	p, ok := s.intFields()[key]
	if !ok {
		return ValidationError(fmt.Sprintf("unknown setting %q", key))
	}
	n, err := strconv.Atoi(value)
	if err != nil {
		return ValidationError(fmt.Sprintf("%s must be an integer", key))
	}
	*p = n
	return nil
}

// SettingsFromKV overlays stored key/values on the defaults; unknown keys are ignored.
func SettingsFromKV(kv map[string]string) Settings {
	s := DefaultSettings()
	for _, k := range SettingKeys {
		if v, ok := kv[k]; ok {
			_ = s.Set(k, v)
		}
	}
	return s
}

func rangeErr(name string, v, lo, hi int) error {
	if v < lo || v > hi {
		return ValidationError(fmt.Sprintf("%s must be between %d and %d", name, lo, hi))
	}
	return nil
}

func reminderErr(name string, v int) error {
	if v != 0 && (v < MinReminderM || v > MaxReminderM) {
		return ValidationError(fmt.Sprintf("%s must be 0 (off) or between %d and %d", name, MinReminderM, MaxReminderM))
	}
	return nil
}

// Validate checks every setting against the D5 limits.
func (s Settings) Validate() error {
	checks := []error{
		rangeErr("default_interval_s", s.DefaultIntervalS, MinIntervalS, MaxIntervalS),
		rangeErr("default_timeout_s", s.DefaultTimeoutS, MinTimeoutS, MaxTimeoutS),
		rangeErr("default_failure_threshold", s.DefaultFailureThreshold, MinThreshold, MaxThreshold),
		rangeErr("default_success_threshold", s.DefaultSuccessThreshold, MinThreshold, MaxThreshold),
		reminderErr("default_reminder_m", s.DefaultReminderM),
		rangeErr("retention_days", s.RetentionDays, MinRetentionDays, MaxRetentionDays),
		rangeErr("incident_retention_days", s.IncidentRetentionDays, MinIncidentRetDays, MaxIncidentRet),
	}
	for _, err := range checks {
		if err != nil {
			return err
		}
	}
	if s.DefaultTimeoutS >= s.DefaultIntervalS {
		return ValidationError(fmt.Sprintf("default_timeout_s %ds must be less than default_interval_s %ds", s.DefaultTimeoutS, s.DefaultIntervalS))
	}
	if _, err := time.LoadLocation(s.Timezone); err != nil || s.Timezone == "" {
		return ValidationError(fmt.Sprintf("timezone %q is not a valid IANA time zone", s.Timezone))
	}
	if utf8.RuneCountInString(s.InstanceName) > MaxInstanceName {
		return ValidationError(fmt.Sprintf("instance_name must be at most %d characters", MaxInstanceName))
	}
	return nil
}

// Location returns the configured time zone, falling back to UTC.
func (s Settings) Location() *time.Location {
	if loc, err := time.LoadLocation(s.Timezone); err == nil && s.Timezone != "" {
		return loc
	}
	return time.UTC
}
