# AgentMux 第三轮软件评测与修复清单（UX · 资源消耗 · 系统 Bug）

- **审查基线**：`main` @ `89f582a`（`v0.6.3`）
- **审查日期**：2026-12-14
- **审查方法**：从软件评测角度切 6 个视角并行审查，全程只读：
  - UX：Web 前端
  - UX：桌面端与运维
  - 资源：Go 服务端（含对线上进程的只读实测）
  - 资源：Web 前端 / 桌面端（含 jsdom 实测）
  - Bug：Go 核心
  - Bug：服务端边界层、Web store、桌面端

  主会话抽检了每一条 High 与关键 Medium 的代码。其中 3 组问题由两个视角各自独立发现，并都用真实 tmux 或测试复现过。
- **基线之后已合入**：`#61`–`#66`（`v0.6.4`），涉及侧栏导航、文件拖放与上传、桌面端拖放等。部分行号可能已经偏移。
  - **修复前必须在最新的 `origin/main` 上复核每一条**。
  - 已被后续 PR 解决或不再适用的条目，直接勾选，并注明“已由 #xx 解决 / 不再适用”及理由。
- **上一轮清单**：
  - 第二轮（`R2-*`，全部已修复，含“复核结论与已排除项”）：`git show 89f582a:dev-docs/code-review-bugs.md`
  - 第一轮：`git show 7265396:dev-docs/code-review-bugs.md`
  - 两轮中已修复、已排除的项本轮不再重复。

> **编号说明**：
> - 本轮统一使用 `R3-` 前缀：`R3-H-*` / `R3-M-*` / `R3-L-*`。
> - 批次用字母 `A`–`G` 标记，以免与第二轮的 Batch 1–5 混淆。
> - 跨批次的条目拆成多个子复选框（例如 `R3-M-04（服务端）` 在 Batch A，`R3-M-04（Web）` 在 Batch C）。
>
> **使用说明**：
> - 每个修复 PR 合并前，把本批次已完成项的复选框改为 `- [x]`，并在行尾注明 PR 号。
> - 只完成了一部分的项保持 `- [ ]`，并补一行“部分完成（PR #xx）：已做…；未做…，原因…”。
> - 跨会话交接方式见 `dev-docs/multi-session-orchestration-paradigm.md`。
>
> **严重度统计**：High 6 项，Medium 30 项，Low 28 项，共 64 项。分类为：系统 Bug / 安全 15 项、UX 29 项、资源 20 项；部分条目兼具两类，按主类计数。（`R3-L-27` 为 #78 之后补充的条目，`R3-M-30` 为 Batch B 期间补充的新发现，`R3-L-28` 为 Batch B 发现、Batch F 登记的条目，本轮未排期。）

---

## 〇、线上实测基线

测量对象为 whrpc 上运行中的 agentmux 进程：45 个会话、55 个 pane，测于 2026-12-14 07:59–08:30 UTC。

| 指标 | 数值 | 结论 |
|---|---|---|
| CPU（进程自身） | 稳态 1.74%；有 pending continuation 时 2.8% | 已经很轻（v0.6.1 时为 6.6%） |
| RSS / 线程 / fd | 21–26 MB / 20 / 16–18，全程平稳 | 无泄漏迹象 |
| fork | 2.4–2.5 次/s | 可减半（`R3-M-24`） |
| `/proc` 读系统调用 | 922 次/s，与活跃度无关 | 没有跨 tick 缓存（`R3-M-23`） |
| 写入 | 平均 3.9–5.0 KB/s（约 345 MB/天）；每 5 min 一次约 684 KB、持续 2–3 s 的突发 | **主要问题**（`R3-H-05`） |
| SQLite | DB 128 KB，WAL 长期约 4 MB | 见 `R3-M-22` |
| AgentsView 请求 | 40 次/min，设计值为 20 次/min | 缺负缓存（`R3-M-25`） |
| `GET /api/tree` | 33 KB（gzip 后 5.5 KB），19–43 ms，每次约 27 ms CPU | 未压缩，也不复用 poller 快照 |
| 日志 | 6 行/h | 很安静，但也说明错误被吞掉了（`R3-M-20`） |
| 前端单个 SSE 事件耗时（jsdom 实测） | 45 会话 2.6 ms，200 会话 39.5 ms | 改用 `$state.raw` 后为 0.59 / 1.7 ms（`R3-H-06`） |

**总体判断**：
- 服务端资源占用已经很低，剩下的大头是落在 HDD 上的同步写和 fsync。
- 前端的主要开销在响应式层，会随会话数超线性增长。
- UX 上最大的短板是提醒链路是否可信：断线、迁移、恢复等非理想路径会悄悄失效，而“不漏掉需要处理的会话”恰恰是产品的核心承诺。

---

## 修复批次总览

批次按目录和 CI 触发范围划分为 3 条**并行通道**，同一通道内**串行**：

- 不同通道的目录基本不重叠，可以同时推进。
- 同一通道内的后一批必须等前一批 squash-merge 进 `origin/main`、CI 转绿后，再从最新的 `origin/main` 拉起。
- Web 通道的每个 PR 都会重新生成 `internal/webui/dist/`，因此 Web 批次之间必须串行。

| 通道 | 批次 | 主题 | 包含条目 | 主要目录 |
|---|---|---|---|---|
| Go | **A** | 归档 / 恢复 / 状态机 / 存储的正确性，以及归档写放大 | `R3-H-01`, `R3-H-05`, `R3-M-01`, `R3-M-02`, `R3-M-03`, `R3-M-04`（服务端）, `R3-M-22`, `R3-L-07`, `R3-L-08` | `internal/archive`, `internal/state`, `internal/store`, `internal/server`（archive / pty / tree handlers）, `cmd/agentmux` |
| Go | **B** | 服务端开销：`/proc`、fork、AgentsView、Build、压缩、零碎 SQL；审批提示检测窗口 | `R3-M-23`, `R3-M-24`, `R3-M-25`, `R3-M-28`（服务端 + Caddy）, `R3-M-30`, `R3-L-23`, `R3-L-24`, `R3-L-25`, `R3-L-26` | `internal/provider`, `internal/tree`, `internal/tmux`, `internal/agentsview`, `internal/state`, `internal/server`, `deploy/` |
| Go | **F** | 运维体验与会话鉴权的服务端部分 | `R3-M-19`, `R3-M-20`（服务端）, `R3-M-21`, `R3-L-03`（服务端）, `R3-L-04`（服务端）, `R3-L-16`, `R3-L-17`；另登记 `R3-L-28`（未排期，需 Web 配合） | `internal/updater`, `cmd/agentmux`, `internal/config`, `internal/server`（health / session）, `deploy/` |
| Web | **C** | Web 可靠性与性能 | `R3-H-03`, `R3-H-06`, `R3-M-04`（Web）, `R3-M-05`（Web）, `R3-M-26`, `R3-M-28`（Web）, `R3-M-29`, `R3-L-01`, `R3-L-04`（Web）, `R3-L-05`, `R3-L-18`, `R3-L-19`, `R3-L-21` | `web/src/lib/stores`, `TerminalPane`, `AuthGate`, `WorkspaceRail`, `TreeSidebar`, `App.svelte` |
| Web | **D** | Web 交互 | `R3-H-04`（Web）, `R3-M-06`–`R3-M-11`, `R3-M-13`, `R3-M-20`（Web）, `R3-L-03`（Web）, `R3-L-09`–`R3-L-14`, `R3-L-22`, `R3-L-27` | `web/src/` |
| Web | **G** | 窄屏与触屏 | `R3-M-12` | `web/src/` |
| Desktop | **E** | 桌面端：默认地址、通知链路、托盘、窗口、更新、ACL | `R3-H-02`, `R3-H-04`（桌面）, `R3-M-05`（桌面）, `R3-M-14`–`R3-M-18`, `R3-M-27`, `R3-L-02`, `R3-L-03`（桌面）, `R3-L-06`, `R3-L-15`, `R3-L-20` | `desktop/` |

**依赖与约定**：
- 跨通道的接口改动一律做成**向后兼容的可选字段或参数**，两侧谁先合并都不出错：
  - `R3-M-04`：`/ws/pty` 的可选 `created_at` 参数。
  - `R3-M-20`：`TreeResponse.agentsview_ok` 字段。
  - `R3-H-04`：桌面端通知状态事件。
- `R3-H-05` 与 `R3-M-22` 建议放在同一个 PR。
- `R3-H-06` 是改动最小、收益最大的一项，可以作为 Batch C 的第一个 PR 单独先合。
- 本轮各批次**不**升级版本号，也**不**打 tag。发版由用户另行指定版本号。

---

## Batch A：Go 正确性（归档 / 恢复 / 状态机 / 存储）

### - [x] `R3-H-01` [Batch A] [Go] tmux 最后一个会话正常结束后被判为 lost；开启自动恢复时，下次启动会把已结束的对话 `--resume` 拉起来 — PR #71
- **修复（PR #71）**：采用方案三（纯推断，不改用户 tmux 的全局选项或 hook）。server 消失时如果只带走一个会话，判为 exited；该会话创建于本次开机之前（`/proc/stat` btime）时仍判为 lost。取舍见 PR 描述。
- **位置**：
  - `internal/archive/archive.go:292-293`（`case !probe.Running → ArchiveLost`）
  - `internal/tmux/client.go:326-331`（`isNoServerError` 让 `ListSessions` 返回 `nil, nil`）、`:596-606`（`ProbeServer`）
  - `internal/server/handlers_archive.go:187-214`（`AutoRestoreOnStartup`）
  - `cmd/agentmux/main.go:154`
- **根因**：
  - tmux 默认 `exit-empty on`：最后一个会话结束后，server 会自行退出。tmux 3.7b 实测如此，本机 `~/.tmux.conf` 也没有改这个选项。
  - 因此“最后一个会话正常收尾”与“server 崩溃”的探测结果完全一样。
  - 全仓没有设置 `exit-empty off`。`dev-docs`（R2-F-01）默认“no server running 意味着所有会话同时消失”，漏掉了只剩一个会话的情况。
  - 现有测试 `TestObserveClassifiesSingleSessionExitAsExited` 只覆盖“server 里还有其他会话”。
- **触发**：只剩一个会话时，出现以下任一情况：
  - Agent 正常退出（`WrapResilientShell` 在退出码为 0 时关闭 pane）；
  - 用户执行 `exit`；
  - 在外部执行 `tmux kill-session`。

  此外，通过 UI 销毁最后一个会话时，如果 `createdAt` 为 0，且 poller 先把这一行标成了 lost，它会一直停留在 lost。
- **影响**：
  - “可恢复会话”横幅会列出用户自己结束的会话，并广播 `sessions_lost`。
  - 如果开启了 `auto_restore_sessions`，在记录保留的 30 天内，每次 agentmux 启动（包括每次自更新）都会把这些会话自动 `--resume`。
- **修复方向**（任选，或组合）：
  - 在受管 server 上执行 `set -s exit-empty off`：启动时执行一次，每次 `new-session` 后也执行一次。
  - 注册 `session-closed` hook，记录“正常关闭”标记。
  - 如果上一轮只剩这一个会话、本轮 server 不在，判为 exited。

  同时补充“唯一会话正常退出”的测试。
- **置信度**：confirmed。两个视角各自用真实 tmux（独立 `-L` socket、`-f /dev/null`）复现：`becameLost=true status=lost`。

### - [x] `R3-H-05` [Batch A] [Go] 归档每 5 分钟同步重写全部未变化的行，每行一次 fsync，期间整个 DB 被卡住 — PR #71
- **位置**：
  - `internal/archive/archive.go:42`（`refreshInterval = 5m`）、`:213-226`（逐行自动提交）
  - `internal/store/archive.go:236-275`（upsert 里 SET 了 `status`，每次 upsert 都消耗一个 AUTOINCREMENT 值）、`:102`
- **根因**：
  - 启动时缓存中所有会话的 `writtenAt` 相同，于是之后每 5 分钟，同一个 tick 会执行 N 个独立的自动提交 UPSERT，每个都 fsync。
  - 每个事务要写表叶子页、status 索引页和 `sqlite_sequence` 页。
  - Observe 在 poller 中同步执行，而连接池是 `MaxOpenConns(1)`，所以 poller 和所有用到 DB 的请求都会一起阻塞。
- **实测**：
  - 每次突发写 684 KB、持续 2–3 s，约合 197 MB/天、540 次 fsync/h。
  - 突发期间 `GET /api/preferences` 从约 1 ms 升到 12–78 ms。
  - 5 分钟内 sqlite_sequence 从 2372 涨到 2418，而 `max(id)` 一直停在 2324。
- **影响**：
  - N=45 时，每 5 分钟卡 3–5 s。
  - N=200 时，单次突发 10–15 s，可能撞上 `pollScanTimeout`（10 s）（plausible）。
- **修复方向**：
  - 一次 Observe 的所有写入放进同一个事务，N 次 fsync 降为 1 次。
  - 未变化的行不按定时器重写：`last_seen_at` 只留在内存里，在 ended 或关机时落盘；或者把间隔拉长到 30–60 min 并加随机抖动。
  - 已知行改用 `UPDATE … WHERE id=?`，并且不 SET `status`。
- **收益**：归档写入和 fsync 减少 95% 以上，周期性卡顿消除。
- **置信度**：confirmed（实测）

### - [x] `R3-M-01` [Batch A] [Go] 恢复流程的后续记账绑在 `r.Context()` 上：请求被取消后，记录仍是 lost，再恢复一次就会出现两个进程 `--resume` 同一个对话；恢复前也不检查这个对话是否已在运行 — PR #77
- **修复（PR #77）**：
  - `NewSession` 之前先把记录 CAS 成新状态 `restoring`，建会话失败时退回 lost。
  - 会话建出来之后的记账（恢复、派生、revive、销毁）改用 `WithoutCancel` + 10 s 超时；失败项写进结果的 `warnings`。
  - 对话已在 live 会话中运行时，不再新建会话：lost 行直接标记 restored 并指向那个会话，结果带 `already_running`。同一 CID 的多代 lost 行只恢复最新一代，旧行指向它。
  - 自动恢复经 `Archiver.SetSpawner(startBG)` 纳入 `bgWG`。
  - 取舍：进程若恰好在 claim 与记账之间被 SIGKILL，行会停在 `restoring`，不再提供恢复，30 天后清理。宁可少一次恢复入口，也不冒重复 `--resume` 的风险。
- **位置**：
  - `internal/server/handlers_archive.go:127`（传入 `r.Context()`）
  - `:282-351`：`NewSession` 之后依次执行 `RecordSessionLaunch` → `MarkSessionArchiveRestored`（失败只打日志）→ `Rebind` → `MovePendingContinuation`，并且照样返回 `OK:true`
  - 同类问题：`handlers_tree.go:74,166,206,209`（派生）、`:713`（销毁时的 `MarkSessionArchiveKilled`）
  - `internal/archive/archive.go:248`：自动恢复用 `go startupFn()` 启动，没有纳入 `main.go` 的 `bgWG`，shutdown 时可能先关库
  - `archive.go:460-510`（`PlanRestore`）：不比对当前 live 会话中有没有相同的 CID，同一 CID 的多代 lost 行也会全部恢复
- **触发**：
  - 点击“恢复”或“全部恢复”后，在 `NewSession` 已完成、标记 restored 之前，关闭或刷新页面、断网，或者进程收到 SIGTERM。
  - 先在树上手动 revive 了某个对话，再执行全部恢复或自动恢复。
- **影响**：
  - 记录仍是 lost，横幅继续显示。
  - 再次恢复会建出 `xxx-2`，对同一个 CID 第二次执行 `--resume`，两个 Agent 并发写同一份 transcript。
  - 工作区归属和父子续接关系不会迁移。
- **修复方向**：
  - 会话建出来之后的所有记账改用 `context.WithoutCancel(ctx)` 加超时，与 `handleCheckUpdate` 的写法一致。
  - 在 `NewSession` 之前先把记录 CAS 为 `restoring`。
  - 按 live CID 去重，同一 CID 只恢复最新一代。
  - 记账失败要计入返回结果。
  - 自动恢复的 goroutine 纳入 `bgWG`。
- **置信度**：取消路径 confirmed（两个视角均用测试复现：第一次返回 `OK:true $201` 但行仍为 lost，第二次得到 `$202 xxx-2`，两条 `new-session` 都 `--resume` 同一个 CID）；“已在运行”路径为 plausible。

### - [x] `R3-M-02` [Batch A] [Go] 无 Hook 的 claude/other 会话一旦进入 `waiting_input`，Layer 3 永远不会让它离开 — PR #72
- **位置**：
  - `internal/state/machine.go:2151`：Layer 3 只允许 idle / other / done 转为 working
  - `:1747-1765`：`HandlePTYInput` 只在判定为 Enter 时清除
  - `:1788`：SetFocus 不清除
- **根因**：无 Hook 会话通过 BEL / OSC、bell flag 或 Layer 2 正则进入 `waiting_input` 后，只有三条退出路径：Web PTY 中按 Enter、ClearPending、对话切换。
- **触发**：用单键 `1` 或 Esc 回答 Claude 的权限菜单，或在原生 tmux / SSH 客户端里作答，之后 Agent 继续工作直到这一轮结束。
- **影响**：
  - 节点一直显示橙色，待处理计数虚高，“跳到下一个”总会跳到它。
  - 这一轮结束时的 done 不会上报。
- **修复方向**：Layer 3 在 activity 与 capture 同时变化时，允许 `waiting_input` 转为 working（保留 unread）。或者对 layer3Eligible 的会话，任何非粘贴输入都清除 `waiting_input`。
- **置信度**：confirmed（测试序列 working → BEL → `HandlePTYInput("1")` → 5 拍输出 → 10 拍静止，最终状态为 `waiting_input`）

### - [x] `R3-M-03` [Batch A] [Go] 无 Hook 会话的 Layer 2 审批检测被 Layer 3 抢先，永远不会生效 — PR #72
- **位置**：`internal/state/machine.go:2130`（Layer 2 要求处于 working 且静默 ≥8 s）、`:2158-2166`（Layer 3 在静默 5 s 时已把 working 转为 done 或 idle，且 notify=false）
- **影响**：无 Hook 的 Claude 停在 “Do you want to proceed? ❯ 1. Yes” 这类菜单上、且终端没有响铃时，只显示为被动的绿色 done：不变橙，也不弹 Toast。这违背了 `dev-docs/v1-spec.md:123` 中第 2 层检测的设计。
- **修复方向**：Layer 3 在把 working 转为 done 之前，先跑一次 `matchApprovalPrompt`，命中则转为 `waiting_input`；或者对符合 Layer 3 条件的会话，把 Layer 2 阈值降到 5 s 以下，并放在 Layer 3 之前判断。
- **置信度**：confirmed（审批画面静止 12 s 后为 `state=done unread=true`）

### - [x] `R3-M-04`（服务端）[Batch A] [Go] tmux `$N` 被当作稳定身份：server 重启或恢复后 ID 被复用，续接关系被误删，PTY 没有会话代次校验 — PR #77
- **修复（PR #77）**：
  - `pending_continuations` 唯一键改为 `(tmux_session_id, tmux_created_at)`，旧库在事务中重建该表。
  - `MovePendingContinuation` 只替换目标代次的行；销毁、续接 PUT/DELETE 改为按代次删除（`DeletePendingContinuationByTmuxIdentity`）。
- **跨通道约定（Web 侧 `R3-M-04`（Web）按此实现）**：
  - 参数：`/ws/pty/{tmuxID}?created_at=<n>`，可选。取值等于树节点 JSON 的 `tmux_created_at`，即 tmux `#{session_created}`，**Unix 秒，int64**。
  - 不一致（tmux 里没有该 ID，或该 ID 的创建时间不同）时：握手完成后，先发文本帧 `{"type":"closed","reason":"session_ended"}`，再以 **1000（normal closure）、reason `session_ended`** 关闭。这与已 attach 的会话结束时 PTY 桥发出的内容完全相同，现有 `handleClosedControlMessage` 会按 `ended` 处理：不自动重连，并刷新树。不会 attach PTY，也不会踢掉其他客户端。
  - 不带参数，或参数为空、`0`、非正整数：忽略，行为与原来完全一致。`tmux list-sessions` 失败时放行（fail-open）。
- **问题描述（Web 部分见 Batch C）**：
  - 新 tmux server 从 `$0` 重新编号。R2-F-01 恢复出的会话保留 `av:` 键，但拿到的是新的 `$N`。
  - Web 端把 `$N` 当成稳定身份，选中项、导航历史、PTY 重连都可能落到另一个会话上。
  - 服务端有两处问题：
    - `internal/store/archive.go:586` 的 `DELETE FROM pending_continuations WHERE tmux_session_id = ? AND id <> ?`，再加上 `internal/store/sqlite.go:211` 的 `UNIQUE(tmux_session_id)`：新会话一旦撞上另一个尚未恢复的 lost 会话的旧 ID，就会删掉后者的续接关系。新 server 里的派生（`handlers_tree.go:166/800` 的 `UpsertPendingContinuation ON CONFLICT(tmux_session_id)`）也会覆盖它。
    - `internal/server/handlers_pty.go:37-85`：`/ws/pty/{tmuxID}` 不做任何会话代次校验。
- **影响**：父子续接关系永久丢失；PTY 可能 attach 到错误的会话，按键送进错误的 Agent。
- **修复方向**：
  - `pending_continuations` 的唯一键改为 `(tmux_session_id, tmux_created_at)`；或者迁移时，遇到同一 ID、不同 `created_at` 的行，先挂起而不是删除。
  - `/ws/pty` 增加**可选**参数 `created_at`：服务端用 `ListSessions` 校验，不一致时拒绝（返回可区分的关闭码或 `session_ended`）。不带参数时保持现有行为，以兼容旧客户端。
- **置信度**：续接被删已用 store 测试 confirmed。

### - [x] `R3-M-22` [Batch A] [Go] SQLite 使用默认的 `synchronous=FULL`，每次提交都 fsync；WAL 长期 4 MB 不截断，checkpoint 在调用方路径中同步执行 — PR #71
- **位置**：`internal/store/sqlite.go` 的 DSN（基线 `:174`，只有 `journal_mode(WAL)`、`busy_timeout(5000)`、`foreign_keys(1)`）。modernc 的 `SQLITE_DEFAULT_SYNCHRONOUS` 和 `SQLITE_DEFAULT_WAL_SYNCHRONOUS` 都是 2（FULL）。
- **影响**：
  - runtime_states 状态迁移、归档、pending 等每次提交都 fsync，合计约 750 次/h。
  - 只有一个连接，fsync 延迟会直接变成 poller、hook 持久化和 HTTP 的延迟。
- **修复方向**：DSN 增加 `_pragma=synchronous(NORMAL)`。WAL 模式下这是安全的，断电时最多丢掉最后几个事务，对“tmux 挂掉后恢复”的场景可以接受。可选再加 `journal_size_limit`。
- **置信度**：配置 confirmed；fsync 次数为估算。

- [x] **`R3-L-07` [Batch A] [Go] lost 判定识别不出 tmux server 换代** — PR #71（未加表结构：探测读取 server 的 `#{start_time}`，创建时间早于当前 server 启动时间的会话按“旧 server 已消失”处理）
  - 位置：`internal/archive/archive.go:292-297`（只看 `probe.Running`，再用 `probe.Has(id, createdAt)` 判断）
  - 现象：旧 server 崩溃后，只要 agentmux 下一次 poll 之前已经有新 server 在跑（用户或脚本 2 s 内重开、tmux-resurrect、开机自启，或 agentmux 停机期间 tmux 重启过），旧会话就一律被判为 exited，无法恢复，自动恢复也不会处理。
  - 修复方向：持久化 server 的 `#{pid}` / `#{start_time}`，在不同代 server 上消失的会话按 lost 处理。
  - 置信度：plausible
- [x] **`R3-L-08` [Batch A] [Go] 计时使用 `time.Now().UTC()`，丢失了单调时钟** — PR #71（archive）、PR #72（state）
  - 位置：`internal/state/machine.go:407` 的 `now()`、`internal/archive/archive.go` 的 `now()`
  - 现象：`.UTC()` 会剥掉 monotonic reading，`Sub` 退化为墙钟差。NTP 大步校时或休眠唤醒导致时钟回拨时，working 卡住不转 done；焦点租约（90 s）不过期，后续 Stop 直接转为 idle、不再提醒。时钟前跳时，状态会过早切换。受影响的还有 Layer 2/3 阈值、avMiss 宽限、`restoredWorkingQuietAfter`，以及归档的 5 min 刷新和每小时清理。
  - 修复方向：计时用 `time.Now()`，只在序列化或持久化时转成 UTC。测试注入的 `nowFn` 需要同步调整。
  - 已完成：PR #71 改了 `internal/archive` 的 `now()`，PR #72 改了 `internal/state` 的 `now()`，对外时间戳统一显式 `.UTC()`。

---

## Batch B：Go 服务端开销

### - [x] `R3-M-23` [Batch B] [Go] 每个 tick 都对所有 pane 完整重扫 `/proc`，没有跨 tick 缓存 — PR #85
- **修复（PR #85）**：
  - `Registry.InspectPaneCached` 按 `(pane_id, pane_pid, pane_current_command, 去掉 spinner 的 title)` 缓存检测结果，TTL 10 s + 0–5 s 随机抖动。
  - 命中时只校验指纹：Claude 为进程 starttime 加 `sessions/<pid>.json` 的 stat，AGY 为 presence lock 那一个 fd 的 readlink。`/clear`、`/resume` 或换会话会立即重新检测。
  - 标题每次命中都从 agent 自己的标题来源重新取。
  - 只缓存找到会话 ID 的 agent，shell 和其他命令每次照扫。
  - 实测（合成的同规模 `/proc`，strace 计数，未测线上）：每 tick 文件类系统调用 5,311 → 1,277（−76%），CPU 7.3–8.2 ms → 1.55 ms（−80%）。
  - 未做：按 `(pid, starttime)` 缓存 environ / exe，以及全局 ppid 表；达到目标降幅后已无必要。
- **位置**：
  - `internal/provider/provider.go:216-240`：procView 只在单次调用内有效
  - `internal/provider/agy.go:581-601`：逐个 readlink fd 找 presence lock
  - `internal/provider/agy.go:660-676`：逐线程读 children
  - `internal/provider/claude.go:619-664, 753-794`：每 tick 读 environ、cwd、exe、stat、`sessions/<pid>.json`
  - `internal/tree/projection.go:1105-1115`：折叠的会话也照扫
- **实测**：每 tick 约 2,300 次文件操作：约 1,040 次 `task/*/children`、约 840 次 fd readlink、约 230 次 comm/cmdline。syscr 恒定 922 次/s。用 stdlib 复刻完整扫描约 7.3 ms CPU/tick，约占进程自身 CPU 的三成。N=200 时约占 1.6–2.5% 的核。
- **修复方向**：
  - 按 `(pane_id, pane_pid, pane_current_command[, title])` 缓存检测结果，TTL 10–15 s，各 pane 的刷新时间错开。
  - 按 `(pid, starttime)` 缓存 environ / `CLAUDE_CONFIG_DIR`、exe，以及 agy lock 的 fd 号（每 tick 只用 1 次 readlink 校验）。
  - 随 N 增长后，可考虑一次全局扫描 `/proc/*/stat` 建 ppid 表。
- **收益**：`/proc` 系统调用减少 70–85%。
- **置信度**：confirmed

### - [x] `R3-M-24` [Batch B] [Go] tmux fork 可以减半：`list-sessions` 多余，安静的 working 会话也每 tick 都 capture — PR #83
- **修复（PR #83）**：
  - poller 与 Build 改为一次 `list-panes -a` 同时取会话与 pane（`tmux.SnapshotLister`）。
  - working 会话只在 `#{window_activity}` 变化（或与上次 capture 同一秒）时才 capture，否则复用上次 capture 文本跑 Layer 2/3 的静默判定，阈值处不再额外 capture。
  - 同一 tick 的多个 capture 合并为一次 tmux 调用（`tmux.BatchCapturer`），失败时逐个补拍。
  - 单元级计数（45 会话 / 55 pane，30 s）：tmux 进程 105 → 30（3.5/s → 1.0/s）。未做：常驻 control-mode 客户端。
- **位置**：`internal/tree/projection.go:941-951`、`internal/tmux/client.go:348-395`、`internal/state/machine.go:2039, 2061-2076`
- **实测**：
  - fork 2.4–2.5 次/s。30 s 内：`list-sessions` 12–22 次、`list-panes` 11–24 次、capture 22–46 次。
  - tmux 3.7b 已验证：`list-panes -a` 可以输出所有 `session_*` 字段，以及 `@cc_project`、`@agentmux_name_origin`。
- **修复方向**：
  - 只跑一次 `list-panes -a`，同时消除两次 list 之间状态不一致的窗口。
  - working 会话只在 `window_activity` 变化、或首次跨过 5 s / 8 s 静默阈值时才 capture。
  - 多个 capture 用 `\;` 合并成一次 tmux 调用。
  - 长期方案：常驻 control-mode 客户端。
- **收益**：fork 从 2.4 次/s 降到约 0.6–1 次/s。
- **注意**：capture 门控必须与 Batch A 修复后的 Layer 2/3 判定保持一致（`R3-M-02`、`R3-M-03`）。
- **置信度**：confirmed

### - [x] `R3-M-25` [Batch B] [Go] AgentsView 客户端不对查不到的 ID 做负缓存，这些 ID 每个 tick 都单独请求一次 — PR #86
- **修复（PR #86）**：
  - 请求过但 AV 没返回的 ID 进入负缓存，TTL 与正常条目一致；`InvalidateCache`（refresh=1、改名）会同时清空两边。
  - TTL 从 5 s 提到 15 s。快到期的条目搭同一次请求刷新（只填满最后一批 25 个的空位），同一轮的条目一起到期。
  - `include_children` 保留：当前 AV（`d7560c384`）的 `ids=` 不受发现期排除规则影响，这个参数不起作用；但旧版 AV 没有它时会把 continuation / subagent 子会话从结果中滤掉。
  - 单元级计数（40 个已知 ID + 1 个未知，每 2 s 一次，60 s）：AV 请求 40 → 8 次/min，其中带未知 ID 的 30 → 4 次。
- **位置**：`internal/agentsview/client.go:115`（TTL 5 s）、`:203-283`（只缓存返回的会话）、`internal/tree/projection.go:268-307`
- **实测**：41 个在线 AV ID 中有 1 个 AV 不认识（某个 claude 会话），导致请求量为 40 次/min，按设计应为 20 次/min。
- **修复方向**：
  - 查不到的 ID 也缓存，TTL 30 s 或与正常 TTL 一致。
  - 轮询路径的 TTL 提高到 15–30 s。
  - 去掉不需要的 `include_children=true`。
- **置信度**：confirmed

### - [ ] `R3-M-28`（服务端）[Batch B] [Go + Ops] Build 每次都完整重扫，不复用 poller 快照，也不合并并发请求；全链路不压缩
- 部分完成（PR #86）：
  - 已做：
    - Build 合并：进行中的一次，或 1 s 内完成的一次，交给后来的调用方共用，前提是开始以来状态机没有广播过任何事件（`Machine.BroadcastSeq`）。所有状态变化和 `tree_updated` 都会让下一次重新 Build；refresh=1 总是重新 Build。结果只读共享，`Roots` 在 Build 内置为 `[]`。
    - Caddy 片段加 `encode zstd gzip`，用 `not path /api/events /ws/*` 排除 SSE 和 WebSocket，线上需用户手动合并。
    - 单元级计数：5 个并发 + 1 个 1 s 内的后续请求，Build 6 → 1 次。
  - 未做：
    - Build 复用 poller 的 tmux 列表：derive、kill、rename 之后，客户端会按事件立刻刷新，这时旧列表会漏掉刚发生的变化，用广播序号门控又几乎命中不了。`/proc` 检测部分已经通过 #85 的按 pane 缓存与 poller 共用，现在一次 Build 只剩 1 次 `list-panes`。
    - ETag / 304、Go 端预压缩、WebSocket 压缩：Caddy 已经负责压缩。
- **位置**：
  - `internal/server/handlers_tree.go:22-39`
  - `internal/tree/projection.go:382-939`
  - `internal/server/handlers_hooks.go:245-262`（SSE snapshot）
  - `internal/state/machine.go:333-343`（拓扑比较包含 agyTitle / avDisplayName，标题一变就广播）
  - `deploy/caddy-av-whrpc.snippet:11-23`（没有 `encode`）
  - `coder/websocket` 默认不压缩
- **实测**：
  - 每次 Build 约 27 ms CPU、19–43 ms，另有 2 次 fork 和一次完整 `/proc` 扫描。
  - tree 33 KB（gzip 后 5.5 KB），snapshot 47.7 KB。
  - JS 约 740 KB（gzip 后 206 KB），每个版本都要重新下载。
- **修复方向**：
  - Build 直接使用 poller 最近一次（≤2 s）的 inspected 结果。
  - 加 singleflight 和 1 s 结果缓存，可选 ETag / 304。
  - Caddy 加 `encode zstd gzip`，用 matcher 排除 `/api/events` 和 `/ws/*`，避免 SSE 被缓冲。
  - 可选：Go 端对静态资源按 `Accept-Encoding` 返回预压缩文件。
- **注意**：`deploy/` 片段改动后，线上 Caddyfile 需要用户自己合并，在 PR 描述中说明。
- **置信度**：confirmed

### - [x] `R3-M-30` [Batch B] [Go] 审批提示检测只看最后 4 个非空行，Claude 全屏权限框的问题行落在窗口之外 — PR #83
- **修复（PR #83）**：在底部 18 个非空行内按结构匹配“带选中标记的选项行 + 紧挨在上方的问题行”；原正则仍只看最后 4 行。夹具只保留框架、选项与状态栏。
- **来源**：Batch B 期间补充的新发现（不在 89f582a 的原始审查范围内）。
- **位置**：`internal/state/machine.go` 的 `matchApprovalPrompt`（基线后约 2394 行）。
- **根因**：
  - 只扫描 capture 末尾 4 个非空行。
  - Claude Code 的权限框是“问题行 + 3 个选项 + 底部提示行（`Esc to cancel · Tab to amend`）”，单是选项和提示行就占满 4 行。
  - whrpc 上的 Claude 会话运行在 `"tui": "fullscreen"` 模式，底部还有自定义状态栏（常折成 2 行）和模式行（`⏵⏵ auto mode on`），问题行实际在倒数第 6–8 行。
- **影响**：
  - whrpc 上的 Claude 会话全部没有装 Hook，只靠 Layer 2/3 启发式。
  - Batch A `R3-M-03`（PR #72，Layer 3 判 done 前先跑 `matchApprovalPrompt`）和 Layer 2 的“静默 8 s + 审批正则”在实际布局下都不会命中，停在权限框上的会话仍显示为被动的 done + 未读，不变橙、不弹 Toast。
  - `R3-M-02` 的“离开 waiting_input”判定同样依赖这个函数：状态栏的时钟一走，画面变化又匹配不到审批提示，会话会被误判回 working。
- **复现**：用脱敏的全屏权限框夹具（只保留规则线、问题行、选项、提示行、状态栏、模式行）跑 Layer 3，静止 8 s 后为 `state=done unread=true`。
- **修复方向**：按结构匹配“带选中标记的选项行（`❯ 1. Yes`）+ 紧挨在选项上方的问题行”，扫描范围放宽到底部十几行；普通正则仍只看最后 4 行，避免把正文里偶然出现的 “proceed?” 当成审批提示。
- **置信度**：confirmed（夹具测试复现）

- [x] **`R3-L-23` [Batch B] [Go] 每 tick 执行 O(N) 条无效 SQL** — PR #86
  - 修复（PR #86）：
    - 先用一条 SELECT 查出还缺 AV ID 的 workspace 成员（通常没有），只对它们执行 backfill。
    - `hidden_sessions` 每 tick 只读一次，有过期行时才 GC。
    - 归档只读 active 行的 `id` 和 tmux 标识，只有遇到未缓存的会话时才读整行。
    - 单元级计数（30 会话 / 24 个 agent）：稳态每 tick 27 条语句（24 条 UPDATE）→ 3 条 SELECT。
  - 位置：
    - `internal/tree/projection.go:248-254`：每个会话一条 `BackfillWorkspaceMemberAVID` 空 UPDATE，Build 中 `:408-415` 也有
    - `:953-972`：`hidden_sessions` 每 tick 查两遍
    - `internal/archive/archive.go:257`：每 tick 读出全部 active 行的 25 列
  - 修复方向：
    - backfill 只在 tmux → AV 映射首次出现或变化时执行；
    - 两次 hidden 查询合并为一次；
    - reconcile 使用内存中的 active 集合，或只 SELECT 标识列。
- [x] **`R3-L-24` [Batch B] [Go] continuation syncer 用独立的 3 s 定时器，重复 list 和 inspect** — PR #88
  - 修复（PR #88）：
    - poller 每次把 tmux 列表交给 syncer（`OfferSnapshot`），syncer 不再自己 fork。没有 pending 行时连查询都不跑，`Trigger` 仍立即跑一轮并自行 list。
    - 在列表之后（含之前 1 s 内）写入的行留到下一轮处理，避免先建会话、后写行的 derive 被旧列表判成已关闭。
    - PUT 遇到 404 或错误时退避重试：3 s 起翻倍，最长 1 min。pair 变化或 `Trigger` 时立即推送。
    - continuation 写入后只让相关会话和 continuation 列表的缓存失效。
    - 单元级计数：有 pending 行时 syncer 额外的 tmux 进程从每 3 s 2 个降到 0；404 持续 9 min 时 PUT 从 180 次降到 13 次。
  - 位置：`internal/tree/continuation_sync.go:14-16, 69-112, 185-207`
  - 现象：
    - 有 pending 行时，每 3 s 多出 2 次 fork 和一次 inspect，最长持续 30 min；
    - AV 返回 404 期间，每 3 s PUT 一次，最长 10 min；
    - PUT 成功后 `InvalidateCache` 会清空整个 AV 缓存。
  - 修复方向：在 poll tick 末尾用 poller 的快照执行 SyncOnce；PUT 失败用指数退避；只让相关 ID 的缓存失效。
- [x] **`R3-L-25` [Batch B] [Go] working 的 Claude 会话每 tick 都重读 JSONL 末尾 64 KB** — PR #85
  - 修复（PR #85）：缓存记住上次扫到的最后一个完整行之后的 offset。文件增长时只扫新增字节，并保留已找到的标题；文件缩短或被改写时，重新扫描末尾 64 KB。
  - 位置：`internal/provider/claude.go:24, 989-1020`
  - 修复方向：记住上次读到的 offset，只扫描新增字节，并保留已找到的标题。
  - 置信度：plausible
- [x] **`R3-L-26` [Batch B] [Go] 零碎项** — PR #88
  - 修复（PR #88）：
    - Broadcast 对每个事件只编码一次（`SSEEvent.EncodedData`），N 个订阅者从 N 次编码降到 1 次。
    - PTY 泵直接发送读缓冲，不再每次读都复制。每帧的 context 保留：换成看门狗反而会让空闲终端多出定时器开销。
    - syncer 每小时清理一次：synced 行保留 1 天，failed 行保留到归档保留期（30 天），因为恢复时会把 failed 行迁到新会话。
    - 未做：可选的 pprof 端点。Caddy 会把整个 AgentMux 源都代理到 tailnet，暴露面不值得。
  - SSE 为每个订阅者重复编码 JSON（`internal/server/handlers_hooks.go:316-324`）：改为在 Broadcast 中只编码一次。
  - PTY 泵每次读都分配新缓冲、每帧新建 context（`internal/pty/manager.go:362, 381-386`）：writeFrame 是同步的，可以直接复用读缓冲。
  - `pending_continuations` 中 synced / failed 的行从不清理，Build 每次都会读取 failed 行：按时间清理。
  - 没有 pprof，进程自身约 0.6–0.8 个百分点的 CPU 无法拆分：可选增加一个只监听回环、需要鉴权的 pprof 端点。

---

## Batch F：运维体验与会话鉴权（服务端）

### - [x] `R3-M-19` [Batch F] [Go] 服务端自更新没有回滚，也不检查 systemd 的 KillMode — PR #91
- **修复（PR #91）**：
  - 自更新替换前把当前二进制保留为 `<exe>.prev`（硬链接，失败则复制；保留失败则本次更新失败）。`agentmux --rollback` 在读配置、开库之前执行，交换 `<exe>` 与 `<exe>.prev`，再执行一次即回到新版本。
  - 与修复方向的差异：`.prev` 一直保留到下一次更新覆盖，而不是“健康运行一段时间后删除”，这样任何时候都能回滚，代价是多占一个二进制的磁盘。没有做崩溃循环自动回滚，改为文档给出手动步骤。
  - systemd 检查：有 `INVOCATION_ID` 时，从 `/proc/self/cgroup` 取 unit（区分 user / system），执行 `systemctl [--user] show -p KillMode -p Restart -p RestartForceExitStatus`。要求 `KillMode=process|none`，且 Restart 能重新拉起；否则 `/api/update/status` 的 `can_self_update=false`，原因里附 drop-in 修复命令，启动日志告警一次；读不到时 fail-closed。结果缓存 30 s，Check / StartApply 时重新评估，修好 unit 并 `daemon-reload` 后无需重启 agentmux。
  - 退出码按 unit 选择：`Restart=always|on-success` 时 exit 0；`on-failure` 或 `RestartForceExitStatus=75` 时 exit 75。
- **位置**：`internal/updater/updater.go:673`（直接 rename 覆盖，不留备份）、`cmd/agentmux/main.go:329-341`（在 systemd 下以 exit 0 退出，依赖 `Restart=always` 拉起）
- **触发**：
  - 新版本启动即崩溃：systemd 每 3 s 重启一次，Web 不可达，旧二进制已经不在，只能 SSH 上去手动恢复。
  - #42 之前安装、没有补 drop-in 的主机：点击“更新”会连带杀掉 tmux 和全部 Agent（R2-H-01 的存量风险）。
  - 自写的 unit 使用 `Restart=on-failure` 时：exit 0 不会被拉起。
- **修复方向**：
  - 替换前保留 `agentmux.prev`，新版本健康运行一段时间后再删除，并提供 `--rollback`。
  - 启动时检测到 `INVOCATION_ID` 后，从 `/proc/self/cgroup` 取 unit 名，查询 `systemctl --user show -p KillMode,Restart`。不满足要求时，在日志和 `/api/update/status` 中把自更新标为不可用，并给出修复命令。
  - 可选：systemd 下改用非 0 退出码，配合 `RestartForceExitStatus`。
- **置信度**：confirmed

### - [x] `R3-M-20`（服务端）[Batch F] [Go] 可观测性不足：健康检查太浅，后台错误被静默吞掉，用户无从自助诊断 — PR #91
- **修复（PR #91）**：
  - 新增 `internal/health.Probe`：poller 的扫描错误和每次 AgentsView 请求的结果都上报。故障开始时立即记一条日志，持续故障最多每 5 min 一条（带次数），恢复时记一条；抖动也有上限。
  - `TreeResponse` 增加可选字段 `agentsview_ok` / `agentsview_error`，与 #84 的 Web 契约一致（只有严格为 `false` 时提示；没有 AV 客户端时不输出该字段）。原因文本不含请求 URL 和 token。
  - 新增需鉴权的 `GET /api/diagnostics`：tmux（二进制、socket、版本、可达性、poller 状态）、AgentsView（URL、是否配置 token、可达性、token 是否被接受）、各 provider 最近一次收到 Hook 的时间与 has_hooks 数、systemd unit 检查结果、自更新 / 回滚是否可用、运行时长、监听地址、数据目录。不含 auth token、cookie 密钥和 AV token（有测试断言）。
  - 找不到 AgentsView token 时启动日志告警。
  - `agentmux doctor` 放在 Batch F 的第 3 个 PR（CLI）。
- **位置**：
  - `internal/server/server.go:121-132`：`/api/health` 只返回 ok 和版本号
  - `internal/state/machine.go:621-626`：poller 的非超时错误直接 continue
  - `internal/tree/projection.go:293-296`：AgentsView 失败时静默使用缓存
  - `internal/config/config.go:124-131`：找不到 AV 配置时静默以无 token 状态运行
  - `internal/tmux/client.go:172-186`：只有超时会写日志
  - 整个 `internal/` 只有 14 处 `log.Printf`
- **影响**：tmux、AgentsView 或 Hook 任一配置出错，表现都只是“树变扁、标题不对、不提醒”，用户无法判断是哪一层出了问题。
- **修复方向**：
  - poller、AV、tmux 错误加限频日志，恢复时打印一条“已恢复”。
  - `TreeResponse` 增加**可选**字段 `agentsview_ok`（以及降级原因），供 Web 端提示（见 Batch D）。
  - 新增需要鉴权的 `/api/diagnostics` 或 `agentmux doctor` 子命令，内容包括：tmux 是否可达及其版本、AV 是否可达及鉴权是否通过、各 provider 最近一次收到 Hook 的时间、has_hooks 的比例、KillMode、数据目录、监听地址。
- **置信度**：confirmed

### - [x] `R3-M-21` [Batch F] [Ops] Hook 接入全靠手工：没有 hooks.json 模板，没有 Claude 转发器或配置片段；转发器写死端口，失败时静默丢弃 — PR #92
- **修复（PR #92）**：
  - 新的通用转发器 `deploy/agentmux_hook.py`，`agy_hook_agentmux.py` 改为指向它的符号链接，现有 AGY 配置调用的路径不变。支持 `--agent claude|agy`；URL 依次取 `--url` / `AGENTMUX_HOOK_URL`（完整 URL 或基础 URL）、配置中的 `listen_addr`、默认值；从 `$TMUX_PANE` 取值发送 `X-Tmux-Pane`；失败时在 `~/.local/state/agentmux/hook-forward.log` 记一行（不含 payload，256 KiB 轮转）。对 Claude Code 不输出任何内容，对 AGY 输出它要求的 JSON。
  - `deploy/hooks/claude-settings.json`（provider 能解析的 10 个 Claude 事件）和 `deploy/hooks/agy-hooks.json`（AGY 全部 6 个事件），由测试保证与生成器一致。
  - `agentmux hooks print|install claude|agy`：幂等、保守地合并（已转发的事件不动，其他内容和键顺序保持不变，用户禁用的 AGY 块不会被重新启用），修改前先备份，支持 `--dry-run` / `--settings`。只在临时 HOME 中测试过；线上的 hooks.json 和 settings.json 没有改动。
- **位置**：
  - `README.md:64`
  - `deploy/`：只有 `agy_hook_agentmux.py`，第 15-16 行写死 `HOOK_URL` 为 22180 端口，第 46-47 行 0.15 s 失败后直接丢弃、不留日志
  - `internal/server/handlers_hooks.go:182-200`：服务端已支持 `X-Tmux-Pane` / `X-Tmux-Session-Id`，但转发器没有发送
  - `internal/provider/claude.go:319-347`
- **修复方向**：
  - 在 `deploy/` 下提供 AGY 的 hooks.json 片段（覆盖全部 6 类事件）和 Claude Code 的 `settings.json` hooks 片段。
  - 转发器增加 `--agent claude|agy` 和可覆盖的 URL（环境变量，或读取 `listen_addr`），附带 `X-Tmux-Pane`，失败时写一行本地日志。
  - 可选（较大改动）：`agentmux hooks install agy|claude`，幂等合并配置。
- **置信度**：confirmed

- [x] **`R3-L-03`（服务端）[Batch F] [Go] [安全] 登出不会吊销会话** — PR #89
  - 修复（PR #89）：cookie 改为 `v2.<epoch>.<会话 ID>.<过期时间>.<mac>`。`DELETE /api/auth/session` 在服务端吊销该 cookie 的会话 ID（持久化到 `state.db`，重启后仍有效），并关闭该会话已打开的 SSE、PTY WebSocket 和进行中的请求。新增 `DELETE /api/auth/sessions`（需鉴权）：递增 `session_epoch`，此前签发的 cookie 全部失效，所有 cookie 连接一并关闭；Bearer 客户端和 `auth_token` 本身不受影响。旧的 v1 cookie 升级后仍可用，下次请求时换成 v2，第一次任何登出后作废。吊销状态读不出时 cookie 一律拒绝（fail-closed）。桌面端窗口在 epoch 递增后靠 token 交接重新登录，登录本身不递增 epoch，因此不会循环（有测试覆盖）。存储没有放进 preferences 表，因为 `GET/PUT /api/preferences` 会读写整张表。
  - 补充说明（Batch D 发现，第 3 个 Batch F PR 写进文档）：“登出所有会话”只吊销浏览器 cookie，不吊销访问权。桌面端持有 token，epoch 递增后它的窗口遇到 401 会 reload 一次并重新交接 token 登录（#87 的预期行为），所以踢不掉桌面端。要彻底吊销持有 token 的客户端，必须 `agentmux --rotate-token`、重启服务，再在浏览器和桌面端设置中填入新 token。#89 的 README 原文“a desktop window signs in again by itself”没有点明这意味着桌面端不会被踢出，已在 README 鉴权一节、`--rotate-token` 帮助文本和 `agentmux --help` 中改写清楚。`DELETE /api/auth/sessions` 的处理函数注释原本就写明 Bearer 客户端不受影响，接口没有误导性的 UI 文案（Web 端尚未提供该按钮）。
  - 位置：
    - `internal/server/session.go:115-161`：HMAC 无状态 cookie，在 `auth_token` 轮换前一直有效
    - `:267-275`：`handleDeleteSession` 只清除当前浏览器的 cookie
    - `server.go:183-197`、`internal/pty/manager.go:325-489`：只在握手时鉴权
  - 现象：在 A 标签页点退出登录，B 标签页已打开的终端仍可交互；复制出去的 cookie 最长 30 天内有效。
  - 修复方向：
    - 在 MAC 中加入可递增的 `session_epoch`，存放在偏好中；
    - 提供“登出所有会话”；
    - 服务端按会话跟踪 WS / SSE 连接，登出时一并关闭。
  - 桌面端部分见 Batch E。
- [x] **`R3-L-04`（服务端）[Batch F] [Go] cookie 只在 `/api/auth/check` 时滑动续期** — PR #89
  - 修复（PR #89）：续期移到鉴权中间件，任何 cookie 鉴权的请求只要 cookie 超过 1 天就重签，会话 ID 不变（之后登出仍能吊销）；WebSocket 握手不续期。
  - 位置：`internal/server/session.go:277-285`，中间件 `server.go:182-197` 不续期
  - 现象：页面或桌面窗口连续开 30 天，期间没有出过 SSE 错误，之后会被锁在外面。
  - 修复方向：对 cookie 鉴权的请求，在中间件中按天节流续期。
  - Web 端部分见 Batch C。
- [x] **`R3-L-16` [Batch F] [Go] 配置与 CLI 的易用性** — PR #92
  - 修复（PR #92）：未知键只告警（附最接近的正确键名），不会报错退出；`config.EnvVars` 一张表同时驱动环境变量覆盖、`--help` 和 README 检查；自定义 `flag.Usage`，写明配置路径、所有 `AGENTMUX_*` 变量、“只在启动时读取，修改后需重启”以及常见操作；新增 `--rotate-token`，只改写 `auth_token` 这一行，`AGENTMUX_AUTH_TOKEN` 生效时拒绝执行（只在临时配置上测试，线上 token 未轮换）；新增只读的 `agentmux doctor`。文档写明“登出所有会话”踢不掉持有 token 的桌面端，必须轮换 token。
  - 位置：
    - `internal/config/config.go:116`：丢弃了 `toml.MetaData`，未检查 `Undecoded()`
    - `:136-176`：13 个 `AGENTMUX_*` 环境变量没有文档
    - `cmd/agentmux/main.go:34-40`：只有 4 个 flag，没有自定义 Usage
    - README 中令牌轮换需要 4 个手工步骤
  - 修复方向：
    - 遇到未知键打印警告，并给出最接近的正确键名；
    - 自定义 `flag.Usage`，列出配置路径、环境变量和常见操作；
    - 新增 `--rotate-token`；
    - 说明配置不支持热加载。
- [x] **`R3-L-17` [Batch F] [Ops] `deploy/verify-e2e.sh` 依赖本机路径，没有预检，也不检查最常出错的项** — PR #92
  - 修复（PR #92）：新增 `--help`（列出所有可覆盖的变量）和 `--preflight`；工具按“覆盖值 → 默认路径 → `command -v`”的顺序查找并打印实际路径；Python 低于 3.11、没有 tomllib 时也能读出 token；新增断言：unit 的 `KillMode` / `Restart`（附修复命令），以及 AGY hooks.json 是否为全部 6 个事件注册了转发器（`ALLOW_NO_AGY_HOOKS=1` 时只告警）；Claude 的注册情况只做提示。没有对线上运行，由 `scripts/test_deploy_hooks.py` 用假工具和临时 HOME 覆盖。
  - 位置：`deploy/verify-e2e.sh:6-18`（写死 tmux / caddy / Caddyfile / CA 路径）、`:36-48`（没有依赖预检；tomllib 需要 Python ≥3.11）、`:142`
  - 修复方向：
    - 开头用 `command -v` 做预检，失败时回退到 PATH，并打印实际使用的路径；
    - 增加实际生效的 KillMode 断言，以及 hooks.json 是否注册了 agentmux 转发器的断言；
    - 增加 `--help`，列出可覆盖的环境变量。
- [ ] **`R3-L-28` [Batch F 登记，未排期] [Go + Web] [资源] 标题变化被当成拓扑变化：每次改标题都广播 `tree_updated`，所有客户端整树重拉**
  - 来源：Batch B 期间发现，Batch F 登记；本轮不修。
  - 位置：
    - `internal/state/machine.go` 的 `liveTopologyEntry`（约 398-408 行）包含 `avDisplayName` 和 `agyTitle`；
    - `buildLiveTopology` / `topologiesEqual`（约 1058-1093 行）逐字段比较；
    - `pollTick`（约 2059-2068 行）在不相等时调用 `BroadcastTreeUpdated("sessions_changed")`。
  - 根因：拓扑比较本来只为“会话增删、改名、换 agent、换项目、收起”服务，却把两个展示字段也放了进去。AGY 会话的标题随对话推进由本地文件更新，AgentsView 的 `display_name` 会在重命名或自动生成标题时变化；任何一个变化，poller 都会广播 `tree_updated`。
  - 影响：每次标题变化都会让每个打开的 Web 页面重新 `GET /api/tree`（线上约 33 KB）。服务端虽然有 #86 的共享 Build，但仍要做一次完整 Build；Web 端要整树替换并重算。会话多、AGY 活跃时会周期性出现这种无谓的整树刷新。
  - 修复方向（需要 Web 配合，按向后兼容的可选契约推进）：
    - 服务端：拓扑比较只保留结构字段（`tmuxCreatedAt`、`tmuxSessionName`、`agentType`、`profileID`、`avSessionID`、`project`、`hidden`）。标题变化改走轻量事件，例如新增 `titles_changed`（载荷 `[{tmux_session_id, tmux_created_at, title, av_display_name}]`），或在 `state_changed` 中携带可选的 `title` 字段。
    - Web：收到该事件后按节点原地更新标题，不重拉整树；不认识的事件按现状忽略。
    - 顺序：Web 先合入对新事件的处理，服务端再停止为标题广播 `tree_updated`。否则旧页面在下次整树刷新前会显示旧标题。
  - 置信度：代码路径 confirmed；频率未在线上实测。

---

## Batch C：Web 可靠性与性能

### - [x] `R3-H-03` [Batch C] [Web] 实时通道会“假在线”：SSE 没有看门狗，WS 不检查 pong，断线期间的按键被静默丢弃 — PR #73
- **位置**：
  - `web/src/lib/stores/app.svelte.ts:2540-2543`：heartbeat 只把 `sseConnected` 置为 true
  - `:2557-2568`：只靠 `onerror` 发现断线
  - `web/src/lib/components/TerminalPane.svelte:79-86`：WS 不是 OPEN 时 `sendBinaryText` 直接 return
  - `:280-320`：每 25 s 发 ping，但从不处理 pong（服务端 `internal/pty/manager.go:473` 会回 pong，SSE 每 15 s 发一次 heartbeat）
  - `web/src/lib/components/TopStatusBar.svelte:133-143`：SSE 状态只出现在 tooltip 里
- **触发**：睡眠唤醒、Tailscale 漫游、代理静默断流导致 TCP 半开。树状态冻结，顶栏仍显示绿色“已连接”。WS 重连期间敲下的 y / Enter / 1 全部丢失，终端上也没有遮罩提示。全仓没有 `online` / `offline` 监听。
- **影响**：直接破坏“不漏掉等待输入”的核心承诺：用户以为审批已经发出，实际没有。
- **修复方向**：
  - SSE 超过约 40 s 没收到任何帧，就主动 close、重连并 `refreshTree`。
  - WS 连续 2 个周期没有收到 pong，判定为已断开并重连。
  - 断线或重连期间，在终端上叠加“连接中断，输入不会发送”的提示，顶栏常显 SSE 断开状态。
  - 监听 `online` 和 `visibilitychange`，触发时立即探活。
  - 与 `R3-L-18` 的退避一起实现。
- **置信度**：机制 confirmed；半开连接的实际发生频率为 plausible。

### - [x] `R3-H-06` [Batch C] [Web] 深层 `$state` 代理加上 WorkspaceRail 的 O(N×R) 计算，导致每个 SSE 事件都全量重算 — PR #70
- **位置**：
  - `web/src/lib/stores/app.svelte.ts:1111`（`tree = $state<TreeResponse>`）、`:1124`（`workspaces = $state<Workspace[]>`）、`:572-596`、`:694-701`
  - `web/src/lib/components/WorkspaceRail.svelte:84-88`：每个工作区用 3 个 `@const`，各调用一次 `filterRootsByWorkspace` 等全树扫描
  - `web/src/lib/components/TreeSidebar.svelte:29-35`：每个事件都新建 `activePathKeys`，所有 TreeNodeItem 重新求值
- **实测**（jsdom，挂载真实组件）：
  - `state_changed`：45 会话 2.6 ms，200 会话 39.5 ms，其中 WorkspaceRail 独占 36.5 ms。
  - `tree_updated`：45 会话 7.6 ms，200 会话 83 ms。
  - 200 会话、每秒 3–10 个事件时，约占主线程 12–40%，并且每个事件都是 >16 ms 的长任务，会拖慢终端回显。
  - 6000 个事件后，堆稳定在约 34 MiB，没有泄漏。
- **修复方向**：
  - `tree` 和 `workspaces` 改为 `$state.raw`。代码已经是不可变更新，未发现原地修改，但改之前要逐一确认。实测 45 会话快 4.5 倍，200 会话快 23 倍。
  - 在 store 中加一个单遍 `$derived`，用按成员键建立的 Map，一次遍历得出各工作区的 unread、waiting、treeCount，复杂度降到 O(N+M)。
  - `activePathKeys` 内容不变时复用旧引用。
- **置信度**：confirmed（实测）

### - [x] `R3-M-04`（Web）[Batch C] [Web] 选中项、导航历史、终端 key 只按 `$N` 解析，server 重启或恢复后可能落到别的会话 — PR #78
- **位置**：
  - `web/src/lib/stores/app.svelte.ts:736-752`：`resolveSelectedNode` 优先按 tmux ID 匹配，不校验 `node_key` 或 `created_at`
  - `:2064-2080`
  - `:203-221`、`:1501-1528`：导航历史
  - `web/src/App.svelte:190`：`{#key selectedTmuxSessionID}`
  - `web/src/lib/components/TerminalPane.svelte:254,352`：重连 URL 里只有 `$N`
- **触发**：
  1. 选中 X（`$3`）。
  2. 主机重启并自动恢复后，X 变为 `$4`，`$3` 被会话 Z 占用。
  3. 新快照到来时，选中项按 `$3` 解析成了 Z。终端 key 不变，所以不会重建；如果旧 WS 断开时没收到 `closed`，会自动重连 attach 到 Z。
- **影响**：按键进入错误的 Agent，例如替别的会话批准了权限请求；焦点心跳把 Z 的 done 和未读清掉。
- **修复方向**：
  - 选中项和导航历史一起保存 `tmux_created_at`。`$N` 只有在创建时间也一致时才算命中，否则回退到 `node_key` 匹配，再不行就清空。
  - 终端 key 改为 `$N:created_at`。
  - 如果服务端已支持（Batch A），重连时带上 `created_at`。
- **置信度**：解析逻辑 confirmed（在 vite-node 中加载真实 store：`resolveSelectedNode($3, av:agy:X) -> av:agy:Z`）；WS 重连那一段为 plausible。

### - [x] `R3-M-05`（Web）[Batch C] [Web] SSE 重连后的重同步不完整：R2-L-11 / R2-M-01 的修复在 Web 端没有闭环 — PR #73
- **位置**：
  - `web/src/lib/stores/app.svelte.ts:2487-2499`：`snapshot` 只处理 `payload.tree`，忽略 `states` 和 `unread_count`，也不回退到 `/api/tree`
  - `:2471-2569`：重连路径不调用 `loadWorkspaces`，也不重新拉取更新状态
  - 服务端 `internal/server/handlers_hooks.go:256-276`：`Build` 失败或超过 10 s 时，只发出只含 states 的快照
  - `internal/state/machine.go:2269-2290`：R2-L-11 会主动断开慢订阅者，前提是“客户端靠新快照重同步”
- **影响**：节点一直停在 working，done 和未读丢失，未读计数错误，工作区筛选过期。要等到下一次拓扑变化才会纠正。
- **修复方向**：快照没有 tree 时，把 `states` 合并进当前树，或者直接 `refreshTree(false)`。非首次连接的快照之后，补调 `loadWorkspaces()` 和更新状态查询。
- **置信度**：confirmed（vite-node 复现：发送 `snapshot {states:{X:done}}` 后，状态仍为 working，也没有发出任何 fetch）
- 桌面端部分见 Batch E。

### - [x] `R3-M-26` [Batch C] [Web] 常驻的无限脉冲动画让合成器持续出帧；状态冻结时，blur 遮罩会进一步放大开销 — PR #78
- **位置**：
  - `web/src/lib/components/TreeNodeItem.svelte:768-794`：working / waiting 的 `::after` 使用 `infinite`
  - `:874-879`：`pending-badge` 无限旋转
  - `web/src/lib/components/AuthGate.svelte:306,323,384-387`：鉴权失效后应用仍挂载，上面盖一层 `backdrop-filter: blur(10px)`
  - `web/src/App.svelte:599-608` 及各 Modal 的 `blur(8px)`
- **现状**：PR #55 已经只用合成器属性，但只要还有一个 working 点，合成器就会按刷新率持续出帧。SSE 断开或鉴权锁定时状态停在 working，点一直脉冲；再叠加 blur 遮罩，每帧都要重新模糊整个窗口。
- **修复方向**：
  - 窗口失焦、`!sseConnected` 或鉴权锁定时，在根元素上加类，使用 `animation-play-state: paused`。
  - 动画只用于 `waiting_input`，或者限定为进入该状态时脉冲 3 次。
  - 遮罩改为纯色。
- **置信度**：代码 confirmed；功耗影响为 plausible。
- Modal 遮罩部分 — PR #87：各弹窗、销毁确认框的 `backdrop-filter: blur(8px)` 改为半透明纯色 `--backdrop`。

### - [x] `R3-M-28`（Web）[Batch C] [Web] `tree_updated` 没有防抖或 single-flight，启动时会做两次 Build，workspaces 没变也会整体替换 — PR #70
- **位置**：
  - `web/src/lib/stores/app.svelte.ts:2525-2538`：每个 `tree_updated` 都立即 `refreshTree` 并 `loadWorkspaces`
  - `:1567-1570` + `:2487-2493`：bootstrap 时 refreshTree 和 SSE snapshot 各做一次 Build
  - `:1878-1881`：`workspaces` 内容不变也整体替换
  - `:2918` 等处：操作之后重复刷新（例如 killNode 会自己 refreshTree，之后还会收到 `session_killed` 和一次拓扑变化）
- **修复方向**：
  - `tree_updated` 加 250–500 ms 尾防抖，并做 single-flight：请求进行中只标记为脏，结束后再补拉一次。
  - `workspaces` 先比较内容，有变化才赋值。
  - bootstrap 只依赖 snapshot。
  - 去掉操作后的冗余刷新。
- **置信度**：confirmed

### - [x] `R3-M-29` [Batch C] [Web] 清除 / 标记类辅助函数复制整棵树，没有结构共享 — PR #70
- **位置**：
  - `web/src/lib/stores/app.svelte.ts:959-995`（`clearPendingOnNodeInTree`）、`:997-1035`（`markUnreadOnNodeInTree`）、`:1037-1068`（`clearDoneOnNodeInTree`）：`children = node.children?.length ? clearList(...) : []` 总是生成新数组
  - 正确的参照写法：`applyStateChangedToTree`（`:904-951`）
- **实测**：选中一个 done 节点，45 会话 5.4 ms、200 会话 50.5 ms，代价等同于一次整树刷新。
- **修复方向**：未变化的节点保留原引用。
- **置信度**：confirmed

- [x] **`R3-L-01` [Batch C] [Web] 进行中的 `/api/tree` 响应会覆盖更新的 SSE `state_changed`** — PR #73
  - 位置：`web/src/lib/stores/app.svelte.ts:2019-2046`（`treeRefreshSeq` 只给 REST 请求之间排序，`applyTreeSnapshot` 无条件赋值）、`:2504-2506`
  - 现象：节点卡在 working。done 往往是该会话的最后一个事件，被覆盖后不会再有新事件来纠正。
  - 修复方向：刷新期间缓存 SSE 事件，响应落地后重放；或者服务端提供单调递增的状态版本号（需要服务端配合，可作为后续项）。
  - 置信度：客户端行为 confirmed（复现：`after SSE: done → after stale /api/tree: working`）。
- [x] **`R3-L-04`（Web）[Batch C] [Web] 桌面端的一次性 token 在启动时就被取走并丢弃** — PR #73
  - 位置：`web/src/lib/components/AuthGate.svelte:225`：即使 cookie 有效，也先 `takeDesktopToken()`
  - 现象：cookie 过期后无法自动恢复。
  - 修复方向：只在 `checkSession()` 失败后才调用 `takeDesktopToken()`。
  - 说明：按要求只改了调用顺序。会话中途 401 时用保留下来的桌面 token 自动重新登录未做，它与桌面端登出语义（`R3-L-03`，Batch E）相关。
  - 中途 401 自动恢复 — PR #87（`R3-L-03`（Web），Batch D）：桌面端（有 `window.__TAURI__` 且未登出）会话中途 401 时自动 reload 一次，由 init 脚本重新交接 token 并自动登录；10 分钟内再次 401 则停在令牌表单。纯浏览器行为不变。
- [x] **`R3-L-05` [Batch C] [Web] 服务短暂不可达时，AuthGate 直接显示空的令牌表单，且不重试** — PR #73
  - 场景：自更新重启、502、Tailscale 未就绪。两个视角分别发现了这个问题。
  - 位置：`web/src/lib/components/AuthGate.svelte:229-282`、`:100-106`；`web/src/lib/api.ts:138-162`（fetch 没有超时）
  - 修复方向：
    - 网络错误或 5xx 时显示“正在连接…”，并按退避重试 `checkSession`；只有 401 才显示令牌表单。
    - 校验请求加超时。
- [x] **`R3-L-18` [Batch C] [Web] SSE / WS 重连没有指数退避，也不感知 online 和可见性** — PR #73
  - 位置：`web/src/lib/stores/app.svelte.ts:2440-2469`（固定 3 s，每次都先 `checkSession`）、`web/src/lib/components/TerminalPane.svelte:349`（上限 8 s，不限次数）
  - 量化：断网 1 小时约有 1,200 次 SSE 重连、1,200 次会话探测、450 次 WS 握手。
  - 修复方向：1 → 30/60 s 指数退避加抖动；离线或页面不可见时暂停；收到 `online` 或 `visibilitychange` 时立即重试。
- [x] **`R3-L-19` [Batch C] [Web] 每次切换都重建 Terminal 和 WebGL 上下文，旧上下文要等 GC 才释放；上下文丢失后永久退回 DOM 渲染器** — PR #78
  - 位置：`web/src/lib/components/TerminalPane.svelte:368-412`、`:604-609`（dispose 时没有 `loseContext`）、`:399-406`（上下文丢失后不重建）
  - 修复方向：
    - dispose 前调用 `WEBGL_lose_context.loseContext()`；
    - 上下文丢失后，延时重建 WebglAddon；
    - 可选：复用同一个 Terminal 实例。
- [x] **`R3-L-21` [Batch C] [Web] 包体积：所有 Modal 和 xterm 都同步加载** — PR #78
  - 位置：`web/src/App.svelte:3-18`（11 个 Modal 静态导入）、`web/src/lib/components/TerminalPane.svelte:3-7`
  - 量化：主包约 740 KB，其中 xterm 核心 289 KB、webgl addon 101 KB、各 Modal 共 102 KB；登录页也要加载 xterm。
  - 修复方向：Modal 和 TerminalPane 改为 `import()` 懒加载。

---

## Batch D：Web 交互

### - [x] `R3-M-06` [Batch D] [Web] 默认快捷键截走终端按键，快捷键本身也几乎无法被发现 — PR #87
- **修复（PR #87）**：
  - 新默认值：折叠侧栏 `Ctrl+B` → `Ctrl+Shift+B`；项目名 `Ctrl+P` → `Ctrl+Shift+L`；返回 / 前进 `Alt+←/→` → `Ctrl+Shift+←/→`；同项目新建 `Alt+↓` → `Ctrl+Shift+↓`；跳转提醒 `Alt+N` → `Ctrl+Shift+G`。`Alt+Shift+←/→`（#61）不变。
  - 选键依据：xterm.js 不把 Ctrl+Shift+字母发给 PTY；`CSI 1;6 C/D/B` 在 bash、zsh、tmux 默认表和 Claude Code 中都没有绑定。避开页面拦不住的浏览器保留键（Chromium `kReservedCommandIds` 中的 Ctrl+Shift+N/T/W/Tab、退出键 Ctrl+Shift+Q、Firefox 的 Ctrl+Shift+P），以及 DevTools 的 Ctrl+Shift+I/J/C（可拦截，但在输入框里或对话框打开时快捷键不派发，会弹出 DevTools）。
  - 迁移：服务端存的是整张映射，因此由 `internal/store` 做一次性迁移（`applied_migrations`），只把仍等于旧默认值的绑定改为新默认值；自定义过的、或新键已被别的动作占用的保持不变。Web 端每个浏览器提示一次新键位，可在设置中改回。
  - 可发现性：顶栏加“快捷键一览”按钮和速查弹窗；设置页标出“会截走终端按键”的绑定，并对浏览器保留键、DevTools 键给出提示。
- **位置**：
  - `web/src/lib/utils/shortcuts.ts:108-117`：默认 `Ctrl+B`、`Ctrl+P`、`Alt+←/→`、`Alt+↓`、`Alt+N`
  - `:568-575`：代码里已经把 Ctrl+B / Ctrl+P 标成“与终端冲突”
  - `:682-705` 和 `web/src/lib/components/TerminalPane.svelte:435-445`：快捷键在 PTY 之前处理，命中后按键不会再进终端
  - `web/src/App.svelte:252-279`：快捷键提示只出现在“未选中会话”的空态里，而这个空态几乎被自动选中（`R3-M-08`）挡掉
  - 注意 #61 新增的 `Alt+Shift+Left/Right`
- **影响**：本机 tmux 前缀是默认的 `C-b`。Web 终端里整套 prefix 操作、readline 光标左移、Claude 的 Ctrl+B（转后台）、shell 的 Ctrl+P（上一条历史）、Alt+←/→（按词移动）都用不了。
- **修复方向**：
  - 默认绑定改为终端很少用的组合，例如 Ctrl+Shift+B/P、Alt+Shift+N 或 F 键。已存储了旧默认值的用户需要迁移，并提示一次。
  - 设置里标出“会吞掉终端按键”的绑定。
  - 加一个 `?` 或命令面板形式的快捷键速查入口。
- **置信度**：confirmed

### - [x] `R3-M-07` [Batch D] [Web] 折叠的子树把“待处理”藏起来；跳转后不展开、不滚动；折叠状态不持久化；跳转会静默改掉筛选条件 — PR #84
- **位置**：
  - `web/src/lib/components/TreeSidebar.svelte:27,41-49`：`collapsedNodeKeys` 只在内存中
  - `web/src/lib/components/TreeNodeItem.svelte:270-283,555`
  - `web/src/lib/stores/app.svelte.ts:2109-2134, 2366-2410`
  - 先确认 #61 / #62 是否已部分覆盖
- **修复方向**：
  - 折叠的节点显示子树中 waiting / done 的数量。
  - `selectNode` 时自动展开祖先，并 `scrollIntoView({block:'nearest'})`。
  - 折叠状态存入 localStorage。
  - 跳转导致切换工作区或重置筛选时，用 toast 说明。
- **置信度**：confirmed

### - [x] `R3-M-08` [Batch D] [Web] 每次加载或重载都自动选中第一个 live 节点，并顺手清掉它的未读；也不记得上次选中的会话 — PR #84
- **位置**：
  - `web/src/lib/stores/app.svelte.ts:2095-2106`：`hasAutoSelectedInitial`
  - `:2305-2327`：`selectNode` 会 `clearDoneOnNodeInTree` 并 `postFocus`
  - `:2240-2282`
  - `:1687-1693`：服务端每次自更新后，所有客户端会自动 reload
- **影响**：已完成的结果在用户没看到的情况下被标为已读；每次重载都要重新找回上下文。
- **修复方向**：
  - 持久化选中的节点，加载时优先恢复。
  - 没有记录时，优先选中 `waiting_input` 的会话。
  - 自动选中不触发清除未读，只有用户显式选择后才清除。
- **置信度**：confirmed

### - [x] `R3-M-09` [Batch D] [Web] “待处理”一词指两件事：顶栏计数把 waiting 和 done 加在一起，只要有已完成就常亮审批橙色 — PR #84
- **位置**：
  - `web/src/lib/components/TopStatusBar.svelte:158-171`、`:486-491`（`has-unread` 使用 `--signal-waiting` 橙色）、`:213-232`
  - `web/src/lib/stores/app.svelte.ts:676-682`
  - `web/src/lib/components/TreeNodeItem.svelte:119-138, 318-346`：行标签“待处理”指 waiting，“未读”指 done；按钮却叫“手动清除待处理”
  - WorkspaceRail 区分了橙色和绿色，与顶栏不一致
- **修复方向**：
  - 顶栏拆为“等待 N｜完成 M”，只有 waiting > 0 时才用橙色。
  - 统一术语，例如“等待输入 / 已完成未读 / 清除提醒”。
- **置信度**：confirmed

### - [x] `R3-M-10` [Batch D] [Web] 弹窗关闭规则不一致 — PR #87
- **修复（PR #87）**：所有弹窗和销毁确认框改用统一的 `modalShell`（`web/src/lib/utils/modalShell.ts`）：Esc 一律走 `isModalEscapeKey`，只有最上层弹窗响应；请求进行中不能关闭（取消 / 关闭按钮禁用），失败信息留在弹窗里；有输入或改动时点击背景不关闭并提示；更新下载 / 安装 / 重启期间可“收起”为顶栏进度胶囊，失败时自动重新打开显示原因。
- **问题**：
  - 创建类弹窗在提交中可以被关掉，失败信息写进已卸载的组件，用户看不到。
  - 点击背景会丢失已输入的内容。
  - ProjectModal 的 Esc 没有输入法组字防护。
  - UpdateModal 在下载期间完全关不掉。
- **位置**：
  - `web/src/lib/components/DeriveModal.svelte:323,339-345,670-676`、`:272-295`
  - `web/src/lib/utils/deriveModalKeys.ts:57-59`
  - `web/src/lib/components/RenameModal.svelte:40-50`
  - `web/src/lib/components/ProjectModal.svelte:54-62`：`:57` 是裸 `e.key === 'Escape'`，属于 R2-L-22 的同类问题，#39 引入，晚于 R2-L-22 的修复
  - `web/src/lib/components/UpdateModal.svelte:81-93,114`
  - 对照：只有 Revive 做了 R2-L-25 的防护（`app.svelte.ts:2716-2721`）
- **修复方向**：
  - Derive / Rename / Project 在提交中禁止关闭，或者关闭时把错误转为全局 `actionError`。
  - 有未保存的输入时，点击背景不关闭，或先确认。
  - Esc 一律走 `isModalEscapeKey`。
  - 更新下载改为可以收起到顶栏的进度胶囊。
  - 最好抽出统一的 Modal 外壳，同时解决 `R3-L-12`。
- **置信度**：confirmed

### - [x] `R3-M-11` [Batch D] [Web] 恢复列表的“忽略所选”默认全选、立即生效且不可撤销（#51） — PR #87
- **修复（PR #87，Web 侧）**：恢复列表默认不勾选；“忽略所选（N）”先弹出带数量的二次确认，焦点在“取消”，Esc 先撤回确认；解除父子关系、收起会话的 toast 带“撤销”。
- **未做**：后端 undismiss API 不在本批范围，“忽略”本身仍不可撤销（确认文案已注明），可作为后续项。
- **位置**：
  - `web/src/lib/components/RecoveryModal.svelte:19-20`：`selectedIds` 初始为全部
  - `:94-104, 253-261`：“忽略所选”不需要确认
  - `internal/store/archive.go:437-455`：改为 dismissed，没有恢复用的 API
  - 同类问题：
    - 解除父子关系（`TreeNodeItem.svelte:490-499`、`app.svelte.ts:3094-3106`）一键写回 AV；
    - 收起会话（`TopStatusBar.svelte:234-242`）的 toast 不带撤销。
- **修复方向**：
  - 默认不勾选。
  - “忽略”增加二次确认，并显示将要忽略的数量。
  - 解除父子关系时给出撤销 toast。
  - 后端 undismiss API 不在本批强制范围内，可以作为后续项。
- **置信度**：confirmed

### - [x] `R3-M-13` [Batch D] [Web] 会话多到几十个时，没有按名字查找或快速切换的入口 — PR #90
- **修复（PR #90）**：
  - 侧栏名称筛选：匹配标题、会话名、项目和 tmux ID（`$N` 精确匹配），保留祖先链；筛选时忽略折叠，清除后恢复。Enter 打开第一个自身匹配的终端，↓ 进入列表，Esc 清除。跳转到被筛掉的会话时自动清除筛选并在 toast 中说明。不跨重载保存。
  - 快速切换面板：新的可配置动作 `quick_switch`，默认 `Ctrl+Shift+K`（Ctrl+K 是 shell 的删至行尾；加 Shift 后 xterm.js 不发给 PTY）。排序为等待输入 → 未读 → 文本匹配度 → 最近访问。
  - 服务端：`quick_switch` 加入允许的动作和默认值；旧的已存映射里若别的动作已占用 Ctrl+Shift+K，新动作留空，避免出现重复键导致保存失败。
- **位置**：`web/src/lib/components/TreeSidebar.svelte:247-307`（只有项目下拉和类型按钮）、`web/src/lib/utils/shortcuts.ts:41-96`。`web/src/lib/utils/reparentSearch.ts` 已有现成的搜索与键盘选择逻辑，#61 的 `listNavigation.ts` 也可以复用。
- **修复方向**：
  - 侧栏加文本过滤，匹配标题、会话名、项目和 tmux ID，并保留祖先链。
  - 加一个 Ctrl+K 式的快速切换面板，waiting 的会话排在前面。
- **置信度**：confirmed（功能缺失）

### - [x] `R3-H-04`（Web）[Batch D] [Web] 桌面端通知通道离线时，Web 顶栏没有任何提示 — PR #84
- **说明**：主问题见 Batch E 的 `R3-H-04`。远端主窗口已获准 listen 桌面事件。
- 契约：桌面端（PR #74）通过 `app.emit` 向包括远端 `main` 在内的所有 webview 广播 `agentmux://notification-status`，载荷为 `NotificationStatusSnapshot`，新增可选字段 `channel_state`（`'unconfigured'|'connecting'|'connected'|'reconnecting'|'auth_failed'|'tls_error'|'redirected'|'error'`）、`channel_detail`（string|null，原因说明）、`channel_alert`（boolean）、`unread_count`（number|null）、`muted_for_secs`（number|null）；初始状态用 `window.__TAURI__.core.invoke('get_notification_status')` 获取（远端主窗口已获准，返回同一对象）。Web 仅当 `channel_alert === true` 时在顶栏常显“桌面通知离线”，文案可附 `channel_detail`，可选按钮调用已获准的 `invoke('open_settings_dialog')`；字段缺失、旧版桌面或无 `window.__TAURI__` 时不显示。
- **修复方向**：在桌面端（存在 Tauri 桥接时），Web 监听桌面端的通知状态事件（`agentmux://notification-status`，事件名以 Batch E 的实现为准），通道异常时在顶栏常显“桌面通知离线”。纯浏览器环境下不显示。
- **依赖**：必须做成可选，在事件不存在或桌面端为旧版本时静默无效果。

### - [x] `R3-M-20`（Web）[Batch D] [Web] AgentsView 不可用时，树静默变平 — PR #84
- **修复方向**：`TreeResponse.agentsview_ok === false` 时（字段由 Batch F 添加；作为可选字段处理，缺失时视为正常），在侧栏顶部提示“AgentsView 不可用，父子关系暂不完整”。

- [x] **`R3-L-03`（Web）[Batch D] [Web] 登出后桌面端不应自动重新登录；会话中途 401 时桌面端应自动恢复** — PR #87
  - 契约见 Batch E 的 `R3-L-03`（桌面）。
  - 登出：`DELETE /api/auth/session` 成功后、`location.reload()` 之前写入 `sessionStorage['agentmux:desktop-token-handover'] = 'suppressed'`。
  - 手动登录：令牌表单登录成功后移除该标记。
  - 会话中途 401（`R3-L-04`（Web）遗留）：仅当存在 `window.__TAURI__` 且标记不是 `suppressed` 时自动 reload 一次；时间记在 sessionStorage，10 分钟内再次 401 停在令牌表单，不循环 reload。纯浏览器行为不变。
- [x] **`R3-L-09` [Batch D] [Web] 深树或窄侧栏时，行内按钮和 ⋯ 菜单被挤出可视区；底部行的菜单溢出；Esc 关不掉菜单（#56）** — PR #90
  - 修复：菜单改为 `position: fixed`，按触发点（⋯ 按钮、右键位置或键盘时的整行）放置，下方放不下时翻到上方并限制在窗口内；树滚动时跟随所在行，行离开树的可视区时关闭；Esc / Tab 关闭并把焦点还给该行。树的祖先没有建立 fixed 包含块，因此不必把节点挪到 body。工作区归属收进一个可展开的条目。行内操作改为 `position: sticky; right: 0`。
  - 位置：
    - `web/src/lib/utils/treeLayout.ts:221`：画布最小宽度 = 状态点偏移 + 180 px
    - `web/src/lib/components/TreeNodeItem.svelte:333,944-954, 994-1008`：菜单绝对定位
    - `web/src/lib/components/TreeSidebar.svelte:97-103, 767-771`
    - `web/src/App.svelte:33-44`
  - 修复方向：
    - 菜单改为 fixed 定位，挂到 body 层，并在视口边缘自动翻转；
    - 行内操作使用 `position: sticky; right: 0`；
    - Esc 关闭菜单；
    - 工作区归属收进子菜单。
- [x] **`R3-L-10` [Batch D] [Web] 浏览器端的注意力提示偏弱** — PR #84
  - 位置：
    - `web/index.html:6`：静态标题，没有 favicon
    - `web/src/lib/components/SettingsModal.svelte:726-736`：权限状态直接显示英文原值，被拒绝时没有指引
    - `web/src/lib/stores/app.svelte.ts:177-178`：通知默认开启，但从不主动申请权限
    - `:2581-2605`：窗口在前台时也弹系统通知
  - 修复方向：
    - 标题加计数，并提供动态 favicon 角标；
    - 第一次出现 waiting 时，在应用内横幅引导用户授权；
    - 窗口在前台时只用应用内 toast；
    - 权限状态文案中文化。
- [x] **`R3-L-11` [Batch D] [Web] 加载中、出错、降级时显示成“空”或原始报错** — PR #84
  - 位置：`web/src/lib/components/TreeSidebar.svelte:317-352`（加载中也显示“没有匹配的活跃会话”）、`web/src/App.svelte:176-212`、`web/src/lib/stores/app.svelte.ts:2033-2036`（直接显示 `err.message` 原文）
  - 修复方向：
    - 首屏使用骨架屏；
    - “加载失败 + 重试”与“确实为空”分开显示；
    - 错误文案按网络错误、401、5xx 分类映射。
- [x] **`R3-L-12` [Batch D] [Web] 焦点管理问题** — PR #87
  - 修复：`modalShell` 打开时把焦点移入弹窗（`[data-autofocus]` 优先，否则第一个输入框），Tab 在弹窗内循环，关闭时还给原焦点，原焦点不在时还给终端；销毁确认框改为 `alertdialog`，默认聚焦“取消”；DeriveModal 初始焦点落在任务 / 目录输入框。
  - 弹窗不困住焦点，关闭后焦点不还给终端。
  - 销毁确认框打开时没有聚焦，也不能用 Enter 确认（`web/src/App.svelte:326-366`）。
  - DeriveModal 的初始焦点落在卡片上，而不是输入框（`web/src/lib/components/DeriveModal.svelte:148-151`）。
  - 修复方向：
    - 打开弹窗时记下当前焦点，关闭时还原；如果原焦点在终端，调用 `term.focus()`；
    - 焦点在弹窗内循环，或给背景加 `inert`；
    - 确认框默认聚焦“取消”。
- [x] **`R3-L-13` [Batch D] [Web] 切换终端时先闪“已断开”，终端空白期间没有提示，过早按下的键会丢** — PR #87
  - 修复：新增 `'connecting'` 状态（顶栏显示“连接中”，初始值也是它）；终端首次连接期间显示“连接中…”提示，直到首个输出（空闲 pane 最多 1.5 s）；首次连接打开前的按键最多缓存 4 KB，连上后在 resize 之后补发；首次连接失败或重连时不补发旧按键，仍显示“输入不会发送”。
  - 位置：`web/src/App.svelte:189-192`、`web/src/lib/components/TerminalPane.svelte:255, 261-278`、`web/src/lib/components/TopStatusBar.svelte:46-56`
  - 修复方向：
    - 增加 `'connecting'` 状态，显示“连接中…”；
    - 终端上加一层轻量的加载提示；
    - WS 连上之前缓冲少量输入，连上后补发。
- [x] **`R3-L-14` [Batch D] [Web] 可访问性** — PR #90
  - 修复：树改为扁平 ARIA 模式（行上带 `aria-level` / `aria-posinset` / `aria-setsize` / `aria-expanded`，去掉不在 treeitem 内的 `role=group`），每行 `aria-label` 含标题、状态、项目；整棵树只有一个 Tab 停靠点（roving tabindex），↑↓ / Home / End / ←→ 导航，Shift+F10 或菜单键打开菜单；菜单项为 `menuitem` / `menuitemcheckbox`，支持方向键；空闲点改为空心环，与运行中的实心点不靠颜色也能区分。对比度：深色 `--ink-muted` → `#8a91a1`、浅色 → `#5f6673`（均 ≥ 4.5:1），深色主按钮文字改为 `#0b1020`（6.2:1），浅色 waiting / done 文字改为 `#92400e` / `#03724f`。
  - 树的 ARIA 不完整：没有 `aria-expanded` / `aria-level`，子节点的 `role=group` 不在 treeitem 内部（`web/src/lib/components/TreeNodeItem.svelte:259-261, 564`）。
  - 每一行都是一个 Tab 停靠点。
  - 菜单项没有使用 `menuitem`（`:385`）。
  - “运行中”与“空闲”只靠颜色区分（`:286-289`）。
  - 对比度不足（`web/src/app.css:30,104`）：
    - `--ink-muted` 为 3.3–3.7:1；
    - 浅色主题的橙色约 2.9:1；
    - 深色主题主按钮约 3.0:1。
  - 修复方向：
    - 调深相关颜色，达到 WCAG AA；
    - 树改为单一 Tab 停靠点加方向键导航（可复用 #61 的 `listNavigation.ts`），并补全 ARIA；
    - 状态点附加只给读屏软件的隐藏文字。
- [x] **`R3-L-22` [Batch D] [Web] 每一行都渲染隐藏的操作按钮，DOM 偏重** — PR #90
  - 修复：`.row-actions` 只为悬停、持有焦点或菜单打开的行渲染。jsdom 实测 200 行：每行 9 个元素（约 1.8 k），原来 24 个（约 4.8 k）。点击或触摸选中的行持有焦点，操作按钮同样会出现，不妨碍 Batch G。
  - 位置：`web/src/lib/components/TreeNodeItem.svelte:333-381, 944-954`
  - 量化：200 行时约 5,555 个元素，平均每行 27 个。
  - 修复方向：只为悬停、聚焦或选中的行渲染 `row-actions`，或改为一个浮动操作条。
- [x] **`R3-L-27` [Batch D] [Web] 服务端更新后，已打开页面的懒加载 chunk 失效，弹窗和终端只剩“刷新页面”** — PR #84
  - 背景：#78（`R3-L-19` / `R3-L-21`）之后，弹窗和 TerminalPane 通过 `import()` 懒加载。服务端二进制被替换后（自更新、重新部署），旧页面引用的带哈希的 chunk 在新服务上已不存在。
  - 位置：`web/src/lib/lazyComponents.ts`（`lazyModule`）、`web/src/lib/components/LazyLoadError.svelte`
  - 影响：打开任意弹窗或切换到终端时只显示“加载失败 + 刷新页面”，需要用户自己判断并手动刷新。
  - 修复方向：
    - chunk 加载失败时自动 reload 一次；
    - 用 sessionStorage 标记防止循环 reload；reload 后仍失败，再显示提示；
    - 服务不可达（断网、服务重启中）时不 reload，以免页面变成浏览器错误页。

---

## Batch G：Web 窄屏与触屏

### - [x] `R3-M-12` [Batch G] [Web] 窄屏、手机和平板上基本不可用 — PR #93
- **修复（PR #93）**：
  - **窄屏布局**：`< 768 px`，或无 hover 且 `< 1024 px` 的触屏平板竖屏。导轨和侧栏改为覆盖式抽屉（`SidebarDrawer.svelte`）。
    - 打开：顶栏 ☰ 或 Ctrl+Shift+B。
    - 收起：选中会话（`selectNode` 非被动选择）、Esc、点背景。
    - 实测终端列数：390 px 手机从 2 列变为 45 列；768 px 平板从 46 列变为 92 列。
  - **触屏（`hover: none`）**：
    - 每行常显 ⋯。长按打开同一菜单（`utils/longPress.ts`），长按导轨上的工作区则编辑工作区。行不再 HTML5 可拖拽，菜单里有同样的关系操作。
    - 点按目标加大。
    - 终端不再自动聚焦，以免每次切换都弹出软键盘。
  - **按键条**：Esc、Tab、↑、↓、^C、⏎，触屏或窄屏时显示，放在终端下方（紧贴软键盘）。按键走 PTY 输入路径，方向键跟随 DECCKM，按下时不改变焦点。
  - **顶栏**：按自身宽度把次要按钮收进 ⋯ 菜单。
    - 宽度 ≥ 900 px 时不变：1280 px 窗口配默认侧栏时顶栏为 908 px。每多一个状态胶囊，阈值加 110 px。
    - 宽度 < 600 px 时，历史导航也收进菜单，面包屑只显示当前项。
  - **持久化**：侧栏宽度和折叠状态写入 localStorage。
  - **iOS 适配**：
    - `viewport-fit=cover` 配合 safe-area 内边距；
    - 软键盘弹出时 `#app` 贴合 visualViewport；
    - 触屏下输入框字号 ≥ 16 px；
    - 弹窗高度加 `dvh`。
  - **Android 适配**：`interactive-widget=resizes-content`。
  - **桌面宽度**：前后像素对比一致。
  - **未做**：平板横屏下用触摸拖动侧栏宽度；按住 ↑/↓ 连发。
- **位置**：
  - `web/src/App.svelte:374-389`：固定横向 flex，没有任何断点
  - `web/src/lib/components/WorkspaceRail.svelte:156-158`：常驻 52 px
  - `web/src/App.svelte:25` 和 `web/src/lib/utils/modalsTreeHelpers.ts:401`：侧栏默认 320 px、最小 230 px，宽度和折叠状态都不持久化
  - `web/src/lib/components/TreeNodeItem.svelte:944-954`：行内操作只在 hover 时出现
  - `:250-258`：依赖 HTML5 拖拽和右键菜单
  - `web/src/lib/components/TopStatusBar.svelte:626-631`
- **影响**：
  - 390 px 宽的屏幕上，终端只剩十几列。
  - 触屏没有 hover，行内操作没法用；iOS 上没有 contextmenu。
  - 软键盘上没有 Esc、方向键、Tab、Ctrl+C，而 Agent 的审批操作需要这些键。
- **修复方向**：
  - 宽度 < 768 px 时，侧栏改为覆盖式抽屉，选中会话后自动收起。
  - 在 `(hover: none)` 设备上常显 ⋯ 按钮。
  - 终端上方加按键条：Esc、Tab、↑、↓、Ctrl+C、Enter。
  - 顶栏的次要按钮收进溢出菜单。
  - 持久化侧栏宽度和折叠状态。
- **置信度**：布局 confirmed；触屏细节为 plausible。

---

## Batch E：桌面端

### - [x] `R3-H-02` [Batch E] [Desktop] [安全] 默认地址和静态可信源仍是 `https://av.whrpc/term/`：新装或未迁移的客户端直接不可用，报错还指向错误的原因；未迁移时 token 会交给 AgentsView 的源 — PR #69
- **位置**：
  - `desktop/crates/agentmux-core/src/config.rs:11`（`DEFAULT_REMOTE_URL`）
  - `config.rs:17-21`（`STATIC_TRUSTED_ORIGINS` 含 `https://av.whrpc`，不含 `agentmux.whrpc`）
  - `config.rs:400-445`（`decide_main_navigation`）
  - `desktop/src-tauri/capabilities/remote-main.json:9`
  - `desktop/src-tauri/ui/settings.html:341-342, 595`（占位符、提示文案、回填值）
  - `desktop/src-tauri/src/lib.rs:650-690`（token 交接的源、导航守卫）
  - `desktop/src-tauri/src/sse_client.rs:282-318`（reqwest 默认重定向策略；401 时提示“请检查访问令牌”）
  - `deploy/caddy-av-whrpc.snippet:44-47`（`/term/*` 302 到 `agentmux.whrpc`）
- **现象**：
  - **主窗口**：302 到 `agentmux.whrpc` 后，导航守卫判定为外站，转到系统浏览器打开。主窗口留白，每次建窗还会弹一次浏览器。
  - **后台 SSE**：reqwest 跨主机跟随重定向时会去掉 `Authorization`，于是 401，界面让用户反复去换令牌。
- **影响**：
  - 首次使用和迁移路径完全走不通。
  - 未迁移的用户，一次性 token 和桌面 IPC 能力都授予了会渲染不可信 transcript 的 AgentsView 源（R2-M-02 要防范的正是这个源）。
- **修复方向**：
  - 默认地址改为 `https://agentmux.whrpc/`，加载配置时把旧的默认值迁移到新地址。
  - 从静态白名单和 `remote-main.json` 中移除 `av.whrpc`。注意它们与 `STATIC_TRUSTED_ORIGINS` 的一致性测试。
  - SSE 使用 `redirect::Policy::none()`，收到 3xx 时提示“服务已迁移到 X，是否更新远端地址”。
  - 主窗口遇到从配置的源跳到其他源的重定向时，提示用户迁移，而不是静默改用外部浏览器打开。
- **置信度**：代码层 confirmed；WebView2 对重定向会触发 NavigationStarting，这一点按文档推断，未在实机验证。

### - [x] `R3-H-04`（桌面）[Batch E] [Desktop] 通知通道（后台 SSE）出故障时，用户完全看不出来 — PR #74
- **位置**：
  - `desktop/src-tauri/src/sse_client.rs:313-324, 466-469`：错误只写入 `notif_status`，然后最长 30 s 退避、无限重试
  - `desktop/src-tauri/ui/settings.html:382-395`：唯一展示错误的地方
  - `desktop/src-tauri/src/lib.rs:1250`：托盘 tooltip 固定为 “AgentMux”
  - `web/src/lib/components/AuthGate.svelte:221-236`：cookie 有效时，桌面端 token 从不被验证
  - `desktop/src-tauri/src/lib.rs:39-51`：远端主窗口没有 `save_desktop_config` 权限
- **触发**：
  - 轮换令牌后，用户在 Web 登录页填了新令牌，但 `desktop.toml` 仍是旧值，后台 SSE 一直 401。
  - 或者 `desktop.toml` 中的令牌写错了，但 30 天的 cookie 仍有效。

  这两种情况下工作台都正常，Toast 却永远静默。
- **修复方向**：
  - 连续出现 401 或证书错误时，弹一次 Toast，并把托盘图标和 tooltip 改为“通知已断开”。
  - 向主窗口发出通知状态事件，供 Web 顶栏显示（Batch D）。
  - 可选：遇到 401 时自动打开设置页并定位到令牌栏。
- **置信度**：confirmed

### - [x] `R3-M-05`（桌面）[Batch E] [Desktop] 断线、休眠或服务端重启期间进入 `waiting_input` 的会话，重连后不会补报 — PR #74
- **位置**：
  - `desktop/src-tauri/src/sse_client.rs:360-361`：只处理 `state_changed`
  - `desktop/crates/agentmux-core/src/sse.rs:38-44`：丢弃其他帧
  - 服务端每次连接都会推送带完整 `states` 和 `unread_count` 的 `snapshot`（`internal/server/handlers_hooks.go:256-283`）
- **关联**：R2-L-16 已经指出“断开期间的 state_changed 会丢失”，当时的修复只减少了重连次数。
- **修复方向**：
  - 解析 `snapshot.states`，与断线前最后已知的状态做比对。
  - 把新出现的 `waiting_input` 和未读 done 合并成一条汇总 Toast，例如“离线期间 3 个会话待处理”。
  - 进程启动后的首个连接只发汇总，或者不发。
- **置信度**：confirmed

### - [x] `R3-M-14` [Batch E] [Desktop] 隐藏到托盘后，没有任何持续可见的“待处理”提示 — PR #74
- **位置**：
  - `desktop/src-tauri/src/lib.rs:1435-1441`：关闭窗口即隐藏，`close_to_tray` 默认 true（`config.rs:60`）
  - `sse_client.rs:389-393`、`win32.rs:437-449`：对已隐藏的窗口调用 FlashWindowEx，不会有任何效果
  - `lib.rs:1240-1251`：托盘图标和菜单都是静态的
  - `agentmux-core/src/sse.rs:30-31`：事件里的 `unread_count` 没有被使用
- **修复方向**：
  - 根据 `unread_count` 更新托盘 tooltip 和角标图标。
  - waiting 类 Toast 使用 `scenario="reminder"` 或 `duration="long"`。
  - 首次隐藏时提示一次“仍在后台运行”。
  - 托盘菜单显示连接状态。
- **置信度**：confirmed

### - [x] `R3-M-15` [Batch E] [Desktop] Toast 没有 tag/group，不合并、不撤回，也不能静音；SSE 读循环会逐个同步 await Toast — PR #74
- **位置**：
  - `desktop/crates/agentmux-core/src/notify.rs:175-181`：去重键里包含每个事件都不同的时间戳，实际上不起去重作用
  - `notify.rs:47-54`：Toast XML 没有 tag、group，也没有 audio 设置
  - `desktop/src-tauri/src/win32.rs:53, 452-530`：只保留最近 32 个 Toast 对象
  - `win32.rs:592-594`、`sse_client.rs:394-433`：每个 Toast 最多同步等待 5 s
  - 全仓没有调用 `ToastNotificationHistory`
- **修复方向**：
  - 设置 `tag=node_key`、`group=agentmux`，同一会话的新通知替换旧通知。
  - 会话被聚焦或离开 waiting 状态时，从历史中移除对应通知。
  - 1–2 s 内的突发合并成一条摘要。
  - Toast 改为通过 channel 异步派发。
  - 托盘提供“暂停通知 30/60 分钟”。
- **置信度**：通知堆积 confirmed；超过 32 条后点击失效为 plausible。

### - [x] `R3-M-16` [Batch E] [Desktop] 主窗口首次加载失败后，没有任何重新加载的入口 — PR #81
- **位置**：
  - `desktop/src-tauri/src/lib.rs:796-805`：窗口已存在且配置未变时，只做 show 和 focus
  - `:1252-1258`：托盘“打开”
  - `desktop/src-tauri/src/win32.rs:427-432`：`SetAreBrowserAcceleratorKeysEnabled(false)` 连带禁用了 F5 和 Ctrl+R
  - `lib.rs:659-679`：没有加载失败处理
- **触发**：开机时 Tailscale 尚未就绪，或服务端正在重启。后台 SSE 会自行恢复，主窗口则一直停在错误页。
- **修复方向**：
  - 托盘加“重新加载工作台”。
  - 加载失败时显示本地离线页，提供重试和打开设置的入口。
  - SSE 恢复连接后，自动重新加载停在错误页的主窗口。
- **置信度**：confirmed

### - [x] `R3-M-17` [Batch E] [Desktop] 不支持开机自启 — PR #81
- **位置**：`desktop/src-tauri/Cargo.toml` 没有 autostart 插件，`tauri.conf.json` 的打包配置没有启动项，设置页也没有这个选项。
- **影响**：Windows 重启后，后台通知就中断了，与 `v1-spec` §3.5 中“常驻入口”的定位不符。
- **修复方向**：
  - 设置页增加“开机启动（最小化到托盘）”，通过 tauri-plugin-autostart 或写 HKCU Run 键实现。
  - 以 `--minimized` 启动时不弹出主窗口。
- **置信度**：confirmed

### - [x] `R3-M-18` [Batch E] [Desktop] 设置页的三个问题：没有“测试连接”；自定义 CA 只对 SSE 生效；配置损坏时被静默重置 — PR #81
- **位置**：
  - `desktop/src-tauri/ui/settings.html:336-360, 399-405`、`lib.rs:1312-1330`：没有测试连接的命令
  - `desktop/src-tauri/src/sse_client.rs:182-201`：`ca_cert_path` 唯一的使用处，WebView2 仍然只认系统根证书
  - `settings.html:354-357`：提示文案与实际行为不符
  - `lib.rs:1308`：`config::load().unwrap_or_default()`，解析失败时把整份配置静默替换为默认值，保存时覆盖原文件
- **修复方向**：
  - 增加“测试连接”，用 `/api/health` 和 `/api/auth/check` 分步区分 DNS、TLS、重定向、401 四类问题。
  - 修正证书提示文案。
  - 配置解析失败时，先备份原文件，再在设置页显示错误。
- **置信度**：confirmed
- 已完成：PR #69 做了“配置损坏时备份原文件（`desktop.toml.corrupt-<hash>`）并在设置页显示错误，`remote_url` 无效时只重置该字段”；PR #81 做了“测试连接”（DNS / TLS / 重定向 / 401 分步）和证书提示文案。

### - [x] `R3-M-27` [Batch E] [Desktop] 主窗口隐藏到托盘或最小化后，没有把 WebView2 设为不可见，整页仍全速运行 — PR #81
- **位置**：
  - `desktop/src-tauri/src/lib.rs:1435-1441`：HideToTray 只调用 `window.hide()`
  - `:1408-1462`：没有处理最小化和恢复事件
  - `desktop/src-tauri/src/win32.rs:416-435`：从未调用 `SetIsVisible`
- **影响**：页面不会进入 hidden 状态，CSS 动画、xterm 渲染、定时器都不节流。当前选中会话的 WS 会持续挂着一个 `tmux attach`。
- **修复方向**：
  - 在 hide / show / 最小化 / 恢复时，通过 `with_webview` 调用 `controller.SetIsVisible(false/true)`。
  - 隐藏超过 N 分钟后调用 `TrySuspend`。原生通知由 Rust 侧的 SSE 负责，不受影响。
- **置信度**：代码路径 confirmed；运行时效果需在 Windows 上验证。

- [x] **`R3-L-02` [Batch E] [Desktop] [安全加固] 远程主窗口被授予 `core:default`** — PR #69
  - 位置：`desktop/src-tauri/capabilities/remote-main.json:15`、`desktop/src-tauri/src/lib.rs:39-40`（`REMOTE_MAIN_PERMISSIONS`）
  - 问题：在 Tauri 2.13 中，这组权限包含 `core:image:default`（`allow-from-path`，没有路径范围限制，且项目启用了 `image-png`）、`core:tray:default`（`remove-by-id`）和 `core:event:default`（`emit_to`）。可信源一旦能执行脚本，就能读取 Windows 上任意 PNG、移除托盘图标、伪造事件。
  - 修复方向：换成实际用到的最小集合，例如 `core:event:allow-listen` / `allow-unlisten`。测试中加入对 `plugin:image|from_path` 等命令的拒绝断言。
- [x] **`R3-L-03`（桌面）[Batch E] [Desktop] 桌面端点击登出后立即自动重新登录** — PR #81
  - 位置：`desktop/crates/agentmux-core/src/config.rs:488-511`：init 脚本在每次文档加载（包括 reload）时都会重新注入一次性 token
  - 修复方向：登出改为经 IPC 处理，并抑制下一次 token 交接。
  - 契约：桌面端（PR #81）的 init 脚本在 `sessionStorage.getItem('agentmux:desktop-token-handover') === 'suppressed'` 时不定义 `window.__agentmuxTakeDesktopToken`。Web 在登出成功（`DELETE /api/auth/session`）后、`location.reload()` 之前执行 `sessionStorage.setItem('agentmux:desktop-token-handover', 'suppressed')`；手动登录成功后执行 `sessionStorage.removeItem('agentmux:desktop-token-handover')`。标记随 `"main"` webview 生命周期存在：重启应用或保存设置导致主窗口重建后恢复自动交接。Web 不配合时行为与现状完全一致。
- [x] **`R3-L-06` [Batch E] [Desktop] 更新失败时应用直接消失；更新窗口会抢焦点** — PR #81
  - 位置：
    - `desktop/src-tauri/src/win32.rs:639-682`：MSI `/passive` 由普通权限启动，拒绝 UAC 时 `ShellExecuteW` 已经返回成功，#60 的注释与实际行为不符
    - `desktop/crates/agentmux-core/src/update.rs:557-589, 620-650`：便携版替换失败回滚后不重启
    - `desktop/src-tauri/src/updater.rs:351-377, 846-849, 881-882`
    - `desktop/src-tauri/src/lib.rs:708-720`：更新窗口默认获得焦点，正在输入的按键会被抢走
  - 修复方向：
    - 用辅助进程等待安装程序或 msiexec 退出，失败时重新启动旧版本；
    - 替换脚本无论成功与否都启动目标 exe，并写下结果标记，下次启动时展示；
    - 自动检查发现新版本时用 `.focused(false)` 建窗，或改为 Toast 提示。
  - 置信度：plausible（未在 Windows 实测）
- [x] **`R3-L-15` [Batch E] [Desktop] 不记住窗口尺寸、位置和最大化状态；固定尺寸在 150% 缩放下可能超出屏幕** — PR #81
  - 位置：`desktop/src-tauri/src/lib.rs:659-665`（主窗口 1360×860）、`:695-699`、`:334-342`
  - 修复方向：使用 window-state 插件；初始尺寸按显示器工作区等比计算，并限制在工作区内。
- [x] **`R3-L-20` [Batch E] [Desktop] 设置窗口关闭后只是隐藏，WebView 常驻，每个事件还会收到一次 IPC** — PR #81
  - 位置：`desktop/src-tauri/src/lib.rs:194-212, 1113-1144`、`desktop/src-tauri/ui/settings.html:746-752`
  - 修复方向：主窗口存在时，设置窗口正常关闭并销毁，需要时再重建。

---

## 已核查、未发现问题（避免重复排查）

- **鉴权与 Origin**：
  - `Sec-Fetch-Site` 先 trim 再转小写比较；`same-site` / `cross-site` 一律拒绝；`none` 只放行安全方法；没有 Fetch Metadata 的写请求必须带合法 Origin。
  - 显式给出的 Bearer 错误时不回退到 cookie；`?token=` 只在 3 个 GET 端点生效。
  - `routingPath`（R2-L-03）和 Hook 的 loopback + JSON 限制（R2-L-02）修复完整。
  - 按 PSL 默认规则，`av.whrpc` 与 `agentmux.whrpc` 属于不同站点，Strict cookie 不会跨站携带。
- **SSE**：先订阅、再写首帧；溢出时关闭订阅；`defer cancel` 不泄漏；写超时不会残留到 keep-alive 复用的连接上（已测试）。
- **PTY / WS**：
  - 关闭顺序 Terminate → CloseNow → `wg.Wait`，没有死锁。
  - OSC 扫描器跨分片保持状态，超长 OSC 被丢弃，UTF-8 不受影响。
  - 在 cgroup 中实测，始终只有 1 个 attach 进程，没有泄漏。
- **tmux 注入**：rename / set-option 带 `--`；启动命令都经过 `ShellQuote`；会话名中的 `#(...)` 只做格式展开，不会被执行（已在独立 socket 实测）。
- **服务端自更新**：先校验 SHA256 再原子 rename；有 host 白名单；SemVer 比较正确。唯一的缺口是无法回滚，见 `R3-M-19`。
- **R2 修复复核**：
  - 正确：R2-M-03、M-04、M-05、M-06、M-08、M-09，R2-L-10、L-14、L-15、L-16。
  - #52、#53、#55（procView 与标题缓存）、#59（capture 门控）未发现问题。
- **长期运行**：
  - 服务端内存结构都有界；RSS 和 fd 平稳；日志量可以忽略。
  - Web store 的各集合有上限，监听器和 Observer 在销毁时清理；6000 个事件后堆稳定。
  - 桌面端 Rust 的 SSE 有 1→30 s 退避，去重表有上限。
- **低于报告阈值的候选**：
  - 恢复与 `GCStaleHiddenSessions` 之间存在极小的竞态窗口。
  - 恢复时如果 AGY profile 已删除，会静默回退到默认账号，但仍报告 OK。
  - `profileMatchesAgent` 使用启动时的静态 profile 列表。
  - AGY 标题缓存在一次解析失败后，会一直缓存空串，直到文件指纹变化。
