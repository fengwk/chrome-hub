#!/usr/bin/env bash
# M2 Live E2E verification: drives real chrome-hub-server (Docker) with the
# compiled local bin/chrome-hub-cli binary, proving an Agent only changes the
# command prefix from `chrome-use` to `chrome-hub-cli` for browsing, upload,
# download, screenshot, and `script -`.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CLI="${CHROME_HUB_CLI:-$ROOT_DIR/bin/chrome-hub-cli}"
IMAGE="${CHROME_HUB_IMAGE:-chrome-hub:m1}"
CONTAINER="chrome-hub-m2-e2e-$$"
ADMIN_KEY="m2-e2e-admin-secret"
TMP_DIR="$(mktemp -d)"

log()  { printf '\n[%s] %s\n' "$(date +%H:%M:%S)" "$*"; }
pass() { printf '  PASS: %s\n' "$*"; }
fail() { printf '  FAIL: %s\n' "$*" >&2; exit 1; }

cleanup() {
  docker rm -f "$CONTAINER" >/dev/null 2>&1 || true
  rm -rf "$TMP_DIR" 2>/dev/null || true
}
trap cleanup EXIT

[ -x "$CLI" ] || fail "CLI binary not found or not executable: $CLI (run make build)"

log "Starting server container $CONTAINER"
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

# Fixture page supporting upload, download, and scripting
docker exec -d "$CONTAINER" python3 -c '
import http.server, socketserver
HTML = """<!doctype html><html><head><title>M2 CLI Fixture</title></head><body>
  <h1>M2 CLI Fixture</h1>
  <input id="file-inp" type="file" onchange="
    const f = this.files[0];
    const r = new FileReader();
    r.onload = () => { document.getElementById(\x27file-out\x27).textContent = f.name + \x27|\x27 + r.result; };
    r.readAsText(f);
  " />
  <div id="file-out">none</div>
  <a id="dl-link" href="/sample.txt" download="sample.txt">Download Sample</a>
</body></html>"""
class H(http.server.BaseHTTPRequestHandler):
  def do_GET(self):
    if self.path == "/":
      d = HTML.encode()
      self.send_response(200)
      self.send_header("Content-Type", "text/html; charset=utf-8")
      self.send_header("Content-Length", str(len(d)))
      self.end_headers()
      self.wfile.write(d)
    elif self.path == "/sample.txt":
      d = b"DOWNLOADED_FROM_REMOTE_CHROME_OK"
      self.send_response(200)
      self.send_header("Content-Type", "application/octet-stream")
      self.send_header("Content-Disposition", "attachment; filename=sample.txt")
      self.send_header("Content-Length", str(len(d)))
      self.end_headers()
      self.wfile.write(d)
    else:
      self.send_response(404); self.end_headers()
  def log_message(self, *a): pass
socketserver.TCPServer.allow_reuse_address = True
with socketserver.TCPServer(("127.0.0.1", 18999), H) as s:
  s.serve_forever()
'

for _ in $(seq 1 30); do
  if curl -fsS "$CHROME_HUB_URL/healthz" >/dev/null 2>&1; then break; fi
  sleep 0.2
done

# Bootstrap one profile + one scoped API key via admin API
curl -fsS -X POST "$CHROME_HUB_URL/v1/admin/browsers" \
  -H "Authorization: Bearer $ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{"id":"work","name":"Work","description":"M2 CLI profile","tags":["m2"],"maxSessions":2,"start":true}' >/dev/null

export CHROME_HUB_KEY="$(curl -fsS -X POST "$CHROME_HUB_URL/v1/admin/keys" \
  -H "Authorization: Bearer $ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d '{"name":"cli-key","scope":"profile","browsers":["work"]}' | jq -r '.token')"

log "1. chrome-hub-cli status & browsers (auto-select single profile)"
"$CLI" status --json | jq -e '.success == true and .data.server.status == "ok"' >/dev/null || fail "cli status failed"
"$CLI" browsers --json | jq -e '.browsers | length == 1 and .[0].id == "work"' >/dev/null || fail "cli browsers failed"
pass "status & browsers succeeded"

log "2. chrome-hub-cli open & transparent local upload"
printf 'LOCAL_AGENT_UPLOAD_CONTENT' >"$TMP_DIR/brief.txt"
"$CLI" --session agent1 open "http://127.0.0.1:18999/" --json | jq -e '.success == true' >/dev/null || fail "cli open failed"
# An origin is not a second input path. Check both delivery and refusal in Chrome.
if DENIED="$("$CLI" --session agent1 upload '#file-inp' "$TMP_DIR/brief.txt" --expect-origin https://wrong.example --json)"; then
  fail "upload to an unexpected origin succeeded"
fi
jq -e '.success == false and .code == "upload_origin_mismatch"' <<<"$DENIED" >/dev/null || fail "upload did not reach the origin check"
"$CLI" --session agent1 eval 'document.querySelector("#file-inp").files.length' --json | jq -e '.data.result == 0' >/dev/null || fail "refused upload changed the file input"
"$CLI" --session agent1 upload '#file-inp' "$TMP_DIR/brief.txt" --expect-origin http://127.0.0.1:18999 --json | jq -e '.success == true' >/dev/null || fail "cli upload failed"
sleep 0.3
UPLOADED_TEXT="$("$CLI" --session agent1 get text '#file-out' --json | jq -r '.data.text // .data')"
[ "$UPLOADED_TEXT" = "brief.txt|LOCAL_AGENT_UPLOAD_CONTENT" ] || fail "upload not reflected in DOM: $UPLOADED_TEXT"
pass "Transparent local file upload worked identically to local chrome-use"

log "3. chrome-hub-cli transparent screenshot & download to local paths"
SHOT_LOCAL="$TMP_DIR/out/page.png"
"$CLI" --session agent1 screenshot "$SHOT_LOCAL" --json | jq -e '.success == true' >/dev/null || fail "cli screenshot failed"
[ -s "$SHOT_LOCAL" ] || fail "local screenshot missing: $SHOT_LOCAL"
PNG_MAGIC="$(head -c 8 "$SHOT_LOCAL" | od -An -tx1 | tr -d ' \n')"
[ "$PNG_MAGIC" = "89504e470d0a1a0a" ] || fail "invalid PNG written locally: $PNG_MAGIC"

DL_LOCAL="$TMP_DIR/out/sample.txt"
"$CLI" --session agent1 download '#dl-link' "$DL_LOCAL" --timeout 60000 --json | jq -e '.success == true' >/dev/null || fail "cli download failed"
[ -f "$DL_LOCAL" ] || fail "downloaded file missing locally: $DL_LOCAL"
[ "$(cat "$DL_LOCAL")" = "DOWNLOADED_FROM_REMOTE_CHROME_OK" ] || fail "downloaded content mismatch: $(cat "$DL_LOCAL")"
pass "Transparent screenshot (PNG verified) and browser download landed at exact local paths"

log "4. chrome-hub-cli eval --stdin & script (stdin JSON op-list + JS heredoc + unmapped artifact pull)"
EVAL_OUT="$(printf 'document.title' | "$CLI" --session agent1 eval --stdin --json | jq -r '.data.result // .data')"
[ "$EVAL_OUT" = "M2 CLI Fixture" ] || fail "eval --stdin mismatch: $EVAL_OUT"

SCRIPT_OUT="$(
  cd "$TMP_DIR"
  printf '[{"do":"screenshot","path":"from-script.png"},{"do":"evaluate","script":"document.title","bind":"t"},{"return":"{{t.result}}"}]' \
    | "$CLI" --session agent1 script - --json
)"
echo "$SCRIPT_OUT" | jq -e '.ok == true and .return == "M2 CLI Fixture"' >/dev/null || fail "script - failed: $SCRIPT_OUT"
[ -s "$TMP_DIR/from-script.png" ] || fail "unmapped artifact from script - did not sync to local cwd"

JS_OUT="$(
  printf 'return cu.eval("document.title");\n' | "$CLI" --session agent1 script --timeout 30000 --json
)"
echo "$JS_OUT" | jq -e '.ok == true and .return == "M2 CLI Fixture"' >/dev/null || fail "script JS heredoc failed: $JS_OUT"
pass "eval --stdin, script - (with unmapped artifact sync), and script JS heredoc all passed"

log "5. chrome-hub-cli session list & session stop"
"$CLI" session list --json | jq -e '.sessions | length == 1 and .[0].name == "agent1"' >/dev/null || fail "session list failed"
"$CLI" session stop agent1 --json | jq -e '.success == true' >/dev/null || fail "session stop failed"
"$CLI" session list --json | jq -e '.sessions | length == 0' >/dev/null || fail "session not removed after stop"
pass "session list & stop succeeded"

log "M2 LIVE CLI-TO-DOCKER E2E: ALL CHECKS PASSED"
