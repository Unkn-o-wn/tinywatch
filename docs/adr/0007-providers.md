# ADR-0007: Providers and the adapter interface

**Status:** Accepted (2026-12-09)

## Context

Required channels: Telegram, email, Viber and SMS. Research findings:

- Telegram Bot API is free and simple.
- SMTP is universal.
- Since 2024-02-05 new Viber bots are commercial-only, so a plain bot is not guaranteed to be available. Viber business messages through aggregators (TurboSMS, Infobip, Sinch) are also paid.
- TurboSMS (Ukraine) sends both SMS and Viber through one Bearer-token API. Twilio covers global SMS.
- The operator is Ukrainian-speaking, so one TurboSMS account for SMS and Viber is a good fit.

## Options considered

| Option | Pros | Cons |
|---|---|---|
| **One interface; TurboSMS (SMS + Viber), Twilio, Viber bot, webhook** | Covers every requirement. Webhook is about 30 lines and reaches any other gateway | Four SMS/Viber code paths |
| Add Infobip, Sinch, Vonage adapters | More coverage | More code, no clear user; use the webhook |
| Viber Bot API only | Simple | May be unobtainable for a new user |
| Twilio only for SMS | One provider | Less suitable or more expensive in Ukraine |

## Decision

One interface. Six channel types: `telegram`, `email`, `viber`, `sms`, `webhook`, `log`. `viber` and `sms` take a `provider` field. TurboSMS is the recommended default provider for both. Twilio is the global SMS alternative. The Viber Bot REST API is supported for users who already have a commercial bot.

### Interface (`internal/notify/notifier.go`)

```go
type Message struct {
    Kind       string // down|recovered|reminder|test
    Subject    string // email subject
    Body       string // full text (telegram/email/viber/webhook/log)
    SMSBody    string // <=160 chars, GSM-7 safe, no emoji
    Target     string // target name
    IncidentID int64  // 0 for test
}
type Notifier interface {
    Send(ctx context.Context, m Message) error
}
func New(ch model.Channel, hc *http.Client, log *slog.Logger) (Notifier, error) // validates config
type PermanentError struct{ Err error } // non-retryable failures
```

### Channel configs

`config` is JSON. (S) marks a secret, masked in output. Every HTTP adapter has `api_base` so tests can use fakes.

| type / provider | Fields (required **bold**) | Wire call |
|---|---|---|
| `telegram` | **`bot_token`**(S), **`chat_id`**, `api_base`=`https://api.telegram.org` | `POST {api_base}/bot{token}/sendMessage`, JSON `{"chat_id":..,"text":Body,"disable_web_page_preview":true}`. No `parse_mode`. Success requires `"ok":true` |
| `email` | **`host`**, `port`=587, `username`, `password`(S), **`from`**, **`to`** (comma list), `tls_mode`=`starttls` (`starttls`, `tls`, `none`) | `net/smtp`. `tls` uses `tls.DialWithDialer` (port 465). `starttls` requires the server to offer STARTTLS, else permanent error. AUTH PLAIN when `username` is set. Headers `From`, `To`, `Subject`, `Date`, `Content-Type: text/plain; charset=UTF-8` |
| `viber` / `bot` | **`auth_token`**(S), **`receiver`** (Viber user id), `sender_name`=`Health Check` (max 28 chars), `api_base`=`https://chatapi.viber.com` | `POST {api_base}/pa/send_message`, header `X-Viber-Auth-Token`, JSON `{"receiver":..,"type":"text","sender":{"name":..},"text":Body}`. Success requires `status == 0` |
| `viber` / `turbosms` (default) | **`token`**(S), **`sender`** (max 28 chars), **`recipients`** (comma list, digits like `380671234567`), `api_base`=`https://api.turbosms.ua` | `POST {api_base}/message/send.json`, `Authorization: Bearer`, JSON `{"recipients":[..],"viber":{"sender":..,"text":Body}}` |
| `sms` / `turbosms` (default) | **`token`**(S), **`sender`**, **`recipients`**, `api_base`=`https://api.turbosms.ua` | Same endpoint, JSON `{"recipients":[..],"sms":{"sender":..,"text":SMSBody}}` |
| `sms` / `twilio` | **`account_sid`**, **`auth_token`**(S), **`from`**, **`to`** (comma list, E.164 with `+`), `api_base`=`https://api.twilio.com` | One `POST {api_base}/2010-04-01/Accounts/{sid}/Messages.json` per recipient, Basic auth, form `To`, `From`, `Body=SMSBody`. Success is 2xx |
| `webhook` | **`url`**, `headers` (map; every value treated as secret) | `POST url`, JSON `{"kind":..,"subject":..,"text":Body,"sms_text":SMSBody,"target":..,"incident_id":..}`. Success is 2xx |
| `log` | none | Writes through slog at `warn` (`msg="notification" kind=... text=...`). Always succeeds. Used for the demo |

### TurboSMS success rule (SMS and Viber)

| Response | Outcome |
|---|---|
| Network error, timeout, HTTP 429 or 5xx | Retryable |
| Other HTTP 4xx | `PermanentError` |
| 2xx with a non-JSON body | Retryable |
| `response_code` in {0, 800, 801} | Success |
| `response_code` in {802, 803} | Success, plus a `warn` log with `response_result` (partial accept) |
| Any other `response_code` | `PermanentError("TurboSMS response_code=<n> <response_status>")` |

The test fake returns 800 `SUCCESS_MESSAGE_ACCEPTED`, 802 `SUCCESS_MESSAGE_PARTIAL_ACCEPTED` and 105 `INVALID_TOKEN`.

### Error classification

- `PermanentError`: HTTP 4xx other than 429, Telegram `ok:false` with 400/401/403, Viber `status != 0` other than rate limits, SMTP 5xx, TurboSMS codes above, invalid config.
- Everything else is retryable.

### Email transport details

- Dial with `net.Dialer{Timeout: 10s}` (or `tls.DialWithDialer`).
- `conn.SetDeadline` to the context deadline, or now+15 s.
- Then `smtp.NewClient(conn, host)`.
- The subject is encoded with `mime.QEncoding.Encode("utf-8", subject)`.

### HTTP client

One shared `*http.Client` with a 15 s timeout that does not follow redirects (a 3xx is returned and classified as a permanent error, so a token never travels to another host). Provider errors are summarized as `HTTP 401: <first 200 bytes of body>`. Transport errors drop the request URL entirely (only the inner error of `*url.Error` is kept), so tokens in URLs (Telegram `/bot{token}/`) never reach logs or `last_error`.

## Consequences

- Twilio sends one request per recipient. If a later recipient fails and the whole alert is retried, earlier recipients may receive a duplicate. This is accepted and documented in the README.
- The README "What you need to do" section has step-by-step guides for Telegram (BotFather, then chat_id via `getUpdates`), SMTP (Gmail app password example), TurboSMS (sender registration and token), Twilio (SID, token, From number) and the Viber bot path.
- Other gateways use the webhook adapter.

## Amendments applied

- **A5:** `Message` gains `Target` and `IncidentID`.
- **A13:** email dial timeouts, deadlines, `smtp.NewClient`, Q-encoded subject.
- **N8:** Twilio per-recipient duplicate on retry is documented.
- **N11:** Viber `sender_name` and TurboSMS Viber `sender` validated to at most 28 characters.
- **O1:** TurboSMS success-code rule (above).

## References

- Research: [analogs.md](../research/analogs.md) (channel landscape); Viber REST Bot API, TurboSMS API, Telegram sendMessage, Twilio Message resource (links in analogs.md)
- Related: [ADR-0006](0006-notification-routing.md), [ADR-0010](0010-security.md), [ADR-0011](0011-message-format.md)
