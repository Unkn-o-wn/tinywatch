# ADR-0001: Language and runtime

**Status:** Accepted (2026-12-09)

## Context

`health_check` must run the same way in Docker, on a bare VPS and inside a VPC where no language runtime may be installed. It needs a server, a UI and a CLI. Analog tools differ: Gatus is a single Go binary using about 40 MB of RAM, while Uptime Kuma needs Node. The dev machine has Go 1.24.3, Node 22 and Python 3.15.

## Options considered

| Option | Pros | Cons |
|---|---|---|
| **(a) Go, single static binary with embedded UI** | Runs anywhere with no runtime. Distroless image under 20 MB. About 20-40 MB RAM. Server and CLI are one artifact, so versions cannot drift. Trivial cross-compile | More verbose UI glue (templates and handlers) |
| (b) Node/TypeScript | Fast UI development | Needs a runtime. Image about 150 MB. A separate CLI package is needed |
| (c) Python/FastAPI | Fast development | Needs a runtime and packaging (venv/uv) on bare servers. Large image |

## Decision

Go 1.24 (raised to 1.27.5, see Amendments). One statically linked binary `hc`, built with `CGO_ENABLED=0`. The UI is embedded with `embed.FS`.

- Module path `healthcheck`, binary `hc`.
- Version is set at build time with `-ldflags "-X main.version=$(git describe --always --dirty || echo dev)"`. Fallback: `dev`.
- Allowed third-party modules: `modernc.org/sqlite` and `github.com/prometheus-community/pro-bing`. No cobra, no router library, no ORM, no YAML library, no htmx.
- Routing uses Go 1.22+ `net/http.ServeMux` method patterns, for example `"GET /api/v1/targets/{ref}"`.
- Logging uses `log/slog`. CLI output uses `text/tabwriter`. Email uses `net/smtp` plus `crypto/tls`.
- `main` imports `_ "time/tzdata"` so IANA timezone names work in a distroless image.
- `CGO_ENABLED=0` applies to the build and the Dockerfile only. The race detector needs CGO, so `make test-race` runs with `CGO_ENABLED=1`.

## Consequences

- UI code is more verbose than in a JS framework.
- Cross-compiling for linux/amd64 and linux/arm64 is trivial.
- No CGO means the SQLite driver must be the pure-Go modernc one (see ADR-0002).
- Binary size and memory fit the footprint targets in [nfr.md](../nfr.md).

## Amendments applied

- **N1:** `make test` is `go test ./...`; `make test-race` is `CGO_ENABLED=1 go test -race ./...`. `CGO_ENABLED=0` applies only to build and Docker.
- **N3:** `main` imports `time/tzdata`.
- **2026-12-09, Go 1.27.5:** the first CI `govulncheck` run found 55 reachable standard-library vulnerabilities in Go 1.24 (`net/http`, `crypto/tls`, `crypto/x509`, `html/template`, `net/mail`, `net/url`). The 1.24 and 1.25 release lines are out of support, so the fixes exist only in 1.26.11+ and 1.27.x. `go.mod` now says `go 1.27.5` with no separate `toolchain` line, so CI `setup-go`, local builds and the Docker build stage (`golang:1.27.5-alpine`) all use the same patched release. `golang.org/x/net` was raised from v0.49.0 to v0.64.0 for the same reason. Dependabot keeps both current.

## References

- Research: [analogs.md](../research/analogs.md) (Gatus footprint)
- Related: [ADR-0002](0002-storage.md), [ADR-0013](0013-layout-testing.md)
