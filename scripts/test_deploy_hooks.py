"""Tests for deploy/agentmux_hook.py and deploy/verify-e2e.sh (R3-M-21, R3-L-17).

Everything runs against a local HTTP server on an ephemeral port, a temporary
HOME and fake tools; nothing touches a live AgentMux, tmux or systemd.
"""
from __future__ import annotations

import http.server
import importlib.util
import json
import os
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent
FORWARDER = REPO / "deploy" / "agentmux_hook.py"
AGY_LINK = REPO / "deploy" / "agy_hook_agentmux.py"
VERIFY = REPO / "deploy" / "verify-e2e.sh"
BASH = shutil.which("bash") or "/bin/bash"


class _Recorder(http.server.BaseHTTPRequestHandler):
    received: list = []
    status = 200

    def do_POST(self):  # noqa: N802
        length = int(self.headers.get("Content-Length") or 0)
        body = self.rfile.read(length)
        type(self).received.append((self.path, dict(self.headers), body))
        self.send_response(type(self).status)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(b'{"ok":true}')

    def log_message(self, *args):
        pass


class ForwarderTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), _Recorder)
        cls.port = cls.server.server_address[1]
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()

    def setUp(self):
        _Recorder.received = []
        _Recorder.status = 200
        self.tmp = tempfile.TemporaryDirectory()
        self.home = Path(self.tmp.name)

    def tearDown(self):
        self.tmp.cleanup()

    def env(self, **extra):
        env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "HOME": str(self.home), "TMUX_PANE": "%42"}
        env.update(extra)
        return env

    def run_hook(self, script, args, payload, **env):
        start = time.monotonic()
        res = subprocess.run(
            [sys.executable, "-I", str(script), *args],
            input=json.dumps(payload).encode(),
            capture_output=True,
            env=self.env(**env),
            timeout=10,
        )
        return res, time.monotonic() - start

    def test_claude_posts_with_pane_and_prints_nothing(self):
        res, _ = self.run_hook(FORWARDER, ["--agent", "claude"], {"hook_event_name": "UserPromptSubmit", "session_id": "s1", "prompt": "secret prompt"},
                               AGENTMUX_HOOK_URL=f"http://127.0.0.1:{self.port}")
        self.assertEqual(res.returncode, 0)
        self.assertEqual(res.stdout, b"", "Claude Code would add the output to the conversation")
        self.assertEqual(len(_Recorder.received), 1)
        path, headers, body = _Recorder.received[0]
        self.assertEqual(path, "/api/hooks/claude")
        self.assertEqual(headers.get("X-Tmux-Pane"), "%42")
        self.assertEqual(headers.get("Content-Type"), "application/json")
        self.assertEqual(json.loads(body)["session_id"], "s1")

    def test_codex_posts_with_pane_and_prints_nothing(self):
        res, _ = self.run_hook(FORWARDER, ["--agent", "codex"], {"hook_event_name": "Interrupt", "session_id": "019d0000-0000-7000-8000-000000000001"},
                               AGENTMUX_HOOK_URL=f"http://127.0.0.1:{self.port}")
        self.assertEqual(res.returncode, 0)
        self.assertEqual(res.stdout, b"", "Codex must receive empty stdout (Interrupt rejects non-JSON, SessionStart injects stdout)")
        self.assertEqual(len(_Recorder.received), 1)
        path, headers, body = _Recorder.received[0]
        self.assertEqual(path, "/api/hooks/codex")
        self.assertEqual(headers.get("X-Tmux-Pane"), "%42")
        self.assertEqual(headers.get("Content-Type"), "application/json")
        self.assertEqual(json.loads(body)["hook_event_name"], "Interrupt")

    def test_agy_outputs_and_listen_addr_from_config(self):
        cfg = self.home / "agentmux.toml"
        cfg.write_text(f'# comment\nauth_token = "never-read"\nlisten_addr = "0.0.0.0:{self.port}"\n', encoding="utf-8")
        res, _ = self.run_hook(AGY_LINK, [], {"hookEventName": "PreToolUse", "conversationId": "c1"}, AGENTMUX_CONFIG=str(cfg))
        self.assertEqual(json.loads(res.stdout), {"decision": "allow"})
        res, _ = self.run_hook(AGY_LINK, [], {"hookEventName": "Stop", "conversationId": "c1"}, AGENTMUX_CONFIG=str(cfg))
        self.assertEqual(json.loads(res.stdout), {})
        self.assertEqual([r[0] for r in _Recorder.received], ["/api/hooks/agy", "/api/hooks/agy"])

    def test_listen_addr_from_a_toml_literal_string(self):
        cfg = self.home / "agentmux.toml"
        cfg.write_text(f"listen_addr = '127.0.0.1:{self.port}'  # comment\n", encoding="utf-8")
        for script, agent in ((FORWARDER, "claude"), (AGY_LINK, "agy")):
            _Recorder.received = []
            self.run_hook(script, ["--agent", agent], {"hook_event_name": "Stop"}, AGENTMUX_CONFIG=str(cfg))
            self.assertEqual([r[0] for r in _Recorder.received], [f"/api/hooks/{agent}"])

    def run_hook_under(self, chain, agent="codex"):
        """Runs the forwarder below nested fake processes with the given argvs (outermost
        first), through a shell as the agents do, and returns the pane it sent."""
        _Recorder.received = []
        spawn = (
            "import json, os, subprocess, sys\n"
            "chain = json.loads(os.environ['CHAIN'])\n"
            "if not chain: sys.exit(subprocess.call(['/bin/sh', '-c', os.environ['HOOK'] + '; true']))\n"
            "argv = chain.pop(0)\n"
            "env = dict(os.environ, CHAIN=json.dumps(chain))\n"
            "sys.exit(subprocess.call([argv[0], '-c', os.environ['SPAWN'], *argv[1:]], executable=os.environ['PYTHON'], env=env))\n"
        )
        hook = f"'{sys.executable}' -I '{FORWARDER}' --agent {agent} --url http://127.0.0.1:{self.port}"
        res = subprocess.run([sys.executable, "-c", spawn], input=b'{"hook_event_name":"Stop"}', capture_output=True, timeout=30,
                             env=self.env(CHAIN=json.dumps(chain), SPAWN=spawn, HOOK=hook, PYTHON=sys.executable))
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertEqual(len(_Recorder.received), 1)
        return _Recorder.received[0][1].get("X-Tmux-Pane")

    @unittest.skipUnless(os.path.exists("/proc/self/stat"), "needs /proc")
    def test_codex_daemon_does_not_send_its_own_pane(self):
        """R4-state-01: the daemon's TMUX_PANE is the pane that started it."""
        codex = "/nonexistent/bin/codex"  # a path: Python would look a bare name up in PATH
        daemon = [codex, "app-server", "--managed-daemon"]
        self.assertIsNone(self.run_hook_under([daemon]))
        # The TUI that started the daemon may still be its parent.
        self.assertIsNone(self.run_hook_under([[codex], daemon]))
        # An app-server nobody's TUI owns (an editor started from a pane).
        self.assertIsNone(self.run_hook_under([[codex, "app-server"]]))
        # A TUI running its hooks itself, or through its own app-server.
        self.assertEqual(self.run_hook_under([[codex]]), "%42")
        self.assertEqual(self.run_hook_under([[codex], [codex, "app-server"]]), "%42")
        self.assertEqual(self.run_hook_under([[codex, "--", "app-server"]]), "%42")
        # Only Codex has such a daemon.
        self.assertEqual(self.run_hook_under([daemon], agent="claude"), "%42")

    def test_codex_keeps_the_pane_when_proc_is_unreadable(self):
        code = (
            "import importlib.util, sys\n"
            f"spec = importlib.util.spec_from_file_location('hook', {str(FORWARDER)!r})\n"
            "hook = importlib.util.module_from_spec(spec); sys.dont_write_bytecode = True; spec.loader.exec_module(hook)\n"
            "hook.PROC = '/nonexistent'\n"
            "print(hook.run_by_codex_daemon())\n"
        )
        res = subprocess.run([sys.executable, "-c", code], capture_output=True, text=True, timeout=10)
        self.assertEqual(res.stdout.strip(), "False", res.stderr)

    def test_url_flag_and_invalid_pane(self):
        res, _ = self.run_hook(FORWARDER, ["--agent=claude", f"--url=http://127.0.0.1:{self.port}/api/hooks/claude"], {"hook_event_name": "Stop"},
                               TMUX_PANE="not-a-pane")
        self.assertEqual(res.returncode, 0)
        path, headers, _ = _Recorder.received[0]
        self.assertEqual(path, "/api/hooks/claude")
        self.assertNotIn("X-Tmux-Pane", headers)

    def load_hook(self):
        spec = importlib.util.spec_from_file_location("agentmux_hook_under_test", FORWARDER)
        hook = importlib.util.module_from_spec(spec)
        write_bytecode, sys.dont_write_bytecode = sys.dont_write_bytecode, True
        try:
            spec.loader.exec_module(hook)
        finally:
            sys.dont_write_bytecode = write_bytecode
        return hook

    def test_a_delivered_event_imports_no_heavy_modules(self):
        """The script runs for every event of every agent: importing urllib.request alone
        costs twice as much CPU as starting Python."""
        for agent in ("claude", "agy", "codex"):
            _Recorder.received = []
            res = subprocess.run(
                [sys.executable, "-I", "-X", "importtime", str(FORWARDER), "--agent", agent, "--url", f"http://127.0.0.1:{self.port}"],
                input=b'{"hook_event_name":"PostToolUse"}', capture_output=True, env=self.env(), timeout=10)
            self.assertEqual(len(_Recorder.received), 1, res.stderr)
            imported = {line.rpartition("|")[2].strip() for line in res.stderr.decode().splitlines() if line.startswith("import time:")}
            self.assertIn("socket", imported)
            self.assertEqual(imported & {"json", "http.client", "urllib.request", "ssl", "email"}, set(), agent)

    def test_large_payload_arrives_whole(self):
        payload = {"hook_event_name": "PostToolUse", "tool_response": "\u4e2d" * (2 << 20)}
        res, _ = self.run_hook(FORWARDER, ["--agent", "claude", "--url", f"http://127.0.0.1:{self.port}", "--timeout", "8"], payload)
        self.assertEqual(res.returncode, 0)
        self.assertEqual(json.loads(_Recorder.received[0][2]), payload)

    def test_rejected_event_is_logged(self):
        _Recorder.status = 415
        log = self.home / "hook.log"
        res, _ = self.run_hook(FORWARDER, ["--agent", "agy", "--url", f"http://127.0.0.1:{self.port}"],
                               {"hookEventName": "PreToolUse"}, AGENTMUX_HOOK_LOG=str(log))
        self.assertEqual(json.loads(res.stdout), {"decision": "allow"})
        self.assertRegex(log.read_text(encoding="utf-8"), r"agent=agy event=PreToolUse .*error=OSError: HTTP 415 ")

    def test_other_urls_still_go_through_urllib(self):
        res, _ = self.run_hook(FORWARDER, ["--agent", "claude", "--url", f"HTTP://127.0.0.1:{self.port}/api/hooks/claude"], {"hook_event_name": "Stop"},
                               HTTP_PROXY="http://127.0.0.1:9", http_proxy="http://127.0.0.1:9")
        self.assertEqual(res.returncode, 0)
        self.assertEqual([r[0] for r in _Recorder.received], ["/api/hooks/claude"])
        self.assertEqual(_Recorder.received[0][1].get("X-Tmux-Pane"), "%42")

    def test_split_http_url(self):
        split = self.load_hook().split_http_url
        self.assertEqual(split("http://127.0.0.1:22180/api/hooks/agy"), ("127.0.0.1", 22180, "127.0.0.1:22180", "/api/hooks/agy"))
        self.assertEqual(split("http://localhost/term/api/hooks/agy?x=1"), ("localhost", 80, "localhost", "/term/api/hooks/agy?x=1"))
        self.assertEqual(split("http://[::1]:22180/a"), ("::1", 22180, "[::1]:22180", "/a"))
        self.assertEqual(split("http://[::1]"), ("::1", 80, "[::1]", "/"))
        for other in ("https://127.0.0.1/a", "127.0.0.1:22180/a", "http:///a", "http://u@h/a", "http://h:x/a", "http://[::1]x/a", "http://::1/a",
                      "http://h/a b", "http://h/a\r\nX: y", "http://h/\u4e2d", "http://h/a#b", "http://h?x/a"):
            self.assertIsNone(split(other), other)

    def test_parse_listen_addr(self):
        parse = self.load_hook().parse_listen_addr
        for config, want in (
            ('listen_addr = "127.0.0.1:1"', "127.0.0.1:1"),
            ("  listen_addr='127.0.0.1:2'\t# \"x\"\r\n", "127.0.0.1:2"),
            ('listen_addr = "a:1#b" # c', "a:1#b"),
            ('# listen_addr = "x"\nlisten_addr2 = "y"\nx = "listen_addr = 1"\nlisten_addr = "z:3"\nlisten_addr = "late"', "z:3"),
            ('listen_addr = "open', ""),
            ('listen_addr = "a" b', ""),
            ("listen_addr = 5", ""),
            ("listen_addr =", ""),
            ("", ""),
        ):
            self.assertEqual(parse(config), want, config)

    def test_failure_is_logged_without_payload_and_never_blocks(self):
        log = self.home / "state" / "hook.log"
        res, elapsed = self.run_hook(FORWARDER, ["--agent", "claude", "--url", "http://127.0.0.1:9/api/hooks/claude"],
                                     {"hook_event_name": "Stop", "prompt": "top secret text"}, AGENTMUX_HOOK_LOG=str(log))
        self.assertEqual(res.returncode, 0)
        self.assertEqual(res.stdout, b"")
        self.assertLess(elapsed, 5)
        line = log.read_text(encoding="utf-8")
        self.assertIn("agent=claude event=Stop", line)
        self.assertIn("error=", line)
        self.assertNotIn("top secret text", line)

    def test_default_log_location_and_cap(self):
        state = self.home / ".local" / "state" / "agentmux"
        state.mkdir(parents=True)
        log = state / "hook-forward.log"
        log.write_bytes(b"x" * (300 * 1024))
        self.run_hook(FORWARDER, ["--agent", "agy", "--url", "http://127.0.0.1:9"], {"hookEventName": "Stop"})
        self.assertTrue((state / "hook-forward.log.1").exists(), "an oversized log is rotated")
        self.assertIn("agent=agy event=Stop", log.read_text(encoding="utf-8"))

    def test_garbage_input_still_exits_zero(self):
        res = subprocess.run([sys.executable, "-I", str(FORWARDER), "--agent", "agy", "--url", "http://127.0.0.1:9"],
                             input=b"\xff not json", capture_output=True, env=self.env(AGENTMUX_HOOK_LOG=os.devnull), timeout=10)
        self.assertEqual(res.returncode, 0)
        self.assertEqual(json.loads(res.stdout), {})


class VerifyE2EScriptTest(unittest.TestCase):
    def test_help(self):
        res = subprocess.run([BASH, str(VERIFY), "--help"], capture_output=True, text=True, timeout=10)
        self.assertEqual(res.returncode, 0)
        for name in ("AGENTMUX_CONFIG", "TMUX_BIN", "CADDY_BIN", "AGY_HOOKS_JSON", "AM_BASE", "--preflight"):
            self.assertIn(name, res.stdout)

    def test_preflight_falls_back_to_path_and_reports_missing_tools(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp) / "home"
            home.mkdir()
            bindir = Path(tmp) / "bin"
            bindir.mkdir()
            for tool in ("tmux", "caddy", "curl", "ss", "systemctl"):
                p = bindir / tool
                p.write_text("#!/bin/sh\nexit 0\n")
                p.chmod(0o755)
            (bindir / "python3").symlink_to(sys.executable)
            env = {"HOME": str(home), "PATH": f"{bindir}:/usr/bin:/bin"}
            res = subprocess.run([BASH, str(VERIFY), "--preflight"], capture_output=True, text=True, env=env, timeout=20)
            self.assertEqual(res.returncode, 0, res.stderr)
            self.assertIn(f"tmux:      {bindir}/tmux", res.stdout)
            self.assertIn("preflight OK", res.stdout)

            (bindir / "caddy").unlink()
            env["PATH"] = str(bindir)
            res = subprocess.run([BASH, str(VERIFY), "--preflight"], capture_output=True, text=True, env=env, timeout=20)
            self.assertEqual(res.returncode, 1)
            self.assertIn("required tool 'caddy' not found", res.stderr)

            env["PATH"] = f"{bindir}:/usr/bin:/bin"
            env["TMUX_BIN"] = str(Path(tmp) / "no-such-tmux")
            res = subprocess.run([BASH, str(VERIFY), "--preflight"], capture_output=True, text=True, env=env, timeout=20)
            self.assertEqual(res.returncode, 1)
            self.assertIn("is not executable", res.stderr)


if __name__ == "__main__":
    unittest.main()
