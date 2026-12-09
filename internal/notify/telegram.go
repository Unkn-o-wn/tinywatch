package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

type telegram struct {
	hc                  *http.Client
	base, token, chatID string
}

func (t *telegram) Send(ctx context.Context, m Message) error {
	status, body, err := postJSON(ctx, t.hc, t.base+"/bot"+t.token+"/sendMessage", map[string]any{
		"chat_id": t.chatID, "text": m.Body, "disable_web_page_preview": true,
	}, nil)
	if err != nil {
		return err
	}
	var r struct {
		OK          bool   `json:"ok"`
		ErrorCode   int    `json:"error_code"`
		Description string `json:"description"`
	}
	if json.Unmarshal(body, &r) == nil && r.OK && status/100 == 2 {
		return nil
	}
	code := r.ErrorCode
	if code == 0 {
		code = status
	}
	if r.Description == "" {
		return httpError(status, body)
	}
	err = fmt.Errorf("telegram error %d: %s", code, r.Description)
	if code == http.StatusTooManyRequests || code >= 500 {
		return err
	}
	return Permanent(err)
}
