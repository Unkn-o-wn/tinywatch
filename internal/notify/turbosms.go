package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
)

// turboSMS sends SMS or Viber messages through TurboSMS (O1 success rules).
type turboSMS struct {
	hc                  *http.Client
	log                 *slog.Logger
	base, token, sender string
	recipients          []string
	viber               bool
}

func (t *turboSMS) Send(ctx context.Context, m Message) error {
	req := map[string]any{"recipients": t.recipients}
	if t.viber {
		req["viber"] = map[string]string{"sender": t.sender, "text": m.Body}
	} else {
		req["sms"] = map[string]string{"sender": t.sender, "text": m.SMSBody}
	}
	status, body, err := postJSON(ctx, t.hc, t.base+"/message/send.json", req, map[string]string{"Authorization": "Bearer " + t.token})
	if err != nil {
		return err
	}
	if err := httpError(status, body); err != nil {
		return err
	}
	var r struct {
		Code   *int            `json:"response_code"`
		Status string          `json:"response_status"`
		Result json.RawMessage `json:"response_result"`
	}
	if json.Unmarshal(body, &r) != nil || r.Code == nil {
		return fmt.Errorf("TurboSMS: unexpected non-JSON response")
	}
	switch *r.Code {
	case 0, 800, 801:
		return nil
	case 802, 803:
		t.log.Warn("TurboSMS partially accepted", "response_code", *r.Code, "response_status", r.Status, "response_result", string(r.Result))
		return nil
	}
	return Permanent(fmt.Errorf("TurboSMS response_code=%d %s", *r.Code, r.Status))
}
