# AgentMux (`agentmux`)

Active-session tree terminal cockpit integrating `tmux`, `AgentsView`, multi-profile AGY/Claude/Codex providers, real-time 3-layer agent state notifications (Hooks + `tmux` BEL/OSC + PTY activity), and a Tauri v2 thin client for Windows and Linux.

## Architecture

- **Go Server (`cmd/agentmux`, `internal/`)**:
  - `internal/config`, `internal/store`: TOML config (`~/.config/agentmux/config.toml`) and SQLite WAL state (`~/.local/share/agentmux/state.db`).
  - `internal/provider`: `AgentProvider` abstraction with multi-profile `AGYProvider` (`agy`, `agy2`–`agy4` via `/proc` fd & cmdline inspection), `ClaudeProvider`, and `CodexProvider` (`codex` via `/proc` rollout FD, `codex resume` cmdline, `state_*.sqlite`, and `sessions/` rollout inspection).
  - `internal/tree`: Active projection tree preserving full skeleton ancestor chains from AgentsView, pruning dead historical branches, and syncing `pending_continuations` asynchronously.
  - `internal/archive`: persistent tmux session archive (`session_archive`). Every poll records each session's name, project, cwd, agent / profile / conversation ID, launch command and collapsed state (only new or changed sessions are written; `last_seen_at` of unchanged ones is refreshed every 30 min in one transaction). Sessions lost together with their tmux server (tmux's explicit `no server running`, or a running server that started after them; timeouts and other errors never count) can be restored via `GET /api/session-archive/recoverable` and `POST /api/session-archive/restore` / `dismiss`: AGY / Claude resume with `--resume <cid>` under the recorded profile and Codex resumes with `codex resume <thread-id>` (the original command, which may carry an initial prompt, is never replayed), shells reopen as a fresh shell in their cwd, and name, project, collapsed state and workspace membership move to the new session. A conversation is resumed at most once: a lost session whose conversation already runs (revived from the tree, or an older lost generation of it) resolves to that session (`already_running` in the result) instead of starting a second agent on the same transcript. Only the agent pane comes back (other windows / panes and scrollback are not saved). Sessions that exited on their own or were killed from the UI are never offered; since tmux stops its server when the last session ends (`exit-empty`), a server that disappears together with its only session counts as that session exiting, unless the host rebooted since it was created. In the web UI a banner and a sidebar entry list them (restore all, restore selected with an optional AGY account override, or dismiss), and Settings has an opt-in "auto-restore at startup" (`auto_restore_sessions`, off by default). Ended records are pruned after 30 days.
  - Session notes (`notes` table in `state.db`): Markdown notes attached to any session tree node (live or ghost) as leaf child nodes. A note's anchor stores the session's AgentsView ID and its tmux identity; the poller backfills the AgentsView ID of tmux-only anchors (no statement per poll in the steady state), so a note stays attached after the node key changes from `tmux:` to `av:`. Restoring a lost session moves its notes to the new tmux session. REST: `GET/POST /api/notes`, `GET/PATCH/DELETE /api/notes/{id}` (1 MiB per note; `PATCH` needs `base_revision` and answers `409 {current}` when another client saved first). Changes are pushed as the SSE event `notes_updated` (never a tree rebuild). The tree never contains notes: the web UI merges them in, and notes whose session is no longer in the tree are listed under "孤立笔记" in the sidebar, where they can be attached to the selected session or deleted.
  - Sibling order: sessions under the same parent (and the top-level trees) are sorted by title, whether they are live or exited, so destroying or reviving a terminal leaves its node in place. The last title a conversation showed while live is kept for its exited node (`session_titles`), unless it is renamed in AgentsView afterwards. Dragging a row to the top / bottom edge of a sibling, or 上移 / 下移 in its menu, arranges the group by hand (`session_order`, shared by all clients); arranged sessions come first, sessions that join later follow by title, and 同级恢复默认排序 undoes it. Entries store both the AgentsView ID and the tmux identity and follow a revive, a restore and `/clear`. REST: `POST /api/tree/reorder` (`{node_key, target_key, placement: "before" | "after"}`; 409 if the two are not siblings) and `POST /api/tree/reorder/reset` (`{node_key}`).
  - `internal/state`: 3-layer state machine (`waiting_input` > `done` > `working` > `idle`/`shell`/`other`) with SSE push stream (`GET /api/events`) and 2s background `tmux` poller.
  - `internal/pty`, `internal/server`, `internal/webui`: `creack/pty` `tmux attach-session` WebSocket bridge (`/ws/pty/{tmuxID}`; an optional `created_at=<tmux_created_at>` pins the session generation: if `$N` now belongs to another session the socket closes with `{"type":"closed","reason":"session_ended"}` and close code 1000 / `session_ended`), loopback-guarded `/api/hooks/{agent}`, REST/SSE/WebSocket APIs authenticated by `Authorization: Bearer` (scripts, desktop client) or an HttpOnly browser session cookie (web UI, see [Authentication](#authentication)), and embedded Svelte frontend.
- **Web Frontend (`web/`)**: Svelte 5 + TypeScript + `@xterm/xterm` (`WebGL` + `Fit` + `Unicode11` + `Clipboard`), built with `base: './'` into `internal/webui/dist/`. Notes open in a lazily loaded editor with edit / split (live preview) / preview modes, rendered by the same AST-only Markdown renderer as ghost transcripts (no `{@html}`, raw HTML stays literal); it autosaves, saves on Ctrl+S, continues lists on Enter (never during IME composition), writes task checkboxes clicked in the preview back to the source, and can copy or export the note as `.md`.
- **Desktop Thin Client (`desktop/`)**: Cargo workspace (`agentmux-core` pure-Rust logic + `src-tauri` Tauri v2 tray client) targeting the AgentMux origin (e.g. `https://agentmux.whrpc/`). The platform layer is `src-tauri/src/win32.rs` on Windows (WebView2, `FlashWindowEx`, WinRT Toasts) and `src-tauri/src/linux.rs` on Linux (WebKitGTK, `org.freedesktop.Notifications`, XDG autostart), see [Linux desktop client](#linux-desktop-client).
- **Deployment (`deploy/`)**: `systemd --user` unit (`KillMode=process`, so tmux outlives agentmux restarts), Caddy snippet serving AgentMux on its own origin (`https://agentmux.whrpc`; legacy `https://av.whrpc/term/*` redirects there), the `<150ms` hook forwarder for Claude Code, AGY and Codex (`agentmux_hook.py`, also shipped as `agy_hook_agentmux.py`) with ready-to-merge hook configs in `deploy/hooks/`, and `verify-e2e.sh`.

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
4. Cut a release build by pushing a `v*` tag on a green `origin/main` commit (builds Linux `amd64`/`arm64` server binaries with embedded Web UI + Windows Tauri `.exe`/NSIS/MSI installers + Linux desktop `.deb`/`.AppImage` and publishes a GitHub Release):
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

# Desktop client on Linux (needs the WebKitGTK packages listed in .github/workflows/linux-tauri.yml)
cd desktop && cargo test --workspace
cd desktop/src-tauri && cargo tauri build   # deb + AppImage in desktop/target/release/bundle/
```

## Linux desktop client

x86_64 packages are attached to every [release](https://github.com/whr819987540/agentmux/releases/latest):

- `AgentMux_<version>_amd64.deb` (Ubuntu 22.04+, Debian 12+): `sudo apt install ./AgentMux_<version>_amd64.deb`
- `AgentMux_<version>_amd64.AppImage` (other distributions): `chmod +x`, then run it. It brings its own GTK, so input methods of the system (ibus, fcitx) may not work in it; prefer the `.deb` where possible.

On first start enter the server URL and the `auth_token` in the settings window; they are stored in `~/.config/agentmux/desktop.toml`. It does the same as the Windows client, with these differences:

- **Certificates**: the workbench only trusts the system store. For a private CA, copy the root certificate (`.crt`) to `/usr/local/share/ca-certificates/` and run `sudo update-ca-certificates`. The custom CA path in the settings only covers background notifications and the connection test.
- **Tray**: the icon only opens a menu (choose 打开). GNOME needs the AppIndicator extension, which Ubuntu ships by default. Without a tray, start AgentMux again to get the hidden window back.
- **Updates**: the AppImage replaces itself; the `.deb` asks for the administrator password (`pkexec`). Both are checked against `SHA256SUMS.txt` first.
- **NVIDIA**: with the proprietary driver loaded, the client sets `WEBKIT_DISABLE_DMABUF_RENDERER=1` to avoid a blank window. Set the variable yourself (e.g. to `0`) to override it.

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

   **Manual server update.** When replacing `~/.local/bin/agentmux` manually from a GitHub Release archive (especially after extracting on Windows or transferring over SFTP, which can strip the Unix execute bit and cause `status=203/EXEC`), ensure it is executable before restarting:
   ```bash
   chmod +x ~/.local/bin/agentmux && systemctl --user restart agentmux.service
   ```

   **Diagnostics.** `GET /api/diagnostics` (authenticated, e.g. `curl -H "Authorization: Bearer $TOKEN" http://127.0.0.1:22180/api/diagnostics`) reports tmux (binary, socket, version, reachable, poller state), AgentsView (URL, whether a token is configured, reachable, token accepted), per provider the last hook received and how many live sessions have hooks, the systemd unit settings, self-update / rollback availability, uptime, listen address and data directory. It never includes the auth token, the session-cookie key or the AgentsView token. Poller and AgentsView failures are also logged (first failure at once, then at most every 5 min, and the recovery), and `GET /api/tree` carries `agentsview_ok` / `agentsview_error` so the web UI can say "AgentsView unavailable" instead of showing a silently flat tree.
2. Serve AgentMux on its **own origin**, never under a path of the AgentsView origin (AgentsView renders untrusted transcripts; a same-origin XSS could read the AgentMux token and open `/ws/pty/*` as a shell). Merge `deploy/caddy-av-whrpc.snippet` into `~/.agentsview/caddy/Caddyfile` (`https://agentmux.whrpc` → `127.0.0.1:22180`; legacy `https://av.whrpc/term/*` redirects there), create the DNS record for the new name, validate with `caddy validate`, and reload `agentsview-caddy.service`. Then point the desktop client at the new URL. When migrating from the old `/term/` layout, rotate the token (the old one stays readable in the AgentsView origin's `localStorage`): `~/.local/bin/agentmux --rotate-token`, restart the service, and re-enter the token in the clients (rotation also revokes every browser session cookie). The PTY WebSocket only accepts browser handshakes from AgentMux's own origin (plus loopback dev proxies); list extra origins in `ws_allowed_origins = ["https://..."]` (or `AGENTMUX_WS_ALLOWED_ORIGINS`) only if really needed.
3. Send agent hooks to AgentMux (Layer 1: exact working / waiting / done instead of screen heuristics). Without hooks every session falls back to pane heuristics; `agentmux doctor` and `GET /api/diagnostics` show how many live sessions send hooks.
   ```bash
   agentmux hooks install agy      # forwarder -> ~/.gemini/antigravity-cli/hooks/agy_hook_agentmux.py,
                                   # "agentmux" block -> ~/.gemini/antigravity-cli/hooks/hooks.json
   agentmux hooks install agy --settings ~/.gemini/config/hooks.json && ~/.local/bin/agy-sync-config --all
   agentmux hooks install claude   # forwarder -> ~/.local/share/agentmux/hooks/agentmux_hook.py,
                                   # hooks -> $CLAUDE_CONFIG_DIR/settings.json or ~/.claude/settings.json
   agentmux hooks install codex    # forwarder -> ~/.local/share/agentmux/hooks/agentmux_hook.py,
                                   # hooks -> $CODEX_HOME/hooks.json or ~/.codex/hooks.json
   ```
   `install` is idempotent (run it again after updating AgentMux to refresh the forwarder): events that already run an AgentMux forwarder are left alone, nothing else in the file changes (key order kept), and every changed file is first saved as `<file>.bak-agentmux-<time>`. Add `--dry-run` to see the result first, `--settings` for another settings file (e.g. a Claude Code started through a wrapper with its own config directory), `agentmux hooks print claude|agy|codex` to merge by hand. The static snippets are `deploy/hooks/claude-settings.json` (all 10 Claude Code events the provider reads), `deploy/hooks/agy-hooks.json` (all 6 AGY events), and `deploy/hooks/codex-hooks.json` (all 8 Codex CLI events). Restart running agent sessions afterwards (in Codex CLI, approve user hooks via `/hooks` if prompted).

   The forwarder (`deploy/agentmux_hook.py --agent claude|agy|codex`) posts the payload to `http://<listen_addr>/api/hooks/<agent>` (listen_addr from the AgentMux config, or `AGENTMUX_HOOK_URL` / `--url` with a full hook URL or a base URL), sends the tmux pane as `X-Tmux-Pane` (not from Codex's shared background daemon, which runs the hooks of every Codex session with the pane it was started from), waits at most 0.15 s (`AGENTMUX_HOOK_TIMEOUT`), and never blocks the agent. A failed post appends one line (time, agent, event, error; never the payload) to `~/.local/state/agentmux/hook-forward.log` (`AGENTMUX_HOOK_LOG`). It prints nothing for Claude Code and Codex (their SessionStart / UserPromptSubmit stdout would enter the conversation, and Codex `Interrupt` rejects non-JSON stdout) and the JSON AGY expects for AGY.
4. Check the installation, then run the live E2E verification (`AM_BASE` defaults to `https://agentmux.whrpc`; use `AM_BASE=https://av.whrpc/term` for the legacy layout; `./deploy/verify-e2e.sh --help` lists the overridable paths, `--preflight` only checks the tools):
   ```bash
   ~/.local/bin/agentmux doctor
   ./deploy/verify-e2e.sh
   ```

## Command Line & Configuration

`agentmux --help` prints everything below.

| Command | What it does |
|---|---|
| `agentmux` | Run the server. |
| `agentmux --init-token` | Create `auth_token` if missing, print it. |
| `agentmux --rotate-token` | Replace `auth_token` in the config file (only that line changes), print the new one. Then restart the service, sign in again in each browser, and put the new token into the desktop client's settings. This is the only way to lock out a client that holds the token. |
| `agentmux --rollback` | Swap the binary with the copy the last self-update kept (`<binary>.prev`); restart the service afterwards. |
| `agentmux doctor` | Read-only checks: config (unknown keys), data directory, tmux, AgentsView and its token, the running server (`/api/health`, `/api/diagnostics`), the systemd unit's `KillMode` / `Restart`, and whether Claude Code / AGY / Codex hooks are registered and their forwarder exists. Exit 1 on failures. Never prints secrets. |
| `agentmux hooks print\|install claude\|agy\|codex` | Hook configuration, see Host Deployment step 3. |

The config file is `$AGENTMUX_CONFIG` or `~/.config/agentmux/config.toml`. Unknown keys are logged as warnings at startup (with the nearest valid key) and never stop the server. **The server reads the config once at start**: restart it (`systemctl --user restart agentmux.service`) after editing the file. Environment variables override the file:

| Variable | Config key | Meaning |
|---|---|---|
| `AGENTMUX_CONFIG` | | config file path |
| `AGENTMUX_LISTEN_ADDR` | `listen_addr` | HTTP listen address (default `127.0.0.1:22180`) |
| `AGENTMUX_AUTH_TOKEN` | `auth_token` | access token (overrides the file, so `--rotate-token` refuses while it is set) |
| `AGENTMUX_DATA_DIR` | `data_dir` | state directory (`state.db`, uploads) |
| `AGENTMUX_AGENTSVIEW_URL` | `agentsview_url` | AgentsView API base URL |
| `AGENTMUX_AGENTSVIEW_PUBLIC_URL` | `agentsview_public_url` | AgentsView URL for links in the UI |
| `AGENTMUX_AGENTSVIEW_CONFIG_PATH` | `agentsview_config_path` | AgentsView `config.toml` to read its `auth_token` from |
| `AGENTMUX_AV_TOKEN` | | AgentsView token (instead of `agentsview_config_path`) |
| `AGENTMUX_PROJECTS_TOML_PATH` | `projects_toml_path` | `projects.toml` with project names, paths and colors |
| `AGENTMUX_AGY_MAIN_DIR` | `agy_main_dir` | AGY main directory |
| `AGENTMUX_AGY_PROFILES_DIR` | `agy_profiles_dir` | AGY profiles directory |
| `AGENTMUX_TMUX_SOCKET` | `tmux_socket` | tmux socket name (`tmux -L`) or, when it contains a `/`, socket path (`tmux -S`, `~` is expanded); empty = default server |
| `AGENTMUX_UPDATE_REPO` | `update_repo` | GitHub `owner/repo` checked for server updates |
| `AGENTMUX_WS_ALLOWED_ORIGINS` | `ws_allowed_origins` | extra browser origins for the terminal WebSocket (comma separated) |

## Authentication

- **Scripts and the desktop client's own notification stream** send `Authorization: Bearer <auth_token>` on every request, including `GET /api/events` and the `/ws/pty/{tmuxID}` handshake. `?token=` is still accepted on `GET /api/events`, `/ws/pty/*` and `/api/auth/check` for older clients, but is deprecated: URLs end up in proxy logs, so prefer the header.
- **The web UI never keeps the token.** The token entered on the login screen (or passed once as `?token=` in the page URL, or handed over by the desktop client) is exchanged at `POST /api/auth/session` for an `HttpOnly`, `SameSite=Strict` session cookie (`Secure` behind HTTPS, 30-day sliding expiry). Fetches, the SSE stream and the PTY WebSocket then authenticate with that cookie, so no token sits in `localStorage` or in a URL. Cookie-authenticated requests must come from AgentMux's own origin (`Sec-Fetch-Site: same-origin`, or a matching `Origin` on older browsers). Any cookie-authenticated request renews a cookie older than a day, so a window left open for weeks stays signed in.
- **Logging out**: "Log out" in Settings calls `DELETE /api/auth/session`, which revokes that cookie's session on the server (copies of the cookie stop working too, also after a restart) and closes the SSE stream and terminal WebSockets it has open, e.g. in another tab. `DELETE /api/auth/sessions` (authenticated; for a cookie caller from AgentMux's own page) signs out **every** browser and desktop window: it increments a session epoch stored in `state.db`, so every cookie issued so far is invalid, and closes all their connections. Example: `curl -X DELETE -H "Authorization: Bearer $TOKEN" http://127.0.0.1:22180/api/auth/sessions`. Bearer clients are not affected and the token is unchanged. **Signing out everywhere revokes browser session cookies only, not access:** a desktop client holds the token, so its window signs in again by itself through the token hand-over (its 401 reloads the page once). To really lock out a client that holds the token (a lost laptop, a leaked `desktop.toml`), rotate it: `agentmux --rotate-token`, restart the service, then enter the new token in the browsers and in the desktop client's settings. Rotating also revokes every session cookie.
- **Desktop client**: its WebView init script exposes the configured token to the configured origin only, through a one-shot `window.__agentmuxTakeDesktopToken()` that the web UI calls once to sign in. Desktop builds up to v0.5.3 still seed `localStorage['agentmux_token']`; the web UI exchanges such a leftover for the cookie and deletes it.
