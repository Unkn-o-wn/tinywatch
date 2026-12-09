package notify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"healthcheck/internal/model"
	"healthcheck/internal/store"
)

// Backoff after the n-th failed attempt (A2): next = now + Backoff[n-1].
var Backoff = []time.Duration{10 * time.Second, 30 * time.Second, 2 * time.Minute, 5 * time.Minute}

// MaxAttempts is the delivery attempt limit per alert.
const MaxAttempts = 5

// SendTimeout bounds each send.
const SendTimeout = 15 * time.Second

// Dispatcher drains the alerts outbox (D6).
type Dispatcher struct {
	DB       *store.DB
	Log      *slog.Logger
	Clock    func() time.Time
	Interval time.Duration // poll period, default 2s
	// NewNotifier builds the adapter for a channel; defaults to New with a shared client.
	NewNotifier func(model.Channel) (Notifier, error)
}

// NewDispatcher returns a dispatcher with production defaults.
func NewDispatcher(db *store.DB, hc *http.Client, log *slog.Logger) *Dispatcher {
	if hc == nil {
		hc = NewHTTPClient()
	}
	if log == nil {
		log = slog.Default()
	}
	return &Dispatcher{
		DB: db, Log: log, Clock: time.Now, Interval: 2 * time.Second,
		NewNotifier: func(ch model.Channel) (Notifier, error) { return New(ch, hc, log) },
	}
}

// Run polls until ctx is cancelled; pending rows are resumed on start.
// Cancellation stops picking new alerts, but a send already in progress and
// its outcome write are not cancelled (N10): they finish within SendTimeout,
// and Run returns after that.
func (d *Dispatcher) Run(ctx context.Context) {
	t := time.NewTicker(d.Interval)
	defer t.Stop()
	for {
		if _, err := d.Tick(ctx); err != nil && ctx.Err() == nil {
			d.Log.Error("dispatcher", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Tick expires stale alerts, then sends due alerts in id order until no
// further progress is possible now. It returns the number of alerts settled
// (sent or failed).
func (d *Dispatcher) Tick(ctx context.Context) (int, error) {
	now := d.Clock()
	if n, err := store.ExpireAlerts(ctx, d.DB, now.Add(-time.Hour)); err != nil {
		return 0, err
	} else if n > 0 {
		d.Log.Error("alerts expired undelivered after 1h", "count", n)
	}
	settled := 0
	for ctx.Err() == nil {
		batch, err := store.PendingAlerts(ctx, d.DB, d.Clock(), 50)
		if err != nil || len(batch) == 0 {
			return settled, err
		}
		progress := 0
		for _, a := range batch {
			if ctx.Err() != nil {
				return settled + progress, ctx.Err()
			}
			done, err := d.deliver(context.WithoutCancel(ctx), a)
			if err != nil {
				return settled, err
			}
			if done {
				progress++
			}
		}
		settled += progress
		if progress == 0 {
			return settled, nil
		}
	}
	return settled, ctx.Err()
}

// deliver sends one alert and records the outcome; done reports sent/failed.
// Tick passes a context that shutdown does not cancel.
func (d *Dispatcher) deliver(ctx context.Context, a model.Alert) (done bool, err error) {
	ch, err := store.GetChannel(ctx, d.DB, a.ChannelID)
	if err != nil {
		return false, err
	}
	var sendErr error
	if !ch.Enabled {
		sendErr = Permanent(errors.New("channel disabled"))
	} else if n, err := d.NewNotifier(ch); err != nil {
		sendErr = Permanent(err)
	} else {
		m := Message{Kind: a.Kind, Subject: a.Subject, Body: a.Body, SMSBody: a.SMSBody, Target: a.TargetName, IncidentID: a.IncidentID}
		sendErr = SafeSend(ctx, n, m)
	}
	now := d.Clock()
	attempts := a.Attempts + 1
	log := d.Log.With("alert_id", a.ID, "channel", ch.Name, "kind", a.Kind, "attempt", attempts)
	switch {
	case sendErr == nil:
		return true, store.MarkAlertSent(ctx, d.DB, a.ID, attempts, now)
	case !IsPermanent(sendErr) && attempts < MaxAttempts:
		log.Warn("notification attempt failed", "error", sendErr)
		return false, store.MarkAlertRetry(ctx, d.DB, a.ID, attempts, now.Add(Backoff[attempts-1]), errText(sendErr))
	default:
		log.Error("notification failed", "error", sendErr)
		return true, store.MarkAlertFailed(ctx, d.DB, a.ID, attempts, errText(sendErr))
	}
}

// SafeSend sends with SendTimeout, converting adapter panics into permanent errors.
func SafeSend(ctx context.Context, n Notifier, m Message) (err error) {
	ctx, cancel := context.WithTimeout(ctx, SendTimeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			err = Permanent(fmt.Errorf("notifier panic: %v", r))
		}
	}()
	return n.Send(ctx, m)
}

func errText(err error) string {
	s := err.Error()
	if r := []rune(s); len(r) > 500 {
		s = string(r[:500])
	}
	return s
}

// SendTest sends a test notification synchronously (single attempt) and
// records a kind=test alert row with status sent or failed. The returned error
// is the delivery error (nil on success).
func SendTest(ctx context.Context, db *store.DB, ch model.Channel, s model.Settings, hc *http.Client, log *slog.Logger, now time.Time) error {
	m := Test(ch, now, s)
	n, sendErr := New(ch, hc, log)
	if sendErr == nil {
		sendErr = SafeSend(ctx, n, m)
	}
	a := model.Alert{ChannelID: ch.ID, Kind: model.KindTest, Status: model.AlertSent, Subject: m.Subject, Body: m.Body,
		SMSBody: m.SMSBody, Attempts: 1, SentAt: now}
	if sendErr != nil {
		a.Status, a.LastError, a.SentAt = model.AlertFailed, errText(sendErr), time.Time{}
	}
	if err := store.InsertAlert(ctx, db, &a, now); err != nil {
		return err
	}
	return sendErr
}
