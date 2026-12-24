#!/usr/bin/env python3
"""Fast (<150 ms) hook forwarder for AgentMux (Claude Code, Antigravity CLI and Codex).

Reads the agent's JSON hook payload from stdin and posts it to AgentMux's
loopback hook endpoint, POST /api/hooks/<agent>. It never blocks or fails the
agent: it always exits 0, with the stdout each agent expects.

    agentmux_hook.py --agent claude      # Claude Code settings.json hooks
    agentmux_hook.py --agent agy         # Antigravity CLI hooks.json
    agentmux_hook.py --agent codex       # Codex CLI hooks.json

Options / environment (the first one set wins):
  --agent claude|agy|codex
                       AGENTMUX_HOOK_AGENT; else from the file name
                       (agy_hook_agentmux.py -> agy, codex* -> codex), else agy.
  --url URL            AGENTMUX_HOOK_URL: a full hook URL (…/api/hooks/<agent>)
                       or a base URL (http://127.0.0.1:22180); else
                       http://<listen_addr>/api/hooks/<agent> with listen_addr
                       read from AGENTMUX_LISTEN_ADDR or the AgentMux config
                       (AGENTMUX_CONFIG, default ~/.config/agentmux/config.toml),
                       else 127.0.0.1:22180.
  --timeout SECONDS    AGENTMUX_HOOK_TIMEOUT (default 0.15).
  --log PATH           AGENTMUX_HOOK_LOG; default
                       $XDG_STATE_HOME/agentmux/hook-forward.log
                       (~/.local/state/agentmux/hook-forward.log).

The tmux pane ($TMUX_PANE) is sent as X-Tmux-Pane so AgentMux can bind the
event to its session, except when Codex's shared daemon runs the hook: its
environment names the pane that happened to start the daemon. A failed post
appends one line (time, agent, event, error; never the payload) to the log,
which is capped at 256 KiB.
"""
from __future__ import annotations

# Agents run this script for every event, often more than once per second, and most of
# its cost is importing modules: urllib.request alone takes twice as long as starting
# Python. Import nothing else here; json and urllib are imported where they are needed.
import os
import socket
import sys
import time

DEFAULT_LISTEN = "127.0.0.1:22180"
DEFAULT_TIMEOUT = 0.15
LOG_MAX_BYTES = 256 * 1024
AGENTS = ("claude", "agy", "codex")
PROC = "/proc"


def parse_args(argv: list[str]) -> dict:
    opts: dict = {}
    i = 0
    while i < len(argv):
        arg = argv[i]
        key, val = arg, None
        if arg.startswith("--") and "=" in arg:
            key, val = arg.split("=", 1)
        if key in ("--agent", "--url", "--timeout", "--log"):
            if val is None:
                i += 1
                val = argv[i] if i < len(argv) else ""
            opts[key[2:]] = val
        i += 1
    return opts


def resolve_agent(opts: dict) -> str:
    agent = (opts.get("agent") or os.environ.get("AGENTMUX_HOOK_AGENT") or "").strip().lower()
    if not agent:
        name = os.path.basename(sys.argv[0]).lower()
        if name.startswith("claude"):
            agent = "claude"
        elif name.startswith("codex"):
            agent = "codex"
        else:
            agent = "agy"
    if agent == "antigravity":
        agent = "agy"
    if agent == "codex-cli":
        agent = "codex"
    return agent if agent in AGENTS else "agy"


def config_path() -> str:
    path = os.environ.get("AGENTMUX_CONFIG", "").strip()
    if not path:
        path = os.path.join(os.path.expanduser("~"), ".config", "agentmux", "config.toml")
    return os.path.expanduser(path)


def parse_listen_addr(config: str) -> str:
    """The value of listen_addr, a TOML basic ("...") or literal ('...') string."""
    for line in config.split("\n"):
        key, eq, value = line.partition("=")
        if not eq or key.strip() != "listen_addr":
            continue
        value = value.strip()
        quote = value[:1]
        if quote not in ('"', "'"):
            continue
        addr, closed, rest = value[1:].partition(quote)
        rest = rest.strip()
        if closed and (not rest or rest.startswith("#")):
            return addr.strip()
    return ""


def listen_addr() -> str:
    addr = os.environ.get("AGENTMUX_LISTEN_ADDR", "").strip()
    if not addr:
        try:
            with open(config_path(), "r", encoding="utf-8", errors="replace") as f:
                # Only listen_addr is read; the file also holds the auth token.
                addr = parse_listen_addr(f.read(64 * 1024))
        except OSError:
            pass
    addr = addr or DEFAULT_LISTEN
    host, sep, port = addr.rpartition(":")
    if not sep:
        host, port = addr, "22180"
    # Hooks are accepted from loopback only: a wildcard listener is reached on 127.0.0.1.
    if host in ("", "0.0.0.0", "[::]", "::"):
        host = "127.0.0.1"
    return f"{host}:{port}"


def resolve_url(opts: dict, agent: str) -> str:
    url = (opts.get("url") or os.environ.get("AGENTMUX_HOOK_URL") or "").strip()
    if not url:
        return f"http://{listen_addr()}/api/hooks/{agent}"
    if "/api/hooks/" in url:
        return url
    return url.rstrip("/") + f"/api/hooks/{agent}"


def resolve_timeout(opts: dict) -> float:
    raw = opts.get("timeout") or os.environ.get("AGENTMUX_HOOK_TIMEOUT") or ""
    try:
        val = float(raw)
        if 0 < val <= 10:
            return val
    except ValueError:
        pass
    return DEFAULT_TIMEOUT


def log_path(opts: dict) -> str:
    path = opts.get("log") or os.environ.get("AGENTMUX_HOOK_LOG") or ""
    if not path:
        state = os.environ.get("XDG_STATE_HOME") or os.path.join(os.path.expanduser("~"), ".local", "state")
        path = os.path.join(state, "agentmux", "hook-forward.log")
    return os.path.expanduser(path)


def log_failure(path: str, agent: str, event: str, url: str, err: BaseException) -> None:
    try:
        os.makedirs(os.path.dirname(path), mode=0o700, exist_ok=True)
        try:
            if os.path.getsize(path) > LOG_MAX_BYTES:
                os.replace(path, path + ".1")
        except OSError:
            pass
        reason = f"{type(err).__name__}: {err}".replace("\n", " ")[:300]
        stamp = time.strftime("%Y-%m-%dT%H:%M:%S%z")
        with open(path, "a", encoding="utf-8") as f:
            f.write(f"{stamp} agent={agent} event={event or '?'} url={url} error={reason}\n")
    except Exception:
        pass


def event_name(raw: bytes) -> str:
    if not raw:
        return ""
    import json

    try:
        data = json.loads(raw.decode("utf-8", errors="replace"))
    except Exception:
        return ""
    if not isinstance(data, dict):
        return ""
    return str(data.get("hookEventName") or data.get("hook_event_name") or "")


def run_by_codex_daemon() -> bool:
    """Whether an ancestor is the app-server shared by all Codex TUIs.

    An app-server that a TUI runs for itself is fine: it inherits that TUI's pane.
    Unreadable process information counts as "no".
    """
    pid = os.getppid()
    app_server = False
    try:
        for _ in range(64):
            if pid <= 1:
                return app_server
            with open(f"{PROC}/{pid}/cmdline", "rb") as f:
                args = f.read(64 * 1024).split(b"\0")
            with open(f"{PROC}/{pid}/stat", "rb") as f:
                ppid = int(f.read(4096).rpartition(b")")[2].split()[1])
            if b"--" in args:
                args = args[: args.index(b"--")]
            if b"app-server" in args[1:]:
                if b"--managed-daemon" in args:
                    return True
                app_server = app_server or any(b"codex" in os.path.basename(a) for a in args[:2])
            elif app_server and os.path.basename(args[0]) == b"codex":
                return False
            pid = ppid
    except (OSError, ValueError, IndexError):
        pass
    return False


def is_pane_id(pane: str) -> bool:
    return pane.startswith("%") and pane.isascii() and pane[1:].isdigit()


def split_http_url(url: str) -> tuple[str, int, str, str] | None:
    """(host, port, Host header, path) of a plain http:// URL, or None for any other."""
    if not url.startswith("http://") or not (url.isascii() and url.isprintable()) or " " in url:
        return None
    netloc, _, path = url[len("http://"):].partition("/")
    if any(c in netloc for c in "@%?#") or "#" in path:
        return None
    host, port = netloc, ""
    if netloc.startswith("["):
        host, _, rest = netloc[1:].partition("]")
        if rest and not rest.startswith(":"):
            return None
        port = rest[1:]
    elif ":" in netloc:
        host, _, port = netloc.partition(":")
    if not host or (port and not port.isdigit()):
        return None
    return host, int(port or 80), netloc, "/" + path


def post(url: str, agent: str, body: bytes, timeout: float) -> None:
    headers = {"Content-Type": "application/json"}
    pane = os.environ.get("TMUX_PANE", "").strip()
    if is_pane_id(pane) and not (agent == "codex" and run_by_codex_daemon()):
        headers["X-Tmux-Pane"] = pane
    target = split_http_url(url)
    if target is None:
        post_with_urllib(url, headers, body, timeout)
        return
    host, port, netloc, path = target
    head = f"POST {path} HTTP/1.1\r\nHost: {netloc}\r\nContent-Length: {len(body)}\r\nConnection: close\r\n"
    head += "".join(f"{k}: {v}\r\n" for k, v in headers.items()) + "\r\n"
    reply = b""
    with socket.create_connection((host, port), timeout) as sock:
        # One write: a separate small body would wait for the ACK of the headers.
        sock.sendall(head.encode("ascii") + body)
        while b"\r\n" not in reply and len(reply) < 4096:
            chunk = sock.recv(4096)
            if not chunk:
                break
            reply += chunk
    status = reply.partition(b"\r\n")[0].decode("latin-1").split(" ", 2)
    if len(status) < 2 or not status[0].startswith("HTTP/"):
        raise OSError("no HTTP response")
    if not status[1].startswith("2"):
        raise OSError("HTTP " + " ".join(status[1:]))


def post_with_urllib(url: str, headers: dict, body: bytes, timeout: float) -> None:
    """https:// and other URLs post() does not handle itself."""
    import urllib.request

    req = urllib.request.Request(url, data=body, method="POST", headers=headers)
    # Never through a proxy: AgentMux accepts hooks from loopback only.
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    with opener.open(req, timeout=timeout) as resp:
        resp.read(256)


def main(argv: list[str]) -> int:
    opts = parse_args(argv)
    agent = resolve_agent(opts)
    try:
        raw = sys.stdin.buffer.read()
    except Exception:
        raw = b""
    url = resolve_url(opts, agent)
    body = raw if raw.strip() else b"{}"
    try:
        post(url, agent, body, resolve_timeout(opts))
    except Exception as err:  # noqa: BLE001 - the agent must never see a failure
        log_failure(log_path(opts), agent, event_name(raw), url, err)

    if agent == "agy":
        # Antigravity expects JSON on stdout; PreToolUse needs a decision.
        pre_tool_use = b"PreToolUse" in raw and event_name(raw) == "PreToolUse"
        sys.stdout.write('{"decision": "allow"}\n' if pre_tool_use else "{}\n")
        sys.stdout.flush()
    # Claude Code and Codex: print nothing. SessionStart / UserPromptSubmit stdout
    # would be injected as prompt context, PreToolUse / PermissionRequest stdout
    # can alter permission decisions, and Codex Interrupt rejects non-JSON stdout.
    return 0


if __name__ == "__main__":
    try:
        raise SystemExit(main(sys.argv[1:]))
    except SystemExit:
        raise
    except Exception:
        raise SystemExit(0)
