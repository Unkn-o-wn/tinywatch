# ADR-0010: Security posture without authentication

**Status:** Accepted (2026-12-09)

## Context

The spec forbids authentication. The tool is meant for a trusted network, yet it holds provider secrets and can probe private addresses. The realistic threat for a no-auth localhost tool is not a remote attacker on the port (that is an exposure error) but a malicious web page driving the operator's browser: cross-site request forgery and DNS rebinding. The Critic review showed that Origin and Sec-Fetch checks alone do not stop DNS rebinding, and that `GET /api/v1/export?secrets=true` would leak secrets through it.

## Options considered

| Option | Pros | Cons |
|---|---|---|
| **No auth; safe defaults, Host allowlist, origin checks, docs** | Meets the spec. Few lines of code | Anyone with network access has full control |
| Optional `HC_API_TOKEN` | Protects the API | Inconsistent: the equally powerful UI stays open. False security and an extra knob |
| Encrypt secrets at rest | Hides secrets in a stolen file | The key must live on the same host: security theater at this scale |
| Bind `0.0.0.0` on bare metal | Convenient | Unsafe default |

## Decision

No authentication of any kind, including no API token. Safety comes from safe defaults, request checks and documentation.

### Bind address

- Bare-metal default: `127.0.0.1:8080`.
- The Docker image sets `HC_LISTEN=0.0.0.0:8080` (a container must bind all interfaces) and `HC_IN_CONTAINER=1`.
- Compose publishes only `127.0.0.1:8080:8080`.
- `hc serve` logs a `warn` at startup when bound to a non-loopback address. When `HC_IN_CONTAINER=1`, it logs `info` instead: `listening on 0.0.0.0 inside container; publish the port only on 127.0.0.1 or a private interface`.

The README says to expose the service only on a private network, through an SSH tunnel (`ssh -L 8080:127.0.0.1:8080 host`), or behind a reverse proxy with auth (a Caddy `basicauth` example that also sets `HC_ALLOWED_HOSTS`).

### Host allowlist (DNS rebinding defense)

Middleware on **all** requests, including `/health`. The `Host` header (port stripped, case-insensitive) must be one of:

- `localhost` or `*.localhost`;
- any IP literal (IPv4 or `[IPv6]`);
- an entry of `HC_ALLOWED_HOSTS` (comma-separated, default empty).

Otherwise the response is `403 {"error":"host not allowed; add it to HC_ALLOWED_HOSTS"}`. Tests: `Host: evil.example` returns 403; `127.0.0.1:8080` and `[::1]:8080` return 200.

### Cross-site request protection

Middleware on every non-GET request. It rejects with `403` when either holds:

1. `Sec-Fetch-Site` is present and not `same-origin` or `none`.
2. `Origin` is present and its host is neither equal to `r.Host` nor in `HC_ALLOWED_HOSTS`. An absent `Origin` passes.

A `Sec-Fetch-Site: same-origin` request is trusted even when `Origin` is `null` (Chrome sends that on some same-origin form posts).

Non-GET UI requests (outside `/api/`) must also carry at least one browser signal, `Origin` or `Sec-Fetch-Site`; a form post with neither gets `403`. Old browsers that send neither cannot use the UI forms. The API keeps accepting requests without them, so the CLI and scripts work.

In addition, non-GET requests under `/api/v1` require `Content-Type: application/json`.

Same-origin trust means any other application served on the same origin (for example under another path of the same reverse-proxy host) can drive the API. Give health_check its own host name.

Behind a reverse proxy, the proxy must forward the original `Host` header, or its public hostname must be listed in `HC_ALLOWED_HOSTS`. README proxy examples show this.

### Security headers

- `X-Frame-Options: DENY`
- `Content-Security-Policy: default-src 'self'; style-src 'self'; script-src 'self'` (templates therefore contain no inline script, handlers or styles; ADR-0008)
- `X-Content-Type-Options: nosniff`
- `Referrer-Policy: same-origin`

### Secrets

- Stored in plaintext in the SQLite JSON `config`. DB file `0600` (re-applied at every start), data directory `0700`; `hc serve` sets umask `077` and warns when the data directory is group- or world-accessible. The container runs as non-root (distroless `nonroot`, uid 65532).
- Channel secret fields: `bot_token`, `password`, `auth_token`, `token`, every `headers` value of webhooks, and the webhook `url` (shown as `scheme://host/********`).
- Target secrets: every `params.headers` value of a target (for example `Authorization`).
- The API, the UI and the export return `"********"` for a secret that is set and `""` for one that is not.
- On PATCH or PUT, `"********"` or an absent key keeps the stored value. `""` clears it. On a new channel or target, `"********"` counts as empty. A masked webhook URL keeps the stored URL only if it is the masked form of that URL.
- Header maps (webhook and target) are replaced as a whole when present: a header left out is removed; a `"********"` value keeps that header's stored value.
- If a channel's type, provider or destination (`api_base`, `host`, `port`, `url`) changes, stored secrets are **not** carried over and must be entered again (the update then fails with e.g. `bot_token is required`). This stops a page or a careless edit from redirecting a stored token to another server.
- Secrets never appear in logs or `last_error`: provider transport errors drop the request URL entirely (the inner error of `*url.Error` is kept), so Telegram tokens in the path never show. Provider redirects are not followed (a 3xx is a permanent error).
- Target URLs: notifications and UI lists show `DisplayAddress` (URL userinfo removed, query replaced by `…`); check causes drop the request URL (`*url.Error` is unwrapped).
- `GET /api/v1/export` masks secrets. `?secrets=true` includes them and is protected only by the checks above.

### HTTP server

`ReadHeaderTimeout` 10 s, `ReadTimeout` 30 s, `WriteTimeout` 75 s (above the 60 s maximum check timeout), `IdleTimeout` 120 s.

### SSRF

The operator is trusted and probing private addresses is the purpose of the tool, so there are no address restrictions. The docs say so explicitly.

## Consequences

- Anyone who can reach the port with an allowed Host has full control. This is documented prominently in the README and [nfr.md](../nfr.md) (Security and Threat model).
- Reverse-proxy users must set `HC_ALLOWED_HOSTS`, an extra setup step.
- Non-browser clients can still forge `Host`; the allowlist targets browsers, which is the rebinding threat.

## Amendments applied

- **A6:** Host allowlist middleware on all requests.
- **A7:** Origin passes if absent, equal to `r.Host`, or in `HC_ALLOWED_HOSTS`; README Caddy example.
- **A18:** no inline script, handlers or styles, so the CSP holds.
- **N4:** `"********"` on a new channel means empty.
- **N9:** `HC_IN_CONTAINER=1` message handling.
- **Review fix-wave:** browser signal required on UI posts; target header secrets; webhook URL masking; no secret carry-over on destination change; display addresses; no provider redirects; umask/chmod; server timeouts.

## References

- Related: [ADR-0002](0002-storage.md), [ADR-0003](0003-config-source.md), [ADR-0008](0008-ui-tech.md), [nfr.md](../nfr.md)
