// Package notify renders alert messages and delivers them through channel
// adapters (telegram, email, viber, sms, webhook, log) via a DB outbox.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"healthcheck/internal/model"
)

// Message is one rendered notification.
type Message struct {
	Kind       string // down|recovered|reminder|test
	Subject    string // email subject
	Body       string // full text (telegram/email/viber/webhook/log)
	SMSBody    string // ≤160 chars, ASCII, no emoji
	Target     string // target name ("" for test)
	IncidentID int64  // 0 for test
}

// Notifier delivers a message to one channel.
type Notifier interface {
	Send(ctx context.Context, m Message) error
}

// PermanentError marks a non-retryable failure.
type PermanentError struct{ Err error }

func (e *PermanentError) Error() string { return e.Err.Error() }
func (e *PermanentError) Unwrap() error { return e.Err }

// Permanent wraps err as non-retryable.
func Permanent(err error) error { return &PermanentError{Err: err} }

// IsPermanent reports whether err is non-retryable.
func IsPermanent(err error) bool {
	var p *PermanentError
	return errors.As(err, &p)
}

// NewHTTPClient returns the shared provider client (15s timeout). Redirects
// are not followed: a 3xx is returned as is and classified as an error, so
// requests (and their tokens) never go to a host the channel did not name.
func NewHTTPClient() *http.Client {
	return &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

// New builds the adapter for a channel after validating its config.
func New(ch model.Channel, hc *http.Client, log *slog.Logger) (Notifier, error) {
	if err := model.ValidateChannel(ch); err != nil {
		return nil, Permanent(err)
	}
	if hc == nil {
		hc = NewHTTPClient()
	}
	if log == nil {
		log = slog.Default()
	}
	c := ch.Config
	base := func(def string) string {
		if b := c.Str("api_base"); b != "" {
			return strings.TrimRight(b, "/")
		}
		return def
	}
	switch ch.Type + "/" + ch.Provider() {
	case "telegram/":
		return &telegram{hc: hc, base: base("https://api.telegram.org"), token: c.Str("bot_token"), chatID: c.Str("chat_id")}, nil
	case "email/":
		return newEmail(c), nil
	case "viber/bot":
		name := c.Str("sender_name")
		if name == "" {
			name = "Health Check"
		}
		return &viberBot{hc: hc, base: base("https://chatapi.viber.com"), token: c.Str("auth_token"), receiver: c.Str("receiver"), sender: name}, nil
	case "viber/turbosms", "sms/turbosms":
		return &turboSMS{hc: hc, log: log, base: base("https://api.turbosms.ua"), token: c.Str("token"), sender: c.Str("sender"),
			recipients: c.List("recipients"), viber: ch.Type == model.ChannelViber}, nil
	case "sms/twilio":
		return &twilio{hc: hc, base: base("https://api.twilio.com"), sid: c.Str("account_sid"), token: c.Str("auth_token"),
			from: c.Str("from"), to: c.List("to")}, nil
	case "webhook/":
		return &webhook{hc: hc, url: c.Str("url"), headers: c.Headers()}, nil
	case "log/":
		return &logNotifier{log: log, channel: ch.Name}, nil
	}
	return nil, Permanent(fmt.Errorf("unsupported channel %s/%s", ch.Type, ch.Provider()))
}

// post sends a request and returns status and up to 64 KiB of body. Network
// errors are stripped of the URL so tokens in paths never leak.
func post(ctx context.Context, hc *http.Client, rawURL, contentType string, body []byte, hdr map[string]string, basic *[2]string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return 0, nil, Permanent(errors.New("invalid request URL"))
	}
	req.Header.Set("Content-Type", contentType)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	if basic != nil {
		req.SetBasicAuth(basic[0], basic[1])
	}
	resp, err := hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return 0, nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, b, nil
}

func postJSON(ctx context.Context, hc *http.Client, rawURL string, v any, hdr map[string]string) (int, []byte, error) {
	b, _ := json.Marshal(v)
	return post(ctx, hc, rawURL, "application/json", b, hdr, nil)
}

// httpError classifies a non-2xx response: 429 and 5xx are retryable;
// 1xx, 3xx and other 4xx are permanent. The message is "HTTP <code>: <first 200 bytes of body>".
func httpError(status int, body []byte) error {
	if status >= 200 && status < 300 {
		return nil
	}
	b := strings.TrimSpace(string(body))
	if len(b) > 200 {
		b = b[:200]
	}
	err := fmt.Errorf("HTTP %d: %s", status, b)
	if status == http.StatusTooManyRequests || status >= 500 {
		return err
	}
	return Permanent(err)
}
