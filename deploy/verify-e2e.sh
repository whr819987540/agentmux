#!/usr/bin/env bash
# End-to-end live verification for AgentMux deployment on whr-pc-ubuntu.
# Redacts all auth tokens from output and cleans up any temporary tmux sessions.
set -euo pipefail

CONFIG_FILE="${AGENTMUX_CONFIG:-$HOME/.config/agentmux/config.toml}"
CADDYFILE="${CADDYFILE:-$HOME/.agentsview/caddy/Caddyfile}"
CADDY_BIN="${CADDY_BIN:-$HOME/.local/bin/caddy}"
TMUX_BIN="${TMUX_BIN:-$HOME/.local/bin/tmux}"
HOOK_SCRIPT="${HOOK_SCRIPT:-$HOME/.gemini/antigravity-cli/hooks/agy_hook_agentmux.py}"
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

cleanup() {
  if [[ -n "$TEST_TMUX_ID" ]]; then
    "$TMUX_BIN" kill-session -t "$TEST_TMUX_ID" 2>/dev/null || true
  fi
  "$TMUX_BIN" kill-session -t "$TEST_SESSION_NAME" 2>/dev/null || true
}
trap cleanup EXIT

log() { printf '[verify-e2e] %s\n' "$*"; }
fail() { printf '[verify-e2e] FAIL: %s\n' "$*" >&2; exit 1; }

# 1. systemd --user service & port 22180
log "1. Checking agentmux.service and 127.0.0.1:22180..."
[[ "$(systemctl --user is-active agentmux.service)" == "active" ]] || fail "agentmux.service is not active"
ss -tlnp | grep -Eq '127\.0\.0\.1:22180\b' || fail "port 127.0.0.1:22180 is not listening"

# 2. Caddy validation
log "2. Validating Caddyfile..."
"$CADDY_BIN" validate --adapter caddyfile --config "$CADDYFILE" >/dev/null

# 3. Extract AgentMux auth_token cleanly (never print it)
if [[ ! -f "$CONFIG_FILE" ]]; then
  fail "missing config file: $CONFIG_FILE"
fi
AGENTMUX_TOKEN="$(python3 -c '
import tomllib, sys
with open(sys.argv[1], "rb") as f:
    data = tomllib.load(f)
tok = str(data.get("auth_token", "")).strip()
if not tok:
    sys.exit(1)
print(tok)
' "$CONFIG_FILE")" || fail "auth_token empty in $CONFIG_FILE"
export AGENTMUX_TOKEN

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
pretool_out="$(printf '{"hookEventName":"PreToolUse","conversationId":"00000000-0000-0000-0000-000000000099","toolCall":{"name":"read_file","args":{}}}' | AGENTMUX_HOOK_URL="http://127.0.0.1:59999/api/hooks/agy" python3 "$HOOK_SCRIPT")"
python3 -c 'import json,sys; d=json.loads(sys.argv[1]); assert d.get("decision")=="allow"' "$pretool_out" \
  || fail "PreToolUse hook output invalid: $pretool_out"

stop_out="$(printf '{"hookEventName":"Stop","conversationId":"00000000-0000-0000-0000-000000000099"}' | AGENTMUX_HOOK_URL="http://127.0.0.1:59999/api/hooks/agy" python3 "$HOOK_SCRIPT")"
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
