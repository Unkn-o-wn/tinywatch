#!/usr/bin/env bash
# Automated acceptance check for the compose demo (D12 steps 1-4).
# Usage: make demo && make demo-check
# Env: HC_URL (default http://127.0.0.1:8080), DEMO_URL (default http://127.0.0.1:8081),
#      TARGET (default demo), WAIT_S (timeout per step in seconds, default 90).
# Needs only bash and curl.
set -euo pipefail

HC_URL="${HC_URL:-http://127.0.0.1:8080}"
DEMO_URL="${DEMO_URL:-http://127.0.0.1:8081}"
TARGET="${TARGET:-demo}"
WAIT_S="${WAIT_S:-90}"

step() { printf '\n==> %s\n' "$*"; }
pass() { printf 'PASS: %s\n' "$*"; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

# GET an API path as one line of JSON with whitespace around tokens removed,
# so the greps below work for compact and indented output alike.
api() {
  curl -fsS --max-time 5 "$HC_URL$1" | tr -d '\n\r' \
    | sed -E 's/[[:space:]]*([][{}:,])[[:space:]]*/\1/g'
}

# State ("up", "down", "unknown") of $TARGET from GET /api/v1/status.
target_state() {
  api /api/v1/status | awk '{gsub(/\{"target":\{/, "\n&"); print}' \
    | grep "\"name\":\"$TARGET\"" | head -n1 \
    | grep -o '"state":{"state":"[a-z]*"' | sed 's/.*"state":"//; s/"$//'
}

# Id of the open incident of $TARGET (empty if none).
open_incident_id() {
  api "/api/v1/incidents?target=$TARGET&open=true&limit=1" \
    | grep -o '{"id":[0-9]*,"target_id"' | head -n1 | grep -o '[0-9][0-9]*' | head -n1
}

# One incident object (with its alerts) of $TARGET by id.
incident() {
  api "/api/v1/incidents?target=$TARGET&limit=50" \
    | awk '{gsub(/\{"id":[0-9]+,"target_id"/, "\n&"); print}' | grep "^{\"id\":$1,\"target_id\"" | head -n1
}

# wait_for <description> <command...>: retries every 2 s until the command succeeds.
wait_for() {
  local what="$1"; shift
  local deadline=$((SECONDS + WAIT_S))
  until "$@" >/dev/null 2>&1; do
    if (( SECONDS >= deadline )); then fail "timed out after ${WAIT_S}s waiting for: $what"; fi
    sleep 2
  done
  pass "$what"
}

is_state() { [[ "$(target_state)" == "$1" ]]; }
has_open_incident() { [[ -n "$(open_incident_id)" ]]; }
is_resolved() { incident "$1" | grep -q '"resolved_at":"'; }

command -v curl >/dev/null || fail "curl is required"

step "1. server and demo target are reachable"
wait_for "hc server healthy at $HC_URL" curl -fsS --max-time 3 "$HC_URL/health"
wait_for "demo target reachable at $DEMO_URL" curl -fsS --max-time 3 "$DEMO_URL/health"
curl -fsS --max-time 3 -X POST "$DEMO_URL/up" >/dev/null
wait_for "target '$TARGET' is UP" is_state up

step "2. take the demo target down"
curl -fsS --max-time 3 -X POST "$DEMO_URL/down" >/dev/null
code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 "$DEMO_URL/health")
[[ "$code" == 503 ]] || fail "demo /health returned $code after POST /down, want 503"
pass "demo /health returns 503"

step "3. target goes DOWN and an incident opens"
wait_for "target '$TARGET' is DOWN" is_state down
wait_for "open incident for '$TARGET'" has_open_incident
id=$(open_incident_id)
pass "incident #$id is open"

step "4. bring the demo target back up"
curl -fsS --max-time 3 -X POST "$DEMO_URL/up" >/dev/null
wait_for "target '$TARGET' is UP again" is_state up
wait_for "incident #$id resolved" is_resolved "$id"
inc=$(incident "$id")
started=$(grep -o '"started_at":"[^"]*"' <<<"$inc" | head -n1 | cut -d'"' -f4)
resolved=$(grep -o '"resolved_at":"[^"]*"' <<<"$inc" | head -n1 | cut -d'"' -f4)
[[ -n "$started" && -n "$resolved" ]] || fail "incident #$id lacks started_at/resolved_at: $inc"
pass "incident #$id: started $started, resolved $resolved (duration = resolved - started)"
grep -q '"kind":"down"' <<<"$inc" || fail "incident #$id has no DOWN alert: $inc"
pass "DOWN alert recorded"
grep -q '"kind":"recovered"' <<<"$inc" || fail "incident #$id has no RECOVERED alert: $inc"
pass "RECOVERED alert recorded"

printf '\nPASS: demo acceptance check completed\n'
echo "Notifications: docker compose logs hc | grep -E 'DOWN|RECOVERED'"
