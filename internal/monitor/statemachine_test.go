package monitor

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"healthcheck/internal/model"
)

var t0 = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

// feed feeds a sequence like "FFFS" (F=fail, S=success), one per minute, and
// returns the final state and a compact event log such as "3:open 4:resolve".
func feed(start State, th Thresholds, seq string) (State, string) {
	s := start
	var log []string
	for i, c := range seq {
		at := t0.Add(time.Duration(i) * time.Minute)
		r := model.Result{TS: at, OK: c == 'S'}
		if !r.OK {
			r.Error = fmt.Sprintf("err%d", i+1)
		}
		var evs []Event
		s, evs = Evaluate(s, th, r, at)
		for _, e := range evs {
			switch e.(type) {
			case OpenIncident:
				log = append(log, fmt.Sprintf("%d:open", i+1))
				s.Open.ID = int64(i + 1) // as the scheduler would after inserting
			case ResolveIncident:
				log = append(log, fmt.Sprintf("%d:resolve", i+1))
			case Reminder:
				log = append(log, fmt.Sprintf("%d:remind", i+1))
			}
		}
	}
	return s, strings.Join(log, " ")
}

func up() State   { return State{TargetState: model.TargetState{State: model.StateUp}} }
func down() State { return State{} }

func TestEvaluateTable(t *testing.T) {
	ft3 := Thresholds{Failure: 3, Success: 1}
	cases := []struct {
		name   string
		start  State
		th     Thresholds
		seq    string
		state  string
		events string
	}{
		{"fail x2 stays up", up(), ft3, "FF", model.StateUp, ""},
		{"fail x3 goes down", up(), ft3, "FFF", model.StateDown, "3:open"},
		{"down only once", up(), ft3, "FFFFFF", model.StateDown, "3:open"},
		{"recovery ST=1", up(), ft3, "FFFS", model.StateUp, "3:open 4:resolve"},
		{"recovery ST=2", up(), Thresholds{Failure: 3, Success: 2}, "FFFSFSS", model.StateUp, "3:open 7:resolve"},
		{"flapping never down at FT=3", up(), ft3, "FSFSFSFFSFFS", model.StateUp, ""},
		{"unknown to down at startup", down(), ft3, "FFF", model.StateDown, "3:open"},
		{"unknown to up silently", down(), ft3, "S", model.StateUp, ""},
		{"unknown stays unknown below ST", down(), Thresholds{Failure: 3, Success: 2}, "S", model.StateUnknown, ""},
		{"flapping cycles", up(), ft3, "FFFSFFFS", model.StateUp, "3:open 4:resolve 7:open 8:resolve"},
		{"no reminder when off", up(), Thresholds{Failure: 1, Success: 1}, "FFFFFFFFFF", model.StateDown, "1:open"},
		{"reminder once per period", up(), Thresholds{Failure: 1, Success: 1, Reminder: 3 * time.Minute}, "FFFFFFFF", model.StateDown, "1:open 4:remind 7:remind"},
		{"none before period", up(), Thresholds{Failure: 1, Success: 1, Reminder: 3 * time.Minute}, "FFF", model.StateDown, "1:open"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, ev := feed(c.start, c.th, c.seq)
			if s.State != c.state || ev != c.events {
				t.Fatalf("state=%s events=%q, want state=%s events=%q", s.State, ev, c.state, c.events)
			}
		})
	}
}

func TestEvaluateTimestamps(t *testing.T) {
	th := Thresholds{Failure: 3, Success: 2}
	s := up()
	var open OpenIncident
	var resolve ResolveIncident
	seq := "SFFFFSS"
	for i, c := range seq {
		at := t0.Add(time.Duration(i) * time.Minute)
		r := model.Result{TS: at, OK: c == 'S', Error: fmt.Sprintf("cause%d", i)}
		var evs []Event
		s, evs = Evaluate(s, th, r, at.Add(time.Second))
		for _, e := range evs {
			switch e := e.(type) {
			case OpenIncident:
				open = e
			case ResolveIncident:
				resolve = e
			}
		}
	}
	// started_at = first failure (index 1); cause = result that crossed the threshold.
	if !open.StartedAt.Equal(t0.Add(time.Minute)) || open.Cause != "cause3" {
		t.Fatalf("open %+v", open)
	}
	// resolved_at = first success of the recovering streak (index 5).
	if !resolve.ResolvedAt.Equal(t0.Add(5 * time.Minute)) {
		t.Fatalf("resolve %+v", resolve)
	}
	if s.ConsecutiveFailures != 0 || !s.FirstFailureAt.IsZero() || s.Open != nil || !s.LastOK {
		t.Fatalf("final state %+v", s)
	}
}

func TestEvaluateCauseKeptAndReminderBase(t *testing.T) {
	th := Thresholds{Failure: 1, Success: 1, Reminder: 10 * time.Minute}
	s := up()
	s, ev := Evaluate(s, th, model.Result{TS: t0, Error: "first"}, t0)
	if len(ev) != 1 || s.Open.Cause != "first" || !s.StateChangedAt.Equal(t0) {
		t.Fatalf("%+v %v", s, ev)
	}
	s, ev = Evaluate(s, th, model.Result{TS: t0.Add(9 * time.Minute), Error: "second"}, t0.Add(9*time.Minute))
	if len(ev) != 0 || s.Open.Cause != "first" || s.LastError != "second" {
		t.Fatalf("cause must stay original: %+v %v", s, ev)
	}
	// Base is state_changed_at until the first reminder, then last_reminder_at.
	s, ev = Evaluate(s, th, model.Result{TS: t0.Add(10 * time.Minute), Error: "x"}, t0.Add(10*time.Minute))
	if len(ev) != 1 || !s.Open.LastReminderAt.Equal(t0.Add(10*time.Minute)) {
		t.Fatalf("%+v %v", s, ev)
	}
	prev := s
	s, ev = Evaluate(s, th, model.Result{TS: t0.Add(19 * time.Minute), Error: "x"}, t0.Add(19*time.Minute))
	if len(ev) != 0 {
		t.Fatal("reminder too early")
	}
	if !prev.Open.LastReminderAt.Equal(t0.Add(10 * time.Minute)) {
		t.Fatal("Evaluate mutated its input")
	}
}
