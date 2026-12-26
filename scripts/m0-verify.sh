#!/usr/bin/env bash
# M0 Gate verification harness: runs inside the chrome-hub-m0 container.
# Validates direct-CDP chrome-use on headed Google Chrome + Xvfb:
#   1. First-tab --new-tab bootstrap & VNC/placeholder tab safety
#   2. Multi-session tab isolation (s1 vs s2 vs VNC manual tab)
#   3. Popup (target="_blank") ownership with click --follow
#   4. Concurrent background-tab rendering (visibilityState + rAF + interaction)
#   5. Chrome managed policy URLBlocklist blocking file://*
#   6. Anti-detection probes (rebrowser bot-detector, sannysoft, creepjs, browserscan, cloudflare, target sites)
set -euo pipefail

MODE="${1:-all}" # all | local | external
CDP_PORT="${M0_CDP_PORT:-19222}"
FIXTURE_PORT="${M0_FIXTURE_PORT:-18999}"
DISPLAY_NUM="${M0_DISPLAY:-:99}"
PROXY_SERVER="${M0_PROXY_SERVER:-}"

WORK_ROOT="/tmp/m0-run-$$"
PROFILE_DIR="$WORK_ROOT/chrome-profile"
CU_HOME="$WORK_ROOT/cu-home"
SOCK_DIR="$WORK_ROOT/sock"
mkdir -p "$PROFILE_DIR" "$CU_HOME" "$SOCK_DIR"

export HOME="$CU_HOME"
export AGENT_BROWSER_SOCKET_DIR="$SOCK_DIR"
export CHROME_USE_NO_UPDATE_CHECK=1
export CHROME_USE_AUTO_UPGRADE=0
export AGENT_BROWSER_SITES_NO_AUTO_UPDATE=1

PIDS=()
cleanup() {
  for pidfile in "$SOCK_DIR"/*.pid; do
    [ -f "$pidfile" ] || continue
    kill "$(cat "$pidfile")" 2>/dev/null || true
  done
  for pid in "${PIDS[@]:-}"; do
    kill "$pid" 2>/dev/null || true
  done
  sleep 0.2
  rm -rf "$WORK_ROOT" 2>/dev/null || true
}
trap cleanup EXIT

log() { printf '\n[%s] %s\n' "$(date +%H:%M:%S)" "$*"; }
pass() { printf '  PASS: %s\n' "$*"; }
fail() { printf '  FAIL: %s\n' "$*" >&2; exit 1; }

# 1. Start local fixture HTTP server
cat >"$WORK_ROOT/fixture.py" <<'PY'
import http.server, socketserver, sys

PORT = int(sys.argv[1])

PAGES = {
    "/vnc-sim": """<!doctype html><html><head><title>VNC Manual Tab</title></head>
<body><h1>VNC Manual Tab</h1><p id="secret">MANUAL_USER_SESSION</p></body></html>""",
    "/page-a": """<!doctype html><html><head><title>Page A</title></head>
<body>
  <h1>Page A</h1>
  <div id="vis">unknown</div>
  <div id="raf">0</div>
  <input id="inp-a" type="text" placeholder="Input A" />
  <button id="btn-a" onclick="document.getElementById('out-a').textContent='A:'+document.getElementById('inp-a').value">Submit A</button>
  <div id="out-a">idle</div>
  <a id="open-popup" href="/popup-a" target="_blank">Open Popup A</a>
  <script>
    let c = 0;
    function tick() {
      c++;
      document.getElementById('raf').textContent = String(c);
      document.getElementById('vis').textContent = document.visibilityState + '|' + document.hasFocus();
      requestAnimationFrame(tick);
    }
    requestAnimationFrame(tick);
  </script>
</body></html>""",
    "/popup-a": """<!doctype html><html><head><title>Popup A</title></head>
<body><h1>Popup A</h1><div id="popup-marker">POPUP_FROM_A_OK</div></body></html>""",
    "/page-b": """<!doctype html><html><head><title>Page B</title></head>
<body>
  <h1>Page B</h1>
  <div id="vis">unknown</div>
  <div id="raf">0</div>
  <input id="inp-b" type="text" placeholder="Input B" />
  <button id="btn-b" onclick="document.getElementById('out-b').textContent='B:'+document.getElementById('inp-b').value">Submit B</button>
  <div id="out-b">idle</div>
  <script>
    let c = 0;
    function tick() {
      c++;
      document.getElementById('raf').textContent = String(c);
      document.getElementById('vis').textContent = document.visibilityState + '|' + document.hasFocus();
      requestAnimationFrame(tick);
    }
    requestAnimationFrame(tick);
  </script>
</body></html>""",
}

class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        body = PAGES.get(self.path)
        if body is None:
            self.send_response(404)
            self.end_headers()
            return
        data = body.encode("utf-8")
        self.send_response(200)
        self.send_header("Content-Type", "text/html; charset=utf-8")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)
    def log_message(self, *args):
        pass

socketserver.TCPServer.allow_reuse_address = True
with socketserver.TCPServer(("127.0.0.1", PORT), Handler) as httpd:
    httpd.serve_forever()
PY

python3 "$WORK_ROOT/fixture.py" "$FIXTURE_PORT" &
PIDS+=($!)

# 2. Start Xvfb + openbox + branded Google Chrome (headed, real sandbox)
Xvfb "$DISPLAY_NUM" -screen 0 1280x900x24 -ac +extension GLX +render -noreset >/tmp/xvfb.log 2>&1 &
PIDS+=($!)
export DISPLAY="$DISPLAY_NUM"
sleep 0.6

openbox >/tmp/openbox.log 2>&1 &
PIDS+=($!)
sleep 0.3

CHROME_ARGS=(
  "--user-data-dir=$PROFILE_DIR"
  "--remote-debugging-address=127.0.0.1"
  "--remote-debugging-port=$CDP_PORT"
  "--no-first-run"
  "--no-default-browser-check"
  "--disable-background-networking"
  "--window-size=1280,900"
  "--window-position=0,0"
)
if [ -n "$PROXY_SERVER" ]; then
  CHROME_ARGS+=("--proxy-server=$PROXY_SERVER" "--proxy-bypass-list=127.0.0.1;localhost")
fi
CHROME_ARGS+=("http://127.0.0.1:${FIXTURE_PORT}/vnc-sim")

google-chrome-stable "${CHROME_ARGS[@]}" >/tmp/chrome.log 2>&1 &
PIDS+=($!)

# Wait for CDP port readiness
for _ in $(seq 1 50); do
  if curl -fsS "http://127.0.0.1:${CDP_PORT}/json/version" >/dev/null 2>&1; then
    break
  fi
  sleep 0.2
done
curl -fsS "http://127.0.0.1:${CDP_PORT}/json/version" | jq -c '{Browser, Protocol: ."Protocol-Version"}' || fail "Chrome CDP did not start"
pass "Headed Chrome started on Xvfb (real sandbox, no --no-sandbox, no --enable-automation)"

cu() {
  local sess="$1"; shift
  chrome-use --cdp "http://127.0.0.1:${CDP_PORT}" --session "$sess" "$@"
}

cdp_page_titles() {
  curl -fsS "http://127.0.0.1:${CDP_PORT}/json/list" | jq -r '[.[] | select(.type=="page") | .title] | sort | join(" | ")'
}

cdp_target_id_by_url() {
  local pat="$1"
  curl -fsS "http://127.0.0.1:${CDP_PORT}/json/list" | jq -r --arg p "$pat" '.[] | select(.type=="page" and (.url | contains($p))) | .id' | head -n1
}

if [ "$MODE" = "all" ] || [ "$MODE" = "local" ]; then
  log "TEST 1: First-tab behavior without vs with --new-tab (VNC tab safety)"
  VNC_ID="$(cdp_target_id_by_url '/vnc-sim')"
  [ -n "$VNC_ID" ] || fail "VNC manual tab missing"

  set +e
  OUT_NO_NEWTAB="$(cu s1 --json open "http://127.0.0.1:${FIXTURE_PORT}/page-a" 2>&1)"
  RC_NO_NEWTAB=$?
  set -e
  echo "  [observed] plain open without --new-tab on fresh session: rc=$RC_NO_NEWTAB out=$(echo "$OUT_NO_NEWTAB" | tr '\n' ' ' | cut -c1-220)"
  # Confirm VNC tab was NOT overwritten regardless
  VNC_TITLE_AFTER="$(curl -fsS "http://127.0.0.1:${CDP_PORT}/json/list" | jq -r --arg id "$VNC_ID" '.[] | select(.id==$id) | .title')"
  [ "$VNC_TITLE_AFTER" = "VNC Manual Tab" ] || fail "VNC tab was modified by plain open! title=$VNC_TITLE_AFTER"
  pass "VNC manual tab untouched by plain open"

  cu s1 --json open --new-tab "http://127.0.0.1:${FIXTURE_PORT}/page-a" >/dev/null
  T1="$(cu s1 --json get title | jq -r '.data.title // .data')"
  [ "$T1" = "Page A" ] || fail "s1 expected Page A, got $T1"
  pass "s1 bootstrapped with --new-tab -> Page A"

  log "TEST 2: Dual-session tab isolation (s1 vs s2 vs VNC)"
  cu s2 --json open --new-tab "http://127.0.0.1:${FIXTURE_PORT}/page-b" >/dev/null
  T2="$(cu s2 --json get title | jq -r '.data.title // .data')"
  T1_AGAIN="$(cu s1 --json get title | jq -r '.data.title // .data')"
  [ "$T2" = "Page B" ] || fail "s2 expected Page B, got $T2"
  [ "$T1_AGAIN" = "Page A" ] || fail "s1 drifted after s2 opened: got $T1_AGAIN"

  S2_ID="$(cdp_target_id_by_url '/page-b')"
  set +e
  CROSS_SEL="$(cu s1 --json tab select "$S2_ID" 2>&1)"
  RC_CROSS_SEL=$?
  CROSS_CLOSE="$(cu s1 --json tab close "$VNC_ID" 2>&1)"
  RC_CROSS_CLOSE=$?
  set -e
  [ "$RC_CROSS_SEL" -ne 0 ] || fail "s1 was able to select s2 tab! $CROSS_SEL"
  [ "$RC_CROSS_CLOSE" -ne 0 ] || fail "s1 was able to close VNC tab! $CROSS_CLOSE"
  pass "Cross-session tab select and VNC tab close both rejected"

  log "TEST 3: Concurrent background tab rendering & interaction"
  RAF_A1="$(cu s1 --json get text '#raf' | jq -r '.data.text // .data')"
  RAF_B1="$(cu s2 --json get text '#raf' | jq -r '.data.text // .data')"
  sleep 0.4
  RAF_A2="$(cu s1 --json get text '#raf' | jq -r '.data.text // .data')"
  RAF_B2="$(cu s2 --json get text '#raf' | jq -r '.data.text // .data')"
  VIS_A="$(cu s1 --json get text '#vis' | jq -r '.data.text // .data')"
  VIS_B="$(cu s2 --json get text '#vis' | jq -r '.data.text // .data')"
  echo "  [observed] s1(Page A): vis=$VIS_A raf=$RAF_A1->$RAF_A2 | s2(Page B): vis=$VIS_B raf=$RAF_B1->$RAF_B2"
  [ "$RAF_A2" -gt "$RAF_A1" ] || fail "s1 rAF stalled ($RAF_A1 -> $RAF_A2)"
  [ "$RAF_B2" -gt "$RAF_B1" ] || fail "s2 rAF stalled ($RAF_B1 -> $RAF_B2)"

  T0=$(date +%s%3N)
  cu s1 --json fill '#inp-a' 'hello-a' >/dev/null
  cu s1 --json click '#btn-a' >/dev/null
  OUT_A="$(cu s1 --json get text '#out-a' | jq -r '.data.text // .data')"
  cu s2 --json fill '#inp-b' 'hello-b' >/dev/null
  cu s2 --json click '#btn-b' >/dev/null
  OUT_B="$(cu s2 --json get text '#out-b' | jq -r '.data.text // .data')"
  T1_MS=$(date +%s%3N)
  [ "$OUT_A" = "A:hello-a" ] || fail "s1 interaction failed: $OUT_A"
  [ "$OUT_B" = "B:hello-b" ] || fail "s2 interaction failed: $OUT_B"
  pass "Both sessions rendered (rAF advancing) and interacted cleanly in $((T1_MS - T0))ms"

  log "TEST 4: Popup (target=_blank) ownership isolation"
  cu s1 --json click '#open-popup' >/dev/null
  # Wait briefly for Chrome to register popup target
  sleep 0.5
  S1_TABS="$(cu s1 --json tab list)"
  S2_TABS="$(cu s2 --json tab list)"
  POPUP_TAB_ID="$(echo "$S1_TABS" | jq -r '.data.tabs[] | select(.title=="Popup A" and .ownership=="created") | .tabId' | head -n1)"
  S2_POPUP_OWNERSHIP="$(echo "$S2_TABS" | jq -r '.data.tabs[] | select(.title=="Popup A") | .ownership' | head -n1)"
  [ -n "$POPUP_TAB_ID" ] || fail "Popup A was not claimed as created by s1: $S1_TABS"
  [ "$S2_POPUP_OWNERSHIP" = "foreign" ] || fail "Popup A was not marked foreign for s2: ownership=$S2_POPUP_OWNERSHIP"
  cu s1 --json tab select "$POPUP_TAB_ID" >/dev/null
  POPUP_MARKER="$(cu s1 --json get text '#popup-marker' | jq -r '.data.text // .data')"
  S2_STILL="$(cu s2 --json get title | jq -r '.data.title // .data')"
  [ "$POPUP_MARKER" = "POPUP_FROM_A_OK" ] || fail "s1 could not read popup content: $POPUP_MARKER"
  [ "$S2_STILL" = "Page B" ] || fail "s2 affected by s1 popup: title=$S2_STILL"
  pass "Popup A owned by s1 ($POPUP_TAB_ID), foreign to s2; s1 switched and read POPUP_FROM_A_OK"

  log "TEST 5: Session close isolation"
  cu s1 --json close >/dev/null
  TITLES_AFTER_CLOSE="$(cdp_page_titles)"
  echo "  [observed] tabs after s1 close: $TITLES_AFTER_CLOSE"
  echo "$TITLES_AFTER_CLOSE" | grep -q "VNC Manual Tab" || fail "VNC tab closed by s1 close!"
  echo "$TITLES_AFTER_CLOSE" | grep -q "Page B" || fail "s2 tab closed by s1 close!"
  if echo "$TITLES_AFTER_CLOSE" | grep -q "Page A\|Popup A"; then
    fail "s1 tabs leaked after s1 close: $TITLES_AFTER_CLOSE"
  fi
  pass "s1 close removed Page A + Popup A while keeping Page B and VNC Manual Tab intact"

  log "TEST 6: Chrome managed policy URLBlocklist blocking file://*"
  set +e
  FILE_OUT="$(cu s2 --json open "file:///etc/passwd" 2>&1)"
  FILE_RC=$?
  set -e
  FILE_BODY="$(cu s2 --json eval 'document.body ? document.body.innerText.slice(0,200) : ""' 2>&1 || true)"
  echo "  [observed] open file:///etc/passwd rc=$FILE_RC out=$(echo "$FILE_OUT" | tr '\n' ' ' | cut -c1-200)"
  echo "  [observed] body after file:// attempt: $(echo "$FILE_BODY" | tr '\n' ' ' | cut -c1-200)"
  if echo "$FILE_BODY" | grep -q "root:x:0:0"; then
    fail "SECURITY: /etc/passwd was readable via file://!"
  fi
  pass "Chrome managed policy blocked file:///etc/passwd"

  cu s2 --json close >/dev/null
fi

if [ "$MODE" = "all" ] || [ "$MODE" = "external" ]; then
  log "EXTERNAL PROBE 1: bot-detector.rebrowser.net (CDP Runtime.enable leak check)"
  cu ext --json open --new-tab "https://bot-detector.rebrowser.net/" >/dev/null || true
  sleep 3
  cu ext --json eval 'JSON.stringify(window.dummyFn ? "dummyFn-ok" : "no-dummy")' >/dev/null || true
  # Trigger main-world & isolated-world probes by reading table text
  REBROWSER_TEXT="$(cu ext --json read 2>&1 | head -c 2500)"
  echo "$REBROWSER_TEXT"

  log "EXTERNAL PROBE 2: bot.sannysoft.com"
  cu ext --json open "https://bot.sannysoft.com/" >/dev/null || true
  sleep 2
  cu ext --json eval 'JSON.stringify([...document.querySelectorAll("table tr")].map(tr => [...tr.children].map(td => td.innerText.trim())).filter(r => r.length>=2).slice(0,25))' || true

  log "EXTERNAL PROBE 3: CreepJS"
  cu ext --json open "https://abrahamjuliot.github.io/creepjs/" >/dev/null || true
  sleep 10
  cu ext --json eval 'document.body.innerText.split("\n").filter(Boolean).slice(0,35).join("\n")' || true

  log "EXTERNAL PROBE 4: Cloudflare managed challenge"
  cu ext --json open "https://www.scrapingcourse.com/cloudflare-challenge" >/dev/null || true
  sleep 6
  cu ext --json eval 'JSON.stringify({title: document.title, url: location.href, text: (document.body.innerText||"").slice(0,300)})' || true

  log "EXTERNAL PROBE 5: Target sites (ChatGPT & Jimeng reachability)"
  cu ext --json open "https://chatgpt.com/" >/dev/null || true
  sleep 4
  cu ext --json eval 'JSON.stringify({site: "chatgpt", title: document.title, url: location.href, hasChallenge: /just a moment|verify you are human/i.test(document.title + " " + (document.body.innerText||"").slice(0,400))})' || true

  cu ext --json open "https://jimeng.jianying.com/ai-tool/home" >/dev/null || true
  sleep 4
  cu ext --json eval 'JSON.stringify({site: "jimeng", title: document.title, url: location.href, textLen: (document.body.innerText||"").length})' || true

  cu ext --json close >/dev/null || true
fi

log "M0 VERIFICATION FINISHED"
