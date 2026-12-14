# AgentMux 全量代码审查与隐藏 Bug 清单（第二轮）

- **审查基线**：`main` @ `7265396`（`v0.5.1`，含 PR #36）
- **审查日期**：2026-12-13
- **审查范围**：
  - Go 服务端（`cmd/`、`internal/`）
  - Web 前端（`web/src/`）
  - Rust/Tauri 桌面端（`desktop/src-tauri/`、`desktop/crates/agentmux-core/`）
  - 运维与 CI（`deploy/`、`scripts/`、`.github/workflows/`）
- **上一轮清单**：基线 `8d87e14`，共 44 项（`H-01`…`L-19`），已在 PR #24、#25、#29–#32 中全部修复并勾选。原文见 `git show 7265396:dev-docs/code-review-bugs.md`。本轮复核了其中多项修复的正确性，结论见文末「五」。
- **基线测试状态**：
  - Go：`go vet ./...` 无告警；`go test -race ./...` 通过。其中 `TestBridgeWebSocket_M02_*` 在 `-race` 下偶发失败一次，单独重跑 5 次均通过，见 `R2-L-05`。
  - Web：`svelte-check` 0 errors / 0 warnings；Vitest 176/176 通过。
  - Rust：`cargo test -p agentmux-core` 42/42 通过；`cargo check -p agentmux-desktop --target x86_64-pc-windows-msvc` 通过。

> **编号说明**：为避免与上一轮编号（已出现在 PR 标题中）混淆，本轮统一使用 `R2-` 前缀：`R2-H-*` / `R2-M-*` / `R2-L-*` 为缺陷，`R2-F-*` 为新需求。
>
> **使用说明（串行修复跟踪）**：本文档按模块与 CI 边界聚合为 5 个串行批次。每个修复 PR 合并前，把本批次已完成项的复选框改为 `- [x]` 并注明 PR 号，便于下一会话核对进度（参见 `dev-docs/multi-session-orchestration-paradigm.md`）。
>
> **严重度统计**：High 1 项，Medium 11 项，Low 26 项，新需求 1 项。

---

## 修复批次总览

| 批次 | 主题范围 | 包含条目 | 涉及主要目录 |
|---|---|---|---|
| **Batch 1** | 运维部署、Go 服务端边缘（SSE 首帧、鉴权、Hook、更新器、PTY）、CI 与脚本 | `R2-H-01`, `R2-M-01`, `R2-M-02`, `R2-L-01` – `R2-L-09` | `deploy/`, `internal/server/`, `internal/pty/`, `internal/updater/`, `internal/tmux/client.go`（环境变量）, `.github/workflows/`, `scripts/wt.sh` |
| **Batch 2** | Go 核心：状态机、投影树、持久化一致性、Claude Hook 映射 | `R2-M-03` – `R2-M-07`, `R2-M-11`, `R2-L-10` – `R2-L-14` | `internal/state/`, `internal/tree/`, `internal/store/`, `internal/tmux/`（超时）, `internal/provider/claude.go` |
| **Batch 3** | 桌面端：单实例启动竞态、外部拖放导航、配置保存与 SSE 重连、权限回收 | `R2-M-08`, `R2-M-09`, `R2-L-15` – `R2-L-18`（以及 `R2-M-01` 的客户端部分，可选） | `desktop/src-tauri/`, `desktop/crates/agentmux-core/` |
| **Batch 4** | Web 前端：终端焦点、键盘与输入法、粘贴、更新轮询、通知跳转、新弹窗 | `R2-M-10`, `R2-L-19` – `R2-L-26` | `web/src/` |
| **Batch 5** | 新需求：tmux 会话档案与崩溃恢复 | `R2-F-01` | `internal/store/`, `internal/state/`, `internal/tree/`, `internal/server/`, `internal/tmux/`, `web/src/` |

> **依赖**：`R2-F-01` 依赖 Batch 1 的 `R2-H-01`（避免 agentmux 重启时连带杀掉 tmux），以及 Batch 2 的 `R2-M-04`（持久化 `tmux_created_at`）和 `R2-L-12`（tmux 调用超时），应最后实施。

---

## 一、High 严重度（1 项）

### - [x] `R2-H-01` [Batch 1] [Ops + Go] systemd 服务未设置 `KillMode`：agentmux 一重启，就会杀掉它拉起的 tmux server 及全部 Agent 会话 — PR #42
- **位置**：
  - `deploy/agentmux.service:5-9`：未设置 `KillMode`，默认 `control-group`
  - `internal/tmux/client.go:166`：`exec.CommandContext` 执行 `tmux new-session -d`
  - `cmd/agentmux/main.go:316-322`：在 systemd 下，自更新后正常退出，由 `Restart=always` 重新拉起
- **根因**：tmux server 尚未运行时，Web UI 的派生/复活/新建会由 agentmux 自己 fork 出 tmux server。该进程留在 `agentmux.service` 的 cgroup 中。主进程一退出，systemd 按 `control-group` 模式杀掉整个 cgroup。
- **触发与影响**：
  - 开机后由 user service 自启，用户在 Web 上新建第一个会话之后，以下任意一种情况都会把 tmux server 和全部 Agent 会话一起杀掉：
    - 自更新重启（H-11 修复后，每次自更新都会走到这条路径）
    - 崩溃后 `Restart=always` 拉起
    - `systemctl --user restart agentmux`
  - 已在临时 unit 中实验确认：`control-group` 下 tmux server 随 unit 退出；改为 `KillMode=process` 后存活。
- **附带问题**：tmux server 会继承 agentmux 的环境变量（`INVOCATION_ID`、`JOURNAL_STREAM`，以及通过环境变量配置的 `AGENTMUX_AUTH_TOKEN` / `AGENTMUX_AV_TOKEN`），所有 pane 都可见。若在这些 pane 中手动运行 agentmux，它会误以为自己跑在 systemd 下，自更新后直接退出、不再回来。
- **修复方向**：
  - service 增加 `KillMode=process`（或 `mixed`）；也可以通过 `systemd-run --user --scope` 或独立的 tmux unit 启动 tmux server。
  - spawn tmux 时清除上述环境变量。
  - tmux server 本身意外退出（崩溃、OOM、主机重启）的场景，由 `R2-F-01` 兜底。
- **修复说明（PR #42）**：仓库内的 `deploy/agentmux.service` 已加 `KillMode=process`；agentmux 启动的所有 tmux 进程都会清除 systemd 上下文变量和 `AGENTMUX_AUTH_TOKEN` / `AGENTMUX_AV_TOKEN`。自更新只替换二进制，**已安装的 unit 需手动更新一次**（见 README）。

---

## 二、Medium 严重度（11 项）

### - [x] `R2-M-01` [Batch 1] [Go + Desktop] SSE 先完整 `Build` 才写首帧；与桌面端 20s 响应头超时冲突，AgentsView 卡顿时桌面端无限重连并丢失全部通知 — PR #42
- **位置**：
  - 服务端：`internal/server/handlers_hooks.go:217-238`，依次 `Subscribe` → `Builder.Build(r.Context())` → 写出首帧，在此之前没有任何 flush
  - 桌面端：`desktop/src-tauri/src/sse_client.rs:17, 251-279`，`SSE_RESPONSE_HEADER_TIMEOUT = 20s`
- **根因**：Go 在第一次 Write/Flush 之前不会发出响应头。`Build` 内部串行调用 `GetContinuations` 与 `GetSessionsByIDs`（单次超时 10s，`internal/agentsview/client.go:112`）。L-18 修复把批大小从 100 降到 25，祖先 BFS（`internal/tree/projection.go:298`，最多 64 层）的串行请求数随之增至约 4 倍。
- **触发与影响**：AgentsView 慢但没有直接拒绝连接时，桌面端每次都在收到响应头之前超时；而每次重连又触发一次完整 `Build`，形成死循环。期间与 AgentsView 无关的 `state_changed` 通知（Toast、任务栏闪烁）全部丢失。
- **修复方向**：
  - 服务端：先 `WriteHeader` + flush（或先写一行 `: ok` 注释，或先发只含 states 的 snapshot），再 `Build` 并补发 tree；同时给 `Build` 加总超时。
  - 桌面端（Batch 3，可选）：放宽响应头超时，交给首包 / 心跳 watchdog 处理。
- **修复说明（PR #42）**：服务端已修复：先写响应头和 `: connected` 注释行并 flush，`Build` 最多 10s，超时或失败时退化为只含 states 的 snapshot。桌面端放宽超时仍是 Batch 3 的可选项。
- **桌面端补充（PR #41）**：`SSE_RESPONSE_HEADER_TIMEOUT` 与 `SSE_FIRST_CHUNK_TIMEOUT` 已从 20s 放宽到 60s（兼容未升级的旧服务端），死连接仍由连接超时、TCP/HTTP2 keepalive 与 45s 心跳 watchdog 兜底。

### - [x] `R2-M-02` [Batch 1] [Ops + Go + Web] AgentMux 与 AgentsView 同源部署，且 token 存在 `localStorage`、WS 不校验 Origin：AgentsView 的任何 XSS 都可升级为交互式 shell — PR #42, PR #49
- **位置**：
  - `deploy/caddy-av-whrpc.snippet`：`handle_path /term/*` 与 AgentsView 共用 `https://av.whrpc`
  - `web/src/lib/api.ts`：token 读写 `localStorage`
  - `internal/server/handlers_pty.go:53`：`InsecureSkipVerify: true`
- **根因**：AgentsView 会渲染不可信的 Agent 对话内容。一旦出现 XSS，同源脚本就能读到 `agentmux_token`，再通过 `/ws/pty/{id}?token=` 拿到交互式 shell。
- **触发与影响**：前提是 AgentsView 存在 XSS；一旦成立，即为主机级 RCE。
- **修复方向**：AgentMux 改用独立子域名；WS 改用一次性短期 ticket 或 HttpOnly + SameSite cookie；`websocket.Accept` 开启 Origin 白名单校验。
- **进展（PR #42 + PR #49，代码侧已全部完成；剩余仅为用户自己的部署步骤）**：
  - PR #42：服务端校验 WS Origin（同源 Host / X-Forwarded-Host、`ws_allowed_origins` 白名单、loopback 开发代理）。`deploy/caddy-av-whrpc.snippet`、README 和 `verify-e2e.sh` 已改为独立子域名 `https://agentmux.whrpc`，旧的 `/term/*` 会跳转过去。
  - PR #49：Web 端不再保存长期 token，URL 里也不再带 token。
    - 登录改为用 token 换 Cookie：`POST /api/auth/session`（只认 `Authorization: Bearer`）签发 `HttpOnly`、`SameSite=Strict`、`Path=/` 的会话 Cookie（经 HTTPS 访问时带 `Secure`），有效期 30 天，`GET /api/auth/check` 时滑动续期。Cookie 内容是无状态的 `v1.<过期时间>.<HMAC>`，密钥由 `auth_token` 派生，不含 token 本身；服务重启（自更新）后仍有效，轮换 `auth_token` 会让所有会话立即失效。设置页「退出登录」调用 `DELETE /api/auth/session`。
    - fetch、SSE（`/api/events`）、PTY WS（`/ws/pty/{id}`）都靠浏览器自动携带的 Cookie 鉴权，URL 中不再出现 token。没有另做一次性 ticket：页面脚本本来就拿不到 Cookie，能换 ticket 的脚本照样能直接带 Cookie 连 WS，ticket 只会多出服务端状态和 SSE 重连的复杂度。
    - CSRF / 同站跨源防护：Cookie 鉴权的请求要求 `Sec-Fetch-Site: same-origin`（GET 额外允许 `none`）；浏览器不发 Fetch Metadata 时，非 GET 请求必须带通过 Origin 校验的 `Origin`。`same-site` / `cross-site` 一律 403。这样即使 AgentsView 与 AgentMux 同站（不同子域名），它的 XSS 也用不了这个 Cookie。WS 仍保留 PR #42 的 Origin 校验。
    - 兼容：`Authorization: Bearer` 不变（脚本、桌面端自身的 SSE）。`?token=` 仍在原来的三个 GET 端点（`/api/events`、`/ws/pty/*`、`/api/auth/check`）上接受，但已标为弃用，新 Web UI 不再发送，只为升级前已打开的旧页面和脚本保留。`verify-e2e.sh` 已改用 Header，并新增 Cookie 登录与跨源 POST 被拒的检查。
    - 桌面端：init 脚本不再写 `localStorage`，只在配置的 origin 上定义一次性的 `window.__agentmuxTakeDesktopToken()`，Web UI 启动时取走 token 换成 Cookie，函数随即清空 token 并删除自身。v0.5.3 及更早的桌面端仍会在每次加载时写入 `localStorage['agentmux_token']`：新 Web UI 读到后会用它换 Cookie（已有有效 Cookie 时直接丢弃），并在结果确定后删除（服务端不可达时暂时保留，下次再试）。
    - 已知限制：新桌面端如果连的是尚未升级的旧服务端（旧 Web UI），首次需要手动输入一次 token。请先升级服务端，再升级桌面端。
  - 剩余的用户部署步骤（均不涉及代码改动）：
    1. 升级服务端到包含 PR #49 的版本（自更新或替换二进制），并重启 `agentmux.service`。
    2. 若尚未完成 PR #42 的迁移：为 `agentmux.whrpc` 创建 DNS 记录，把 `deploy/caddy-av-whrpc.snippet` 合并进 `~/.agentsview/caddy/Caddyfile`，`caddy validate` 后重载 `agentsview-caddy.service`。
    3. 把桌面端的服务地址改为 `https://agentmux.whrpc/`。
    4. 轮换 `auth_token`（旧 token 曾存放在 AgentsView 源的 `localStorage` 中）：删除 `~/.config/agentmux/config.toml` 里的 `auth_token`，执行 `agentmux --init-token`，重启服务，再在桌面端设置和浏览器登录页填入新 token。
    5. 新桌面端发布后，在 Windows 上安装，从此不再向 `localStorage` 写入 token。
    6. 运行 `./deploy/verify-e2e.sh` 验证。

### - [x] `R2-M-03` [Batch 2] [Go] `Build()` 吞掉拓扑变化：其他客户端收不到 `tree_updated`，旧快照还可能覆盖新状态 — PR #47
- **位置**：
  - `internal/tree/projection.go:325` 调用 `SyncLiveSessions`
  - `internal/state/machine.go:506-508` 丢弃 `syncLiveSessions` 返回的 `topologyChanged`
  - `internal/state/machine.go:803-806` 照样覆盖 `m.liveTopology`
  - 相同调用方式：`internal/server/handlers_hooks.go:129`（`handleMarkUnreadSession`）
- **根因**：
  1. `Build` 已经更新了 `liveTopology`，下一次 Poller 比较时得到“未变化”，于是不再广播。
  2. `Build` 在 `projection.go:140` 抓取 tmux 快照，随后要经过 AgentsView 网络调用（`projection.go:246-320`，可能耗时数秒）才同步到状态机。这期间若 Poller 已应用更新的快照，`Build` 会用旧快照把新出现的会话剪掉、把 Hook 写入的 done/unread 丢掉，并删除其持久化行。
- **触发与影响**：外部 tmux new/rename/kill，或标题、AV ID 发生变化后 2s 内，任一客户端 GET `/api/tree` 或新建 SSE 连接，其余标签页和桌面端的树就会停留在旧状态，直到下一次拓扑变化。已用复现测试确认。
- **修复方向**：`Build` 不再写状态机的拓扑（只读）；或者沿用返回值，在变化时由它自己广播。同步时携带快照时间戳，拒绝比已应用快照更旧的数据。

### - [x] `R2-M-04` [Batch 2] [Go] 重启后不恢复 `tmuxCreatedAt`：复用的 tmux ID 继承上一代会话的 done / waiting_input / 未读 — PR #47
- **位置**：
  - `internal/state/machine.go:324-335`：`loadInitialStates` 未填 `tmuxCreatedAt`
  - `internal/store/sqlite.go:218-228`：`runtime_states` 表没有该列
  - `internal/state/machine.go:963`：回收检测要求 `rec.tmuxCreatedAt != 0`，因此被跳过
  - 放大因素：`internal/state/machine.go:1724-1729`（#33 MarkUnread）会把 shell/other/无 CID 会话持久化为 done + unread
- **根因**：重启后创建时间为 0，“同一 ID 已被新会话复用”的判断失效；`tmux:` 前缀的记录又没有 AV ID 可供比对。
- **触发与影响**：主机重启后 tmux-resurrect 先恢复会话、agentmux 后启动，或 tmux server 重启后再重启 agentmux。全新会话会显示陈旧的未读标记，`JumpNext` 指向它，`waiting_input` 无法通过聚焦清除。已用复现测试确认（新会话 done、`unread=1`）。
- **修复方向**：`runtime_states` 增加 `tmux_created_at` 列（`migrate()` 需补 `ALTER TABLE` 步骤，参照 `child_detected_at` 的迁移写法），或从 `tmux:$id:<created>` 形式的 key 中解析。可与 `R2-F-01` 的会话档案共用。

### - [x] `R2-M-05` [Batch 2] [Go] Batch 5 的“瞬时空 AV 轮询保护”实际失效：一次空轮询就清掉 done / waiting / unread，nodeKey 来回翻转 — PR #47
- **位置**：
  - `internal/state/machine.go:983-989`：`preserveHookAV` 要求 `rec.avBoundByHook`
  - `internal/state/machine.go:1061-1063`：轮询只要探测到一次 AV 就把 `avBoundByHook` 置为 `false`
  - `internal/state/machine.go:994-1004`：重置分支
- **根因**：H-04 修复后，AV ID 绝大多数由轮询探测得到，`avBoundByHook` 长期为 `false`，保护条件永不成立。
- **触发与影响**：以下任一情况会让某次轮询返回空 AV：
  - Claude 状态变化时重写 `sessions/<pid>.json`，读到写了一半的文件，导致 P1 失败
  - 同一 cwd 下有多个会话，P4 判为歧义
  - AGY 的 presence lock 抖动

  随后走入重置分支，清空 done/waiting/unread/`hasHooks`；`nodeKey` 在 `av:` → `tmux:` → `av:` 之间翻转，触发 `enqueueDelete`，前端选中的 key 也跟着变化。复现测试确认 done 经一次空轮询变为 idle。
- **修复方向**：只要 agentType 不变，就要求连续 N 次（或持续 T 秒）空 AV 才重置，不再依赖 Hook 绑定标志。

### - [x] `R2-M-06` [Batch 2] [Go] Claude 的 `idle_prompt` 被映射为 `waiting_input` 并通知（H-04 修复后已真实可达） — PR #47
- **位置**：
  - `internal/provider/claude.go:386`：`""` / `permission_prompt` / `elicitation_dialog` / `idle_prompt` 一律映射为 `pre_tool` + `WaitingHint`
  - `internal/state/machine.go:1426-1430`：处理时不考虑焦点
- **根因**：Claude Code 在回合结束约 60s 后发出的 `idle_prompt` 只是“空闲提醒”，不是待输入。
- **触发与影响**：用户正盯着终端时，Stop 之后已是 idle，约 60s 后被翻成 `waiting_input` 并弹通知（复现测试 `ShouldNotify=true`）。未聚焦时，则在 done 通知之后再弹第二次。
- **修复方向**：忽略 `idle_prompt`；类型为空的 Notification 仅在消息内容明确属于权限请求时才视为待输入。

### - [x] `R2-M-07` [Batch 2] [Go] PTY 桥把 tmux 客户端的重绘字节当成 Agent 活动：后台会话被周期性误标为 working → done + 未读 — PR #45
- **位置**：
  - `internal/pty/manager.go:369`：每个 chunk 都交给 `HandlePTYOutput`
  - `internal/state/machine.go:1528-1551`：Layer 3 burst 判定
  - `internal/state/machine.go:2044`：`countNonControlBytes` 把转义序列中的可打印字节也计入
- **根因**：attach 客户端的输出流包含 tmux 自己的状态栏、边框和整屏重绘，这些不是 Agent 输出，却会超过 32 字节阈值。
- **触发与影响**：打开终端时的首屏重绘、状态栏时钟每分钟重绘（实测约 82 个可打印字节），都会让无 Hook 的 claude/other 会话从 idle/done 翻成 working，5s 后变为 done 并标未读，未读计数、JumpNext 和角标随之误报。浏览器或桌面端失焦后 WS 不断开，所以会持续发生。
- **修复方向**：活动检测只用 `capture-pane` 内容 diff；或者先剥离转义序列，并忽略 attach / resize 之后一段时间内的重绘。

### - [x] `R2-M-08` [Batch 3] [Desktop] `start_watcher` 早于 `app.manage` 和初始建窗：二次启动唤醒会导致 task panic 丢失激活，或出现重复 / 孤儿窗口 — PR #41
- **位置**：
  - `desktop/src-tauri/src/lib.rs:1074-1083`：先启动 watcher，回调用 `tauri::async_runtime::spawn`
  - `desktop/src-tauri/src/lib.rs:1085`：之后才 `app.manage(AppState)`
  - `desktop/src-tauri/src/lib.rs:1118-1124`：最后才初始建窗
  - `desktop/src-tauri/src/lib.rs:658`：`open_settings_window_async` 中的 `app.state::<AppState>()`
- **根因**：激活事件是 auto-reset。如果第二个实例在 `acquire_single_instance`（`lib.rs:1030`）与 `start_watcher` 之间发出信号，事件会一直保持 signaled，watcher 一启动就立即触发，并与 setup 并发执行。setup 中的初始建窗不经过 `main_window_lock` 或 window gate。
- **触发与影响**：快速双击启动两次，或开机自启时又手动点了一次。
  - AppState 尚未 manage：`try_state` 返回 None，会走 `open_settings_window_async`，然后在 `lib.rs:658` panic，该 task 死掉，激活信号丢失。
  - 已 manage 但初始窗口未建好：可能同时出现 main 与 settings，或出现重复 / 孤儿 `main` 窗口。孤儿窗口日后销毁时，会把仍然存活的 `"main"` 条目从注册表中移除。
- **修复方向**：先 `manage` 并建好初始窗口，再 `start_watcher`；或者在回调中等待 ready 标志；初始建窗也走同一把锁。AppState 不存在时直接 return。

### - [x] `R2-M-09` [Batch 3] [Desktop + Web] #36 关闭原生拖放后，把外部链接拖进 main 窗口会跳转到外站，并把 auth token 写入外站的 localStorage — PR #41
- **位置**：
  - `desktop/src-tauri/src/lib.rs:509`：`.disable_drag_drop_handler()`
  - `web/src/App.svelte:58-63`：`blockStrayFileDrop` 只拦截 `Files`
  - `desktop/crates/agentmux-core/src/config.rs:398-405`：`build_init_script` 不校验 origin，无条件写入 `localStorage['agentmux_token']`
- **根因**：禁用 Tauri drop handler 后，WebView2 恢复默认行为（`AllowExternalDrop = true`），拖入 `text/uri-list` 会执行顶层导航。main 窗口没有 `on_navigation` 白名单；初始化脚本在每次页面加载时运行，包括外站页面。
- **触发与影响**：用户把浏览器里的链接拖进桌面端窗口后，main 停留在外站且无返回入口；token 被写入该站点的 localStorage，可被其脚本读取，结合 `R2-M-02` 即可获得 shell 权限。可信度：plausible（行为基于 WebView2 默认值推断）。
- **修复方向**：
  - 在 `configure_webview2` 中调用 `ICoreWebView2Controller4::SetAllowExternalDrop(false)`，页面内部的 HTML5 拖放不受影响。
  - main builder 增加 `.on_navigation` 同源校验。
  - 初始化脚本只在 `location.origin` 属于允许列表时写 token。
  - `blockStrayFileDrop` 同时拦截 `text/uri-list`。

### - [x] `R2-M-10` [Batch 4] [Web] 终端 WS 每次连上都抢焦点：弹窗中输入的字符被送进背后的 Agent 会话 — PR #40
- **位置**：
  - `web/src/lib/components/TerminalPane.svelte:251`：`onopen` 中无条件 `term?.focus()`
  - `web/src/lib/components/TerminalPane.svelte:124`：图片上传 `finally` 中同样抢焦点
- **根因**：弹窗打开时只禁用了终端快捷键，普通按键仍由 xterm 发往 PTY。
- **触发与影响**：在 Derive、Rename、Workspace、Settings、Reparent、Revive、RelationDrop 等弹窗中输入时，如果 WS 恰好重连（网络抖动、服务端重启、休眠唤醒，或重新登录后 `authGeneration` 变化，见 `:508-534`），焦点会被拉到背后的 xterm，后续字符写入当前 Agent。在 DeriveModal 中按 Enter 更严重：`\r` 发给 PTY，同时弹窗也判定为提交。
- **修复方向**：仅在 `!appStore.hasBlockingModalOpen`，且 `document.activeElement` 为 body 或位于终端容器内时才 focus。

### - [x] `R2-M-11` [Batch 2] [Go] Layer 3 以 `#{session_activity}` 作为活动门控：无人经 tmux 客户端按键时 Agent 开始输出，永远不会被标为 working — PR #48
- **位置**：
  - `internal/tree/projection.go:993`：`LiveSessionInfo.ActivityAt` 取自 `list-sessions` 的 `#{session_activity}`（`internal/tmux/client.go:343`）
  - `internal/state/machine.go:2009`：`needCapture` 只在 working 或 `ActivityAt` 变化时才 `capture-pane`
  - `internal/state/machine.go:2054, 2108`：Layer 3 的 idle/other/done → working 要求 `activityChanged && captureChanged`
- **根因**：tmux 只在客户端按键和 attach 时更新 `session_activity`（`server-client.c` 的 `session_update_activity`）；窗格输出只更新所在窗口的 `window_activity`（`input.c` 的 `window_update_activity`）。用独立 socket 实测（tmux 3.7b）：窗格周期输出、无客户端时，`session_activity` 始终停在会话创建时刻，`window_activity` 随输出前进；`send-keys` 不更新 `session_activity`；attach 只更新 `session_activity`；状态栏刷新和单纯 resize 两者都不更新。该门控自 `52ddb23` 起就存在，PR #45 之前被 PTY 桥的字节 burst（`HandlePTYOutput`）掩盖。#45 删除 `HandlePTYOutput` 后，Layer 3 成了无 Hook 的 claude/other 会话进入 working 的唯一途径。
- **触发与影响**：Agent 在没有客户端按键的情况下开始工作，`session_activity` 不变，既不 capture，也不进入 working，结束时也不会出现 done + 未读，即漏检。典型场景：
  - `claude '<提示词>'` 带初始提示词启动（包括续聊派生的新会话）；
  - 通过 `tmux send-keys` 注入输入；
  - Agent 自行恢复或在后台继续工作。
- **修复方向**：
  - `list-panes` 增加 `#{window_activity}`（`tmux.Pane.WindowActivity`）。仍是同一次调用，没有额外的 tmux 开销。
  - `LiveSessionInfo.ActivityAt` 改为 Agent 窗格所在窗口的 `window_activity`，取不到时回退到 `session_activity`，`needCapture` 和 Layer 3 门控都用它。
  - 保留 #45 的 resize 重绘宽限（`paneResizedAt` / `paneResizeRedrawGrace`），attach 到不同尺寸客户端引起的重绘仍不算活动。
  - `window_activity` 按窗口区分，因此 Agent 窗格切换时重置 capture 基线；收起期间丢弃基线，恢复后重新取基线；capture 期间若 Agent 窗格被并发切换，丢弃这次结果。三者都是为了避免把另一窗格或旧内容误当成新活动。
  - 行为变化：`other`（如普通 shell）会话中无人按键的后台输出，现在同样会触发 working，安静 5s 后变为 done + 未读。这与 `v1-spec.md` 中「PTY 活跃度兜底」的设计一致。

---

## 三、Low / 边界隐患（26 项）

### Batch 1：运维、服务端边缘、CI 与脚本
- [x] **`R2-L-01` [Batch 1] [Go] 手动检查更新无超时，请求取消会污染全局状态；卡住期间无法安装** — PR #42
  - `internal/updater/updater.go:334`：`http.Client` 未设 `Timeout` / `ResponseHeaderTimeout`。
  - `internal/server/handlers_update.go:43`：直接使用 `r.Context()`，用户关页面会向所有客户端广播 `error: context canceled`。
  - M-09 引入的 `checking` 标志使检查卡住期间 `StartApply` 一律返回 409，定时检查也被静默跳过，直到客户端断开。
  - 修复：给 client 加超时，改用 `context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Second)`。
- [x] **`R2-L-02` [Batch 1] [Go] `/api/hooks/*` 可被本机浏览器跨站简单请求伪造，新增的提示参数使其可精确指定目标会话** — PR #42
  - `internal/server/server.go:143-150` 只校验 loopback。
  - `internal/server/handlers_hooks.go:168-187` 新增的 `?tmux_session_id=` / `?tmux_pane=` 提示参数，让 `text/plain` 简单 POST（无需预检）就能对指定会话伪造 waiting/done 事件。
  - 修复：要求 `Content-Type: application/json`，拒绝带 `Origin` 头的请求，或为 Hook 单独配置本地 secret。
- [x] **`R2-L-03` [Batch 1] [Go] 鉴权中间件与 ServeMux 使用不同的路径表示（加固项）** — PR #42
  - `internal/server/server.go:137-150` 用解码后再 `path.Clean` 的 `r.URL.Path` 判断是否属于 `/api/hooks/`，而 ServeMux 按转义路径逐段匹配。
  - 例如 `DELETE /api/continuations/x%2F..%2F..%2Fhooks%2Fy` 会被当作 Hook 放行（只查 loopback、不查 token），然后路由到 `handleDeleteContinuation`。
  - 现有 handler 匹配不到真实资源，暂不可利用；但以后若新增会规范化 ID 的通配路由，就会变成真正的鉴权绕过。
  - 修复：改用 `r.URL.EscapedPath()` 判断，或直接拒绝含 `%2F` 或非规范形式的路径。
- [x] **`R2-L-04` [Batch 1] [Go] tmux `detach-on-destroy` 非 `on` 时，会话结束后 Web 终端静默切到另一个会话** — PR #42
  - `internal/pty/manager.go:206-240, 372-392`：默认使用用户自己的 tmux server 和配置。若 `detach-on-destroy` 为 off / previous / next / no-detached，会话结束时 attach 客户端不会退出，而是切到其他会话。
  - 此时节点 A 的终端显示的是会话 B，输入也进入 B，`closed` 事件永远不会发出。已用独立 socket 实验确认；用户当前配置未设此项。
  - 修复：bridge 开始前执行 `set-option -t <id> detach-on-destroy on`，或定期核对 `#{client_session}`。
- [x] **`R2-L-05` [Batch 1] [Go / Test] `TestBridgeWebSocket_M02_HookedSessionIgnoresOSC9SubcommandsAndOversizedOSC` 在 `-race` 下偶发失败** — PR #42
  - 单独重跑 5 次均通过，属于测试时序问题。需要消除对固定等待时间的依赖，避免 CI 随机变红。
- [x] **`R2-L-06` [Batch 1] [CI] Linux release Go 缓存预热的探测永不命中** — PR #42
  - `.github/workflows/ci.yml:130-137`：探测 path（`/tmp/linux-release-go-cache-probe`）与实际保存的 path 不同，而 actions/cache 的版本号由 path 计算，所以 lookup 必然 miss。
  - 结果是每次 main push 都会重新交叉编译，保存时报 `Unable to reserve cache`（见 run 49125347740）。
  - 修复：探测使用与保存相同的 path。
  - PR #42 只有在合并后 main 的 push CI 中才能验证；首次运行写入缓存后，后续 run 的探测应当命中。
- [x] **`R2-L-07` [Batch 1] [CI] `release.yml` 用 `workflow_dispatch` 指定尚不存在的 tag 时 checkout 失败** — PR #42
  - `.github/workflows/release.yml:97, 200, 293` 写死 `ref: <tag>`，与 `:374` 的 `target_commitish: github.sha`（意图是在当前 sha 上新建 tag）相互矛盾。
  - 修复：tag 不存在时回退到 `github.sha`；或者明确要求 tag 已存在，并删除 `target_commitish`。
- [x] **`R2-L-08` [Batch 1] [CI] docs-only 判定忽略重命名的原路径，可能跳过必需检查** — PR #42
  - `.github/workflows/ci.yml:61, 81` 只取 `filename`，不看 `previous_filename`。
  - 把代码 `git mv` 进 `dev-docs/` 或改名为 `.md` 时，三个必需检查都会被跳过，但代码实际已被删除，main 可能直接构建失败。
  - 修复：同时检查 `previous_filename`。
- [x] **`R2-L-09` [Batch 1] [Scripts] `wt.sh pr` / `wt.sh merge` 在分支名复用时命中已合并的旧 PR** — PR #42
  - `scripts/wt.sh:79-80` 与 `:116` 使用 `gh pr view "${branch}"`：没有 open PR 时会返回已 merged/closed 的旧 PR，于是不建新 PR，转而 watch 旧 PR 的 checks（merge 未传 PR 号时同理）。
  - 修复：改用 `gh pr list --head "$branch" --state open`。

### Batch 2：Go 核心
- [x] **`R2-L-10` [Batch 2] [Go] 重启后原样恢复 `working`，且 `hasHooks` 不持久化** — PR #47
  - `internal/state/machine.go:330`：停机窗口内丢失 Stop Hook 后，AGY 没有 Layer 3 兜底，会永久卡在 working，done 通知永久丢失。
  - Claude 重启后 `hasHooks` 为 false，Layer 3（`machine.go:1907-1925`）在首个 tick 就可能误判为 done + unread。
  - 修复：加载时把 `working` 降级为 Agent 默认状态，或对有 Hook 的会话增加基于 `capture-pane` 静默检测的复核；同时持久化 `hasHooks`。
- [x] **`R2-L-11` [Batch 2] [Go] SSE 慢订阅者被静默丢事件，且无任何重同步** — PR #47
  - `internal/state/machine.go:1995-2023`：订阅缓冲 64，广播非阻塞，满即丢。
  - `internal/server/handlers_hooks.go:217-226` 先订阅、后做耗时的 `Build`，`Build` 期间的事件更容易溢出。
  - 更新下载期间约每 150ms 推一条 `update_status`，最终的 `restarting` / `error` 或 `state_changed` 可能永久丢失。
  - 修复：丢事件时关闭该订阅，让客户端重连并拿到新 snapshot；或使用 `ResponseController.SetWriteDeadline`。
- [x] **`R2-L-12` [Batch 2] [Go] Poller 与 ContinuationSyncer 调用 tmux 无超时** — PR #47
  - `internal/tmux/client.go:155-166` 的 `exec.CommandContext` 没有默认超时。
  - `cmd/agentmux/main.go:155-160` 传入的是根 ctx，`internal/state/machine.go:495, 1839` 和 `internal/tree/continuation_sync.go:93, 104` 都直接使用它。
  - 一次 tmux 挂起，就会让 Layer 2/3 检测、拓扑广播和续接同步永久静默停止。
  - 修复：每次调用包一层 2–5s 的 `context.WithTimeout`。
- [x] **`R2-L-13` [Batch 2] [Go] `SyncOnce` 用过期快照写回 AgentsView，并只按 id 标记 synced** — PR #47
  - `internal/tree/continuation_sync.go:168-174` 与 `internal/store/sqlite.go:434-446`（`WHERE id=?`）：若用户在推送期间改父或删除关联，或 `Build`（`internal/tree/projection.go:197-209`）并发改写了同一行的 child，新值会被标为 synced 却从未推送到 AgentsView。
  - 修复：UPDATE 附带 `AND parent_av_session_id=? AND child_av_session_id=?`，做比较再更新。
- [x] **`R2-L-14` [Batch 2] [Go] #33 的“标记未读”会被 Layer 3 输出冲掉** — PR #47
  - `internal/state/machine.go:1547-1549, 1908-1910` 的两处 Layer 3 转换仍传 `unread=false`（Hook 的 pre/post_tool 已改为保留 `unreadDone`）。
  - 对持续输出的 other 终端（日志、htop、构建）标记未读后，下一次输出即变为 working，未读数减一，JumpNext 跳过它。
  - 修复：这两处改为传 `rec.unreadDone`。

### Batch 3：桌面端
- [x] **`R2-L-15` [Batch 3] [Desktop] `save_desktop_config` 已落盘并广播后才重建主窗口，重建失败时整体返回 Err** — PR #41
  - `desktop/src-tauri/src/lib.rs:756-758`：例如等待旧窗口销毁超过 5s，UI 显示“保存失败”，但配置已保存、SSE 已重连，旧 main 已销毁，新 main 却没有建出来。
  - 再点一次“保存并打开”可以自愈。
  - 修复：重建失败不传播为保存失败，单独返回 warning，并在后台补建 main。
- [x] **`R2-L-16` [Batch 3] [Desktop] 任何配置写入都会中断并重建 SSE 连接** — PR #41
  - `desktop/src-tauri/src/sse_client.rs:114-127` 对 `config_rx.changed()` 无条件取消当前连接；`lib.rs:749, 924` 每次保存（包括只改通知开关）和“跳过此版本”都会 `config_tx.send`。
  - 断开期间的 `state_changed` 会丢失（服务端不重放），每次重连还会触发一次服务端完整 `Build`，与 `R2-M-01` 叠加。
  - 修复：只在 `remote_url` / `auth_token` / `ca_cert_path` 变化时重连；通知开关在每个事件发生时实时读取。
- [x] **`R2-L-17` [Batch 3] [Desktop] 动态授予的 remote origin 权限永不回收，main 窗口无导航白名单** — PR #41
  - `desktop/src-tauri/src/lib.rs:284-310` 只增不减：`remote_url` 从 A 改为 B 后，A 在进程生命周期内仍对 main 保留 `start_desktop_update`、`open_external_url` 等权限。
  - main builder（`lib.rs:497-511`）没有 `on_navigation`。
  - 与 `R2-M-09` 一并修复：按标识移除旧 capability，或改 URL 后重启生效。
  - 实现说明：Tauri 2.13 的 `RuntimeAuthority` 只有 `add_capability`，无法在运行时移除；改为由 main 的 `on_navigation` 白名单（当前 remote origin + 静态可信 origin）保证旧 origin 无法再载入 main，旧授权因此不可达，进程重启后彻底消失。
- [x] **`R2-L-18` [Batch 3] [Desktop / Repo] `desktop/src-tauri/gen/schemas` 自 M4 提交后从未更新** — PR #41
  - 构建后 `acl-manifests.json`、`capabilities.json`、`desktop-schema.json`、`windows-schema.json` 4 个文件出现修改。已提交的 `capabilities.json` 仍是旧版 `default` 能力（main + remote URL + 全量权限），与实际 `capabilities/*.json` 不一致，容易误导审阅者。
  - 修复：提交重新生成的文件，或将该目录加入 `.gitignore`。

### Batch 4：Web 前端
- [x] **`R2-L-19` [Batch 4] [Web] 树节点行的 Enter/Space 处理吞掉了行内按钮与菜单项的键盘激活** — PR #40
  - `web/src/lib/components/TreeNodeItem.svelte:192-197`：菜单 DOM（`:317`）、“设为未读”快捷按钮（`:280-291`）等都是行的后代。在这些按钮上按 Enter 不会激活按钮，只会选中节点。
  - 修复：处理函数开头加 `if (e.target !== e.currentTarget) return;`。
- [x] **`R2-L-20` [Batch 4] [Web] 粘贴时图片优先于文本** — PR #40
  - `web/src/lib/utils/terminalKeys.ts:232-251` 先找 `image/*` 再找文本。从 Word、Excel、飞书等复制文本时（剪贴板同时带有位图），会变成上传 PNG 并插入路径。
  - 修复：`text/plain` 非空时优先文本，只有没有文本时才走图片上传。
- [x] **`R2-L-21` [Batch 4] [Web] 更新下载期间一次状态轮询失败，12s 后即强制刷新页面** — PR #40
  - `web/src/lib/stores/app.svelte.ts:1640-1650` 一次失败就进入 `beginRestartWait`；健康检查正常但版本未变时，在 `:1686-1691` 执行 `location.reload()`，所有终端断开。
  - 修复：要求连续 N 次失败或健康检查确认离线才进入重启等待；重启等待期间收到 `downloading` 时回退到进度轮询。
- [x] **`R2-L-22` [Batch 4] [Web] 4 个弹窗的 Esc 处理未检查输入法组字状态** — PR #40
  - `RenameModal.svelte:42`、`ReparentModal.svelte:132`、`WorkspaceModal.svelte:208`、`SettingsModal.svelte:447` 缺少 `isComposing` / `keyCode === 229` 判断。
  - 用中文输入法按 Esc 取消候选词会直接关闭弹窗、丢失内容。ReparentModal 现在主打中文标题搜索，触发概率更高。
  - 修复：参照 `deriveModalKeys.ts` 的防护方式。
- [x] **`R2-L-23` [Batch 4] [Web] 通知点击定位与待聚焦目标残留** — PR #40
  - (a) `web/src/lib/stores/app.svelte.ts:2421` 的 `focusNodeByKey` 只传 node_key，没有 tmux 回退，节点 key 从 `tmux:` 升级为 `av:` 后无法跳转。
  - (b) `pendingFocusTarget`（`:2177` 写入，`:1885-1897` 只有命中时清除）永不过期，且存的是会被 tmux server 重启复用的 `$N`；之后出现同 id 的新会话会被自动选中，并切换工作区、把筛选重置为 all。
  - (c) `authGate.ts:52-60` 不清理 `#focus=` hash，每次 reload 都会重新跳到旧目标。
  - 修复：传入 tmux 回退参数；`pendingFocusTarget` 加 TTL；跳转后清理 hash。
- [x] **`R2-L-24` [Batch 4] [Web] ReparentModal 空查询时按 Enter 直接提交第一个候选** — PR #40
  - `web/src/lib/components/ReparentModal.svelte:74-86`：`activeIndex` 默认为 0，`!selectedItem && item` 成立即选中并提交；同时不检查 `submitting` 和 `e.repeat`。
  - 打开弹窗后误按 Enter，会把节点挂到树中第一个、通常毫不相关的会话下（旧版在空查询时会提示用户选择）。
  - 修复：要求显式点选或用方向键移动过才提交，并补上 `submitting` / `repeat` 判断。
- [x] **`R2-L-25` [Batch 4] [Web] ReviveModal 提交中可被关闭，失败被静默吞掉** — PR #40
  - `web/src/lib/components/ReviveModal.svelte:113-117`：Esc 在提交中仍返回 `close`；`:132` 点击背景也可关闭。弹窗关闭后，`executeRevive` 的错误只写进已卸载组件的 `errorText`，用户看不到任何提示。
  - 修复：提交中禁止关闭（参照 RelationDropModal），或在 store 层调用 `reportActionError`。
- [x] **`R2-L-26` [Batch 4] [Web] URL 中的 token 无效时不回退到本地已存的有效 token** — PR #40
  - `web/src/lib/components/AuthGate.svelte:187`：`candidate = urlToken || stored`，URL token 校验失败后不会再尝试本地 token。打开带过期 token 的旧链接会卡在登录页，输入框还预填了坏 token。
  - 修复：URL token 校验失败时，再用本地存储的 token 校验一次。

---

## 四、新需求

### - [x] `R2-F-01` [Batch 5] [Go + Web] tmux 会话档案与崩溃恢复：持久化每个 tmux 会话的名称、启动命令和 Agent 会话 ID，tmux server 意外退出后可一键恢复 — PR #50, PR #51

**背景**：`R2-H-01` 解决的是“agentmux 重启时连带杀掉 tmux”。但 tmux server 本身也可能因崩溃、OOM 或主机重启而退出，此时现有实现几乎留不下任何可用于恢复的信息。

**现状（基于 `7265396` 核实）**：

| 信息 | 当前存储位置 | tmux server 退出后 |
|---|---|---|
| 会话名 | 只在 tmux 内存中 | 丢失 |
| 项目名、命名来源 | tmux 会话选项 `@cc_project` / `@agentmux_name_origin`（`internal/tmux/client.go:18-19, 346-354`） | 丢失 |
| 工作目录 | 每次从 tmux pane 实时读取 | 丢失（AGY/Claude 可从 AgentsView 查回） |
| 启动命令 | `BuildLaunchPlan` 的结果直接交给 `NewSession`，不落盘（`internal/server/handlers_tree.go:125/148` 派生、`:305/329` 复活） | 丢失 |
| Agent 会话 ID | SQLite `runtime_states` | 会话消失后的下一轮同步即被删除（`internal/state/machine.go:739-765`，`prunedKeys` → `enqueueDeleteLocked`） |
| 已收起状态 | SQLite `hidden_sessions` | 被 GC 删除（`internal/tree/projection.go:659` → `internal/store/sqlite.go:525`） |
| 工作区成员 | SQLite `workspace_members`，按 `(tmux_session_id, tmux_created_at)` 关联 | 行还在，但永远对不上新会话，成为孤儿 |
| 恢复入口 | Ghost 节点只作为在线节点的祖先生成（`buildGhostNode`，`internal/tree/projection.go:420`，仅由 `ensureAncestorChain` 调用） | 没有在线节点时，界面上没有任何复活入口 |

**设计要点**：
1. **新增会话档案表（如 `session_archive`）**：每个 tmux 会话一行，按 `(tmux_session_id, tmux_created_at)` 唯一标识。字段包括：
   - 会话名、命名来源、项目名、工作目录
   - agent 类型、账号（profile）、`av_session_id` / `raw_cid`
   - 启动命令与启动模式、是否已收起、父会话 `parent_av_session_id`
   - 首次 / 最后一次见到的时间、状态、结束时间与原因
2. **写入时机**：
   - 通过 AgentMux 派生、复活、新建时立即写入，包括原始启动命令。
   - Poller 每轮更新会变化的字段：改名、工作目录、后来才识别出的会话 ID、收起状态。
   - 用户在外部手动 `tmux new` 创建的会话，同样由 Poller 记录。这类会话的启动命令未知，可从 `/proc/<pid>/cmdline` 补录作参考。
3. **会话消失时不删行，只改状态**：
   - tmux server 整体不在（明确的 `no server running`，所有会话同时消失）：标为 `lost`，可恢复。
   - server 仍在、只有单个会话消失（Agent 正常退出或用户手动关闭）：标为 `exited`。
   - 用户在界面上销毁：标为 `killed`，不参与恢复。
   - 已结束的记录按保留期（如 30 天）清理。
   - `runtime_states`、`hidden_sessions`、`workspace_members` 的清理逻辑需要相应调整：恢复前保留、恢复后迁移到新的 tmux 身份。
4. **恢复规则**：
   - **AGY / Claude 不重放原始命令**：原始命令可能带初始提示词，重放会把任务重新执行一遍。应使用记录的账号执行 `--resume <raw_cid>`（复用 `BuildLaunchPlan` 的 `ResumeCID` 分支及 #34 的账号识别与复活确认逻辑）。Claude 的会话 ID 识别已在 PR #32（H-04）中实现。
   - **shell / other 只在原工作目录开新 shell**：原命令仅作参考展示，不自动执行，避免重复执行有副作用的命令。
   - 同时恢复会话名、项目名、命名来源、收起状态，并把工作区成员关系重新绑定到新的 `(tmux_session_id, tmux_created_at)`。AGY/Claude 会话的节点键为 `av:<会话ID>`，恢复后保持不变，状态与父子关系可自然衔接。
   - 名称冲突（同名会话已存在）时自动追加后缀。
5. **界面**：
   - 存在 `lost` 记录时，显示“可恢复会话”面板或提示条，支持全部恢复与勾选恢复。
   - 启动时自动恢复做成偏好设置，默认关闭。

**约束与依赖**：
- 一个 tmux 会话有多个窗口或 pane 时，只恢复 Agent 所在 pane，其余布局与内容不保存，需在界面上说明。
- 必须先完成 `R2-H-01`（`KillMode`），否则 agentmux 自身重启就会频繁制造 `lost` 记录。
- 与 `R2-M-04` 共用 `tmux_created_at` 持久化；与 `R2-L-12` 配合。只有明确的 `no server running` 才判定为 `lost`，临时连接错误、超时不得触发（参考 `internal/tmux/client.go:209` `isNoServerError` 的现有分类）。
- 新表通过 `CREATE TABLE IF NOT EXISTS` 引入；若改动已有表，需补 `ALTER TABLE` 迁移（参照 `child_detected_at`）。

**验收标准**：
- 手动 `tmux kill-server` 后，界面出现可恢复列表；一键恢复后，会话名、项目、工作区归属、收起状态、父子关系完整，AGY/Claude 对话通过 `--resume` 接续。
- 用户在界面上销毁的会话不出现在可恢复列表中。
- agentmux 进程重启（包括自更新）不丢失档案，也不产生误判的 `lost` 记录。
- 补充单元测试：档案写入与更新、三种结束状态的判定、恢复命令的生成（不重放初始提示词）、工作区与收起状态的迁移。

- **实现说明（PR #50 后端，PR #51 界面）**：
  - **档案**：新表 `session_archive`，以 `(tmux_session_id, tmux_created_at)` 唯一。派生、复活、新建时立即写入（含启动命令）；Poller 有变化才更新；外部创建的会话从 `/proc/<pid>/cmdline` 补录参考命令。
  - **结束判定**：会话从列表中消失后，用新的 `tmux list-sessions` 复查。tmux 明确报告 no server running 才标 `lost`；server 还在则标 `exited`；界面销毁标 `killed`（覆盖前两者，永不恢复）。超时和其他错误一律不改状态，所以 agentmux 重启 / 自更新、tmux 卡死都不会误判。结束记录保留 30 天。
  - **恢复**：AGY / Claude 用选定、磁盘识别或记录的账号执行 `--resume <raw_cid>`，不重放原命令；没有会话 ID 时不带提示词直接启动。shell / other 在原目录（不存在时退回项目目录或家目录）开新 shell。名称、`@cc_project`、命名来源、收起状态一并恢复，同名冲突时手动名追加 `-2`、自动名取下一个编号。工作区成员和未同步的 pending continuation 迁移到新身份，`av:` 键不变。
  - **界面**：提示条、侧边栏"可恢复"入口、恢复对话框（全部恢复 / 勾选恢复 / 忽略，AGY 账号可改），并说明只恢复 Agent 所在 pane。设置页提供"启动时自动恢复"（默认关闭）。
  - **未做**：`runtime_states` 没有迁移，恢复后的 Agent 从 idle 开始，由 hook / poller 重新识别状态。

---

## 五、复核结论与已排除项

### 上一轮修复的复核（确认正确，未发现回退）
- **H-06**：Desktop `notify.rs:73-90` 两边 tmux id 都非空时严格按 tmux 比较；Web 与 Go 侧同步修复有效。
- **H-03**：WS 读上限 4 MiB，前端按 16 KiB 分块发送。
- **H-11**：重启顺序改为 stop → Shutdown → wait → 关库。
- **M-02、M-09、L-12、L-16、L-18**：逻辑正确。
  - L-12：上传清理按 mtime 淘汰，会保留本次上传的文件；缓存淘汰无竞态。
- **H-08**：用 `untrack` 修复，有效。
- **M-11**：`onclose` 增加 `ws !== socket` 判断，有效。
- **L-10**：resize 控制器完整清理监听与光标。
- **认证锁屏**：TerminalPane 会暂停并恢复 WS，各弹窗 Esc 先检查 `authLocked`，锁屏遮罩位于所有弹窗之上。
- **Go 持久化与识别**：
  - `child_detected_at` 迁移对已有库幂等，有回填。
  - `assignLiveNodeKeys` 的 key 分配正确。
  - Claude P1 文件读取的 `procStart` 校验已对照真机 `/proc` 核实。
  - AGY 按磁盘识别 profile 无共享可变状态。
  - `RemoveWorkspaceMembers` 的 created_at 限定、`SetNowFunc` 竞态修复正确。
  - `NaturalLess` 与 `compareTreeNodes` 满足严格弱序。
- **#33 标记未读**：标记后挂起心跳与焦点同步，节点回到非待处理状态后自动解除，逻辑自洽（Layer 3 冲掉标记的问题见 `R2-L-14`）。
- **#36 拖拽建立关系**：
  - 防环：拖到自身由 `canDropOn` 拒绝；拖到子孙或同 av 副本由 `collectExcludedReparentSets` 在完整树上拦截。
  - 事件：dragover/drop 不会冒泡到父行；dragstart 时插入提示条导致行下移，headless Chrome 实验表明拖拽不会因此被取消。
- **桌面端接口一致性**：
  - 命令参数 camelCase 写法、事件名（focus-node、window-focus、update-status、notification-status、settings-reload）一致。
  - `build.rs`、`generate_handler!`、capabilities 三方命令列表一致。
- **桌面端锁**：未发现 std 锁跨 `.await`；`main_window_lock` 为 tokio Mutex；updater 加锁顺序全局一致；`WindowOpenGuard` / `RecreateGuard` / `OpGuard` 均在 Drop 时复位。

### 已排除或降级的疑似项
- **“跳过此版本”后设置页仍显示可更新**：设计如此，不列入。`evaluate_release`（`update.rs:364`）本来就不把 skip 计入 `update_available`，skip 只抑制自动弹窗（`should_prompt_user`）。唯一的副作用是设置页“自动更新”按钮仍会直接安装已跳过的版本，可在 Batch 3 顺带确认是否符合预期。
- **服务端其余安全检查无问题**：
  - token 比较使用 `subtle.ConstantTimeCompare`；服务端不记录 query token。
  - 上传文件名由服务端生成，并有大小限制。
  - 自更新只从 tar 中提取单个 `agentmux` 文件，无 zip-slip；先校验 SHA256 再原子替换。
  - 下载 URL 有 host 白名单，重定向也会校验。
  - WS 写操作有互斥锁；`config.Save` 为原子写。
- **`/api/fs/dirs` 可浏览任意目录**：需要鉴权，属于设计如此。

### 上一轮（基于 `687da9d`）25 项发现的去向

| 旧编号 | 本轮状态 | 新编号 |
|---|---|---|
| #1 KillMode | 仍存在 | `R2-H-01` |
| #2 Build 吞拓扑 | 仍存在 | `R2-M-03` |
| #3 tmuxCreatedAt | 仍存在，被 #33 放大 | `R2-M-04` |
| #4 PTY 重绘误判 | 仍存在 | `R2-M-07` |
| #5 working 卡住 | 仍存在 | `R2-L-10` |
| #6 SSE 丢事件 | 仍存在 | `R2-L-11` |
| #7 检查更新无超时 | 部分存在，新增 409 阻塞 | `R2-L-01` |
| #8 tmux 无超时 | 仍存在 | `R2-L-12` |
| #9 SyncOnce 过期写回 | 仍存在，新增并发路径 | `R2-L-13` |
| #10 Claude idle_prompt | 已真实可达，升级为 Medium | `R2-M-06` |
| #11 桌面 watcher 竞态 | 仍存在（描述已修正） | `R2-M-08` |
| #12 SSE 首帧超时 | 仍存在，被 L-18 放大 | `R2-M-01` |
| #13 保存配置报错 | 仍存在 | `R2-L-15` |
| #14 跳过版本不刷新 | 设计如此，不列入 | — |
| #15 终端抢焦点 | 仍存在，影响面扩大 | `R2-M-10` |
| #16 行 keydown 吞按钮 | 仍存在 | `R2-L-19` |
| #17 粘贴图片优先 | 仍存在 | `R2-L-20` |
| #18 单次轮询失败刷新 | 仍存在 | `R2-L-21` |
| #19 输入法 Esc | 部分存在（4 个弹窗） | `R2-L-22` |
| #20 通知跳转残留 | 仍存在 | `R2-L-23` |
| #21 同源 XSS → shell | 仍存在 | `R2-M-02` |
| #22 Hook 跨站伪造 | 仍存在，更易利用 | `R2-L-02` |
| #23 origin 权限不回收 | 仍存在，与 `R2-M-09` 叠加 | `R2-L-17` |
| #24 wt.sh 命中旧 PR | 仍存在 | `R2-L-09` |
| #25 gen/schemas 过期 | 仍存在 | `R2-L-18` |
