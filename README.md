# AgentMux (`agentmux`)

Active-session tree terminal cockpit integrating `tmux`, `AgentsView`, multi-profile AGY/Claude providers, real-time 3-layer agent state notifications (Hooks + `tmux` BEL/OSC + PTY activity), and a Windows Tauri v2 thin client.

## Architecture

- **Go Server (`cmd/agentmux`, `internal/`)**:
  - `internal/config`, `internal/store`: TOML config (`~/.config/agentmux/config.toml`) and SQLite WAL state (`~/.local/share/agentmux/state.db`).
  - `internal/provider`: `AgentProvider` abstraction with multi-profile `AGYProvider` (`agy`, `agy2`–`agy4` via `/proc` fd & cmdline inspection) and `ClaudeProvider`.
  - `internal/tree`: Active projection tree preserving full skeleton ancestor chains from AgentsView, pruning dead historical branches, and syncing `pending_continuations` asynchronously.
  - `internal/state`: 3-layer state machine (`waiting_input` > `done` > `working` > `idle`/`shell`/`other`) with SSE push stream (`GET /api/events`) and 2s background `tmux` poller.
  - `internal/pty`, `internal/server`, `internal/webui`: `creack/pty` `tmux attach-session` WebSocket bridge (`/ws/pty/{tmuxID}`), loopback-guarded `/api/hooks/{agent}`, Bearer-authenticated REST/SSE APIs, and embedded Svelte frontend.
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
2. Serve AgentMux on its **own origin**, never under a path of the AgentsView origin (AgentsView renders untrusted transcripts; a same-origin XSS could read the AgentMux token and open `/ws/pty/*` as a shell). Merge `deploy/caddy-av-whrpc.snippet` into `~/.agentsview/caddy/Caddyfile` (`https://agentmux.whrpc` → `127.0.0.1:22180`; legacy `https://av.whrpc/term/*` redirects there), create the DNS record for the new name, validate with `caddy validate`, and reload `agentsview-caddy.service`. Then point the desktop client at the new URL. When migrating from the old `/term/` layout, rotate the token (the old one stays readable in the AgentsView origin's `localStorage`): remove `auth_token` from `~/.config/agentmux/config.toml`, run `~/.local/bin/agentmux --init-token`, restart the service, and re-enter the token in the clients. The PTY WebSocket only accepts browser handshakes from AgentMux's own origin (plus loopback dev proxies); list extra origins in `ws_allowed_origins = ["https://..."]` (or `AGENTMUX_WS_ALLOWED_ORIGINS`) only if really needed.
3. Install `~/.gemini/antigravity-cli/hooks/agy_hook_agentmux.py` (`0755`), merge `"agentmux"` into `~/.gemini/antigravity-cli/hooks/hooks.json` and `~/.gemini/config/hooks.json`, then run `~/.local/bin/agy-sync-config --all`.
4. Run live E2E verification (`AM_BASE` defaults to `https://agentmux.whrpc`; use `AM_BASE=https://av.whrpc/term` for the legacy layout):
   ```bash
   ./deploy/verify-e2e.sh
   ```
