package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

type viberBot struct {
	hc                            *http.Client
	base, token, receiver, sender string
}

func (v *viberBot) Send(ctx context.Context, m Message) error {
	status, body, err := postJSON(ctx, v.hc, v.base+"/pa/send_message", map[string]any{
		"receiver": v.receiver, "type": "text", "sender": map[string]string{"name": v.sender}, "text": m.Body,
	}, map[string]string{"X-Viber-Auth-Token": v.token})
	if err != nil {
		return err
	}
	if err := httpError(status, body); err != nil {
		return err
	}
	var r struct {
		Status        *int   `json:"status"`
		StatusMessage string `json:"status_message"`
	}
	if json.Unmarshal(body, &r) != nil || r.Status == nil {
		return fmt.Errorf("viber: unexpected response")
	}
	if *r.Status == 0 {
		return nil
	}
	err = fmt.Errorf("viber status %d: %s", *r.Status, r.StatusMessage)
	if *r.Status == 12 { // tooManyRequests
		return err
	}
	return Permanent(err)
}
