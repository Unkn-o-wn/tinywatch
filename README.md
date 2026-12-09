# health_check (`hc`)

A tiny self-hosted health checker. One static Go binary, `hc`, runs the monitor, the web UI, the REST API and the CLI. It probes your services over HTTP, TCP, ICMP or TLS and sends DOWN, RECOVERED and reminder notifications to Telegram, email, Viber, SMS, a webhook or the log. State lives in one embedded SQLite file. No auth, no external services, no runtime to install.

- Web UI and REST API on `127.0.0.1:8080` by default
- Check types: `http` (status codes, keyword, JSON field), `tcp`, `icmp`, `tls` (certificate expiry)
- Global defaults with per-target overrides; failure and success thresholds; optional reminders
- Persistent notification outbox with retries, so alerts survive restarts and provider outages
- The same binary is the CLI: `hc status`, `hc target add ...`, `hc channel test ...`

Design records: [docs/adr](docs/adr/README.md) · [Non-functional requirements](docs/nfr.md) · [Analogs research](docs/research/analogs.md) · [Improvement proposals](docs/improvement-proposals.md)

> **Provider status.** Every channel is tested against fake provider servers in the test suite. Live delivery through the real Telegram, SMTP, TurboSMS, Twilio and Viber services is scheduled for verification on **2026-12-10**; see [docs/live-verification-checklist.md](docs/live-verification-checklist.md).

## Contents

- [Quick start](#quick-start)
- [Demo](#demo)
- [Bare metal](#bare-metal)
- [VPC notes](#vpc-notes)
- [CLI](#cli)
- [Security and exposure](#security-and-exposure)
- [What you need to do](#what-you-need-to-do)
- [Notification message examples](#notification-message-examples)
- [Backup and restore](#backup-and-restore)
- [Configuration reference](#configuration-reference)
- [Check types and defaults](#check-types-and-defaults)
- [Development](#development)

## Quick start

With Docker (the demo stack, which includes a target you can switch off):

```sh
docker compose up -d --build
open http://127.0.0.1:8080          # or xdg-open on Linux
```

Port already in use? The published ports are configurable: `HC_PORT=18080 DEMO_PORT=18081 docker compose up -d --build`, then open `http://127.0.0.1:18080` and run the demo check with `HC_URL=http://127.0.0.1:18080 DEMO_URL=http://127.0.0.1:18081 make demo-check`. (`MAILPIT_PORT` does the same for Mailpit.)

From source (Go 1.27.5+; with the default `GOTOOLCHAIN=auto` an older Go downloads it automatically):

```sh
make build                          # -> bin/hc (static, CGO_ENABLED=0)
./bin/hc serve                      # UI + API on http://127.0.0.1:8080, DB in ./data/hc.db
./bin/hc target add api https://api.example.com   # probes https://api.example.com/health
./bin/hc status
```

In the UI, add a target with **Add target** on the status page, then add a channel under **Channels** and press **Send test**.

## Demo

The compose file runs two services from the same image: `hc` (the server) and `demo-target` (`hc demo`, a health endpoint you can switch between UP and DOWN). The seed file [`deploy/demo-seed.json`](deploy/demo-seed.json) is applied on the first start of an empty database. It sets a 10 s interval, a 5 s timeout and a failure threshold of 2, and creates:

| Kind | Name | What |
|---|---|---|
| target | `demo` | `http://demo-target:8081/health`, must return JSON `status` = `UP` |
| target | `self` | `http://127.0.0.1:8080/health` (the server itself) |
| channel | `console` | `log`, default: notifications appear in `docker compose logs hc` |
| channel | `demo-mail` | `email` to Mailpit (`mailpit:1025`, no TLS), default but **disabled** |

The seed runs only once. Later edits to the seed file are ignored; use `docker compose down -v` to start over.

### Acceptance walk-through

1. Start the stack and open the UI. Both targets turn **UP** within about 20 s.
   ```sh
   docker compose up -d --build
   open http://127.0.0.1:8080
   ```
2. Break the demo target, with curl or the **Down** button on http://127.0.0.1:8081:
   ```sh
   curl -X POST http://127.0.0.1:8081/down
   ```
3. Within about 20 s (2 failures at 10 s) `demo` shows **DOWN** and an open incident appears under **Incidents**. The log channel prints the notification:
   ```sh
   docker compose logs hc | grep "DOWN: demo"
   ```
4. Fix it. The `✅ RECOVERED: demo ... Downtime: ...` notification appears in the log and the incident gets a duration.
   ```sh
   curl -X POST http://127.0.0.1:8081/up
   ```
5. Another failure mode: `docker compose stop demo-target` gives the cause `connection refused` or `DNS lookup failed: demo-target`. Bring it back with `docker compose start demo-target`.
6. Test notifications: `docker compose exec hc /hc channel test console`, or **Send test** on the channel page in the UI.

Steps 1-4 are automated (bash and curl only; asserts on `/api/v1/status` and `/api/v1/incidents`):

```sh
make demo          # docker compose up -d --build
make demo-check    # prints PASS/FAIL per step; exits non-zero on failure
make demo-down     # docker compose down -v (removes the demo DB volume)
```

### Real email with Mailpit

```sh
docker compose --profile mail up -d --build
docker compose exec hc /hc channel edit demo-mail --enabled=true
docker compose exec hc /hc channel test demo-mail
open http://127.0.0.1:8025          # Mailpit inbox (image axllent/mailpit:v1.29.4)
```

## Bare metal

Build a static binary for the server's architecture and copy it over:

```sh
make build                                                       # host OS/arch
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath \
  -ldflags "-s -w -X main.version=$(git describe --always --dirty || echo dev)" -o hc ./cmd/hc
scp hc server:/usr/local/bin/hc
```

On the server:

```sh
sudo useradd --system --home /var/lib/hc --shell /usr/sbin/nologin hc
sudo install -d -o hc -g hc -m 0700 /var/lib/hc
```

`/etc/systemd/system/hc.service`:

```ini
[Unit]
Description=health_check monitor
After=network-online.target
Wants=network-online.target

[Service]
User=hc
Group=hc
ExecStart=/usr/local/bin/hc serve
Environment=HC_LISTEN=127.0.0.1:8080
Environment=HC_DB=/var/lib/hc/hc.db
Environment=HC_LOG_FORMAT=json
# ICMP checks: either allow unprivileged ping system-wide (see below)
# or grant the raw-socket capability to this service only:
AmbientCapabilities=CAP_NET_RAW
CapabilityBoundingSet=CAP_NET_RAW
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=/var/lib/hc
PrivateTmp=true
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
```

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now hc
journalctl -u hc -f                 # log-channel notifications show up here too
hc status                           # the CLI talks to 127.0.0.1:8080 by default
```

**ICMP permissions.** `hc` pings unprivileged first. On Linux that needs the group range sysctl; otherwise use `AmbientCapabilities=CAP_NET_RAW` as above. Without either, ICMP checks fail with `ICMP not permitted: set net.ipv4.ping_group_range or grant CAP_NET_RAW`.

```sh
echo 'net.ipv4.ping_group_range = 0 2147483647' | sudo tee /etc/sysctl.d/60-hc-ping.conf
sudo sysctl --system
```

macOS allows unprivileged ping for development.

## VPC notes

- Run `hc` on a host inside the VPC (or private network) that can reach the targets. Probing private addresses is the purpose of the tool, so there are no address restrictions.
- Before adding a target, test the probe from that exact host: `hc check 10.0.1.20:8080` (HTTP), `hc check 10.0.1.30:5432 --type tcp`, `hc check 10.0.1.40 --type icmp`. It runs locally, needs no server and exits 0 or 1.
- Security groups and firewalls must allow the monitor host to reach each target port (and ICMP echo for `icmp` targets).
- Outbound HTTPS (Telegram, TurboSMS, Twilio, Viber) or SMTP must be allowed from the monitor host. If the VPC has no internet egress, use a `webhook` channel pointing at an internal gateway, or an internal SMTP relay.
- DNS: targets are resolved by the monitor host's resolver, so private DNS names work if the host can resolve them. DNS time counts toward the timeout.
- Manage it remotely over an SSH tunnel: `ssh -L 8080:127.0.0.1:8080 monitor-host`, then use the UI at `http://127.0.0.1:8080` and the CLI from your laptop.

## CLI

The binary is also the CLI. Management commands call the server's REST API at `HC_URL` (default `http://127.0.0.1:8080`) or `--url`. `hc check` runs locally without a server.

```sh
hc status                                         # NAME STATE LATENCY UPTIME24H LAST-CHECK SINCE
hc target list
hc target add api https://api.example.com --json-path status --json-value UP
hc target add web https://example.com --path "" --keyword Welcome --expect 200-399
hc target add db 10.0.0.5:5432 --type tcp --interval 30s --failures 2
hc target add cert example.com --type tls --expiry-days 21
hc target add gw 10.0.0.1 --type icmp --channels ops,sms
hc target edit api --interval 30s --reminder 1h    # only the given flags change
hc target edit api --timeout inherit               # back to the global default
hc target check api                                # probe now on the server (state unchanged)
hc target disable api && hc target enable api
hc target rm api

hc channel add ops telegram --set bot_token=@env:TG_TOKEN --set chat_id=123456789 --default
hc channel edit ops --set chat_id=-1001234567890
hc channel test ops
hc incidents --open
hc incidents --target api --limit 10
hc settings show
hc settings set default_interval_s=30 timezone=Europe/Kyiv instance_name=prod-vpc
hc config export -o config.json                    # secrets masked
hc config export --include-secrets -o full.json    # file mode 0600 (also when overwriting)
hc config import config.json                       # upsert by name; each object replaced as a whole

hc check https://example.com --path "" --timeout 5s   # local one-off check
hc health                                             # exit 0 if the server is healthy
hc --help ; hc target add --help                      # usage with examples
```

- Global flags work anywhere on the line: `--url URL` and `--json` (print the raw API JSON).
- `<ref>` is a numeric id or a name.
- Secrets in `--set` can be written as `@env:VAR` so they stay out of shell history.
- `hc target edit --header K:V` adds or replaces a request header and `--header 'K:'` (empty value) removes it; other headers are kept.
- Times are shown in the CLI machine's local time zone with its label, e.g. `2026-12-09 14:03:12 EET`.
- Exit codes: `0` success, `1` check failed / health not OK / test notification failed, `2` usage error, `3` server unreachable or API error (message on stderr).

## Security and exposure

`hc` has **no authentication**. Anyone who can reach the port can change targets, read channel config and send notifications. The defaults are safe; keep them that way:

- **Bind address.** Bare metal listens on `127.0.0.1:8080`. The Docker image listens on `0.0.0.0:8080` inside the container, and the compose file publishes it on `127.0.0.1` only.
- **Host allowlist.** Every request must use a `Host` that is `localhost`, `*.localhost`, an IP literal, or listed in `HC_ALLOWED_HOSTS`; anything else gets `403`. This blocks DNS-rebinding attacks.
- **Cross-site protection.** Non-GET requests from another origin (`Origin` / `Sec-Fetch-Site`) get `403`; API writes require `Content-Type: application/json`. UI form posts must carry `Origin` or `Sec-Fetch-Site`: very old browsers that send neither are rejected (`403`); the API (and so the CLI) does not need them. Same-origin requests are trusted, so do not serve another application on the same origin (same scheme, host and port) behind a proxy; give `hc` its own host name.
- **Secrets** are stored in plaintext in the DB (file `0600`, directory `0700`, umask `077`, container user 65532; `hc serve` warns if the data directory is readable by others). The API, UI and export show them as `********`. Secrets are channel tokens and passwords, webhook header values, the webhook URL (shown as `https://host/********`) and **target request header values** (`params.headers`, e.g. `Authorization`).
  - Sending `********` back keeps the stored value; an empty string clears it. A header left out of a submitted header list is removed.
  - Changing where a channel delivers (`api_base`, `host`, `port`, `url`) or its type/provider drops the stored secrets: enter them again in the same update, otherwise it fails with e.g. `bot_token is required`.
  - Notifications and UI lists show target URLs without user:password and with the query string replaced by `…`; check errors never include the request URL. Prefer headers over URL query tokens for target credentials.
  - Notification providers' redirects are not followed.

Ways to reach it remotely:

1. **SSH tunnel** (recommended): `ssh -L 8080:127.0.0.1:8080 monitor-host`, then browse `http://127.0.0.1:8080`.
2. **Private network** only: bind to a private interface, e.g. `HC_LISTEN=10.0.0.5:8080`, and firewall it.
3. **Reverse proxy with auth.** Caddy with basic auth and TLS; the public name must be added to `HC_ALLOWED_HOSTS`:

   ```caddyfile
   hc.example.com {
       basic_auth {
           # caddy hash-password --plaintext 'your-password'
           admin $2a$14$REPLACE_WITH_BCRYPT_HASH
       }
       reverse_proxy 127.0.0.1:8080
   }
   ```

   ```sh
   HC_ALLOWED_HOSTS=hc.example.com HC_LISTEN=127.0.0.1:8080 hc serve
   ```

## What you need to do

To get real notifications, create accounts and credentials with the providers you want, then add a channel for each. Channels marked **default** notify for every target that has no channel list of its own.

### Telegram

1. In Telegram, open **@BotFather**, send `/newbot`, choose a name and a username ending in `bot`. BotFather replies with a token like `123456789:AA...`.
2. Send any message to your new bot (or add the bot to a group and post a message there).
3. Get the chat id:
   ```sh
   curl -s "https://api.telegram.org/bot<TOKEN>/getUpdates"
   ```
   Look for `"chat":{"id":...}`. Private chats have a positive id; groups have a negative one (supergroups start with `-100`).
4. Add the channel and test it:
   ```sh
   export TG_TOKEN='123456789:AA...'
   hc channel add ops-telegram telegram --set bot_token=@env:TG_TOKEN --set chat_id=123456789 --default
   hc channel test ops-telegram
   ```

### Email (SMTP, e.g. Gmail)

1. Turn on 2-Step Verification for the Google account.
2. Create an app password at https://myaccount.google.com/apppasswords (16 characters).
3. Add the channel (`tls_mode` is `starttls` on port 587, `tls` on port 465, or `none` for a local relay):
   ```sh
   export SMTP_PASS='abcd efgh ijkl mnop'
   hc channel add ops-mail email --set host=smtp.gmail.com --set port=587 --set tls_mode=starttls \
     --set username=you@gmail.com --set password=@env:SMTP_PASS \
     --set from=you@gmail.com --set to=ops@example.com,oncall@example.com
   hc channel test ops-mail
   ```

### TurboSMS (SMS and Viber, one account)

TurboSMS (https://turbosms.ua) sends both SMS and Viber business messages with one Bearer token. Recommended for Ukrainian numbers.

1. Register at turbosms.ua and top up the balance.
2. Register a **sender name** (alpha name) for SMS in the cabinet. It goes through moderation; until it is approved, use the shared test sender the cabinet offers.
3. For Viber, register a **Viber sender** in the cabinet too (a separate request; Viber business messaging is paid). The Viber sender name is at most 28 characters.
4. Copy the API token from the cabinet's API (HTTP API) settings.
5. Add channels. Recipients are a comma list of phone numbers without `+`, e.g. `380671234567`:
   ```sh
   export TURBOSMS_TOKEN='...'
   hc channel add ops-sms sms --set token=@env:TURBOSMS_TOKEN --set sender=MyBrand --set recipients=380671234567
   hc channel add ops-viber viber --set token=@env:TURBOSMS_TOKEN --set sender=MyBrand --set recipients=380671234567
   hc channel test ops-sms
   hc channel test ops-viber
   ```
   (`--provider turbosms` is the default for `sms` and `viber`.)

### Twilio (SMS, global)

1. Sign up at https://www.twilio.com. On the Console home page copy the **Account SID** (`AC...`) and **Auth Token**.
2. Buy or pick a phone number that can send SMS; that is the `from` number. Trial accounts can send only to verified numbers.
3. Add the channel. Numbers are E.164 with `+`:
   ```sh
   export TWILIO_TOKEN='...'
   hc channel add ops-twilio sms --provider twilio --set account_sid=AC0123456789abcdef \
     --set auth_token=@env:TWILIO_TOKEN --set from=+15550001111 --set to=+15552223333,+15554445555
   hc channel test ops-twilio
   ```
   Twilio is called once per recipient. If one recipient fails with a retryable error the whole alert is retried, so the others may get a duplicate.

### Viber bot (only if you already have one)

Since **2024-02-05** new Viber bots are commercial-only (they need an agreement with Viber), so this path is for owners of an existing bot; otherwise use TurboSMS Viber above.

1. Get the bot's auth token from the Viber Admin Panel (partners.viber.com).
2. Find the receiver's Viber user id. The user must have subscribed to the bot; the id arrives in your bot's webhook callbacks (`sender.id`).
3. Add the channel:
   ```sh
   export VIBER_TOKEN='...'
   hc channel add ops-viberbot viber --provider bot --set auth_token=@env:VIBER_TOKEN \
     --set receiver='01234567890A=' --set sender_name='Health Check'
   hc channel test ops-viberbot
   ```

### Webhook (any other gateway)

```sh
hc channel add hook webhook --set url=https://hooks.example.com/hc --set headers.Authorization=@env:HOOK_AUTH
```

It POSTs JSON `{"kind","subject","text","sms_text","target","incident_id"}`; any 2xx is success.

### In the UI

Everything above can also be done at **Channels -> Add channel**: pick the type, fill in the fields and save, then press **Send test**. Secret fields are never shown again; leave one blank to keep the stored value.

### Routing

- A target with no channels selected notifies every enabled **default** channel.
- A target with channels selected (`--channels a,b` or the checkboxes in the UI) notifies exactly those. If all its selected channels are deleted, it falls back to the default channels.
- Failed sends are retried 4 more times (after 10 s, 30 s, 2 min and 5 min) and then marked failed; see them in the incident's alert list (`hc incidents`).

## Notification message examples

Telegram, email body, Viber, webhook `text` and the log channel:

```
🔴 DOWN: api [prod-vpc]
https://api.example.com/health
Cause: HTTP 503 Service Unavailable
Since: 2026-12-09 14:03:12 EET
```

```
✅ RECOVERED: api [prod-vpc]
https://api.example.com/health
Downtime: 3m 12s
Cause was: HTTP 503 Service Unavailable
Recovered: 2026-12-09 14:06:24 EET
```

```
🔴 STILL DOWN: api [prod-vpc]
https://api.example.com/health
Down for: 1h 5m 2s (since 2026-12-09 14:03:12 EET)
Last error: timeout after 10s
```

```
🧪 TEST: health_check notification [prod-vpc]
Channel: ops-telegram (telegram)
Sent: 2026-12-09 14:10:00 EET
If you see this, the channel works.
```

`[prod-vpc]` appears only when `instance_name` is set. Times use the `timezone` setting.

Email subjects: `[health_check prod-vpc] DOWN: api`, `[health_check] RECOVERED: api (down 3m 12s)`, `[health_check] STILL DOWN: api (1h 5m 2s)`, `[health_check] Test notification`.

SMS (one line, ASCII, at most 160 characters):

```
DOWN api: HTTP 503 Service Unavailable (https://api.example.com/health) since 14:03
RECOVERED api after 3m 12s (https://api.example.com/health)
STILL DOWN api for 1h 5m 2s: timeout after 10s
TEST health_check: channel ops-sms OK
```

## Backup and restore

All state (targets, channels with secrets, settings, history) is in one SQLite file, `HC_DB`.

**Online backup** (consistent while the server runs; needs the `sqlite3` tool):

```sh
sqlite3 /var/lib/hc/hc.db ".backup '/backups/hc-$(date +%F).db'"
```

**Offline copy:** stop the server, copy the file (`hc.db`; the `-wal`/`-shm` files are merged on clean shutdown), start it again.

**Docker** (volume `health_check_hc-data` when the compose project directory is `health_check`):

```sh
docker compose stop hc
docker run --rm -v health_check_hc-data:/data -v "$PWD":/backup alpine cp /data/hc.db /backup/hc.db
docker compose start hc
```

**Config only** (no history): `hc config export --include-secrets -o hc-config.json` (file mode `0600`). Restore into a new instance with `hc config import hc-config.json`.

**Restore** a DB file: stop the server, put the file at `HC_DB` (owned by the service user, mode `0600`; uid 65532 in Docker), start the server.

```sh
docker compose stop hc
docker run --rm -v health_check_hc-data:/data -v "$PWD":/backup alpine \
  sh -c 'cp /backup/hc.db /data/hc.db && rm -f /data/hc.db-wal /data/hc.db-shm && chown 65532:65532 /data/hc.db && chmod 600 /data/hc.db'
docker compose start hc
```

## Configuration reference

### Environment variables

| Variable | Default | Purpose |
|---|---|---|
| `HC_LISTEN` | `127.0.0.1:8080` (Docker image: `0.0.0.0:8080`) | HTTP bind address |
| `HC_DB` | `./data/hc.db` (Docker image: `/data/hc.db`) | SQLite DB path (directory created `0700`, file `0600`) |
| `HC_SEED_FILE` | empty | JSON config applied once, on the first start of an empty DB |
| `HC_ALLOWED_HOSTS` | empty | Extra allowed `Host` / `Origin` names, comma-separated (for reverse proxies) |
| `HC_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `HC_LOG_FORMAT` | `text` | `text` or `json` |
| `HC_IN_CONTAINER` | empty (Docker image: `1`) | Logs the non-loopback bind at info instead of warn |
| `HC_URL` | `http://127.0.0.1:8080` | Server URL used by the CLI (`--url` overrides) |

### Settings

Change them in the UI (**Settings**), with `hc settings set key=value`, or `PATCH /api/v1/settings`. A change that would make an existing target invalid (for example a timeout not below its interval) is rejected with the list of affected targets.

| Key | Default | Range | Meaning |
|---|---|---|---|
| `default_interval_s` | 60 | 10-86400 | Seconds between checks |
| `default_timeout_s` | 10 | 1-60, less than the interval | Probe timeout |
| `default_failure_threshold` | 3 | 1-10 | Consecutive failures before DOWN |
| `default_success_threshold` | 1 | 1-10 | Consecutive successes before RECOVERED |
| `default_reminder_m` | 0 (off) | 0 or 5-10080 | Repeat STILL DOWN every N minutes |
| `retention_days` | 30 | 1-365 | Keep raw check results |
| `incident_retention_days` | 180 | 7-3650 | Keep resolved incidents, their alerts and test alerts |
| `timezone` | `UTC` | IANA name, e.g. `Europe/Kyiv` | Timestamps in messages |
| `instance_name` | `""` | 0-40 characters | Appended to messages as `[name]` |

Per-target overrides (`--interval`, `--timeout`, `--failures`, `--successes`, `--reminder`) use the same ranges; `inherit` returns to the global value.

### Seed / export format

```json
{
  "settings": {"default_interval_s": 60},
  "channels": [{"name": "console", "type": "log", "config": {}, "is_default": true, "enabled": true}],
  "targets": [{"name": "api", "type": "http", "address": "https://api.example.com",
               "params": {"json_path": "status", "json_value": "UP"}, "channels": ["console"], "enabled": true}]
}
```

Targets refer to channels by name. Import upserts by name and is all-or-nothing. Each channel or target in the file replaces the stored object of that name as a whole: fields omitted from it get their defaults, not the stored values. Omitted or masked (`********`) secrets keep the stored value unless the channel's type, provider or destination changed.

### Channel config keys

| Type / provider | Required | Optional |
|---|---|---|
| `telegram` | `bot_token`*, `chat_id` | `api_base` |
| `email` | `host`, `from`, `to` (comma list) | `port` (587), `username`, `password`*, `tls_mode` (`starttls`, `tls`, `none`) |
| `viber` / `turbosms` (default) | `token`*, `sender`, `recipients` | `api_base` |
| `viber` / `bot` | `auth_token`*, `receiver` | `sender_name` (`Health Check`), `api_base` |
| `sms` / `turbosms` (default) | `token`*, `sender`, `recipients` | `api_base` |
| `sms` / `twilio` | `account_sid`, `auth_token`*, `from`, `to` (comma list) | `api_base` |
| `webhook` | `url` | `headers` (all values secret; CLI `--set headers.K=V`) |
| `log` | none | none |

\* secret: shown as `********`. Sending `********` back keeps the stored value; an empty string clears it. The webhook `url` is shown as `scheme://host/********`; sending that back keeps the stored URL. Changing `api_base`, `host`, `port` or `url` requires re-entering the secrets.

## Check types and defaults

| Type | Address | Success when | Options (CLI flag: default) |
|---|---|---|---|
| `http` (default) | `[scheme://]host[:port][/basepath]`; scheme defaults to `http://` | Status matches, plus keyword / JSON field if set, within the timeout | `--path`: `/health` (`""` = the address as is), `--expect`: `2xx` (e.g. `200,204`, `200-399`), `--keyword`, `--json-path` + `--json-value`, `--header K:V`, `--insecure`: off, `--no-follow`: follows up to 5 redirects |
| `tcp` | `host:port` | TCP connect completes | none |
| `icmp` | host or IP | At least one echo reply (latency = average RTT) | `--packets`: 3 |
| `tls` | `host[:port]`, port 443 | Handshake and verification succeed and the certificate expires later than the threshold | `--expiry-days`: 14, `--server-name`: the host, `--insecure`: off |

HTTP probes always use `GET`, read at most 1 MiB of the body, send `User-Agent: health_check/<version>` and never reuse connections. Failure causes are short strings such as `HTTP 503 Service Unavailable`, `timeout after 10s`, `connection refused`, `DNS lookup failed: host`, `keyword "ok" not found`, `JSON status = "DOWN", expected "UP"`, `certificate expires in 5 days (2026-12-14)`, `no ICMP reply (0/3)`.

With the defaults (60 s interval, 3 failures) an outage is reported within 2-3 minutes; the incident starts at the first failed check. A target that is down when `hc` starts alerts once; a restart never sends a second DOWN.

## Development

```sh
make test         # go test ./...
make test-race    # CGO_ENABLED=1 go test -race ./...
make test-icmp    # real ping to 127.0.0.1 (build tag icmp)
make lint         # gofmt, go vet, no TODO/FIXME/XXX markers
make build        # bin/hc with the version from git describe
make docker       # health_check:local image
```

Layout and testing strategy: [ADR 0013](docs/adr/0013-layout-testing.md).
