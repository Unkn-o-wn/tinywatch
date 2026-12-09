# Live delivery verification (planned 2026-12-10)

All four channels pass automated tests against fake provider servers. This checklist covers the one remaining step: sending through the real providers with real credentials.

Start the server first (`docker compose up -d --build`, or `HC_PORT=18080 ...` if 8080 is taken). Keep secrets out of shell history with `@env:VAR`.

## 1. Telegram
1. Create a bot with @BotFather and copy the token.
2. Send any message to the bot, then open `https://api.telegram.org/bot<TOKEN>/getUpdates` and copy `chat.id`.
3. Add the channel and send a test:
   ```sh
   export TG_TOKEN=...   # bot token
   hc channel add tg telegram --set bot_token=@env:TG_TOKEN --set chat_id=<chat_id> --default
   hc channel test tg
   ```
4. Expected: the message `🧪 TEST: health_check notification` arrives in the chat.

## 2. Email (SMTP)
```sh
export SMTP_PASS=...  # e.g. a Gmail app password
hc channel add mail email --set host=smtp.gmail.com --set port=587 --set tls_mode=starttls \
  --set username=you@gmail.com --set password=@env:SMTP_PASS \
  --set from=you@gmail.com --set to=you@gmail.com
hc channel test mail
```

## 3. SMS (TurboSMS, or Twilio)
```sh
export TURBO_TOKEN=...
hc channel add sms sms --provider turbosms --set token=@env:TURBO_TOKEN \
  --set sender=<approved sender> --set recipients=380XXXXXXXXX
hc channel test sms
```
- Confirm which `response_code` values TurboSMS actually returns. The code currently treats {0, 800, 801} as success and {802, 803} as partial success.
- If the real codes differ, change only the success-set constant in `internal/notify/turbosms.go` (ADR-0007, O1).

## 4. Viber
- Via TurboSMS (the usual route):
  ```sh
  hc channel add viber viber --provider turbosms --set token=@env:TURBO_TOKEN \
    --set sender=<approved Viber sender, ≤28 chars> --set recipients=380XXXXXXXXX
  ```
- With your own commercial bot: `--provider bot --set auth_token=@env:VIBER_TOKEN --set receiver=<user id>`.
  - Since 2024-02-05, Viber creates new bots on commercial terms only.
- Then send a test: `hc channel test viber`.

## 5. End to end
1. Point a target at something you can switch off, or use `demo-target` with `curl -X POST http://127.0.0.1:8081/down`.
2. Expected: exactly one DOWN message on every channel.
3. Switch it back on. Expected: one RECOVERED message with the downtime.
4. `hc incidents` shows each alert as `sent`. If not, `last_error` gives the cause.
