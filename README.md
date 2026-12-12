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
- **Windows Thin Client (`desktop/`)**: Cargo workspace (`agentmux-core` pure-Rust logic + `src-tauri` Tauri v2 tray/WebView2/Win32 `FlashWindowEx`/WinRT Toast client) targeting `https://av.whrpc/term/`.
- **Deployment (`deploy/`)**: `systemd --user` unit, Caddy `https://av.whrpc` reverse-proxy snippet (`/term/*`), fast `<150ms` AGY hook forwarder, and `verify-e2e.sh`.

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
2. Configure Caddy (`~/.agentsview/caddy/Caddyfile` using `deploy/caddy-av-whrpc.snippet`) for `https://av.whrpc/term/*` only, validate with `caddy validate`, and reload `agentsview-caddy.service`.
3. Install `~/.gemini/antigravity-cli/hooks/agy_hook_agentmux.py` (`0755`), merge `"agentmux"` into `~/.gemini/antigravity-cli/hooks/hooks.json` and `~/.gemini/config/hooks.json`, then run `~/.local/bin/agy-sync-config --all`.
4. Run live E2E verification:
   ```bash
   ./deploy/verify-e2e.sh
   ```
