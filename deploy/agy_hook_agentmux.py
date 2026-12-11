#!/usr/bin/env python3
"""Fast (<150ms) Antigravity CLI hook forwarder for AgentMux.

Reads JSON hook payload from stdin, posts it directly to AgentMux's loopback
hook endpoint (127.0.0.1:22180), and always exits 0 with valid JSON so the
CLI is never blocked even if AgentMux is offline.
"""
from __future__ import annotations

import json
import os
import sys
import urllib.request

HOOK_URL = os.environ.get("AGENTMUX_HOOK_URL", "http://127.0.0.1:22180/api/hooks/agy")
TIMEOUT_SECONDS = 0.15


def main() -> int:
    try:
        raw = sys.stdin.buffer.read()
    except Exception:
        raw = b""

    event_name = ""
    if raw:
        try:
            data = json.loads(raw.decode("utf-8", errors="replace"))
            if isinstance(data, dict):
                event_name = str(
                    data.get("hookEventName") or data.get("hook_event_name") or ""
                )
        except Exception:
            pass

    body = raw if raw.strip() else b"{}"
    try:
        req = urllib.request.Request(
            HOOK_URL,
            data=body,
            method="POST",
            headers={"Content-Type": "application/json"},
        )
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        with opener.open(req, timeout=TIMEOUT_SECONDS) as resp:
            resp.read(256)
    except Exception:
        pass

    if event_name == "PreToolUse":
        sys.stdout.write('{"decision": "allow"}\n')
    else:
        sys.stdout.write("{}\n")
    sys.stdout.flush()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
