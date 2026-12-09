package notify

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"healthcheck/internal/model"
	"healthcheck/internal/store"
)

type fakeNotifier struct {
	mu      sync.Mutex
	failN   int   // fail the first failN sends
	err     error // error returned while failing
	panics  bool
	sent    []Message // successful sends in order
	tries   []string  // kinds of every attempt in order
	calledN int
}

func (f *fakeNotifier) Send(_ context.Context, m Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calledN++
	f.tries = append(f.tries, m.Kind)
	if f.panics {
		panic("adapter exploded")
	}
	if f.calledN <= f.failN {
		return f.err
	}
	f.sent = append(f.sent, m)
	return nil
}

type dispFixture struct {
	db    *store.DB
	d     *Dispatcher
	now   time.Time
	fake  *fakeNotifier
	ch    model.Channel
	incID int64
}

func newDispFixture(t *testing.T) *dispFixture {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "hc.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	f := &dispFixture{db: db, fake: &fakeNotifier{}, now: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)}
	tg := model.Target{Name: "api", Type: model.TypeHTTP, Address: "http://x", Enabled: true}
	store.CreateTarget(ctx, db, &tg)
	f.ch = model.Channel{Name: "fake", Type: model.ChannelLog, Enabled: true, IsDefault: true, Config: model.ChannelConfig{}}
	store.CreateChannel(ctx, db, &f.ch)
	f.incID, _ = store.OpenIncident(ctx, db, tg.ID, f.now, "boom")
	f.d = NewDispatcher(db, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	f.d.Clock = func() time.Time { return f.now }
	f.d.NewNotifier = func(model.Channel) (Notifier, error) { return f.fake, nil }
	return f
}

func (f *dispFixture) enqueue(t *testing.T, kind string) int64 {
	t.Helper()
	a := model.Alert{IncidentID: f.incID, ChannelID: f.ch.ID, Kind: kind, Subject: kind, Body: kind + " body", SMSBody: kind}
	if err := store.InsertAlert(context.Background(), f.db, &a, f.now); err != nil {
		t.Fatal(err)
	}
	return a.ID
}

func (f *dispFixture) alert(t *testing.T, id int64) model.Alert {
	t.Helper()
	a, err := store.GetAlert(context.Background(), f.db, id)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (f *dispFixture) tick(t *testing.T) {
	t.Helper()
	if _, err := f.d.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestDispatcherSuccessFillsMessage(t *testing.T) {
	f := newDispFixture(t)
	id := f.enqueue(t, model.KindDown)
	f.tick(t)
	a := f.alert(t, id)
	if a.Status != model.AlertSent || a.Attempts != 1 || !a.SentAt.Equal(f.now) {
		t.Fatalf("%+v", a)
	}
	m := f.fake.sent[0]
	if m.Target != "api" || m.IncidentID != f.incID || m.Body != "down body" || m.Kind != "down" {
		t.Fatalf("A5 fields: %+v", m)
	}
}

func TestDispatcherBackoffThenFailed(t *testing.T) {
	f := newDispFixture(t)
	f.fake.failN, f.fake.err = 100, errors.New("HTTP 500: oops")
	id := f.enqueue(t, model.KindDown)
	for i, wait := range Backoff {
		f.tick(t)
		a := f.alert(t, id)
		if a.Status != model.AlertPending || a.Attempts != i+1 || !a.NextAttemptAt.Equal(f.now.Add(wait)) || a.LastError != "HTTP 500: oops" {
			t.Fatalf("attempt %d: %+v", i+1, a)
		}
		f.tick(t) // not due yet: no extra attempt
		if f.fake.calledN != i+1 {
			t.Fatalf("attempt %d: called %d times", i+1, f.fake.calledN)
		}
		f.now = f.now.Add(wait)
	}
	f.tick(t)
	if a := f.alert(t, id); a.Status != model.AlertFailed || a.Attempts != MaxAttempts {
		t.Fatalf("final: %+v", a)
	}
}

func TestDispatcherPermanentAndPanic(t *testing.T) {
	f := newDispFixture(t)
	f.fake.failN, f.fake.err = 1, Permanent(errors.New("HTTP 401: bad token"))
	id := f.enqueue(t, model.KindDown)
	f.tick(t)
	if a := f.alert(t, id); a.Status != model.AlertFailed || a.Attempts != 1 || a.LastError != "HTTP 401: bad token" {
		t.Fatalf("%+v", a)
	}

	f.fake.panics = true
	id = f.enqueue(t, model.KindReminder)
	f.tick(t)
	if a := f.alert(t, id); a.Status != model.AlertFailed || !strings.Contains(a.LastError, "panic") {
		t.Fatalf("%+v", a)
	}
}

func TestDispatcherExpiry(t *testing.T) {
	f := newDispFixture(t)
	id := f.enqueue(t, model.KindDown)
	f.now = f.now.Add(time.Hour + time.Second)
	f.tick(t)
	if a := f.alert(t, id); a.Status != model.AlertFailed || a.LastError != "expired" || f.fake.calledN != 0 {
		t.Fatalf("%+v calls=%d", a, f.fake.calledN)
	}
}

func TestDispatcherOrdering(t *testing.T) {
	f := newDispFixture(t)
	f.fake.failN, f.fake.err = 1, errors.New("timeout")
	down := f.enqueue(t, model.KindDown)
	rec := f.enqueue(t, model.KindRecovered)

	f.tick(t)
	if f.alert(t, rec).Attempts != 0 || len(f.fake.sent) != 0 {
		t.Fatal("RECOVERED must wait while DOWN is pending")
	}
	f.now = f.now.Add(Backoff[0])
	f.tick(t)
	if f.alert(t, down).Status != model.AlertSent || f.alert(t, rec).Status != model.AlertSent {
		t.Fatal("both should be sent")
	}
	if got := strings.Join(f.fake.tries, ","); got != "down,down,recovered" {
		t.Fatalf("attempt order %s", got)
	}
}

func TestDispatcherDisabledChannel(t *testing.T) {
	f := newDispFixture(t)
	id := f.enqueue(t, model.KindDown)
	f.ch.Enabled = false
	store.UpdateChannel(context.Background(), f.db, &f.ch)
	f.tick(t)
	if a := f.alert(t, id); a.Status != model.AlertFailed || f.fake.calledN != 0 {
		t.Fatalf("%+v", a)
	}
}

func TestSendTest(t *testing.T) {
	f := newDispFixture(t)
	ctx := context.Background()
	s := model.DefaultSettings()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := SendTest(ctx, f.db, f.ch, s, nil, log, f.now); err != nil {
		t.Fatal(err)
	}
	srv, _ := fakeProvider(t, fakeResp{401, `{"ok":false,"error_code":401,"description":"Unauthorized"}`})
	tg := model.Channel{Name: "tg", Type: "telegram", Enabled: true, Config: model.ChannelConfig{"bot_token": "1:x", "chat_id": "1", "api_base": srv.URL}}
	store.CreateChannel(ctx, f.db, &tg)
	err := SendTest(ctx, f.db, tg, s, nil, log, f.now)
	if err == nil || !strings.Contains(err.Error(), "Unauthorized") {
		t.Fatal(err)
	}
	var sent, failed int
	f.db.QueryRow("SELECT COUNT(*) FROM alerts WHERE kind='test' AND status='sent'").Scan(&sent)
	f.db.QueryRow("SELECT COUNT(*) FROM alerts WHERE kind='test' AND status='failed' AND last_error LIKE '%Unauthorized%'").Scan(&failed)
	if sent != 1 || failed != 1 {
		t.Fatalf("sent=%d failed=%d", sent, failed)
	}
	// Test alerts never reach the dispatcher.
	if n, _ := f.d.Tick(ctx); n != 0 {
		t.Fatalf("dispatcher settled %d", n)
	}
}

type slowNotifier struct {
	started, release chan struct{}
	ctxErr           error
}

func (s *slowNotifier) Send(ctx context.Context, _ Message) error {
	close(s.started)
	<-s.release
	s.ctxErr = ctx.Err()
	return ctx.Err()
}

// N10: shutdown during a send must not cancel the send or its outcome write;
// the alert ends sent, and no further alert is picked after the stop signal.
func TestDispatcherShutdownFinishesInFlightSend(t *testing.T) {
	f := newDispFixture(t)
	slow := &slowNotifier{started: make(chan struct{}), release: make(chan struct{})}
	f.d.NewNotifier = func(model.Channel) (Notifier, error) { return slow, nil }
	first := f.enqueue(t, model.KindDown)
	second := f.enqueue(t, model.KindReminder)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.d.Run(ctx); close(done) }()
	<-slow.started
	cancel()
	select {
	case <-done:
		t.Fatal("Run returned before the in-flight send finished")
	case <-time.After(50 * time.Millisecond):
	}
	close(slow.release)
	<-done
	if slow.ctxErr != nil {
		t.Fatalf("send context cancelled by shutdown: %v", slow.ctxErr)
	}
	if a := f.alert(t, first); a.Status != model.AlertSent || a.Attempts != 1 {
		t.Fatalf("in-flight alert %+v", a)
	}
	if a := f.alert(t, second); a.Status != model.AlertPending || a.Attempts != 0 {
		t.Fatalf("alert picked after stop: %+v", a)
	}
}
