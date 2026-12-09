// Package monitor runs the checks (scheduler), the pure UP/DOWN state machine
// and the retention pruner.
package monitor

import (
	"time"

	"healthcheck/internal/model"
)

// Incident is the open incident as seen by the state machine (A4).
type Incident struct {
	ID             int64
	StartedAt      time.Time
	Cause          string
	LastReminderAt time.Time // zero = no reminder yet
}

// State is the target_state row plus the open incident, if any.
type State struct {
	model.TargetState
	Open *Incident
}

// Thresholds are the effective per-target state-machine parameters.
type Thresholds struct {
	Failure  int
	Success  int
	Reminder time.Duration // 0 = off
}

// Event is emitted by Evaluate.
type Event interface{ event() }

// OpenIncident: the target went DOWN.
type OpenIncident struct {
	StartedAt time.Time
	Cause     string
}

// ResolveIncident: the target RECOVERED.
type ResolveIncident struct{ ResolvedAt time.Time }

// Reminder: the target is STILL DOWN and a reminder is due.
type Reminder struct{}

func (OpenIncident) event()    {}
func (ResolveIncident) event() {}
func (Reminder) event()        {}

// Evaluate applies one result to the state (D5 + A4). It is pure: the input
// state is not modified.
func Evaluate(s State, th Thresholds, r model.Result, now time.Time) (State, []Event) {
	if s.Open != nil {
		o := *s.Open
		s.Open = &o
	}
	if s.State == "" {
		s.State = model.StateUnknown
	}
	s.LastCheckedAt, s.LastOK, s.LastLatencyMS, s.LastError = r.TS, r.OK, r.LatencyMS, r.Error
	var ev []Event
	if !r.OK {
		wasDown := s.State == model.StateDown
		s.ConsecutiveFailures++
		s.ConsecutiveSuccesses, s.FirstSuccessAt = 0, time.Time{}
		if s.ConsecutiveFailures == 1 || s.FirstFailureAt.IsZero() {
			s.FirstFailureAt = r.TS
		}
		if !wasDown && s.ConsecutiveFailures >= th.Failure {
			s.State, s.StateChangedAt = model.StateDown, now
			s.Open = &Incident{StartedAt: s.FirstFailureAt, Cause: r.Error}
			ev = append(ev, OpenIncident{StartedAt: s.FirstFailureAt, Cause: r.Error})
		}
		if wasDown && th.Reminder > 0 && s.Open != nil {
			base := s.Open.LastReminderAt
			if base.IsZero() {
				base = s.StateChangedAt
			}
			if now.Sub(base) >= th.Reminder {
				s.Open.LastReminderAt = now
				ev = append(ev, Reminder{})
			}
		}
		return s, ev
	}
	s.ConsecutiveSuccesses++
	s.ConsecutiveFailures, s.FirstFailureAt = 0, time.Time{}
	if s.ConsecutiveSuccesses == 1 || s.FirstSuccessAt.IsZero() {
		s.FirstSuccessAt = r.TS
	}
	if s.ConsecutiveSuccesses >= th.Success {
		switch s.State {
		case model.StateDown:
			s.State, s.StateChangedAt = model.StateUp, now
			s.Open = nil
			ev = append(ev, ResolveIncident{ResolvedAt: s.FirstSuccessAt})
		case model.StateUnknown:
			s.State, s.StateChangedAt = model.StateUp, now
		}
	}
	return s, ev
}
