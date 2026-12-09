# ADR-0008: UI technology

**Status:** Accepted (2026-12-09)

## Context

The UI is CRUD forms plus tables for a single operator. The project limits dependencies and forbids a build toolchain beyond Go. The UI must work under a strict Content Security Policy (ADR-0010).

## Options considered

| Option | Pros | Cons |
|---|---|---|
| **Server-rendered `html/template`, plain forms** | No toolchain or bundle. Works without JS. No SPA state | Full page reloads |
| Server templates plus htmx | Partial updates | Vendored file and new paradigm for little gain |
| Vanilla JS SPA over REST | Smooth UX | Rendering duplicated in JS |
| React/Vite | Rich | Needs Node to build; against "fewest dependencies" |

## Decision

Server-rendered `html/template` pages embedded with `embed.FS`. Plain HTML forms with POST-redirect-GET. One CSS file and one small JS file. No framework and no build step.

### Routes

All UI routes sit outside `/api`. The mux registers `GET /{$}` for the status page and `GET /static/` for assets.

**Pages**

| Method + path | Page |
|---|---|
| `GET /` | Status: table of targets with state badge (UP, DOWN, UNKNOWN, PAUSED), name, type, address, last check, last latency, 24 h uptime, open incident duration. "Add target" button. `<meta http-equiv="refresh" content="15">` on this page only |
| `GET /targets/new` | New target form |
| `GET /targets/{id}` | Detail: effective config, edit form, last 50 results, incidents, "Check now" |
| `GET /channels` | Channel list |
| `GET /channels/new` | New channel form |
| `GET /channels/{id}` | Edit channel and "Send test" |
| `GET /incidents` | Last 100 incidents; open first |
| `GET /settings` | Settings form |

Navigation: Status (`/`), Incidents, Channels, Settings. There is no separate targets list page. `PAUSED` means `enabled = 0`.

**Form posts**

| Method + path | Action |
|---|---|
| `POST /targets` | Create |
| `POST /targets/{id}` | Update |
| `POST /targets/{id}/delete` | Delete |
| `POST /targets/{id}/check` | Run a check now (calls `POST /api/v1/targets/{ref}/check` logic) |
| `POST /channels`, `/channels/{id}`, `/channels/{id}/delete`, `/channels/{id}/test` | Create, update, delete, test |
| `POST /settings` | Save settings |

### Behavior

- Handlers call the same service layer (`internal/app.Service`) as the REST API. No business logic in handlers.
- Validation errors re-render the form with the message. A settings or target error that would invalidate other targets shows the offender list.
- Flash messages travel in the `?msg=` query parameter.
- **Target form:** one checkbox per channel (none checked = use default channels) and an Enabled checkbox.
- **Channel form:** a type select, then field groups. Inputs are namespaced `<group>.<field>`. Groups: `telegram`, `email`, `viber_bot`, `viber_turbosms`, `sms_turbosms`, `sms_twilio`, `webhook`. The server reads only the group that matches the selected type and provider, so same-named fields never collide. The webhook headers textarea takes one `K: V` per line.
- **Secrets:** a secret field always renders empty with the placeholder "set - leave blank to keep". A blank submission keeps the stored value. A "clear" checkbox next to each secret erases it.
- **CSP-safe markup:** no inline `<script>`, `on*=` attributes or `style=` attributes. `static/app.js` uses `addEventListener` for `[data-confirm]` delete confirmations, channel field-group toggling and the test button.
- **Styling:** system font, one `static/style.css` of about 150 lines, light theme. Badges: green UP, red DOWN, grey UNKNOWN or PAUSED.

## Consequences

- Full page reloads are acceptable for a single operator.
- UI and CLI differ only in presentation because both use the service layer.
- Templates and JS must stay CSP-clean; a test can grep templates for inline handlers.

## Amendments applied

- **A8:** namespaced channel form inputs; server reads only the selected group.
- **A9:** target form channel checkboxes and Enabled checkbox; no targets page; nav layout; PAUSED = `enabled=0`.
- **A15:** `GET /{$}` and `GET /static/` mux patterns.
- **A18:** no inline script, handlers or styles; behavior in `static/app.js`.
- **A19:** UI shows the offender list for invalid effective config.
- **N6:** the UI uses `POST /api/v1/targets/{ref}/check`; the ad-hoc `POST /api/v1/check` endpoint was dropped.

## References

- Related: [ADR-0009](0009-cli.md), [ADR-0010](0010-security.md), [ADR-0013](0013-layout-testing.md)
