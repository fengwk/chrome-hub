#!/usr/bin/env bash
# M1 Live Docker E2E verification script.
# Starts chrome-hub-server inside the container with real headed Chrome profiles
# and verifies auth, multi-profile, multi-session capacity/isolation, NDJSON exec,
# file upload, screenshot artifact download + Range resume, security guards, and SIGTERM shutdown.
set -euo pipefail

IMAGE="${CHROME_HUB_IMAGE:-chrome-hub:m1}"
CONTAINER="chrome-hub-m1-e2e-$$"
ADMIN_KEY="m1-e2e-admin-secret-key-do-not-leak"
SENSITIVE_INPUT="TOP_SECRET_PASSWORD_12345"

log()  { printf '\n[%s] %s\n' "$(date +%H:%M:%S)" "$*"; }
pass() { printf '  PASS: %s\n' "$*"; }
fail() { printf '  FAIL: %s\n' "$*" >&2; exit 1; }

cleanup() {
  docker rm -f "$CONTAINER" >/dev/null 2>&1 || true
}
trap cleanup EXIT

log "Starting container $CONTAINER from $IMAGE"
# Run server + local fixture HTTP server inside the container; map random host port to 8080.
docker run -d \
  --name "$CONTAINER" \
  --shm-size=1g \
  --security-opt seccomp=unconfined \
  -p 127.0.0.1::8080 \
  -e CHROME_HUB_LISTEN_ADDR=0.0.0.0:8080 \
  -e CHROME_HUB_ADMIN_KEY="$ADMIN_KEY" \
  -e CHROME_HUB_DATA_DIR=/data \
  -e CHROME_HUB_SOCKET_DIR=/run/chrome-hub \
  -e CHROME_HUB_LOG_LEVEL=info \
  "$IMAGE" >/dev/null

HOST_PORT="$(docker port "$CONTAINER" 8080/tcp | head -n1 | awk -F: '{print $NF}')"
BASE_URL="http://127.0.0.1:${HOST_PORT}"
log "Server exposed at $BASE_URL"

# Start local fixture HTTP server inside the container on 127.0.0.1:18999
docker exec -d "$CONTAINER" python3 -c '
import http.server, socketserver
PAGES = {
  "/page-a": """<!doctype html><html><head><title>Page A</title></head><body>
    <h1>Page A</h1>
    <input id="inp-a" type="text" />
    <button id="btn-a" onclick="document.getElementById(\x27out-a\x27).textContent=\x27A:\x27+document.getElementById(\x27inp-a\x27).value">Go</button>
    <div id="out-a">idle</div>
    <input id="file-inp" type="file" onchange="
      const f = this.files[0];
      const r = new FileReader();
      r.onload = () => { document.getElementById(\x27file-out\x27).textContent = f.name + \x27|\x27 + r.result; };
      r.readAsText(f);
    " />
    <div id="file-out">none</div>
  </body></html>""",
  "/page-b": """<!doctype html><html><head><title>Page B</title></head><body>
    <h1>Page B</h1><div id="marker-b">PAGE_B_OK</div>
  </body></html>""",
}
class H(http.server.BaseHTTPRequestHandler):
  def do_GET(self):
    b = PAGES.get(self.path)
    if b is None:
      self.send_response(404); self.end_headers(); return
    d = b.encode()
    self.send_response(200)
    self.send_header("Content-Type", "text/html; charset=utf-8")
    self.send_header("Content-Length", str(len(d)))
    self.end_headers()
    self.wfile.write(d)
  def log_message(self, *a): pass
socketserver.TCPServer.allow_reuse_address = True
with socketserver.TCPServer(("127.0.0.1", 18999), H) as s:
  s.serve_forever()
'

log "1. Waiting for /healthz"
for _ in $(seq 1 30); do
  if curl -fsS "$BASE_URL/healthz" | jq -e '.status == "ok"' >/dev/null 2>&1; then
    break
  fi
  sleep 0.2
done
curl -fsS "$BASE_URL/healthz" | jq -e '.status == "ok"' >/dev/null || fail "/healthz failed"
pass "/healthz returned status=ok"

log "2. Auth & Admin CRUD (2 profiles + scoped API key)"
UNAUTH_CODE="$(curl -s -o /dev/null -w '%{http_code}' "$BASE_URL/v1/browsers")"
[ "$UNAUTH_CODE" = "401" ] || fail "unauthed /v1/browsers returned $UNAUTH_CODE, want 401"

curl -fsS -X POST "$BASE_URL/v1/admin/browsers" \
  -H "Authorization: Bearer $ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{"id":"work","name":"Work","description":"Primary work profile","tags":["ai","m1"],"maxSessions":2,"start":true}' \
  | jq -e '.success == true and .browser.status == "running"' >/dev/null || fail "create/start work profile failed"

curl -fsS -X POST "$BASE_URL/v1/admin/browsers" \
  -H "Authorization: Bearer $ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{"id":"solo","name":"Solo","description":"Exclusive profile","tags":["solo"],"maxSessions":1,"start":true}' \
  | jq -e '.success == true and .browser.status == "running"' >/dev/null || fail "create/start solo profile failed"

SCOPED_KEY="$(curl -fsS -X POST "$BASE_URL/v1/admin/keys" \
  -H "Authorization: Bearer $ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{"name":"work-agent","scope":"profile","browsers":["work"]}' \
  | jq -r '.token')"
[[ "$SCOPED_KEY" == chk_* ]] || fail "invalid scoped key generated: $SCOPED_KEY"

BROWSERS_JSON="$(curl -fsS "$BASE_URL/v1/browsers" -H "Authorization: Bearer $SCOPED_KEY")"
echo "$BROWSERS_JSON" | jq -e '(.browsers | length) == 1 and .browsers[0].id == "work" and .browsers[0].status == "running" and .browsers[0].load.memoryMb > 0' >/dev/null \
  || fail "unexpected scoped /v1/browsers: $BROWSERS_JSON"

FORBIDDEN_CODE="$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE_URL/v1/browsers/solo/sessions/s1/exec" \
  -H "Authorization: Bearer $SCOPED_KEY" -H "Content-Type: application/json" -d '{"argv":["title"]}')"
[ "$FORBIDDEN_CODE" = "403" ] || fail "scoped key on solo returned $FORBIDDEN_CODE, want 403"
pass "Two real Chrome profiles running; profile-scoped key filtering and 403 isolation verified"

exec_ndjson() {
  local browser="$1" sess="$2" body="$3"
  curl -fsS -X POST "$BASE_URL/v1/browsers/${browser}/sessions/${sess}/exec" \
    -H "Authorization: Bearer $SCOPED_KEY" \
    -H "Content-Type: application/json" \
    -d "$body" | jq -s 'last'
}

log "3. Multi-session isolation & maxSessions=2 capacity enforcement"
R1="$(exec_ndjson work s1 '{"argv":["--json","open","http://127.0.0.1:18999/page-a"]}')"
echo "$R1" | jq -e '.type == "result" and .exitCode == 0' >/dev/null || fail "s1 open failed: $R1"

R2="$(exec_ndjson work s2 '{"argv":["--json","open","http://127.0.0.1:18999/page-b"]}')"
echo "$R2" | jq -e '.type == "result" and .exitCode == 0' >/dev/null || fail "s2 open failed: $R2"

BUSY_RESP="$(curl -s -w '\n%{http_code}' -X POST "$BASE_URL/v1/browsers/work/sessions/s3/exec" \
  -H "Authorization: Bearer $SCOPED_KEY" -H "Content-Type: application/json" -d '{"argv":["title"]}')"
BUSY_CODE="$(echo "$BUSY_RESP" | tail -n1)"
BUSY_BODY="$(echo "$BUSY_RESP" | sed '$d')"
[ "$BUSY_CODE" = "429" ] || fail "expected 429 profile_busy for s3, got $BUSY_CODE: $BUSY_BODY"
echo "$BUSY_BODY" | jq -e '.code == "profile_busy" and .retryable == true' >/dev/null || fail "unexpected busy body: $BUSY_BODY"

exec_ndjson work s1 "{\"argv\":[\"--json\",\"fill\",\"#inp-a\",\"$SENSITIVE_INPUT\"]}" | jq -e '.exitCode == 0' >/dev/null || fail "s1 fill failed"
exec_ndjson work s1 '{"argv":["--json","click","#btn-a"]}' | jq -e '.exitCode == 0' >/dev/null || fail "s1 click failed"
T_S1="$(exec_ndjson work s1 '{"argv":["--json","get","text","#out-a"]}' | jq -r '.stdout' | jq -r '.data.text // .data')"
T_S2="$(exec_ndjson work s2 '{"argv":["--json","get","title"]}' | jq -r '.stdout' | jq -r '.data.title // .data')"
[ "$T_S1" = "A:$SENSITIVE_INPUT" ] || fail "s1 output mismatch: $T_S1"
[ "$T_S2" = "Page B" ] || fail "s2 drifted: $T_S2"
pass "s1 & s2 isolated on real Chrome; s3 immediately rejected with 429 profile_busy"

log "4. Transparent upload + screenshot artifact + Range download"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"; cleanup' EXIT
printf 'hello-from-m1-upload' >"$TMP_DIR/hello.txt"
UPLOAD_SHA="$(sha256sum "$TMP_DIR/hello.txt" | awk '{print $1}')"

UP_RES="$(curl -fsS -X PUT "$BASE_URL/v1/browsers/work/sessions/s1/files/in/${UPLOAD_SHA}?name=hello.txt" \
  -H "Authorization: Bearer $SCOPED_KEY" \
  --data-binary @"$TMP_DIR/hello.txt")"
UP_PATH="$(echo "$UP_RES" | jq -r '.path')"
[ "$UP_PATH" = "in/${UPLOAD_SHA}/hello.txt" ] || fail "unexpected upload path: $UP_RES"

exec_ndjson work s1 "{\"argv\":[\"--json\",\"upload\",\"#file-inp\",\"$UP_PATH\"]}" | jq -e '.exitCode == 0' >/dev/null || fail "upload exec failed"
sleep 0.3
FILE_OUT="$(exec_ndjson work s1 '{"argv":["--json","get","text","#file-out"]}' | jq -r '.stdout' | jq -r '.data.text // .data')"
[ "$FILE_OUT" = "hello.txt|hello-from-m1-upload" ] || fail "uploaded file not read by page: $FILE_OUT"

SHOT_RES="$(exec_ndjson work s1 '{"argv":["--json","screenshot","out/0/page-a.png"]}')"
echo "$SHOT_RES" | jq -e '.exitCode == 0 and (.artifacts | length) >= 1' >/dev/null || fail "screenshot failed: $SHOT_RES"
SHOT_PATH="$(echo "$SHOT_RES" | jq -r '.artifacts[] | select(.path == "out/0/page-a.png") | .path')"
SHOT_SHA="$(echo "$SHOT_RES" | jq -r '.artifacts[] | select(.path == "out/0/page-a.png") | .sha256')"
[ -n "$SHOT_PATH" ] && [ -n "$SHOT_SHA" ] || fail "missing screenshot artifact metadata: $SHOT_RES"

curl -fsS "$BASE_URL/v1/browsers/work/sessions/s1/files/${SHOT_PATH}" \
  -H "Authorization: Bearer $SCOPED_KEY" \
  -o "$TMP_DIR/page-a.png"
DL_SHA="$(sha256sum "$TMP_DIR/page-a.png" | awk '{print $1}')"
[ "$DL_SHA" = "$SHOT_SHA" ] || fail "downloaded screenshot sha mismatch: got $DL_SHA want $SHOT_SHA"

# Verify Range 206 Partial Content returns PNG magic header (8 bytes)
RANGE_CODE="$(curl -s -o "$TMP_DIR/png.head" -w '%{http_code}' \
  -H "Authorization: Bearer $SCOPED_KEY" \
  -H "Range: bytes=0-7" \
  "$BASE_URL/v1/browsers/work/sessions/s1/files/${SHOT_PATH}")"
[ "$RANGE_CODE" = "206" ] || fail "Range request returned $RANGE_CODE, want 206"
PNG_HEX="$(od -An -tx1 "$TMP_DIR/png.head" | tr -d ' \n')"
[ "$PNG_HEX" = "89504e470d0a1a0a" ] || fail "Range bytes not valid PNG header: $PNG_HEX"
pass "Upload -> Chrome FileReader, screenshot artifact diff, SHA-256 verification, and 206 Range download all passed"

log "5. Guard rejection, session teardown, metrics, and log secret hygiene"
GUARD_CODE="$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE_URL/v1/browsers/work/sessions/s1/exec" \
  -H "Authorization: Bearer $SCOPED_KEY" -H "Content-Type: application/json" -d '{"argv":["open","file:///etc/passwd"]}')"
[ "$GUARD_CODE" = "400" ] || fail "file:// guard returned $GUARD_CODE, want 400"

curl -fsS -X DELETE "$BASE_URL/v1/browsers/work/sessions/s1" -H "Authorization: Bearer $SCOPED_KEY" >/dev/null
exec_ndjson work s2 '{"argv":["close"]}' | jq -e '.exitCode == 0' >/dev/null || fail "s2 native close failed"

REMAINING_SESS="$(curl -fsS "$BASE_URL/v1/sessions?browser=work" -H "Authorization: Bearer $SCOPED_KEY" | jq '.sessions | length')"
[ "$REMAINING_SESS" = "0" ] || fail "expected 0 sessions after close, got $REMAINING_SESS"

METRICS="$(curl -fsS "$BASE_URL/metrics" -H "Authorization: Bearer $ADMIN_KEY")"
echo "$METRICS" | grep -q 'chrome_hub_profile_running{browser="work"} 1' || fail "metrics missing work profile"

LOGS="$(docker logs "$CONTAINER" 2>&1)"
if echo "$LOGS" | grep -q "$ADMIN_KEY"; then fail "SECURITY: Admin key leaked in logs!"; fi
if echo "$LOGS" | grep -q "$SCOPED_KEY"; then fail "SECURITY: API key leaked in logs!"; fi
if echo "$LOGS" | grep -q "$SENSITIVE_INPUT"; then fail "SECURITY: Sensitive argv leaked in logs!"; fi
pass "Guards, session teardown, /metrics, and log secret hygiene verified"

log "6. Clean SIGTERM shutdown"
docker stop -t 10 "$CONTAINER" >/dev/null
EXIT_CODE="$(docker inspect -f '{{.State.ExitCode}}' "$CONTAINER")"
[ "$EXIT_CODE" = "0" ] || fail "container exited with $EXIT_CODE after SIGTERM, want 0"
docker logs "$CONTAINER" 2>&1 | grep -q "server stopped cleanly" || fail "missing clean shutdown log"
pass "Server shut down cleanly on SIGTERM (exit 0)"

log "M1 LIVE DOCKER E2E: ALL CHECKS PASSED"
