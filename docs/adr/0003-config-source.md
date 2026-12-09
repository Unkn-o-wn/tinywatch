# ADR-0003: Config source of truth

**Status:** Accepted (2026-12-09)

## Context

The spec requires full create, read, update and delete of targets and channels through the UI and CLI. That means mutable state with a single owner. Uptime Kuma keeps state in its DB and edits it in the UI. Gatus keeps a YAML file in git, which suits GitOps but conflicts with UI editing. Reproducible setups and the compose demo still need a declarative input.

## Options considered

| Option | Pros | Cons |
|---|---|---|
| **(a) DB as truth, edited via UI/CLI/API** | Matches the CRUD requirement. One owner of state | No file to commit to git |
| (b) YAML file as truth | GitOps friendly | UI and CLI would have to rewrite the user's file. Needs a YAML library |
| **(c) DB as truth, plus JSON seed, export and import** | Reproducible setups without a YAML dependency | Seed is one-shot |
| (d) Environment variables only | Simple | Cannot describe a list of targets |

Chosen: (c), which extends (a).

## Decision

The DB is the single source of truth. A JSON seed file is applied once. Config can be exported and imported as JSON at any time.

### Environment variables

| Var | Default | Purpose |
|---|---|---|
| `HC_LISTEN` | `127.0.0.1:8080` (Docker image: `0.0.0.0:8080`) | HTTP bind address |
| `HC_DB` | `./data/hc.db` (Docker: `/data/hc.db`) | DB path |
| `HC_SEED_FILE` | empty | JSON config applied once on first start |
| `HC_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `HC_LOG_FORMAT` | `text` | `text` or `json` |
| `HC_URL` | `http://127.0.0.1:8080` | Server URL used by the CLI |
| `HC_ALLOWED_HOSTS` | empty | Comma list of extra allowed Host and Origin hosts (ADR-0010) |
| `HC_IN_CONTAINER` | unset (Docker image sets `1`) | Downgrades the non-loopback bind message to `info` |

### Seed rule

The seed is applied only if the `settings` table lacks the key `seeded_at` **and** the `targets` and `channels` tables are both empty. On first start the server writes `seeded_at`, whether or not a seed was applied. Deleting every target and channel later therefore does not re-apply the seed. Later changes to the seed file are ignored, and the README says so.

Seed data goes through the same service validation as the API. An invalid seed is a startup error that names the field.

### Export

One JSON document: `{"settings":{...},"channels":[...],"targets":[...]}`. Targets refer to channels by name.

- `GET /api/v1/export` masks secrets (`"********"`).
- `GET /api/v1/export?secrets=true` includes them.

### Import

`POST /api/v1/import` is **merge-only**: it upserts by name. There is no replace mode.

- A secret value `"********"` on a **new** channel is treated as empty. If a required secret is then missing, validation fails and the whole import is rejected atomically, naming the channel.
- On an existing channel, `"********"` or an absent key keeps the stored secret.
- Import runs the same effective-config validation as other writes (ADR-0005): an import that would make any target invalid is rejected and nothing is written.

CLI: `hc config export [--include-secrets] [-o file]` and `hc config import <file>`.

### Settings

Stored in the `settings` table as key-value pairs. Keys and defaults are in ADR-0005.

## Consequences

- GitOps users export and import JSON.
- Removing things via import is not possible. Use delete commands instead.
- The seed runs once per DB. Re-seeding means starting from a new DB.

## Amendments applied

- **A1:** seed and import share the Service validation; invalid seed fails startup naming the field.
- **A10:** `seeded_at` setting; seed only if absent and tables empty.
- **A19:** import validates the effective config of affected targets.
- **N4:** `"********"` for a new channel means empty; missing required secret rejects the import atomically.
- **N5:** import replace mode dropped; merge-only; no `--replace` flag.

## References

- Research: [analogs.md](../research/analogs.md) (Kuma vs Gatus config models)
- Related: [ADR-0005](0005-defaults-state-machine.md), [ADR-0009](0009-cli.md), [ADR-0010](0010-security.md), [ADR-0012](0012-demo.md)
