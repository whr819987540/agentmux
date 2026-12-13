# AgentMux 全量代码审查与隐藏 Bug 清单

- **审查基线**：`main` @ `8d87e14` (`v0.2.8`)
- **审查日期**：2026-12-13
- **审查范围**：Go 服务端（`cmd/`、`internal/`）、Web 前端（`web/src/`）、Rust/Tauri 桌面端（`desktop/src-tauri/`、`desktop/crates/agentmux-core/` 及 `tauri 2.13.0` / `tauri-runtime-wry 2.13.0` / `wry 0.58.2` 源码）、运维与 CI（`deploy/`、`scripts/`、`.github/workflows/`）
- **基线测试状态**：全部通过
  - Go：`go vet ./... && go test -race ./...`（11 个含测试包全部 OK）
  - Web：`cd web && npm run check && npm test`（`svelte-check` 0 errors/warnings，Vitest 8 文件 75/75）
  - Rust：`cd desktop && cargo test -p agentmux-core`（30/30）
  - Scripts：`python3 -m unittest discover -s scripts -p 'test_*.py' -v`（8/8）

> **使用说明（串行修复跟踪）**
> 本文档按模块与风险聚合为 **5 个串行修复批次（Batch 1 – Batch 5）**。每个修复 PR 合并前，请将本批次已完成项的复选框更新为 `- [x]` 并注明 PR 号，便于下一会话核对进度。

---

## 修复批次总览

| 批次 | 主题范围 | 包含条目 | 涉及主要目录 |
|---|---|---|---|
| **Batch 1** | Desktop / Rust 桌面端稳定性（死锁、窗口重建、SSE、更新器、Toast、退出行为） | `H-01`, `H-02`, `H-09`, `H-10`, `M-03`, `M-13`, `L-09`, `L-11`, `L-15` | `desktop/src-tauri/`, `desktop/crates/agentmux-core/` |
| **Batch 2** | Go 后端核心状态机、投影树、tmux 采集与持久化一致性 | `H-06`(Go), `H-07`, `M-01`(Go), `M-04`, `M-05`, `M-06`, `M-07`, `M-08`, `L-01`, `L-02`, `L-03`, `L-05`, `L-06`, `L-13`, `L-17` | `internal/state/`, `internal/tree/`, `internal/tmux/`, `internal/store/`, `internal/server/handlers_tree.go`, `internal/provider/agy.go` |
| **Batch 3** | Go 终端 PTY/WS/OSC、自更新重启、配置与 CI/脚本 | `H-03`, `H-05`, `H-11`, `M-02`, `M-09`, `L-04`, `L-08`, `L-12`, `L-16`, `L-18` | `internal/pty/`, `internal/server/handlers_pty.go`, `internal/server/handlers_update.go`, `internal/updater/`, `cmd/agentmux/`, `internal/config/`, `internal/agentsview/`, `scripts/`, `.github/workflows/`, `web/src/lib/components/TerminalPane.svelte` |
| **Batch 4** | Web 前端状态、鉴权、弹窗、终端生命周期与跨端事件匹配 | `H-06`(Web/Desktop), `H-08`, `M-01`(Web), `M-10`, `M-11`, `M-12`, `M-14`, `L-09`(Web), `L-10`, `L-14`, `L-19` | `web/src/`, `desktop/crates/agentmux-core/src/notify.rs` |
| **Batch 5** | 专项增强：Claude Code 会话身份探测与全链路打通 | `H-04`, `L-07` | `internal/provider/claude.go`, `internal/tree/`, `internal/state/`, `internal/server/` |

---

## 一、Critical / High 严重度（11 项）

### - [x] `H-01` [Batch 1] [Desktop / Rust] 4 个同步 `#[tauri::command]` 直接构建 `WebviewWindow`，在 Windows WebView2 下触发重入死锁（`wry#583`）— PR #24
- **位置**：
  - `desktop/src-tauri/src/lib.rs:277-285` (`ensure_main_window`)
  - `desktop/src-tauri/src/lib.rs:313-319` (`open_settings_window`)
  - `desktop/src-tauri/src/lib.rs:346-352` (`open_update_window`)
  - 同步命令入口：`lib.rs:369-405` (`save_desktop_config`)、`lib.rs:478-495` (`open_settings_dialog`, `open_main_window`)、`lib.rs:568-571` (`open_update_dialog`)
- **根因**：Tauri 2.13.0（`tauri-2.13.0/src/webview/webview_window.rs:115-116`）明确标注：在 Windows 的同步 command 或事件回调中调用 `WebviewWindowBuilder::build()` 会在 WebView2 COM 回调内部重入消息泵 `webview2_com::wait_with_pump` 引发死锁，必须改用 `async` command 或独立线程建窗。
- **触发条件与影响**：首次启动在设置页点「保存并连接」（`open_main_window`），或在主窗口点击打开桌面设置/桌面更新弹窗（`open_settings_dialog` / `open_update_dialog`）时，Windows WebView2 可直接卡死整个客户端进程。
- **修复方向**：将上述 4 个建窗 command 改为 `async fn`（确保 `WebviewWindowBuilder::build()` 在 Tokio 后台线程调用），并核查托盘回调建窗是否也应派发到异步任务执行。

### - [x] `H-02` [Batch 1] [Desktop / Rust] `ensure_main_window(..., recreate: true)` 确定性触发 `WindowLabelAlreadyExists("main")` 并误杀现有主窗口 — PR #24
- **位置**：`desktop/src-tauri/src/lib.rs:263-285` (`ensure_main_window`)、`lib.rs:391-402` (`save_desktop_config`)、`desktop/src-tauri/ui/settings.html:599-610`
- **根因**：`tauri-runtime-wry-2.13.0/src/lib.rs:2183-2190` 中 `existing.destroy()` 永远异步入队 `WindowMessage::Destroy`，`"main"` 直到事件循环处理 `Destroy` → 系统销毁窗口 → `WindowEvent::Destroyed` 后才从 `windows_lock()` 移除。紧随其后调用 `WebviewWindowBuilder::new(app, "main", ...).build()` 必然命中 `tauri-2.13.0/src/manager/window.rs:70-72` 返回 `WindowLabelAlreadyExists("main")`。
- **触发条件与影响**：主窗口已存在时，在设置页修改 `remote_url` 或 `auth_token` 并保存，必然报错 `"a window with label 'main' already exists"`；且已入队的 `Destroy` 在命令返回后仍会关闭现有主窗口。
- **修复方向**：等待现有 `"main"` 窗口的 `WindowEvent::Destroyed` 通知（带超时）后再以 `"main"` 重建；或优先评估更新 `localStorage` + 原地导航（如仅 token 变化）与销毁等待重建的组合方案。

### - [x] `H-03` [Batch 3] [Go + Web] PTY WebSocket 未调用 `SetReadLimit`，粘贴超过 32 KiB 文本直接断连丢数据 — PR #30
- **位置**：`internal/server/handlers_pty.go:40-64` (`handlePTYWebSocket`)、`internal/pty/manager.go:331-345` (`BridgeWebSocketWithOptions`)、`web/src/lib/components/TerminalPane.svelte:135-152` (`handlePasteEvent`)
- **根因**：全仓未对 `github.com/coder/websocket` 连接调用 `conn.SetReadLimit(...)`，默认单帧读取上限仅 **32,768 字节**。前端 `handlePasteEvent` 调用 `term?.paste(payload.text)` 后经 `terminal.onData` 单帧发送整段二进制文本。
- **触发条件与影响**：粘贴 >32 KiB 文本（约 1.1 万中文字符或一段长日志/Diff）时，`conn.Read(bridgeCtx)` 直接返回 `ErrMessageTooBig` 并以状态码 `1009` 关闭 PTY WebSocket，粘贴内容丢失且终端闪断重连。
- **修复方向**：服务端在 `handlePTYWebSocket`（或 `BridgeWebSocketWithOptions`）设置合理的 `conn.SetReadLimit`（如 `2 << 20` 或 `4 << 20`），同时前端发送超大文本时也可按块（如 16 KiB）分片发送避免阻塞单帧。

### - [x] `H-04` [Batch 5] [Go] `ClaudeProvider.InspectPane` 未提取 `RawCID`/`AVSessionID`，导致 Claude 的 Hook、派生同步与 Ghost 复活三条链路全部失效 — PR #32
- **位置**：`internal/provider/claude.go:72-82` (`InspectPane`)、`claude.go:111-145` (`ParseHook`)、`internal/tree/continuation_sync.go:138-155` (`SyncOnce`)、`internal/server/handlers_tree.go:162-181` (`handleDeriveSession`)、`handlers_tree.go:249-305` (`handleReviveSession`)、`internal/state/machine.go:450, 882-902, 1389`
- **根因**：`ClaudeProvider.InspectPane` 仅设置 `AgentType: "claude"` 与 `Profile`，从未填充 `det.RawCID` 或 `det.AVSessionID`，而系统其余模块均按 `AVSessionID = "claude-code:<session_id>"` 关联：
  1. `POST /api/hooks/claude` 无法匹配任何活跃 tmux 会话，新建 `tmuxSessionID == ""` 孤儿记录（不持久化、`isCanonicalLiveLocked == false` 不通知、30s 后被 `syncLiveSessions` 清理）；
  2. 从历史会话派生 Claude 子会话写入 `pending_continuations` 后，因 `ChildAVSessionID` 恒为空在 `SyncOnce` L153 永远 `continue`（连超时都不走），永久显示旋转 `↻`；
  3. 复活 Claude Ghost（`claude --resume <cid>`）后无法反查原 `av_session_id`，分裂为独立 `tmux:$id:...` 根节点而原 Ghost 仍离线。
- **修复方向**：先调研宿主机 Claude Code 实际进程形态（`claude` 二进制/node 进程、`--resume` 参数、`/proc/<pid>/fd` 打开的 `~/.claude/projects/.../<session_id>.jsonl`、以及 Hook payload / 环境变量 `$TMUX_PANE` 关联机制），补充稳定的 `RawCID`/`AVSessionID` 探测与 `MatchCommand` 识别，并编写端到端单测。

### - [x] `H-05` [Batch 3] [Go + Web] `DetachOtherClients` 或外部 `tmux attach -d` 被误判为 `session_ended`，永久锁死 Web 终端 — PR #30
- **位置**：`internal/pty/manager.go:315-327` (`BridgeWebSocketWithOptions`)、`web/src/lib/components/TerminalPane.svelte:202-208, 228-231`
- **根因**：`tmux attach-session` 退出导致 `sess.Read` EOF 时，服务端不区分“tmux 会话已结束”与“当前 attach 客户端被其他客户端踢掉（如开启 `detach_other_clients` 或 SSH 中运行 `tmux attach -d`）”，一律发送 `{"type":"closed","reason":"session_ended"}`。前端置 `sessionEnded = true` 停用自动重连，且 `#key selectedTmuxSessionID` 未变、界面无重连按钮，用户必须切去其他会话再切回。
- **修复方向**：服务端在 `sess.Wait()` 后检查目标 `tmuxID` 是否仍存在于活跃 tmux 会话中：若仍存活则发送 `reason: "detached"`（不广播 `session_ended`）；前端收到 `detached` 时展示明确提示与「重新连接」按钮（不自动死循环抢占，也不永久锁死）。

### - [x] `H-06` [Batch 2 + Batch 4] [Go + Web + Desktop] 多会话共享同一 `av_session_id` 时触发 Svelte 崩溃、Hook 劫持、误删主会话 SQLite、三端焦点/事件误匹配 — PR #29 (Go) + PR #31 (Web/Desktop)
- **位置**：
  - Go：`internal/tree/projection.go:108-130` (`ScanLiveSessions`)、`projection.go:310-334` (`Build`)、`internal/state/machine.go:424-435` (`syncLiveSessions`)、`machine.go:635-684` (`upsertLiveRecordLocked`)、`machine.go:810-830` (`SnapshotStates`)、`machine.go:861-866` (`isFocusedLocked`)
  - Web：`web/src/lib/components/TreeSidebar.svelte:341`、`web/src/lib/stores/app.svelte.ts:730-735` (`applyStateChangedToTree`)、`app.svelte.ts:1709-1728` (`isEventForSelectedNode`)
  - Desktop：`desktop/crates/agentmux-core/src/notify.rs:25-42` (`ActiveSession::matches_event`)
- **根因与四重影响**：
  1. `Build()` 对 `collapsedLive` 无条件赋 `nodeKey = "av:" + avID`，两个共享 `av_session_id` 的会话均被收起时 `TreeResponse.Collapsed` 出现重复 `node_key`，展开「已收起」抽屉在 Svelte 5 中抛出 `each_key_duplicate` 崩溃；
  2. 已收起会话若在 `inspected` 中早于活跃会话，会在 `syncLiveSessions` 中抢占 `m.byAV` / `m.avToTmux`，劫持活跃会话全部 Layer 1 Hook 与通知；
  3. 每 2s 的 `ScanLiveSessions()` 跳过 `primaryByAV` 去重，将副本 `$2` 的 `nodeKey` 覆写回 `"av:<id>"`，既导致 `SnapshotStates()` 与 SSE 事件串台，又在下一次 `Build()` 把 `$2` 改回 `tmux:$2:...` 时触发 `machine.go:683` `enqueueDeleteLocked("av:<id>")`，**误删主会话 `$1` 的 SQLite 行**；
  4. Go `isFocusedLocked`、Web `applyStateChangedToTree`/`isEventForSelectedNode`、Desktop `ActiveSession::matches_event` 在双方 `tmux_session_id` 均非空且不等时仍 fallthrough 比较 `av_session_id`，导致焦点抑制与状态更新错乱。
- **修复方向**：
  - Batch 2（Go）：抽取统一的 `assignLiveNodeKeys` 供 `Build()` 与 `ScanLiveSessions()` 共用，优先 `!hidden` 活跃会话占用 `av:<id>`，其余（含重复/与活跃冲突的已收起会话）使用唯一 `tmux:<id>:<created>`；`syncLiveSessions` 第一遍优先非隐藏会话；`isFocusedLocked` 在双方均有非空 `tmuxSessionID` 且不等时直接不匹配。
  - Batch 4（Web + Desktop）：Web 与 Rust 的事件匹配逻辑均在双方 `tmux_session_id` 均非空且不等时直接返回 `false`；`TreeSidebar` 收起列表使用稳定唯一 key（如 `item.tmux_session_id || item.node_key`）。

### - [x] `H-07` [Batch 2] [Go] 投影树祖先链 BFS 中 `frontier = nil` 丢弃 `collapsedPendingParent`，且父节点优先级与建树倒置 — PR #29
- **位置**：`internal/tree/projection.go:248-289` (`Builder.Build`)、`projection.go:524-566` (`ensureAncestorChain`)
- **根因**：
  1. `for _, id := range frontier` 循环内调用 `enqueue(pAV)` 向 `frontier` 追加后，紧接着 L261 执行 `frontier = nil` 将其立即清空。若中间祖先节点是“已收起且尚未被 AgentsView 入库、仅在 `pending_continuations` 中记录了父节点”的节点，`pAV` 及以上的祖先链完全不会拉取；
  2. BFS（L276-282）按 `s.ParentSessionID` → `logicalParent` → `collapsedPendingParent` 解析父节点，而建树 `ensureAncestorChain`（L550-566）优先 `pendingByTmux`（即 `collapsedPendingParent`）覆盖 AV 原父节点。若已收起节点已有旧 AV parent 又在本地被 reparent 到新 parent，BFS 只拉旧 parent 不拉新 parent，导致新祖先链断链或缺失元数据。
- **修复方向**：BFS 使用独立的 `batch := frontier; frontier = nil; frontierSet = make(...)` 消费当前层，并在 BFS 与建树两处保持完全一致的父节点解析优先级（`collapsedPendingParent` 优先于 AV 原父节点）。

### - [x] `H-08` [Batch 4] [Web] `WorkspaceModal` 的 `$effect` 响应式追踪 `appStore.tree.roots` 与 `appStore.workspaces`，后台任意 SSE 事件瞬间清空正在填写的表单 — PR #31
- **位置**：`web/src/lib/components/WorkspaceModal.svelte:14-60`、`web/src/lib/stores/app.svelte.ts:1630-1631, 1971-1997`
- **根因**：表单初始化 `$effect` 未使用 `untrack()`，同步读取了 `appStore.tree.roots`、`editingWorkspace`（派生自 `appStore.workspaces`）和 `appStore.workspaces.length`。弹窗打开期间任意 Agent 触发 SSE `state_changed`/`tree_updated` 都会重跑 `$effect`，瞬间重置名称、备注、颜色、勾选项、搜索词与删除确认状态。
- **修复方向**：仅追踪弹窗打开状态与 `editingWorkspaceId`（或用 `untrack()` 包裹初始化表单字段的读取），避免后台树或工作区刷新重置用户输入。

### - [x] `H-09` [Batch 1] [Desktop / Rust] 桌面端后台 SSE 客户端无连接/读超时与心跳看门狗，TCP 半开后永久丢失所有通知 — PR #24
- **位置**：`desktop/src-tauri/src/sse_client.rs:63-90` (`build_http_client`)、`sse_client.rs:147-189` (`run_single_connection`)；服务端心跳：`internal/state/machine.go:369-383`（每 15s）
- **根因**：`build_http_client()` 未配置 `connect_timeout` / `tcp_keepalive`；`send().await` 与 `stream.next().await` 均无 `tokio::time::timeout`。系统睡眠唤醒、切网或代理静默断链后连接卡死在半开态，设置页仍显示「已连接」，此后彻底丢失 Windows Toast 与任务栏闪烁。
- **修复方向**：配置 `connect_timeout(15s)` 与 `tcp_keepalive(30s)`，对 `send().await` 加连接/首包超时（如 20s），并对 `stream.next().await` 加空闲心跳看门狗（如 45s，覆盖 3 个 15s 服务端心跳周期），超时即主动断开重连并更新诊断状态。

### - [x] `H-10` [Batch 1] [Desktop / Rust] 桌面端更新器 4 处早退卡死 `Checking`、下载流无空闲超时永久持锁、Check/Install TOCTOU 竞态 — PR #24
- **位置**：`desktop/src-tauri/src/updater.rs:119-135` (`build_github_client`)、`updater.rs:166-275` (`check_for_updates_impl`)、`updater.rs:277-317` (`start_install_impl`)、`updater.rs:373-432` (`run_install_task`)、`desktop/src-tauri/ui/update.html:572-573`、`lib.rs:616-620`
- **根因**：
  1. `check_for_updates_impl` 在 L199 广播 `UpdatePhase::Checking` 后，L201 (`build_github_client()?`)、L256 (`resp.bytes().await`)、L258 (`bytes.len() > MAX_API_BYTES`)、L262 (`serde_json::from_slice`) 直接 `return Err` 未回写 `Error` 也不 emit 事件，导致弹窗按钮永久 `disabled`；
  2. `build_github_client()` 仅设了 `connect_timeout(15s)`，L373-400 安装包请求和 `stream.next().await` 无请求/单块空闲超时，网络假死会永久持有 `BusyGuard` 锁死更新器；
  3. `start_install_impl` 不检查 `checking`，`check_for_updates_impl` 写回 `selected`/`status` 前也不复查 `busy`，两者并发时迟到的检查结果会覆盖正在进行的下载/安装状态。
- **修复方向**：统一错误收口（所有错误路径均回写 `UpdatePhase::Error` + `last_error` 并 emit）；为安装包请求与每个 chunk 读取加空闲超时（如 60s）及总时长保护；消除 `checking` 与 `busy` 的 TOCTOU 竞态（检查写回前校验 `!busy`，`start_install_impl` 在 `checking` 期间拒绝或等待）。

### - [x] `H-11` [Batch 3] [Go] 服务端自更新重启先 `httpSrv.Shutdown` 后 `stop()`，有 SSE 在线时必卡满 5 秒超时，且未等 WebSocket/后台协程退出即关库 — PR #30
- **位置**：`cmd/agentmux/main.go:146, 166, 188-205`、`internal/server/handlers_hooks.go:138-196` (`Server.handleEventsSSE`)
- **根因**：`handleEventsSSE` 阻塞于 `<-r.Context().Done()`（来自 `BaseContext` 的 `ctx`），而重启分支先调用 5s 超时的 `httpSrv.Shutdown(shutdownCtx)`（L192）后才调用 `stop()`（L195）取消 `ctx`，导致任意浏览器/桌面端连着 SSE 时每次重启必超时空等 5 秒；此外已 hijack 的 WebSocket 不受 `Shutdown` 约束，未等待后台协程与 PTY 连接退出即 `closeStore()` + `syscall.Exec()` 存在并发竞争。
- **修复方向**：重启分支先调用 `stop()` 取消根 `ctx`（立即唤醒退出所有 SSE、WebSocket PTY 桥接、Poller、ContinuationSyncer 与定期更新器），等待有限宽限期后再执行 `httpSrv.Shutdown` 与 `closeStore()` + `syscall.Exec()`。

---

## 二、Medium 严重度（14 项）

### - [x] `M-01` [Batch 2 + Batch 4] [Go + Web] 外部（非 tmux）Hook 广播未匹配 `state_changed`，持续引发 `/api/tree` 刷新风暴与表单重置 — PR #29 (Go) + PR #31 (Web)
- **位置**：`internal/state/machine.go:882-978, 1389-1406`、`web/src/lib/stores/app.svelte.ts:1971-1979`
- **根因**：在 tmux 外运行的 `agy`（或孤儿 Hook）到达 `HandleHook` 时虽置 `ShouldNotify = false`，但仍广播 `state_changed`（`tmuxSessionID == ""`）。前端收到后无论 `matched` 是否为真都执行 `this.tree = tree`（破坏对象引用）且 `!matched` 时立即触发全量 `GET /api/tree`。
- **修复方向**：后端对无 `tmuxSessionID` 的非托管孤儿记录不广播无意义的 `state_changed`（仅保留在内存供短期 `syncLiveSessions` 合并）；前端仅在 `matched === true` 时更新 `this.tree`，对未匹配且 `tmux_session_id` 为空的事件不做无脑全量刷树（有 `tmux_session_id` 的新会话可防抖刷新）。

### - [x] `M-02` [Batch 3] [Go] `OSCScanner` 将 `OSC 9;4`（进度条）/`OSC 9;9`（目录）穿透 `hasHooks` 误报 `waiting_input`，且 >16 KiB OSC 产生伪 `bell` — PR #30
- **位置**：`internal/pty/osc_scanner.go:81-87, 114-140` (`OSCScanner.Feed`, `parseOSCPayload`)、`internal/state/machine.go:985-1015` (`HandleBellOrOSC`)
- **根因**：
  1. `parseOSCPayload` 对所有 `code == 9` 无条件放行，未过滤 ConEmu / Windows Terminal 进度条 `OSC 9;4;...` 及目录集成 `OSC 9;9;...`，其非空 `Body` 会令 `HandleBellOrOSC` 判定 `isOSC = true` 并穿透 `rec.hasHooks` 保护误切 `waiting_input`；
  2. 超过 16 KiB 的 OSC（如 `OSC 52` 大剪贴板）在 L86 直接退回 `stateNormal` 而非丢弃至配对终止符，结尾 `\x07` 会被误判为独立 `bell`。
- **修复方向**：增加 `stateOSCDiscard` 状态吞掉超长 OSC 直到 BEL/ST；在 `parseOSCPayload` 中过滤 `9;4` / `9;9`（及常见非通知子命令），并补充单测。

### - [x] `M-03` [Batch 1] [Desktop / Rust] `win32.rs` 的 `xml_escape` 未剔除 XML 1.0 非法控制字符，导致 WinRT `XmlDocument::LoadXml` 静默丢弃 Toast 通知 — PR #24
- **位置**：`desktop/src-tauri/src/win32.rs:441-480` (`xml_escape`, `dispatch_toast_on_worker`)、`desktop/crates/agentmux-core/src/notify.rs:135-167`、`internal/pty/osc_scanner.go:81-82`
- **根因**：XML 1.0 仅允许 `0x09` / `0x0A` / `0x0D` 及 `>= 0x20` 的有效 Unicode 标量值。标题、OSC 通知体、Hook 错误文本或 `capture-pane` 摘录若含 `0x00–0x08`、`0x0B`、`0x0C`、`0x0E–0x1F`，`XmlDocument::LoadXml` 会严格拒绝并返回解析错误，直接丢弃通知。
- **修复方向**：在 `xml_escape`（及 `agentmux-core` 通知格式化层，便于非 Windows 单测验证）过滤所有 XML 1.0 非法控制字符。

### - [x] `M-04` [Batch 2] [Go] `Machine.upsertLiveRecordLocked` 在 `nodeKey` 从 `tmux:...` 升级为 `av:...` 时删除旧 SQLite 行却漏写新行 — PR #29
- **位置**：`internal/state/machine.go:561-562, 635-700` (`upsertLiveRecordLocked`)
- **根因**：初始以 `tmux:$id:<ts>` 持久化了状态后，在无新 Hook 到达时通过轮询探测到 `av_session_id`（`recTmux != nil && recAV == nil && oldAV == ""`）。此时 `shouldPersist` 为 `false`，L682-684 删除了旧 `tmux:...` 行，但 L685 因 `shouldPersist == false` 未持久化新 `av:...` 行，服务重启即丢状态。
- **修复方向**：当 `oldNodeKey != "" && oldNodeKey != rec.nodeKey` 时同步置 `shouldPersist = true`。

### - [x] `M-05` [Batch 2] [Go] `Machine.upsertLiveRecordLocked` 合并 `recAV` 泄漏 `byTmux`/`tmuxToAV` 与 SQLite 旧键，切换至被占 AV 未清旧态，首轮 Poller 前 Hook 丢通知 — PR #29
- **位置**：`internal/state/machine.go:533-572, 600-616, 1389`
- **根因**：
  1. L558 `removeRecordLocked(recAV)` 未清理 `m.byTmux[recAV.tmuxSessionID]`、`m.tmuxToAV[recAV.tmuxSessionID]` 及旧 `recAV.nodeKey`（若与 `rec.nodeKey` 不同）的 SQLite 行，导致僵尸映射永久滞留；
  2. L600 `if recTmux != nil && recAV == nil` 在 `recTmux` 切换到一个已有其他 live tmux 占用的 `AVSessionID` 时不进入清理逻辑，残留旧对话状态；
  3. 新会话在首轮 2s Poller 关联 `av -> tmux` 前触发的 `waiting_input`/`done` Hook 因 `tmuxSessionID == ""` 导致 `ShouldNotify = false`，合并后仅发 `tree_updated` 不补发 `state_changed`，丢失首轮通知。
- **修复方向**：合并摘除 `recAV` 时完整清理别名映射与旧 SQLite 键；将切换对话清理条件覆盖 `avOwnedByOtherLiveTmux` 场景；合并发现待通知态（`waiting_input`/`done`）首次绑定 canonical live tmux 时补发 `state_changed`。

### - [x] `M-06` [Batch 2] [Go] `AGYProvider.ParseHook` 缺少路径提示时默认 `ProfileID = "agy"`，覆写 `agy2`/`agy3`/`agy4` 的 `rec.profileID` — PR #29
- **位置**：`internal/provider/agy.go:596-608` (`ParseHook`)、`internal/state/machine.go:906-908` (`HandleHook`)
- **根因**：`ParseHook` 默认 `profileID := "agy"`，仅当 `transcriptPath`/`artifactDirectoryPath` 匹配硬编码 `agy-profiles/acc(\d+)` 时才覆盖。非主账号触发不含这两个路径字段的 Hook（或自定义了 `AGYProfilesDir`）时，会将 `rec.profileID` 覆写为 `"agy"`。
- **修复方向**：未从路径明确解析出 profile 时让 `sig.ProfileID` 保持为空（或仅在 `rec.profileID == ""` 时回退 `"agy"`），避免覆盖 `InspectPane` 已识别的多账号归属；同时匹配自定义 `p.profilesDir`。

### - [x] `M-07` [Batch 2] [Go] `sortTreeRecursive` 在同级混合 `ghost` 与 `live` 节点时违反严格弱序传递性 — PR #29
- **位置**：`internal/tree/projection.go:1041-1077` (`sortTreeRecursive`)
- **根因**：仅当 `a.Kind == "ghost" && b.Kind == "ghost"` 时按 `StartedAt` 比较，其余组合（`ghost` vs `live`、`live` vs `live`）回退按 `Title` 比较，可构造非传递环 `G1 < G2 < L1 < G1`，违反 `sort.SliceStable` 前提导致列表顺序跳动。
- **修复方向**：对所有节点建立满足严格弱序的总排序键（例如先按组别/类型分区再各自按既定规则排序，或统一排序字段）。

### - [x] `M-08` [Batch 2 + Batch 4] [Go + Web] 对普通 `shell`/`other` 会话执行「设为子会话」会写入永不超时的 `pending_continuation` — PR #29 (Go) + PR #31 (Web)
- **位置**：`web/src/lib/components/TreeNodeItem.svelte:317-324`、`internal/server/handlers_tree.go:529-532` (`handlePutContinuation`)、`internal/tree/continuation_sync.go:153-187` (`SyncOnce`)
- **根因**：`handlePutContinuation` 未像 `handleDeriveSession`（L163）一样校验 `agentType == "agy" || agentType == "claude"`，直接对 `shell`/`other` 入队 `pending_continuations`；而 `SyncOnce` 在 `ChildAVSessionID == ""` 时 L153 直接 `continue` 绕过超时逻辑，节点永久旋转 `↻`。
- **修复方向**：后端 `handlePutContinuation` 拒绝无法产生 AgentsView 会话的 `shell`/`other` 节点（返回 400），同时给 `SyncOnce` 中长期未检出 `ChildAVSessionID` 的记录也加上超时退出；前端（Batch 4）在非 Agent 节点隐藏或禁用该菜单项。

### - [x] `M-09` [Batch 3] [Go] 服务端更新器 `Manager.Check()` 与 `StartApply()` 及并发 `Check()` 存在 TOCTOU 竞态 — PR #30
- **位置**：`internal/updater/updater.go:396-486` (`Check`)、`updater.go:489-539` (`StartApply`)、`internal/server/handlers_update.go:46-49`、`web/src/lib/stores/app.svelte.ts:1373-1387`
- **根因**：`Check()` 发起网络请求期间无互斥标志，并发 `Check()` 会污染 `prev.State == StateChecking`；请求返回写回 `m.status`/`assetURL`/`checksumsURL` 前不检查 `m.active`，可能覆写进行中的 `downloading`/`installing`/`restarting` 并中断前端重启轮询。此外 `handlers_update.go:47` 在 409 时未返回 `{"error": ...}` 字段导致前端 toast 打印原始 JSON。
- **修复方向**：增加 `checking` 互斥保护与写回前 `m.active` 检查，并规范 409 错误响应结构。

### - [x] `M-10` [Batch 4] [Web] `AuthGate` 未捕获 `decodeURIComponent` 的 `URIError` 卡死启动屏，且 401 锁屏下快捷键穿透、SSE/WS 死循环重连、坏 URL Token 覆盖本地有效令牌 — PR #31
- **位置**：`web/src/lib/components/AuthGate.svelte:37-42, 50-58, 126-130, 189-192, 225-240`、`web/src/App.svelte:28-36`、`web/src/lib/stores/app.svelte.ts:2014-2024` (`connectSSE`)、`web/src/lib/components/TerminalPane.svelte:154-160, 219-239`
- **根因**：
  1. 畸形锚点（如 `#focus=%zz`）使 `extractUrlParams()` 在 `onMount` 抛未捕获 `URIError`，永远走不到 `checking = false`；
  2. 401 锁屏时 `hasMountedApp` 仍为 `true`，`appStore.hasBlockingModalOpen` 未包含未认证态，全局快捷键穿透生效；
  3. `connectSSE` 对 401 无限 3s 重连不触发 `unauthorizedHandler`，且 `TerminalPane` 保持挂载并沿用旧 token 每 8s 无限重连 WS；
  4. L191 在 `verifyToken` 校验通过前即调用 `setStoredToken(urlToken)`，URL 带坏 token 会直接覆写原有有效 token。
- **修复方向**：安全包裹 `decodeURIComponent`；将认证锁屏态纳入 `hasBlockingModalOpen`（或 401 时停止 WS/SSE 重连并在重新登录成功后恢复）；仅在 `verifyToken` 成功后持久化 `urlToken`；`connectSSE` 失败时探测鉴权状态遇到 401 触发 `unauthorizedHandler` 停止重连。

### - [x] `M-11` [Batch 4] [Web] 切换终端时旧 `TerminalPane` 的异步 `ws.onclose` 将全局 `appStore.wsStatus` 覆写为 `'disconnected'` — PR #31
- **位置**：`web/src/lib/components/TerminalPane.svelte:219-231, 409-436`
- **根因**：`onDestroy` 设 `destroyed = true` 并调用异步 `ws.close()`；新 `TerminalPane` 建立连接置 `appStore.wsStatus = 'connected'` 后，旧 socket 异步触发 `onclose` 命中 `if (destroyed || sessionEnded)` 将全局 `wsStatus` 改回 `'disconnected'`。
- **修复方向**：在 `onclose` 中 `if (destroyed) return;` 提前返回，不再修改全局 `appStore.wsStatus`。

### - [x] `M-12` [Batch 4] [Web + Desktop] 派生、复活、收起、销毁会话后焦点同步缺失，服务端最长抑制 90s、桌面端无限期抑制通知 — PR #31
- **位置**：`web/src/lib/stores/app.svelte.ts:1630-1682` (`applyTreeSnapshot`)、`app.svelte.ts:1771-1800`、`app.svelte.ts:2089-2113` (`submitDerive`)、`app.svelte.ts:2153-2233` (`reviveGhostNode`, `collapseNode`, `killNode`)、`desktop/src-tauri/src/lib.rs:95, 408-426`
- **根因**：
  1. `submitDerive`/`reviveGhostNode`/`quickCreateTerminalInCurrentProject` 切选新节点刷新树后，`applyTreeSnapshot` 未调用 `syncServerFocusForSelected()`，最长 30s 焦点仍留在旧会话；
  2. `collapseNode`/`killNode` 在刷新树前清空了 `selectedTmuxSessionID`/`selectedNodeKey`，导致 `applyTreeSnapshot` L1663 跳过 `syncDesktopActiveSession(null)` 和 `clearServerFocus()`，且 30s 心跳在 `silent: true` 下不清除焦点；服务端滞留 90s（`focusLeaseTTL`），桌面端 Rust `active_session` 无 TTL 会**无限期抑制**已收起会话的 `waiting_input` 与 `done` Toast。
- **修复方向**：`collapseNode`/`killNode` 显式调用 `syncDesktopActiveSession(null)` 与 `clearServerFocus()`；新建/复活切换节点后立即同步 `syncServerFocusForSelected()`。

### - [x] `M-13` [Batch 1] [Desktop / Rust] 打开设置窗后 `close_to_tray = false` 无法退出进程；隐藏 `settings.html` 保存会静默擦除 `skipped_update_version` — PR #24
- **位置**：`desktop/src-tauri/src/lib.rs:293-324, 529-557, 759-783`、`desktop/src-tauri/ui/settings.html:446, 571-610, 700`
- **根因**：
  1. `settings` 窗口是 UI 中设置 `close_to_tray = false` 的唯一入口，但关闭 `settings` 时永远 `prevent_close()` + `hide()`，随后关闭 `main` 时隐藏的 `settings` 窗口阻止 Tauri 触发退出，进程沦为幽灵托盘进程；且点击 Toast 时 `focus_main_window` 因 `main` 已销毁而无响应；
  2. `settings.html` 仅首次加载调用 `loadConfig()`，在更新窗口跳过版本后再打开隐藏设置页保存配置，旧的 `preservedSkippedVersion` 会静默抹掉 `skipped_update_version`。
- **修复方向**：`main` 在 `close_to_tray == false` 关闭时显式 `app.exit(0)`（并清理 `active_session`）；`settings` 窗口重新显示时主动重载最新配置（或让 `save_desktop_config` 保留后端当前的 `skipped_update_version` 而非依赖前端回传）。

### - [x] `M-14` [Batch 4] [Web + Go] `appStore.profiles` 混入 `claude`，导致 `DeriveModal` 重复 `"claude (AGY)"` 选项、`SettingsModal` 可误设默认 AGY 账号、`buildDerivePayload` 携带脏 `profile_id` — PR #31
- **位置**：`internal/provider/provider.go:104-112`、`web/src/lib/components/DeriveModal.svelte:122-123, 559-577`、`web/src/lib/components/SettingsModal.svelte:644-650`、`web/src/lib/stores/app.svelte.ts:665-680, 704-716`
- **根因**：`AllProfiles()` 返回了 AGY 账号列表 + `claude`，前端未按 provider 过滤，导致 `DeriveModal` 渲染出重复的 `claude (AGY)` 与 `claude`、`SettingsModal` 允许将默认 AGY 账号设为 `claude`，且 `buildDerivePayload` 在选择 `claude`/`shell` 时仍提交残留 AGY `profile_id`。
- **修复方向**：前端过滤 AGY 专属 profiles（或在 `Profile` 结构补充 `agent_type` 字段），并在 `buildDerivePayload` 中按 `agent_type` 规范 `profile_id`（`claude` 用 `'claude'`，`shell`/`other` 置空）。

---

## 三、Low / 边界隐患（19 项）

- [x] **`L-01` [Batch 2] [Go] `tmux.ExecClient` 错误分类过宽、`ListPanes` 列顺序易受 `pane_title` 污染、CLI 缺 `--`** — PR #29
  - `internal/tmux/client.go:209-220, 265-299, 354-363, 402-411`：`isNoServerError` 将 `"error connecting to"`/`"lost server"` 视作 0 会话返回 `nil, nil`，会误触发 `GCStaleHiddenSessions` 清空所有已收起记录和在线状态；`ListPanes` 把 `#{pane_title}` 放在 `#{pane_current_path}` 之前，标题含 `\t` 会污染 `CWD`；`RenameSession` 与 `SetOption` 缺少 `--` 参数分隔符。
- [x] **`L-02` [Batch 2] [Go] `NaturalLess` 按原始 UTF-8 字节调用 `unicode.ToLower` 破坏非 ASCII 排序，且 `readNumber` 溢出返回 0** — PR #29
  - `internal/tree/projection.go:1089-1130`：将首字节 `0xC0..0xDE` 折叠到 `0xE0..0xFE` 破坏多字节字符排序；>19 位纯数字 `strconv.ParseUint` 溢出静默返回 `0` 排在 `1` 之前。
- [x] **`L-03` [Batch 2] [Go] 非活动 tmux 窗口残留 `window_bell_flag` 反复把无 Hook 会话拉回 `waiting_input`** — PR #29
  - `internal/tree/projection.go:692-698`、`internal/state/machine.go:1286-1308`：同会话任意非活动窗口的 `WindowBellFlag` 未切换窗口前不会清零，每 2s 重复拉回 `waiting_input`。
- [x] **`L-04` [Batch 3] [Go] `HandlePTYInput` 对多行粘贴（bracketed paste）误将 `waiting_input` 翻为 `working`** — PR #30
  - `internal/state/machine.go:1057-1078`：仅检测 `bytes.ContainsAny(data, "\r\n")`，在 `waiting_input` 下粘贴多行文本未按回车确认即转 `working`，对有 Hook 的会话无法被 Layer 3 清除。
- [x] **`L-05` [Batch 2] [Go] `resolveChildTarget` 忽略已解析的 `tmuxCreatedAt` 且 `inspectSessionIntoTarget` 不优先活动窗格；`prefillWhenReady` 死代码与多行模板提前提交** — PR #29
  - `internal/server/handlers_tree.go:193-198, 676-755, 816-864`：`resolveChildTarget` 解析 `tmuxCreatedAt` 后匹配时未校验；`inspectSessionIntoTarget` 取首个 Agent pane 不优先活动窗口/窗格；`prefillWhenReady` L835 回退分支为死代码且 `direct` 模式含 `\n` 模板可能提前提交。
- [x] **`L-06` [Batch 2] [Go] `ContinuationSyncer.SyncOnce` 已拿到 `ChildAVSessionID` 后遇到 tmux 退出直接标 `failed`** — PR #29
  - `internal/tree/continuation_sync.go:123-135`：已有 `ChildAVSessionID` 时不再需要 tmux 存活即可尝试调用 `PutContinuation`，快速结束的派生会话因此丢失父子关联。
- [x] **`L-07` [Batch 5] [Go] `ClaudeProvider.ParseHook` 缺少 `UserPromptSubmit` 事件映射** — PR #32
  - `internal/provider/claude.go:147-182`：接入 Claude Code `UserPromptSubmit` Hook 会直接返回 HTTP 400，应映射到 `"pre_invocation"`。
- [x] **`L-08` [Batch 3] [CI / Scripts] `release.yml` 手动触发未检出目标 tag + Rust 缓存不保存；`wt.sh merge` 可误删其他 worktree 分支 + `cmd_tag` 允许四段版本号** — PR #30
  - `.github/workflows/release.yml:95, 168, 181`：`workflow_dispatch` 传 `tag` 时 `actions/checkout` 未设 `ref: ${{ needs.prepare.outputs.tag }}`，会误编 `main` HEAD；`save-if` 仅限 `refs/heads/main` 使 tag 发布不回写 Windows Rust 缓存。
  - `scripts/wt.sh:101-149, 202`：在 worktree A 中执行 `./scripts/wt.sh merge <另一 PR>` 未校验 `branch == pr_branch`，会误删当前 worktree A 并强删未合并分支 A；`cmd_tag` 正则放行四段版本号。
- [x] **`L-09` [Batch 1 + Batch 4] [Desktop + Web] 更新弹窗与设置页在 `error` 或并发 `checking` 态误报「已是最新版本」** — PR #24 (Desktop) + PR #31 (Web)
  - `web/src/lib/components/UpdateModal.svelte:170-175`、`desktop/src-tauri/ui/update.html:469-472`、`desktop/src-tauri/src/updater.rs:171-180`、`desktop/src-tauri/ui/settings.html:635-641`、`web/src/lib/components/SettingsModal.svelte:297-305`。
- [x] **`L-10` [Batch 4] [Web] `TreeSidebar` 拖拽缩放宽度期间折叠卸载组件会泄漏 `window` 事件监听并残留 `col-resize` 光标** — PR #31
  - `web/src/lib/components/TreeSidebar.svelte:78-93`：`onDestroy` 未移除 `mousemove`/`mouseup` 监听并恢复 `document.body.style.cursor`。
- [x] **`L-11` [Batch 1] [Desktop / Rust] `desktop.toml` 与 `toast-icon.png` 非原子写入** — PR #24
  - `desktop/crates/agentmux-core/src/config.rs:117`、`desktop/src-tauri/src/win32.rs:302`：直接 `fs::write` 异常崩溃可能截断配置文件，应改为同目录临时文件 + `rename`。
- [x] **`L-12` [Batch 3] [Go] `<DataDir>/uploads/` 剪贴板图片无清理机制，以及 `HTTPClient.sessionsCache` 过期条目不淘汰** — PR #30
  - `internal/server/handlers_pty.go:132-149`、`internal/agentsview/client.go:250-257`：长期运行会持续占用磁盘/内存。
- [x] **`L-13` [Batch 2] [Go] `handleKillSession`/`handleCollapseSession` 未同步更新内存 `StateMachine` 且与 `persistLoop` 存在写入竞态** — PR #29
  - `internal/server/handlers_tree.go:406-465`。
- [x] **`L-14` [Batch 4] [Web] `SettingsModal` 整表单回写可能覆盖期间变更的 `theme`/`skipped_update_version`，且修改本地 Token 未校验即覆写；`ReparentModal` 未过滤自身子孙及副本节点** — PR #31
  - `web/src/lib/components/SettingsModal.svelte:46-75, 375-379`、`web/src/lib/components/ReparentModal.svelte:13-17`。
- [x] **`L-15` [Batch 1] [Desktop / Rust] `focus_main_and_select_node` 与 `notify_main_webview_focus` 同时 `win.eval` + `app.emit`，每次焦点切换触发 2–3 次重复请求** — PR #24
  - `desktop/src-tauri/src/lib.rs:172-195`、`web/src/lib/components/AuthGate.svelte:132-181`。
- [x] **`L-16` [Batch 3] [Go] `EnsureAuthToken()` 首次生成 Token 固化临时 CLI/Env 覆盖；`projects.toml` 启动解析失败丧失热重载** — PR #30
  - `internal/config/config.go:181-196`、`cmd/agentmux/main.go:45-69`。
- [x] **`L-17` [Batch 2] [Go] `Store.RemoveWorkspaceMembers` 按 `tmux_session_id` 删除未限定 `tmux_created_at`；AGY Profile 发现硬编码路径与 `acc1` 边界；`Machine.SetNowFunc` 并发读写竞态；重命名项目名含 `.`/空格时重复拼前缀** — PR #29
  - `internal/store/workspaces.go:353-361`、`internal/provider/agy.go:36, 111-114, 256-284`、`internal/state/machine.go:205-218`、`internal/server/handlers_tree.go:353-355`。
- [x] **`L-18` [Batch 3] [Go] `agentsview/client.go` 批量拉取 `chunkSize = 100` 且 `limit = 100` + `include_children = true` 存在潜在截断边界** — PR #30
  - `internal/agentsview/client.go:221-233`：单批传入 100 个 ID 时，若带回子会话可能超出 `limit=100`，建议调小 `chunkSize`（如 25–50）或增大 `limit`。
- [x] **`L-19` [Batch 4] [Web] `TreeNodeItem` 对普通 `shell`/`other` 节点仍展示「设为某节点的子会话」菜单入口** — PR #31
  - `web/src/lib/components/TreeNodeItem.svelte:317-324`（配合 `M-08` 一并收敛）。

---

## 四、已核实排除的疑似项（确认非 Bug）

- `internal/provider/agy.go:456-459` `ResolveAGYTitle` SQLite 扫描：宿主机 `conversation_summaries.db` 表定义中 `title` / `preview` 均为 `text NOT NULL DEFAULT ""`，且 40 份 `.pbtxt` 均写入原生 UTF-8 无八进制转义。
- `internal/state/machine.go:1275` 首轮 `captureChanged` 要求 `rec.lastCaptureSum != ""`：属于防止服务启动时将所有空闲 tmux 会话误报为 `working -> done` 的有意基线初始化设计。
- `web/src/lib/utils/terminalImeGuard.ts` 与 `desktop/crates/agentmux-core/src/config.rs` 注入脚本对 `@xterm/xterm` 内部字段与事件行为的依赖：已对照 `web/node_modules/@xterm/xterm/lib/xterm.js` 核验一致。
- `deploy/agentmux.service` `Restart=always`（退出码 0 正常自启）、`desktop/src-tauri/capabilities/remote-main.json` ACL 权限清单、`.github/workflows/release.yml:373` `-f make_latest=true` 均核实无误。
