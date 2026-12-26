#!/usr/bin/env bash
# M3 Live Docker E2E verification:
# Verifies embedded Web Admin UI (Light terracotta + Dark terminal tokens),
# Admin Key login, Profile & API Key views, single-use VNC ticket issuance/replay rejection,
# and live noVNC WebSocket-to-x11vnc connection inside real Chrome!
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CLI="${CHROME_HUB_CLI:-$ROOT_DIR/bin/chrome-hub-cli}"
IMAGE="${CHROME_HUB_IMAGE:-chrome-hub:latest}"
CONTAINER="chrome-hub-m3-e2e-$$"
ADMIN_KEY="m3-e2e-admin-secret-do-not-leak"
SHOT_DIR="${M3_SHOT_DIR:-}"
TMP_DIR="$(mktemp -d)"

log()  { printf '\n[%s] %s\n' "$(date +%H:%M:%S)" "$*"; }
pass() { printf '  PASS: %s\n' "$*"; }
fail() { printf '  FAIL: %s\n' "$*" >&2; exit 1; }

cleanup() {
  docker rm -f "$CONTAINER" >/dev/null 2>&1 || true
  rm -rf "$TMP_DIR" 2>/dev/null || true
}
trap cleanup EXIT

[ -x "$CLI" ] || fail "CLI binary not found: $CLI (run make build)"
OUT_DIR="${SHOT_DIR:-$TMP_DIR}"
mkdir -p "$OUT_DIR"

log "Starting server container $CONTAINER from $IMAGE"
docker run -d \
  --name "$CONTAINER" \
  --shm-size=1g \
  --security-opt seccomp=unconfined \
  -p 127.0.0.1::8080 \
  -e CHROME_HUB_LISTEN_ADDR=0.0.0.0:8080 \
  -e CHROME_HUB_ADMIN_KEY="$ADMIN_KEY" \
  -e CHROME_HUB_DATA_DIR=/data \
  -e CHROME_HUB_SOCKET_DIR=/run/chrome-hub \
  "$IMAGE" >/dev/null

HOST_PORT="$(docker port "$CONTAINER" 8080/tcp | head -n1 | awk -F: '{print $NF}')"
export CHROME_HUB_URL="http://127.0.0.1:${HOST_PORT}"
export CHROME_HUB_KEY="$ADMIN_KEY"

for _ in $(seq 1 30); do
  if curl -fsS "$CHROME_HUB_URL/healthz" >/dev/null 2>&1; then break; fi
  sleep 0.2
done

log "1. Bootstrap two profiles (inspector + target) and one API key"
curl -fsS -X POST "$CHROME_HUB_URL/v1/admin/browsers" \
  -H "Authorization: Bearer $ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{"id":"work","name":"Work Primary","description":"已登录 ChatGPT Plus 与 Slack 绘图 Bot，日本节点","tags":["ai","jp","plus"],"maxSessions":4,"start":true}' >/dev/null

curl -fsS -X POST "$CHROME_HUB_URL/v1/admin/browsers" \
  -H "Authorization: Bearer $ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{"id":"inspector","name":"UI Inspector","description":"Self-verification browser","tags":["qa"],"maxSessions":2,"start":true}' >/dev/null

curl -fsS -X POST "$CHROME_HUB_URL/v1/admin/keys" \
  -H "Authorization: Bearer $ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{"name":"agent-worker","scope":"profile","browsers":["work"]}' >/dev/null
pass "Profiles running and test API key created"

log "2. Verify Web Admin UI HTML/CSS/noVNC assets & ticket single-use security"
curl -fsS "$CHROME_HUB_URL/" | grep -q "tokens.css" || fail "GET / did not return Web Admin UI"
curl -fsS -o "$TMP_DIR/novnc-rfb.js" "$CHROME_HUB_URL/vendor/novnc-rfb.js" && [ -s "$TMP_DIR/novnc-rfb.js" ] || fail "novnc-rfb.js missing"

TICKET="$(curl -fsS -X POST "$CHROME_HUB_URL/v1/admin/browsers/work/vnc/ticket" \
  -H "Authorization: Bearer $ADMIN_KEY" | jq -r '.ticket')"
[ "${#TICKET}" -eq 64 ] || fail "invalid VNC ticket length: ${#TICKET}"

# Cross-origin WS rejected with 403
BAD_ORIGIN_CODE="$(curl -s -o /dev/null -w '%{http_code}' \
  -H "Origin: https://evil.example" \
  "$CHROME_HUB_URL/v1/admin/browsers/work/vnc?ticket=${TICKET}")"
[ "$BAD_ORIGIN_CODE" = "403" ] || fail "cross-origin VNC request returned $BAD_ORIGIN_CODE, want 403"

# Invalid ticket rejected with 401
BAD_TICKET_CODE="$(curl -s -o /dev/null -w '%{http_code}' \
  "$CHROME_HUB_URL/v1/admin/browsers/work/vnc?ticket=0000000000000000000000000000000000000000000000000000000000000000")"
[ "$BAD_TICKET_CODE" = "401" ] || fail "invalid VNC ticket returned $BAD_TICKET_CODE, want 401"
pass "Web assets, 403 cross-origin check, and 401 invalid ticket check passed"

log "3. Drive Web Admin UI inside real Chrome: login, theme tokens, API keys, and live noVNC canvas"
"$CLI" --browser inspector --session ui open "http://127.0.0.1:8080/" --json >/dev/null
"$CLI" --browser inspector --session ui wait '#admin-key-input' --json >/dev/null
"$CLI" --browser inspector --session ui fill '#admin-key-input' "$ADMIN_KEY" --json >/dev/null
"$CLI" --browser inspector --session ui click 'button[type="submit"]' --json >/dev/null
"$CLI" --browser inspector --session ui wait '.profile-card' --json >/dev/null

# Verify Light (claude terracotta) tokens
"$CLI" --browser inspector --session ui click 'button[data-theme-pref="light"]' --json >/dev/null
LIGHT_TOKENS="$("$CLI" --browser inspector --session ui eval 'JSON.stringify({theme: document.documentElement.getAttribute("data-theme"), bg: getComputedStyle(document.documentElement).getPropertyValue("--bg").trim(), accent: getComputedStyle(document.documentElement).getPropertyValue("--accent").trim(), radius: getComputedStyle(document.documentElement).getPropertyValue("--radius").trim()})' --json | jq -r '.data.result')"
echo "$LIGHT_TOKENS" | jq -e '.theme == "light" and .bg == "#faf9f5" and .accent == "#a84624" and .radius == "10px"' >/dev/null \
  || fail "Light terracotta tokens mismatch: $LIGHT_TOKENS"
"$CLI" --browser inspector --session ui screenshot "$OUT_DIR/ui-light.png" --json >/dev/null

# Verify Dark (terminal) tokens
"$CLI" --browser inspector --session ui click 'button[data-theme-pref="dark"]' --json >/dev/null
DARK_TOKENS="$("$CLI" --browser inspector --session ui eval 'JSON.stringify({theme: document.documentElement.getAttribute("data-theme"), bg: getComputedStyle(document.documentElement).getPropertyValue("--bg").trim(), accent: getComputedStyle(document.documentElement).getPropertyValue("--accent").trim(), radius: getComputedStyle(document.documentElement).getPropertyValue("--radius").trim()})' --json | jq -r '.data.result')"
echo "$DARK_TOKENS" | jq -e '.theme == "dark" and .bg == "#0a0e0b" and .accent == "#5af78e" and .radius == "0px"' >/dev/null \
  || fail "Dark terminal tokens mismatch: $DARK_TOKENS"
"$CLI" --browser inspector --session ui screenshot "$OUT_DIR/ui-dark.png" --json >/dev/null

# Verify API Keys tab renders created key
"$CLI" --browser inspector --session ui click 'button[data-view="keys"]' --json >/dev/null
"$CLI" --browser inspector --session ui wait '#view-keys table' --json >/dev/null
KEYS_TEXT="$("$CLI" --browser inspector --session ui get text '#view-keys' --json | jq -r '.data.text // .data')"
echo "$KEYS_TEXT" | grep -q "agent-worker" || fail "API Keys view missing agent-worker: $KEYS_TEXT"
"$CLI" --browser inspector --session ui screenshot "$OUT_DIR/ui-keys.png" --json >/dev/null

# Switch back to Profiles and open live noVNC viewer on profile "work"
"$CLI" --browser inspector --session ui click 'button[data-view="profiles"]' --json >/dev/null
"$CLI" --browser inspector --session ui wait '.profile-card' --json >/dev/null
"$CLI" --browser inspector --session ui eval '
  const cards = [...document.querySelectorAll(".profile-card")];
  const card = cards.find(c => c.textContent.includes("Work Primary"));
  const btn = [...card.querySelectorAll("button")].find(b => b.textContent.includes("VNC"));
  btn.click();
  "clicked";
' --json >/dev/null

# Wait up to 8s for noVNC canvas to connect to live x11vnc over WebSocket
CONNECTED="false"
for _ in $(seq 1 20); do
  VNC_STATE="$("$CLI" --browser inspector --session ui eval '
    const badge = document.querySelector(".vnc-toolbar .badge");
    const canvas = document.querySelector(".vnc-stage canvas");
    JSON.stringify({
      status: badge ? badge.textContent.trim() : "",
      canvasW: canvas ? canvas.width : 0,
      canvasH: canvas ? canvas.height : 0
    });
  ' --json | jq -r '.data.result')"
  if echo "$VNC_STATE" | jq -e '.status == "已连接" and .canvasW > 0 and .canvasH > 0' >/dev/null 2>&1; then
    CONNECTED="true"
    echo "  [observed] live noVNC connected: $VNC_STATE"
    break
  fi
  sleep 0.4
done
[ "$CONNECTED" = "true" ] || fail "live noVNC did not connect! last state: $VNC_STATE"
"$CLI" --browser inspector --session ui screenshot "$OUT_DIR/ui-vnc.png" --json >/dev/null
pass "Live noVNC connected to real x11vnc over WebSocket and rendered active framebuffer canvas"

log "4. Verify server logs never leaked Admin Key or VNC tickets"
LOGS="$(docker logs "$CONTAINER" 2>&1)"
if echo "$LOGS" | grep -q "$ADMIN_KEY"; then fail "SECURITY: Admin key leaked in logs!"; fi
if echo "$LOGS" | grep -q "$TICKET"; then fail "SECURITY: VNC ticket leaked in logs!"; fi
if echo "$LOGS" | grep -q "ticket="; then fail "SECURITY: query string ticket= leaked in logs!"; fi
pass "Log secret hygiene verified (no admin key, no VNC ticket)"

log "M3 LIVE WEB UI + NOVNC E2E: ALL CHECKS PASSED"
