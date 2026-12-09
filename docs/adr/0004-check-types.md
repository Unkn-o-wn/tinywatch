# ADR-0004: Check types and target addressing

**Status:** Accepted (2026-12-09)

## Context

The research compared Uptime Kuma, Gatus, Route 53, Better Stack and others. The overlap is HTTP(S) with status plus optional keyword or JSON-field match, TCP port, ICMP ping and TLS certificate expiry. The spec wants a default `/health` path, and targets may be an IP, domain or URL.

## Options considered

| Option | Pros | Cons |
|---|---|---|
| **Four types: `http`, `tcp`, `icmp`, `tls`; keyword and JSON are `http` options** | Covers the common denominator. One probe validates bodies like `{"status":"UP"}`. No type explosion | No DNS, gRPC and so on |
| Many types (DNS, gRPC, WebSocket, SSH, push, Docker) | Broad | Beyond "tiny" scale |
| Gatus-style conditions DSL | Flexible | Needs a parser for little gain |
| HEAD/POST methods | Rarely useful | Not needed for health endpoints |

## Decision

Four types: `http` (the default), `tcp`, `icmp` and `tls`.

### Common rules

- A check succeeds only if every condition holds within `timeout`.
- `latency_ms` runs from the start of the connection to the completed response (average RTT for ICMP).
- DNS resolution counts toward the timeout.
- Each failure produces one short **cause** string.

### `http`

**Address:** `[scheme://]host[:port][/basepath]`. The scheme defaults to `http://`. An IP or domain is accepted.

**Final URL** = `strings.TrimRight(address, "/") + params.path`.

An address that contains `?` or `#` is rejected when `params.path` is non-empty (an empty `path` lets the address be used exactly as given).

| Param | Default | Meaning |
|---|---|---|
| `path` | `"/health"` | `""` means the address is used exactly as given |
| `expect_status` | `"2xx"` | Comma list of codes, ranges or classes: `"200,204"`, `"200-399"`, `"2xx,3xx"` |
| `keyword` | `""` | If set, the body must contain this substring (case-sensitive) |
| `json_path` | `""` | If set, the body must be JSON. Dot path, for example `status` or `checks.db.status` |
| `json_value` | `""` | Compared to the field's value as a string (numbers and bools via `fmt.Sprint`) |
| `headers` | `{}` | Extra request headers |
| `insecure_skip_verify` | `false` | Skip TLS certificate verification |
| `follow_redirects` | `true` | At most 5 redirects |

Behavior:

- The method is always `GET`. The body is read up to 1 MiB.
- User-Agent: `health_check/<version>`.
- `DisableKeepAlives: true`, so every probe exercises a full connection.

### `tcp`

- **Address:** `host:port`. The port is required.
- **Success:** the TCP connect completes within the timeout.
- **params:** none.

### `icmp`

- **Address:** host or IP.
- **params:** `packets` (default 3), sent 200 ms apart.
- **Success:** at least one reply within the timeout. Latency is the average RTT.
- **Privilege handling:** uses pro-bing. It tries unprivileged mode first (`SetPrivileged(false)`). On a permission error:
  - if the effective uid is 0, it retries in privileged mode;
  - otherwise the check fails with cause `ICMP not permitted: set net.ipv4.ping_group_range or grant CAP_NET_RAW`.
- The permission failure is logged at `warn` at most once per target per process.

### `tls`

- **Address:** `host[:port]`. The port defaults to 443.
- **params:** `expiry_days` (default 14), `server_name` (defaults to the host), `insecure_skip_verify` (default false).
- **Fails if:** the handshake or verification fails, or the leaf certificate's `NotAfter` is less than `expiry_days` away.

### Cause strings

| Condition | Cause |
|---|---|
| Bad status | `HTTP 503` (with reason: `HTTP 503 Service Unavailable`) |
| Timeout | `timeout after 10s` |
| Connection refused | `connection refused` |
| DNS | `DNS lookup failed: <host>` |
| Keyword | `keyword "ok" not found` |
| JSON value | `JSON status = "DOWN", expected "UP"` |
| JSON parse | `response is not valid JSON` |
| TLS handshake | `TLS error: <short err>` |
| TLS expiry | `certificate expires in 5 days (2026-12-14)` |
| ICMP no reply | `no ICMP reply (0/3)` |
| ICMP not permitted | `ICMP not permitted: set net.ipv4.ping_group_range or grant CAP_NET_RAW` |
| Anything else | the error text trimmed to 200 characters |

### Code shape

```go
type Checker interface{ Check(ctx context.Context, t model.Target) model.Result }
```

One implementation per type in `internal/check`. `check.For(type)` returns the matching checker.

### Names

Target and channel names match `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$` and must not be all digits, so a name can never be confused with a numeric id `{ref}`.

## Consequences

- ICMP needs `net.ipv4.ping_group_range` or `CAP_NET_RAW`. Compose sets the sysctl. The README shows the sysctl and the systemd `AmbientCapabilities=CAP_NET_RAW`.
- On macOS, unprivileged UDP ping works for development.
- Deferred to future work: DNS, gRPC, WebSocket, SSH, push/heartbeat and Docker checks; a conditions DSL.

## Amendments applied

- **A14:** name validation regex; all-digit names rejected.
- **N7:** http address with `?` or `#` rejected when `path` is non-empty.
- **O2:** ICMP unprivileged first, privileged retry only for euid 0, explicit cause string, one warning per target per process.

## References

- Research: [analogs.md](../research/analogs.md) (common denominator)
- Related: [ADR-0005](0005-defaults-state-machine.md), [ADR-0013](0013-layout-testing.md)
