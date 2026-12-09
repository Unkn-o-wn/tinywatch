package notify

import (
	"context"
	"net/http"
)

type webhook struct {
	hc      *http.Client
	url     string
	headers map[string]string
}

func (w *webhook) Send(ctx context.Context, m Message) error {
	status, body, err := postJSON(ctx, w.hc, w.url, map[string]any{
		"kind": m.Kind, "subject": m.Subject, "text": m.Body, "sms_text": m.SMSBody,
		"target": m.Target, "incident_id": m.IncidentID,
	}, w.headers)
	if err != nil {
		return err
	}
	return httpError(status, body)
}
