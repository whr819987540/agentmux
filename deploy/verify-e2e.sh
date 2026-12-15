#!/usr/bin/env bash
# End-to-end live verification for AgentMux deployment on whr-pc-ubuntu.
# Redacts all auth tokens from output and cleans up any temporary tmux sessions.
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: deploy/verify-e2e.sh [--help | --preflight]

Live end-to-end check of an AgentMux deployment: systemd unit (incl. KillMode /
Restart), Caddy config, HTTP endpoints, auth and CSRF rules, the AGY hook
registration and forwarder, SSE + hooks state flow, and a PTY WebSocket against
a temporary tmux session (removed again on exit). Tokens are never printed.

  --preflight   only check that the required tools exist and print the paths used
  --help        this text

Environment overrides (defaults in brackets):
  AGENTMUX_CONFIG   AgentMux config        [~/.config/agentmux/config.toml]
  AGENTMUX_UNIT     systemd --user unit    [agentmux.service]
  CADDYFILE         Caddyfile to validate  [~/.agentsview/caddy/Caddyfile]
  CADDY_BIN         caddy binary           [~/.local/bin/caddy, else caddy in PATH]
  TMUX_BIN          tmux binary            [~/.local/bin/tmux, else tmux in PATH]
  HOOK_SCRIPT       installed AGY hook forwarder
                                           [~/.gemini/antigravity-cli/hooks/agy_hook_agentmux.py]
  AGY_HOOKS_JSON    AGY hooks.json that must register it
                                           [~/.gemini/antigravity-cli/hooks/hooks.json]
  CLAUDE_SETTINGS   Claude Code settings (reported, not required)
                                           [$CLAUDE_CONFIG_DIR/settings.json or ~/.claude/settings.json]
  CODEX_HOOKS_JSON  Codex CLI hooks (reported, not required)
                                           [$CODEX_HOME/hooks.json or ~/.codex/hooks.json]
  ALLOW_NO_AGY_HOOKS=1   do not fail when AGY hooks are not registered
  AM_BASE           AgentMux origin        [https://agentmux.whrpc]
                    (legacy same-origin layout: https://av.whrpc/term)
  AV_BASE           AgentsView origin      [https://av.whrpc]
  TS_BASE           Tailscale origin that must not expose AgentMux
                                           [https://whrpc.searobin-alpha.ts.net]
  LOCAL_BASE        loopback AgentMux      [http://127.0.0.1:22180]
  CA_CERT           CA for the HTTPS origins (else -k)
                                           [~/.agentsview/tls/openwrt-lan-root-ca.crt]
Requires: bash, curl, python3 (any 3.x), ss, systemctl, tmux, caddy.
EOF
}

MODE="run"
case "${1:-}" in
  -h|--help) usage; exit 0 ;;
  --preflight) MODE="preflight" ;;
  "") ;;
  *) usage >&2; exit 2 ;;
esac

CONFIG_FILE="${AGENTMUX_CONFIG:-$HOME/.config/agentmux/config.toml}"
AGENTMUX_UNIT="${AGENTMUX_UNIT:-agentmux.service}"
CADDYFILE="${CADDYFILE:-$HOME/.agentsview/caddy/Caddyfile}"
HOOK_SCRIPT="${HOOK_SCRIPT:-$HOME/.gemini/antigravity-cli/hooks/agy_hook_agentmux.py}"
AGY_HOOKS_JSON="${AGY_HOOKS_JSON:-$HOME/.gemini/antigravity-cli/hooks/hooks.json}"
if [[ -n "${CLAUDE_CONFIG_DIR:-}" ]]; then
  CLAUDE_SETTINGS="${CLAUDE_SETTINGS:-$CLAUDE_CONFIG_DIR/settings.json}"
else
  CLAUDE_SETTINGS="${CLAUDE_SETTINGS:-$HOME/.claude/settings.json}"
fi
if [[ -n "${CODEX_HOME:-}" ]]; then
  CODEX_HOOKS_JSON="${CODEX_HOOKS_JSON:-$CODEX_HOME/hooks.json}"
else
  CODEX_HOOKS_JSON="${CODEX_HOOKS_JSON:-$HOME/.codex/hooks.json}"
fi
AV_BASE="${AV_BASE:-https://av.whrpc}"
# AgentMux is served on its own origin (see deploy/caddy-av-whrpc.snippet).
# For the legacy same-origin layout use AM_BASE=https://av.whrpc/term
AM_BASE="${AM_BASE:-https://agentmux.whrpc}"
AM_BASE="${AM_BASE%/}"
TS_BASE="${TS_BASE:-https://whrpc.searobin-alpha.ts.net}"
LOCAL_BASE="${LOCAL_BASE:-http://127.0.0.1:22180}"
CA_CERT="${CA_CERT:-$HOME/.agentsview/tls/openwrt-lan-root-ca.crt}"

TEST_SESSION_NAME="agentmux-e2e-$$"
TEST_TMUX_ID=""

log() { printf '[verify-e2e] %s\n' "$*"; }
fail() { printf '[verify-e2e] FAIL: %s\n' "$*" >&2; exit 1; }

# resolve_tool NAME OVERRIDE DEFAULT_PATH: an explicit override must be
# executable; otherwise DEFAULT_PATH if executable, else NAME from PATH.
resolve_tool() {
  local name="$1" override="$2" default_path="$3" found=""
  if [[ -n "$override" ]]; then
    [[ -x "$override" ]] || fail "$name override $override is not executable"
    printf '%s' "$override"
    return
  fi
  if [[ -n "$default_path" && -x "$default_path" ]]; then
    printf '%s' "$default_path"
    return
  fi
  found="$(command -v "$name" 2>/dev/null || true)"
  [[ -n "$found" ]] || fail "required tool '$name' not found (install it or set its override, see --help)"
  printf '%s' "$found"
}

# 0. Preflight: every tool exists; print what is used.
log "0. Preflight..."
TMUX_BIN="$(resolve_tool tmux "${TMUX_BIN:-}" "$HOME/.local/bin/tmux")"
CADDY_BIN="$(resolve_tool caddy "${CADDY_BIN:-}" "$HOME/.local/bin/caddy")"
CURL_BIN="$(resolve_tool curl "" "")"
PYTHON_BIN="$(resolve_tool python3 "" "")"
SS_BIN="$(resolve_tool ss "" "")"
SYSTEMCTL_BIN="$(resolve_tool systemctl "" "")"
log "   tmux:      $TMUX_BIN"
log "   caddy:     $CADDY_BIN"
log "   curl:      $CURL_BIN"
log "   python3:   $PYTHON_BIN ($("$PYTHON_BIN" -c 'import sys; print("%d.%d" % sys.version_info[:2])'))"
log "   ss:        $SS_BIN"
log "   systemctl: $SYSTEMCTL_BIN"
log "   config:    $CONFIG_FILE"
log "   hook:      $HOOK_SCRIPT"
if [[ "$MODE" == "preflight" ]]; then
  log "preflight OK"
  exit 0
fi

cleanup() {
  if [[ -n "$TEST_TMUX_ID" ]]; then
    "$TMUX_BIN" kill-session -t "$TEST_TMUX_ID" 2>/dev/null || true
  fi
  "$TMUX_BIN" kill-session -t "$TEST_SESSION_NAME" 2>/dev/null || true
}
trap cleanup EXIT

# 1. systemd --user service & port 22180
log "1. Checking $AGENTMUX_UNIT, its KillMode / Restart, and 127.0.0.1:22180..."
[[ "$("$SYSTEMCTL_BIN" --user is-active "$AGENTMUX_UNIT")" == "active" ]] || fail "$AGENTMUX_UNIT is not active"
"$SS_BIN" -tlnp | grep -Eq '127\.0\.0\.1:22180\b' || fail "port 127.0.0.1:22180 is not listening"
kill_mode="$("$SYSTEMCTL_BIN" --user show -p KillMode --value "$AGENTMUX_UNIT")"
case "$kill_mode" in
  process|none) ;;
  *) fail "$AGENTMUX_UNIT has KillMode=$kill_mode: every restart kills the tmux server and all agents in its cgroup. Fix: mkdir -p ~/.config/systemd/user/$AGENTMUX_UNIT.d && printf '[Service]\nKillMode=process\n' > ~/.config/systemd/user/$AGENTMUX_UNIT.d/10-killmode.conf && systemctl --user daemon-reload" ;;
esac
restart_mode="$("$SYSTEMCTL_BIN" --user show -p Restart --value "$AGENTMUX_UNIT")"
case "$restart_mode" in
  always|on-success|on-failure) ;;
  *) fail "$AGENTMUX_UNIT has Restart=$restart_mode: a self-update would not start agentmux again (use Restart=always)" ;;
esac
log "   KillMode=$kill_mode Restart=$restart_mode"

# 2. Caddy validation
log "2. Validating Caddyfile..."
"$CADDY_BIN" validate --adapter caddyfile --config "$CADDYFILE" >/dev/null

# 3. Extract AgentMux auth_token cleanly (never print it). tomllib needs Python
# 3.11+; older Pythons read the top-level auth_token line directly.
if [[ ! -f "$CONFIG_FILE" ]]; then
  fail "missing config file: $CONFIG_FILE"
fi
AGENTMUX_TOKEN="$("$PYTHON_BIN" -c '
import re, sys
path = sys.argv[1]
tok = ""
try:
    import tomllib
    with open(path, "rb") as f:
        tok = str(tomllib.load(f).get("auth_token", "")).strip()
except ImportError:
    with open(path, encoding="utf-8") as f:
        for line in f:
            if line.lstrip().startswith("["):
                break
            m = re.match(r"""\s*auth_token\s*=\s*["\x27]([^"\x27]*)["\x27]""", line)
            if m:
                tok = m.group(1).strip()
                break
if not tok:
    sys.exit(1)
print(tok)
' "$CONFIG_FILE")" || fail "auth_token empty in $CONFIG_FILE"
export AGENTMUX_TOKEN

# 3b. Hook registration: AGY hooks.json must run the AgentMux forwarder (else
# every AGY session falls back to screen heuristics); Claude Code is reported.
log "2b. Checking hook registration..."
[[ -x "$HOOK_SCRIPT" || -f "$HOOK_SCRIPT" ]] || fail "hook forwarder $HOOK_SCRIPT is missing (agentmux hooks install agy)"
agy_hooks_state="$("$PYTHON_BIN" -c '
import json, sys
names = ("agentmux_hook.py", "agy_hook_agentmux.py")
def runs(entries):
    for e in entries or []:
        if not isinstance(e, dict):
            continue
        if any(n in str(e.get("command", "")) for n in names) or runs(e.get("hooks")):
            return True
    return False
try:
    with open(sys.argv[1], encoding="utf-8") as f:
        block = json.load(f).get("agentmux")
except FileNotFoundError:
    print("missing-file"); sys.exit(0)
if not isinstance(block, dict):
    print("no-block"); sys.exit(0)
if block.get("enabled") is False:
    print("disabled"); sys.exit(0)
events = ("SessionStart", "PreInvocation", "PreToolUse", "PostToolUse", "PostInvocation", "Stop")
missing = [e for e in events if not runs(block.get(e))]
print("ok" if not missing else "missing:" + ",".join(missing))
' "$AGY_HOOKS_JSON")"
if [[ "$agy_hooks_state" != "ok" ]]; then
  msg="AGY hooks.json $AGY_HOOKS_JSON: $agy_hooks_state (fix: agentmux hooks install agy)"
  [[ "${ALLOW_NO_AGY_HOOKS:-}" == "1" ]] && log "   WARN: $msg" || fail "$msg"
else
  log "   AGY hooks.json registers the forwarder for all 6 events"
fi
if [[ -f "$CLAUDE_SETTINGS" ]] && grep -q 'agentmux_hook.py' "$CLAUDE_SETTINGS"; then
  log "   Claude Code settings register the forwarder ($CLAUDE_SETTINGS)"
else
  log "   note: Claude Code settings ($CLAUDE_SETTINGS) do not register agentmux_hook.py; Claude sessions use screen heuristics (agentmux hooks install claude)"
fi
if [[ -f "$CODEX_HOOKS_JSON" ]] && grep -q 'agentmux_hook.py' "$CODEX_HOOKS_JSON"; then
  log "   Codex CLI hooks register the forwarder ($CODEX_HOOKS_JSON)"
elif [[ -d "$(dirname "$CODEX_HOOKS_JSON")" ]]; then
  log "   note: Codex CLI hooks ($CODEX_HOOKS_JSON) do not register agentmux_hook.py; Codex sessions use screen heuristics (agentmux hooks install codex)"
fi

# 4. Health, static UI, AgentsView root, and Tailscale non-exposure
log "3. Checking HTTP endpoints on $AM_BASE, $AV_BASE and $TS_BASE..."
curl_ca=()
if [[ -f "$CA_CERT" ]]; then
  curl_ca=(--cacert "$CA_CERT")
else
  curl_ca=(-k)
fi

health_body="$(curl -sf "${curl_ca[@]}" "$AM_BASE/api/health")" || fail "GET $AM_BASE/api/health failed (set AM_BASE for your layout)"
python3 -c 'import json,sys; d=json.loads(sys.argv[1]); assert d.get("status")=="ok"' "$health_body" \
  || fail "unexpected $AM_BASE/api/health body: $health_body"

av_root_code="$(curl -s -o /dev/null -w '%{http_code}' "${curl_ca[@]}" "$AV_BASE/")"
[[ "$av_root_code" == "200" ]] || fail "AgentsView root returned HTTP $av_root_code"

term_html="$(curl -sf "${curl_ca[@]}" "$AM_BASE/")" || fail "GET $AM_BASE/ failed"
grep -q 'AgentMux' <<<"$term_html" || fail "$AM_BASE/ did not return AgentMux HTML"

ts_body="$(curl -sk "$TS_BASE/term/api/health")"
if grep -q '"status":"ok"' <<<"$ts_body"; then
  fail "$TS_BASE/term/api/health exposed agentmux!"
fi

# 5. Auth enforcement, cross-origin WebSocket refusal & /api/tree
log "4. Checking auth enforcement and $AM_BASE/api/tree..."
unauth_code="$(curl -s -o /dev/null -w '%{http_code}' "${curl_ca[@]}" "$AM_BASE/api/tree")"
[[ "$unauth_code" == "401" ]] || fail "unauthenticated $AM_BASE/api/tree returned $unauth_code (expected 401)"

hook_proxy_code="$(curl -s -o /dev/null -w '%{http_code}' "${curl_ca[@]}" -X POST -H 'Content-Type: application/json' -d '{}' "$AM_BASE/api/hooks/agy")"
[[ "$hook_proxy_code" == "403" ]] || fail "proxied $AM_BASE/api/hooks/agy returned $hook_proxy_code (expected 403)"

# Browser WebSocket handshakes from a foreign origin (e.g. AgentsView) must be refused.
xorigin_code="$(curl -s --max-time 5 -o /dev/null -w '%{http_code}' "${curl_ca[@]}" --http1.1 \
  -H 'Connection: Upgrade' -H 'Upgrade: websocket' -H 'Sec-WebSocket-Version: 13' \
  -H 'Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==' -H 'Origin: https://agentmux-e2e-foreign.invalid' \
  -H "Authorization: Bearer $AGENTMUX_TOKEN" "$AM_BASE/ws/pty/%240" || true)"
[[ "$xorigin_code" == "403" ]] || fail "cross-origin WebSocket handshake returned $xorigin_code (expected 403)"

# Browser login (R2-M-02): the token is exchanged for an HttpOnly, SameSite=Strict session
# cookie; cookie-authenticated requests must come from AgentMux's own origin.
session_headers="$(curl -s -o /dev/null -D - "${curl_ca[@]}" -X POST -H 'Sec-Fetch-Site: same-origin' \
  -H "Authorization: Bearer $AGENTMUX_TOKEN" "$AM_BASE/api/auth/session" | tr -d '\r')"
session_cookie_line="$(grep -i '^set-cookie: agentmux_session=' <<<"$session_headers" || true)"
[[ -n "$session_cookie_line" ]] || fail "POST $AM_BASE/api/auth/session did not set the session cookie"
session_attrs=(HttpOnly SameSite=Strict)
[[ "$AM_BASE" == https://* ]] && session_attrs+=(Secure)
for attr in "${session_attrs[@]}"; do
  grep -qi "; $attr" <<<"$session_cookie_line" || fail "session cookie lacks $attr"
done
session_cookie="$(sed -E 's/^[Ss]et-[Cc]ookie: (agentmux_session=[^;]*).*/\1/' <<<"$session_cookie_line")"
cookie_tree_code="$(curl -s -o /dev/null -w '%{http_code}' "${curl_ca[@]}" -H "Cookie: $session_cookie" \
  -H 'Sec-Fetch-Site: same-origin' "$AM_BASE/api/tree")"
[[ "$cookie_tree_code" == "200" ]] || fail "cookie-authenticated $AM_BASE/api/tree returned $cookie_tree_code (expected 200)"
csrf_code="$(curl -s -o /dev/null -w '%{http_code}' "${curl_ca[@]}" -X POST -H "Cookie: $session_cookie" \
  -H 'Origin: https://agentmux-e2e-foreign.invalid' -H 'Content-Type: application/json' -d '{}' \
  "$AM_BASE/api/sessions/%240/clear-pending")"
[[ "$csrf_code" == "403" ]] || fail "cross-origin cookie POST returned $csrf_code (expected 403)"
unset session_headers session_cookie_line session_cookie

# 6. Create temporary tmux session for PTY WebSocket + BEL check
log "5. Creating temporary tmux session ($TEST_SESSION_NAME)..."
"$TMUX_BIN" new-session -d -s "$TEST_SESSION_NAME" -- \
  python3 -u -c 'import sys; [(sys.stdout.write("\x07" if "__BEL__" in l else ""), sys.stdout.write(l), sys.stdout.flush()) for l in sys.stdin]'

TEST_TMUX_ID="$("$TMUX_BIN" list-sessions -F '#{session_id} #{session_name}' | awk -v n="$TEST_SESSION_NAME" '$2==n {print $1; exit}')"
[[ "$TEST_TMUX_ID" =~ ^\$[0-9]+$ ]] || fail "failed to resolve tmux_session_id for $TEST_SESSION_NAME"
log "   Temporary tmux session id: $TEST_TMUX_ID"

tree_json="$(curl -sf "${curl_ca[@]}" -H "Authorization: Bearer $AGENTMUX_TOKEN" "$AM_BASE/api/tree?refresh=1")"
python3 -c '
import json, sys
tree = json.loads(sys.argv[1])
target_id = sys.argv[2]
def walk(nodes):
    for n in nodes or []:
        yield n
        yield from walk(n.get("children"))
all_nodes = list(walk(tree.get("roots"))) + list(walk(tree.get("collapsed")))
assert any(n.get("tmux_session_id") == target_id for n in all_nodes), f"{target_id} missing from /api/tree"
print("   /api/tree OK: roots=%d, collapsed=%d, projects=%d" % (len(tree.get("roots") or []), len(tree.get("collapsed") or []), len(tree.get("projects") or [])))
' "$tree_json" "$TEST_TMUX_ID" || fail "/api/tree verification failed"

# 7. Hook script CLI contract check (offline fail-silent mode)
log "6. Verifying agy_hook_agentmux.py CLI contract..."
pretool_out="$(printf '{"hookEventName":"PreToolUse","conversationId":"00000000-0000-0000-0000-000000000099","toolCall":{"name":"read_file","args":{}}}' | AGENTMUX_HOOK_URL="http://127.0.0.1:59999/api/hooks/agy" AGENTMUX_HOOK_LOG=/dev/null python3 "$HOOK_SCRIPT")"
python3 -c 'import json,sys; d=json.loads(sys.argv[1]); assert d.get("decision")=="allow"' "$pretool_out" \
  || fail "PreToolUse hook output invalid: $pretool_out"

stop_out="$(printf '{"hookEventName":"Stop","conversationId":"00000000-0000-0000-0000-000000000099"}' | AGENTMUX_HOOK_URL="http://127.0.0.1:59999/api/hooks/agy" AGENTMUX_HOOK_LOG=/dev/null python3 "$HOOK_SCRIPT")"
python3 -c 'import json,sys; d=json.loads(sys.argv[1]); assert d == {}' "$stop_out" \
  || fail "Stop hook output invalid: $stop_out"

# 8. Live SSE + Hook state machine + PTY WebSocket bidirectional + resize + BEL -> waiting_input + detach
log "7. Running live SSE + AGY Hooks + PTY WebSocket (wss://) E2E test..."
TEST_TMUX_ID="$TEST_TMUX_ID" AM_BASE="$AM_BASE" CA_CERT="$CA_CERT" HOOK_SCRIPT="$HOOK_SCRIPT" python3 - <<'PY'
import base64
import hashlib
import json
import os
import queue
import socket
import ssl
import struct
import subprocess
import threading
import time
import urllib.parse
import urllib.request

am_base = os.environ["AM_BASE"].rstrip("/")
token = os.environ["AGENTMUX_TOKEN"]
tmux_id = os.environ["TEST_TMUX_ID"]
ca_cert = os.environ.get("CA_CERT", "")
hook_script = os.environ["HOOK_SCRIPT"]

parsed = urllib.parse.urlparse(am_base)
path_prefix = parsed.path.rstrip("/")
host = parsed.hostname
port = parsed.port or (443 if parsed.scheme == "https" else 80)
use_tls = parsed.scheme == "https"

def make_ssl_ctx():
    if ca_cert and os.path.exists(ca_cert):
        return ssl.create_default_context(cafile=ca_cert)
    ctx = ssl.create_default_context()
    ctx.check_hostname = False
    ctx.verify_mode = ssl.CERT_NONE
    return ctx

ssl_ctx = make_ssl_ctx() if use_tls else None

# --- SSE Subscriber Thread ---
sse_events = queue.Queue()
sse_ready = threading.Event()
sse_stop = threading.Event()

def sse_worker():
    # The token goes in the Authorization header, never in the URL (R2-M-02).
    sse_url = f"{am_base}/api/events"
    req = urllib.request.Request(sse_url, headers={"Accept": "text/event-stream", "Authorization": f"Bearer {token}"})
    opener = urllib.request.build_opener(
        urllib.request.ProxyHandler({}),
        *( [urllib.request.HTTPSHandler(context=ssl_ctx)] if ssl_ctx else [] )
    )
    with opener.open(req, timeout=15) as resp:
        cur_event = ""
        cur_data = []
        while not sse_stop.is_set():
            raw_line = resp.readline()
            if not raw_line:
                break
            line = raw_line.decode("utf-8", errors="replace").rstrip("\r\n")
            if line == "":
                if cur_data:
                    payload_str = "\n".join(cur_data)
                    try:
                        payload = json.loads(payload_str)
                    except Exception:
                        payload = payload_str
                    sse_events.put((cur_event or "message", payload))
                    if (cur_event or "message") == "snapshot":
                        sse_ready.set()
                cur_event = ""
                cur_data = []
            elif line.startswith("event:"):
                cur_event = line[6:].strip()
            elif line.startswith("data:"):
                cur_data.append(line[5:].lstrip())

t_sse = threading.Thread(target=sse_worker, daemon=True)
t_sse.start()
assert sse_ready.wait(timeout=8), "timed out waiting for SSE snapshot"
# Drain initial snapshot
while not sse_events.empty():
    ev, _ = sse_events.get_nowait()

def wait_for_state(match_fn, desc, timeout=6.0):
    deadline = time.monotonic() + timeout
    seen = []
    while time.monotonic() < deadline:
        rem = max(0.05, deadline - time.monotonic())
        try:
            ev, data = sse_events.get(timeout=min(0.5, rem))
        except queue.Empty:
            continue
        if ev == "state_changed" and isinstance(data, dict):
            seen.append((data.get("av_session_id") or data.get("tmux_session_id"), data.get("state")))
            if match_fn(data):
                return data
    raise AssertionError(f"timed out waiting for SSE {desc}; seen={seen}")

# --- Test Hook -> SSE state flow ---
cid = f"e2e-{os.getpid()}-0000-0000-000000000001"
av_id = f"antigravity-cli:{cid}"

def run_hook(payload):
    res = subprocess.run(
        ["python3", "-I", hook_script],
        input=json.dumps(payload).encode(),
        capture_output=True,
        check=True,
    )
    return json.loads(res.stdout.decode())

# PreInvocation -> working
out = run_hook({"hookEventName": "PreInvocation", "conversationId": cid})
assert out == {}, f"unexpected PreInvocation hook stdout: {out}"
d = wait_for_state(lambda x: x.get("av_session_id") == av_id and x.get("state") == "working", "hook working")
print(f"   Hook PreInvocation -> SSE state={d['state']}")

# PreToolUse (ask_question) -> waiting_input
out = run_hook({
    "hookEventName": "PreToolUse",
    "conversationId": cid,
    "toolCall": {"name": "ask_question", "args": {"question": "Proceed with E2E?"}},
})
assert out.get("decision") == "allow"
d = wait_for_state(lambda x: x.get("av_session_id") == av_id and x.get("state") == "waiting_input", "hook waiting_input")
print(f"   Hook PreToolUse(ask_question) -> SSE state={d['state']}")

# Stop -> done
out = run_hook({"hookEventName": "Stop", "conversationId": cid})
assert out == {}
d = wait_for_state(lambda x: x.get("av_session_id") == av_id and x.get("state") == "done", "hook done")
print(f"   Hook Stop -> SSE state={d['state']}")

# Reset synthetic hook session back to idle (clears unread_done)
out = run_hook({"hookEventName": "SessionStart", "conversationId": cid})
assert out == {}
wait_for_state(lambda x: x.get("av_session_id") == av_id and x.get("state") == "idle", "hook idle reset")

# --- Minimal RFC 6455 WebSocket Client over TLS ---
class WSClient:
    def __init__(self, path):
        raw = socket.create_connection((host, port), timeout=10)
        self.sock = ssl_ctx.wrap_socket(raw, server_hostname=host) if ssl_ctx else raw
        key = base64.b64encode(os.urandom(16)).decode()
        req = (
            f"GET {path} HTTP/1.1\r\n"
            f"Host: {host}\r\n"
            f"Upgrade: websocket\r\n"
            f"Connection: Upgrade\r\n"
            f"Sec-WebSocket-Key: {key}\r\n"
            f"Sec-WebSocket-Version: 13\r\n"
            f"Authorization: Bearer {token}\r\n\r\n"
        )
        self.sock.sendall(req.encode())
        buf = b""
        while b"\r\n\r\n" not in buf:
            chunk = self.sock.recv(4096)
            if not chunk:
                raise RuntimeError("EOF during WS handshake")
            buf += chunk
        head, rest = buf.split(b"\r\n\r\n", 1)
        status_line = head.split(b"\r\n", 1)[0].decode()
        assert "101" in status_line, f"WS upgrade failed: {status_line}"
        expected_accept = base64.b64encode(
            hashlib.sha1((key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").encode()).digest()
        ).decode()
        assert expected_accept.encode() in head, "bad Sec-WebSocket-Accept"
        self.buf = bytearray(rest)

    def _read_exact(self, n):
        while len(self.buf) < n:
            chunk = self.sock.recv(65536)
            if not chunk:
                raise EOFError("WS closed")
            self.buf.extend(chunk)
        out = bytes(self.buf[:n])
        del self.buf[:n]
        return out

    def recv_frame(self, timeout=5.0):
        self.sock.settimeout(timeout)
        while True:
            b1, b2 = self._read_exact(2)
            opcode = b1 & 0x0F
            masked = (b2 & 0x80) != 0
            length = b2 & 0x7F
            if length == 126:
                length = struct.unpack("!H", self._read_exact(2))[0]
            elif length == 127:
                length = struct.unpack("!Q", self._read_exact(8))[0]
            mask = self._read_exact(4) if masked else b""
            payload = bytearray(self._read_exact(length))
            if masked:
                for i in range(length):
                    payload[i] ^= mask[i % 4]
            if opcode == 0x9:  # ping -> pong
                self.send_frame(0xA, bytes(payload))
                continue
            return opcode, bytes(payload)

    def send_frame(self, opcode, data: bytes):
        mask = os.urandom(4)
        n = len(data)
        hdr = bytearray([0x80 | opcode])
        if n < 126:
            hdr.append(0x80 | n)
        elif n < 65536:
            hdr.append(0x80 | 126)
            hdr.extend(struct.pack("!H", n))
        else:
            hdr.append(0x80 | 127)
            hdr.extend(struct.pack("!Q", n))
        hdr.extend(mask)
        masked = bytearray(data)
        for i in range(n):
            masked[i] ^= mask[i % 4]
        self.sock.sendall(bytes(hdr) + bytes(masked))

    def send_text(self, s: str):
        self.send_frame(0x1, s.encode())

    def send_binary(self, b: bytes):
        self.send_frame(0x2, b)

    def close(self):
        try:
            self.send_frame(0x8, b"\x03\xe8")
        except Exception:
            pass
        self.sock.close()

ws_path = f"{path_prefix}/ws/pty/{urllib.parse.quote(tmux_id)}?cols=100&rows=30"
ws = WSClient(ws_path)
try:
    # Ping / Pong
    ws.send_text(json.dumps({"type": "ping"}))
    got_pong = False
    deadline = time.monotonic() + 5.0
    while time.monotonic() < deadline:
        op, pl = ws.recv_frame(timeout=3.0)
        if op == 0x1 and json.loads(pl.decode()).get("type") == "pong":
            got_pong = True
            break
    assert got_pong, "did not receive WS pong"

    # Resize
    ws.send_text(json.dumps({"type": "resize", "cols": 120, "rows": 40}))

    # Bidirectional binary I/O (>32 bytes to drive Layer 3 other -> working)
    marker = "E2E_PTY_ECHO_MARKER_1234567890_ABCDEFG"
    ws.send_binary((marker + "\r").encode())

    echoed = b""
    got_working = False
    deadline = time.monotonic() + 6.0
    while time.monotonic() < deadline:
        try:
            op, pl = ws.recv_frame(timeout=0.5)
            if op == 0x2:
                echoed += pl
                if marker.encode() in echoed:
                    break
        except socket.timeout:
            pass
    assert marker.encode() in echoed, f"PTY echo marker missing from output: {echoed!r}"
    print("   PTY WebSocket bidirectional echo + resize OK")

    d = wait_for_state(lambda x: x.get("tmux_session_id") == tmux_id and x.get("state") == "working", "PTY burst working")
    print(f"   PTY stdout burst -> SSE state={d['state']}")

    # Trigger BEL -> waiting_input
    ws.send_binary(b"__BEL__\r")
    got_bell_ws = False
    deadline = time.monotonic() + 5.0
    while time.monotonic() < deadline:
        try:
            op, pl = ws.recv_frame(timeout=0.5)
            if op == 0x1 and json.loads(pl.decode()).get("type") == "bell":
                got_bell_ws = True
                break
        except socket.timeout:
            pass
    assert got_bell_ws, "did not receive WS bell control frame"
    d = wait_for_state(lambda x: x.get("tmux_session_id") == tmux_id and x.get("state") == "waiting_input", "PTY BEL waiting_input")
    print(f"   PTY BEL -> WS bell + SSE state={d['state']}")
finally:
    ws.close()
    sse_stop.set()
PY

# 9. Verify WS close did NOT kill the tmux session
log "8. Verifying WebSocket disconnect did NOT kill tmux session $TEST_TMUX_ID..."
"$TMUX_BIN" has-session -t "$TEST_TMUX_ID" || fail "tmux session $TEST_TMUX_ID was killed on WS disconnect!"

log "ALL E2E CHECKS PASSED!"
