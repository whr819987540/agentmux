# AgentMux (`agentmux`)

Active-session tree terminal cockpit integrating `tmux`, `AgentsView`, multi-profile AGY/Claude providers, real-time 3-layer agent state notifications (Hooks + `tmux` BEL/OSC + PTY activity), and a Windows Tauri v2 thin client.

## Architecture

- **Go Server (`cmd/agentmux`, `internal/`)**:
  - `internal/config`, `internal/store`: TOML config (`~/.config/agentmux/config.toml`) and SQLite WAL state (`~/.local/share/agentmux/state.db`).
  - `internal/provider`: `AgentProvider` abstraction with multi-profile `AGYProvider` (`agy`, `agy2`–`agy4` via `/proc` fd & cmdline inspection) and `ClaudeProvider`.
  - `internal/tree`: Active projection tree preserving full skeleton ancestor chains from AgentsView, pruning dead historical branches, and syncing `pending_continuations` asynchronously.
  - `internal/archive`: persistent tmux session archive (`session_archive`). Every poll records each session's name, project, cwd, agent / profile / conversation ID, launch command and collapsed state (only new or changed sessions are written; `last_seen_at` of unchanged ones is refreshed every 30 min in one transaction). Sessions lost together with their tmux server (tmux's explicit `no server running`, or a running server that started after them; timeouts and other errors never count) can be restored via `GET /api/session-archive/recoverable` and `POST /api/session-archive/restore` / `dismiss`: AGY / Claude resume with `--resume <cid>` under the recorded profile (the original command, which may carry an initial prompt, is never replayed), shells reopen as a fresh shell in their cwd, and name, project, collapsed state and workspace membership move to the new session. A conversation is resumed at most once: a lost session whose conversation already runs (revived from the tree, or an older lost generation of it) resolves to that session (`already_running` in the result) instead of starting a second agent on the same transcript. Only the agent pane comes back (other windows / panes and scrollback are not saved). Sessions that exited on their own or were killed from the UI are never offered; since tmux stops its server when the last session ends (`exit-empty`), a server that disappears together with its only session counts as that session exiting, unless the host rebooted since it was created. In the web UI a banner and a sidebar entry list them (restore all, restore selected with an optional AGY account override, or dismiss), and Settings has an opt-in "auto-restore at startup" (`auto_restore_sessions`, off by default). Ended records are pruned after 30 days.
  - `internal/state`: 3-layer state machine (`waiting_input` > `done` > `working` > `idle`/`shell`/`other`) with SSE push stream (`GET /api/events`) and 2s background `tmux` poller.
  - `internal/pty`, `internal/server`, `internal/webui`: `creack/pty` `tmux attach-session` WebSocket bridge (`/ws/pty/{tmuxID}`; an optional `created_at=<tmux_created_at>` pins the session generation: if `$N` now belongs to another session the socket closes with `{"type":"closed","reason":"session_ended"}` and close code 1000 / `session_ended`), loopback-guarded `/api/hooks/{agent}`, REST/SSE/WebSocket APIs authenticated by `Authorization: Bearer` (scripts, desktop client) or an HttpOnly browser session cookie (web UI, see [Authentication](#authentication)), and embedded Svelte frontend.
- **Web Frontend (`web/`)**: Svelte 5 + TypeScript + `@xterm/xterm` (`WebGL` + `Fit` + `Unicode11` + `Clipboard`), built with `base: './'` into `internal/webui/dist/`.
- **Windows Thin Client (`desktop/`)**: Cargo workspace (`agentmux-core` pure-Rust logic + `src-tauri` Tauri v2 tray/WebView2/Win32 `FlashWindowEx`/WinRT Toast client) targeting the AgentMux origin (e.g. `https://agentmux.whrpc/`).
- **Deployment (`deploy/`)**: `systemd --user` unit (`KillMode=process`, so tmux outlives agentmux restarts), Caddy snippet serving AgentMux on its own origin (`https://agentmux.whrpc`; legacy `https://av.whrpc/term/*` redirects there), fast `<150ms` AGY hook forwarder, and `verify-e2e.sh`.

## Development & Release Workflow

See [AGENTS.md](AGENTS.md) for the full repository rules. Summary:

1. Start every change in an isolated worktree & branch under `.worktrees/`:
   ```bash
   ./scripts/wt.sh start feat/my-change
   cd .worktrees/feat-my-change
   ```
2. Develop, run local checks, commit, open a PR, and wait for CI:
   ```bash
   ./scripts/wt.sh pr
   ```
3. Squash-merge once CI passes and clean up the worktree:
   ```bash
   ./scripts/wt.sh merge
   ```
4. Cut a release build by pushing a `v*` tag on a green `origin/main` commit (builds Linux `amd64`/`arm64` server binaries with embedded Web UI + Windows Tauri `.exe`/NSIS/MSI installers and publishes a GitHub Release):
   ```bash
   ./scripts/wt.sh tag v0.1.0
   ```

## Build & Test

```bash
# Web frontend
cd web && npm ci && npm run check && npm test && npm run build

# Go backend & server
go test -race ./... && go vet ./...
go build -o ~/.local/bin/agentmux ./cmd/agentmux

# Rust core (Linux & Windows)
cd desktop && cargo test -p agentmux-core
```

## Host Deployment (`whr-pc-ubuntu`)

1. Initialize token and install `systemd --user` unit:
   ```bash
   ~/.local/bin/agentmux --init-token
   cp deploy/agentmux.service ~/.config/systemd/user/agentmux.service
   systemctl --user daemon-reload && systemctl --user enable --now agentmux.service
   ```
   The unit sets `KillMode=process`: a tmux server that agentmux forked lives in the service's cgroup and must survive agentmux restarts (self-update, crash restart, `systemctl --user restart`). Self-update only replaces the binary, never the installed unit, so existing installs must add it once, e.g. `systemctl --user edit agentmux.service` with `[Service]` / `KillMode=process` (or re-copy the unit), then `systemctl --user daemon-reload`.

   **Self-update safety.** Under systemd, agentmux reads its unit's `KillMode` and `Restart` (`systemctl --user show`) at startup and before every update. Self-update is offered only with `KillMode=process` (or `none`) and a `Restart=` that starts it again: `always` / `on-success` (it exits 0), or `on-failure` / `RestartForceExitStatus=75` (it exits 75). Otherwise the update dialog and `/api/update/status` say "self-update disabled" with the drop-in command that fixes the unit, and the startup log warns once. After fixing the unit and `systemctl --user daemon-reload`, the next update check sees it (results are cached for 30 s); no agentmux restart is needed.

   **Rollback.** Each self-update keeps the replaced binary as `~/.local/bin/agentmux.prev`. If the new version misbehaves (or crash-loops), run `~/.local/bin/agentmux --rollback` (it swaps `agentmux` and `agentmux.prev`; run it again to roll forward), then `systemctl --user restart agentmux.service`. A crash-looping service picks the restored binary up on its next automatic restart. Without the new binary working at all, `mv ~/.local/bin/agentmux.prev ~/.local/bin/agentmux` does the same.

   **Diagnostics.** `GET /api/diagnostics` (authenticated, e.g. `curl -H "Authorization: Bearer $TOKEN" http://127.0.0.1:22180/api/diagnostics`) reports tmux (binary, socket, version, reachable, poller state), AgentsView (URL, whether a token is configured, reachable, token accepted), per provider the last hook received and how many live sessions have hooks, the systemd unit settings, self-update / rollback availability, uptime, listen address and data directory. It never includes the auth token, the session-cookie key or the AgentsView token. Poller and AgentsView failures are also logged (first failure at once, then at most every 5 min, and the recovery), and `GET /api/tree` carries `agentsview_ok` / `agentsview_error` so the web UI can say "AgentsView unavailable" instead of showing a silently flat tree.
2. Serve AgentMux on its **own origin**, never under a path of the AgentsView origin (AgentsView renders untrusted transcripts; a same-origin XSS could read the AgentMux token and open `/ws/pty/*` as a shell). Merge `deploy/caddy-av-whrpc.snippet` into `~/.agentsview/caddy/Caddyfile` (`https://agentmux.whrpc` → `127.0.0.1:22180`; legacy `https://av.whrpc/term/*` redirects there), create the DNS record for the new name, validate with `caddy validate`, and reload `agentsview-caddy.service`. Then point the desktop client at the new URL. When migrating from the old `/term/` layout, rotate the token (the old one stays readable in the AgentsView origin's `localStorage`): remove `auth_token` from `~/.config/agentmux/config.toml`, run `~/.local/bin/agentmux --init-token`, restart the service, and re-enter the token in the clients (rotation also revokes every browser session cookie). The PTY WebSocket only accepts browser handshakes from AgentMux's own origin (plus loopback dev proxies); list extra origins in `ws_allowed_origins = ["https://..."]` (or `AGENTMUX_WS_ALLOWED_ORIGINS`) only if really needed.
3. Install `~/.gemini/antigravity-cli/hooks/agy_hook_agentmux.py` (`0755`), merge `"agentmux"` into `~/.gemini/antigravity-cli/hooks/hooks.json` and `~/.gemini/config/hooks.json`, then run `~/.local/bin/agy-sync-config --all`.
4. Run live E2E verification (`AM_BASE` defaults to `https://agentmux.whrpc`; use `AM_BASE=https://av.whrpc/term` for the legacy layout):
   ```bash
   ./deploy/verify-e2e.sh
   ```

## Authentication

- **Scripts and the desktop client's own notification stream** send `Authorization: Bearer <auth_token>` on every request, including `GET /api/events` and the `/ws/pty/{tmuxID}` handshake. `?token=` is still accepted on `GET /api/events`, `/ws/pty/*` and `/api/auth/check` for older clients, but is deprecated: URLs end up in proxy logs, so prefer the header.
- **The web UI never keeps the token.** The token entered on the login screen (or passed once as `?token=` in the page URL, or handed over by the desktop client) is exchanged at `POST /api/auth/session` for an `HttpOnly`, `SameSite=Strict` session cookie (`Secure` behind HTTPS, 30-day sliding expiry). Fetches, the SSE stream and the PTY WebSocket then authenticate with that cookie, so no token sits in `localStorage` or in a URL. Cookie-authenticated requests must come from AgentMux's own origin (`Sec-Fetch-Site: same-origin`, or a matching `Origin` on older browsers). Any cookie-authenticated request renews a cookie older than a day, so a window left open for weeks stays signed in.
- **Logging out**: "Log out" in Settings calls `DELETE /api/auth/session`, which revokes that cookie's session on the server (copies of the cookie stop working too, also after a restart) and closes the SSE stream and terminal WebSockets it has open, e.g. in another tab. `DELETE /api/auth/sessions` (authenticated; for a cookie caller from AgentMux's own page) signs out **every** browser and desktop window: it increments a session epoch stored in `state.db`, so every cookie issued so far is invalid, and closes all their connections. Example: `curl -X DELETE -H "Authorization: Bearer $TOKEN" http://127.0.0.1:22180/api/auth/sessions`. Bearer clients are not affected and the token is unchanged; a desktop window signs in again by itself through its token hand-over. Rotating `auth_token` also revokes every session.
- **Desktop client**: its WebView init script exposes the configured token to the configured origin only, through a one-shot `window.__agentmuxTakeDesktopToken()` that the web UI calls once to sign in. Desktop builds up to v0.5.3 still seed `localStorage['agentmux_token']`; the web UI exchanges such a leftover for the cookie and deletes it.
