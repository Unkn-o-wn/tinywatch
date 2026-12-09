package notify

import (
	"context"
	"net/http"
	"net/url"
)

// twilio sends one SMS per recipient (N8: a retry may duplicate earlier ones).
type twilio struct {
	hc                     *http.Client
	base, sid, token, from string
	to                     []string
}

func (t *twilio) Send(ctx context.Context, m Message) error {
	endpoint := t.base + "/2010-04-01/Accounts/" + url.PathEscape(t.sid) + "/Messages.json"
	for _, to := range t.to {
		form := url.Values{"To": {to}, "From": {t.from}, "Body": {m.SMSBody}}
		status, body, err := post(ctx, t.hc, endpoint, "application/x-www-form-urlencoded", []byte(form.Encode()), nil, &[2]string{t.sid, t.token})
		if err != nil {
			return err
		}
		if err := httpError(status, body); err != nil {
			return err
		}
	}
	return nil
}
