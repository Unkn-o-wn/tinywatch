# Architecture Decision Records

This directory holds the architecture decisions for `health_check`, a single static Go binary (`hc`) that monitors targets, sends alerts and serves a UI, API and CLI.

All ADRs are **Accepted** (2026-12-09). Each ADR records the final state after the review amendments, not the history of the discussion.

## Index

| ADR | Title | One-line decision |
|---|---|---|
| [0001](0001-language-runtime.md) | Language and runtime | Go 1.27 (amended from 1.24), one static `hc` binary, `CGO_ENABLED=0`, two third-party modules |
| [0002](0002-storage.md) | Storage | Embedded SQLite via pure-Go `modernc.org/sqlite`, WAL, one connection |
| [0003](0003-config-source.md) | Config source of truth | The DB is the truth; one-time JSON seed; JSON export and merge-only import |
| [0004](0004-check-types.md) | Check types | `http` (status, keyword, JSON field), `tcp`, `icmp`, `tls` |
| [0005](0005-defaults-state-machine.md) | Defaults and state machine | 60 s / 10 s / 3 failures / 1 success; pure `Evaluate` function; persisted state |
| [0006](0006-notification-routing.md) | Notification routing | Default channels plus per-target override; persistent outbox with bounded retries |
| [0007](0007-providers.md) | Providers | Telegram, email, Viber, SMS (TurboSMS or Twilio), webhook, log |
| [0008](0008-ui-tech.md) | UI technology | Server-rendered `html/template`, no framework, no build step |
| [0009](0009-cli.md) | CLI | Same binary; management commands call the REST API; local `hc check` |
| [0010](0010-security.md) | Security without auth | No auth; loopback default, Host allowlist, origin checks, CSP, masked secrets |
| [0011](0011-message-format.md) | Message format | Fixed plain-text templates plus a 160-character SMS variant |
| [0012](0012-demo.md) | Demo | `hc demo` toggle server, compose file, seed file, optional Mailpit |
| [0013](0013-layout-testing.md) | Layout, build and testing | Layered `internal/` packages, stdlib-only tests with fake providers |

Related documents: [Non-functional requirements](../nfr.md), [Analogs research](../research/analogs.md).

## Decision process

The product owner was not available for questions, so every undecided question was resolved by a structured, agent-based process (consensus planning):

1. **Research.** The open questions were collected into a decision packet. Analog products (Uptime Kuma, Gatus, Healthchecks.io, Route 53, Kubernetes probes, Better Stack, UptimeRobot) and provider APIs (Telegram, SMTP, Viber, TurboSMS, Twilio) were surveyed. See [analogs.md](../research/analogs.md).
2. **Options.** For each question the packet listed the realistic options with pros and cons.
3. **Architect decision.** An Architect agent decided each question (D1-D13) and gave concrete parameters, a rationale, rejected options and consequences.
4. **Critic review.** A separate Critic agent reviewed the full decision record against the guiding principles. It approved with 20 required amendments and a list of smaller nits.
5. **Architect ruling.** The Architect ruled on each finding. The accepted rulings became amendments (A1-A20), nits (N1-N11) and open-question resolutions (O1-O2). Where an amendment conflicts with the original decision, the amendment wins.

Each ADR below folds the amendments into its Decision section. The "Amendments applied" section lists which ones touched that ADR.

### Guiding principles

These tie-break any question the ADRs leave open:

1. One artifact: a static binary named `hc` that serves the API and UI, runs the monitor and acts as the CLI.
2. Each dependency earns its place. Only `modernc.org/sqlite` and `github.com/prometheus-community/pro-bing` are allowed outside the standard library.
3. State-machine logic is a pure function. The I/O around it is swappable, so it is testable.
4. Every outbound provider URL can be overridden (`api_base`), so all channels can be tested against fake servers.

### Amendment key

| Prefix | Meaning |
|---|---|
| A1-A20 | Required amendments from the Critic review, as ruled by the Architect |
| N1-N11 | Smaller "nit" items that were accepted |
| O1-O2 | Open questions from the review, resolved by the Architect (TurboSMS success codes, ICMP privilege handling) |

### ADR format

Each ADR follows a MADR-like layout: Status, Context, Options considered, Decision, Consequences, Amendments applied, References.
