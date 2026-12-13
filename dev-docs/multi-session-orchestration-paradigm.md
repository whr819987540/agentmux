# 多会话串行编排与自动监控工作范式

本文档沉淀在 `agentmux` 项目中实践验证过的一套**大型复杂改造 / 全量 Bug 清理的多会话工作范式**：由一个**主控会话**统筹全局，先通过 `/boost` 深度发现问题并拆解为无重叠批次，再以串行方式自动启动、监控并验收多个隔离的子会话（`/boost` 或 `/swarm` 模式），最终完成回归校验与自动化发版。

---

## 一、核心原则与适用场景

### 适用场景
- 全仓代码审查后的大规模 Bug 批量修复、跨模块重构、多端联动改造（如 Go 服务端 + Web 前端 + Rust/Tauri 桌面端）。
- 单一会话上下文窗口容易膨胀、任务跨度长、希望按模块拆分多个干净 PR 并保持 `main` 持续可发布。

### 五条设计原则
1. **职责分离**：主会话负责**发现问题、拆解批次、启动子会话、门禁验收、串行推进与发版校验**，不与子会话争抢同一代码文件的编辑权。
2. **清单即单一事实源（SSOT）**：所有发现的问题、批次划分、精确文件路径/行号/符号名与完成状态统一落盘在 `dev-docs/` 下（如 `dev-docs/code-review-bugs.md`），以 Markdown 复选框（`- [ ]` → `- [x]` + PR 号）驱动跨会话交接。
3. **强制隔离与串行推进**：每个子会话按 `AGENTS.md` 在独立 `.worktrees/` + feature branch 工作；主会话在确认前序批次已 squash-merge 到 `origin/main` 且 CI 绿灯后，才基于最新 `origin/main` 启动下一批次，从根源消除合并冲突与回退风险。
4. **三重门禁判定（防误判）**：绝不依赖单一状态信号（例如父对话 `RUN_STATE_IDLE`），必须同时核验 TUI 运行态、递归对话树状态、以及 Git/GitHub Ground Truth。
5. **异常 Fail-Closed**：一旦任一子会话出现空闲停滞、CI 失败、卡在人工确认或存在外部冲突 worktree，立即暂停自动推进并向用户告警，绝不强行跳过或覆盖。

---

## 二、标准四阶段执行流

```text
[Phase 1: 主会话 /boost 深度排查]
        │  多轮独立复核 + 本地测试基线验证
        ▼
[Phase 2: 拆解批次 & 落盘 dev-docs 清单]
        │  按子系统/文件边界划分为 Batch 1..N（纯文档 PR 自动跳过重型 CI 秒级合并）
        ▼
[Phase 3: 后台脚本零 Token 监控 + 事件唤醒主会话串行推进]
        │  Batch 1 ──(后台脚本触发唤醒 + 三重门禁通过)──▶ Batch 2 ──▶ ... ──▶ Batch N
        │  (每批独立 tmux 会话，运行 agy4 -i "/boost ..." 或 "/swarm ...")
        ▼
[Phase 4: 终局发版 & Release 绿灯验收]
           统一升级全部版本号文件 → PR/CI/Merge → wt.sh tag vX.Y.Z → 后台 gh run watch 盯完 Release 产物
```

### Phase 1：主会话 `/boost` 全量排查与交叉复核
1. 在主会话发起 `/boost` 任务，委派 `DeepInvestigator` 对仓库全量源码（后端、前端、桌面端、依赖关键行为、脚本与 CI）进行系统排查。
2. 主会话必须独立抽检关键文件与依赖源码，剔除误报、纠正不准确的行号或符号名；若发现遗漏模块，向同一子代理发起追加轮次补盲，直到全仓无盲区。
3. 输出按严重度分级（High / Medium / Low）且逐行核实的最终问题清单，同时记录已排除的疑似项以免后续重复排查。

### Phase 2：按文件边界拆解子问题并落盘 `dev-docs/`
1. 将问题清单按**代码目录与 CI 触发范围**拆解为若干内聚批次（例如：Desktop/Rust 单独成批以便一次触发 `Windows Desktop Test`；Go 核心状态机与投影树成批；Go PTY/WS/更新器/脚本成批；Web 前端成批；需结合宿主机动态调研的专项需求独立成批）。
2. 将完整清单写入 `dev-docs/`（含批次总览表、全局唯一编号如 `H-01`/`M-01`/`L-01`、精确路径与行号、根因、修复方向、复选框 `- [ ]`），并先通过标准 worktree + PR + CI 流程合入 `main`，确保后续每个子会话从 `origin/main` 拉起时都能直接读取同一份清单。
3. 为每个批次预先生成职责清晰、自包含的 Prompt，明确要求：
   - 严格遵守 `AGENTS.md`（worktree + 测试 + PR + CI + squash-merge + 清理 worktree）；
   - 合并前勾选 `dev-docs/` 中对应已完成项并注明 PR 号；
   - **中间批次切勿提及目标发版版本号**（防止提前触发自动发版），仅在最终批次附带版本号升级与打 tag 要求。

### Phase 3：启动、监控并串行推进子会话

#### 3.1 子会话模式选型：`/boost` vs `/swarm`
Antigravity CLI 中单条首消息仅展开一个前导 slash command，两种子会话模式各有所长：

| 模式 | 首消息前缀 | 内部执行机制 | 适用批次特点 |
|---|---|---|---|
| **Boost 模式** | `/boost <任务>` | 协调器路由给 `DeepCoder` / `DeepInvestigator` 进行多轮深度实现、审校与迭代修复 | 逻辑高度耦合、需要强审校闭环的复杂单线改造 |
| **Swarm 模式** | `/swarm <任务>` | 协调器拆分子任务给多个并行 worker（共享 board 协作 + 独立 verifier 校验） | 同一批次含多个文件边界清晰、可并行推进的子问题 |

> **关键约束**：在 Swarm 模式下，Prompt 中应明确要求协调器在同一 feature worktree（或通过 `workspace: "share"` 合并到同一 feature branch）交付干净的 PR，并在 PR squash-merge 后 `kill` 全部 worker，避免空闲 worker 滞留。

#### 3.2 子会话启动规范（`tmux` + `agy4 -i`）
使用 `tmux` 启动交互式 `agy4` TUI 会话（而非无状态的 `CreateConversation` 或 `-p` 打印模式），确保工作目录、代理环境、权限策略与多轮异步唤醒完全可靠：

```bash
tmux new-session -d \
  -s "agentmux-batch2" \
  -c "/home/whr-pc-ubuntu/projects/agentmux" \
  "agy4 -i '<quoted prompt>'; exec \"\${SHELL:-/bin/zsh}\""

# 绑定项目标签，便于 AgentMux Web / Desktop 实时展示与人工随时接入查看
tmux set-option -t "agentmux-batch2" @cc_project "agentmux"
```

该启动方式具备四项优势：
1. `cwd` 精确锁定在目标仓库根目录，避免多仓库共用 `default-cli-project` 导致的路径错位；
2. 自动复用 `agy4` 的独立数据目录（`acc4`）、代理配置（`px-run`）、模型配置与 `toolPermission: "always-proceed"`；
3. 交互式 TUI 原生支持 `/boost` 子代理异步回传与 `/swarm` 协调器多轮休眠唤醒，且保留完整终端输出供事后复盘；
4. 自动纳入 AgentMux 会话树，用户可随时点击查看 `/swarm board` 或接管对话。

#### 3.3 零 Token 后台脚本监控与事件唤醒机制（禁止定时刷新主会话）
- **反模式警告**：不要使用 `schedule` cron 每隔几分钟周期唤醒主会话去“看一下跑完没”——每次定时唤醒都会重传主会话的完整上下文（数十万 tokens），在子会话长达 15–40 分钟的运行期内造成严重 token 浪费。
- **推荐做法（事件驱动后台脚本）**：
  - 主会话在启动子会话后，仅拉起一个轻量的纯本地 Python 监控脚本（例如 `wait_for_session.py`）作为**后台任务**运行，随后主会话立即结束当前轮次进入完全休眠（**等待期间 LLM 消耗为 0 token**）。
  - 后台脚本每隔 20 秒在本地静默检查 tmux pane 画面、`ConversationService` 递归对话树与 `origin/main` / `gh pr list`，仅在命中以下任一终态或异常事件时输出 JSON 摘要并退出进程，从而触发 Antigravity 运行时**自动唤醒主会话一次**：
    1. `COMPLETED_AND_MERGED`：`origin/main` 相对基线出现新合并提交、无未关闭 PR，且 TUI 与对话树均稳定空闲（例如连续 40s 无活跃 spinner / 子代理）；
    2. `SESSION_EXITED`：tmux 会话或 `agy4` 进程退出；
    3. `IDLE_UNMERGED_OR_BLOCKED`：TUI 与对话树完全空闲超过 3 分钟，但尚未合并或仍有未关闭 PR（疑似等待人工输入、CI 失败或忘记合 PR）；
    4. `STALLED_TIMEOUT`：连续 15 分钟 TUI 输出、对话 `updateTime` 与 PR 均无任何变化（疑似卡死）。
  - 主会话被唤醒后，执行一次严谨的三重门禁终检：确认无误即启动下一批次子会话并挂起下一轮后台脚本；若命中异常则暂停自动推进并第一时间向用户告警。

#### 3.4 三重门禁校验（判断子会话真正结束且可放行下一批次）
实践证明，当父会话启动了 `/boost` 子代理或 `/swarm` worker 时，父会话的 `ConversationService.GetConversation().state.runState` 可能已显示 `RUN_STATE_IDLE`，而深层子代理仍在运行。因此必须同时通过以下三层校验：

1. **信号 1 — TUI 实时画面与进程状态**：
   - 通过 `/proc/<pid>/fd` 定位子会话绑定的 `presence/<cid>.lock` 获取精确对话 ID；
   - 执行 `tmux capture-pane -p -t <pane> -S -30` 检查底部状态区：确认不存在 `Generating`、活跃 `● Agent(...)` 或运行中的 Swarm worker，且已回到空闲输入提示符 `>`。
2. **信号 2 — `ConversationService` 递归对话树检查**：
   - 调用本机 `http://$ANTIGRAVITY_LS_ADDRESS/product.v1.ConversationService/ListConversations`，以父对话 ID 为根递归遍历所有 `parentConversationId` 后代（含孙代理与 Swarm worker），确认整棵树所有节点均为 `RUN_STATE_IDLE`。
3. **信号 3 — Git / GitHub Ground Truth 硬门禁**：
   - `gh pr list --state open` 确认无本批次遗留未合入 PR；
   - `git fetch origin main` 确认本批次 PR 已 squash-merge 到 `origin/main`，且 `gh run list --branch main --workflow ci.yml`（若改动 `desktop/**` 则含 `windows-tauri.yml`）最新提交结论为 `success`；
   - `git show origin/main:dev-docs/code-review-bugs.md` 核实本批次预期条目已勾选；
   - `git worktree list` 核实无与下一批次目标文件冲突的活跃外部 worktree（若检测到同仓库其他人工/自动会话正在修改重叠文件，自动顺延等待其合并后再启动下一批次）。

#### 3.5 异常处置策略（Fail-Closed）
当出现以下任一情况时，主会话**停止自动推进**并输出清晰诊断（卡点会话、PR 链接、CI 失败日志摘要或 TUI 末屏提问），等待用户指示：
- 信号 1 & 2 均已空闲，但 PR 未创建、未合并或 CI 失败；
- TUI 停在权限审批 / 多选提问界面等待用户输入；
- 单个批次运行超过预期阈值且长时间无新提交/无输出进展（疑似卡死）。

### Phase 4：末批次自动发版与 Release 验收
1. 在最后一个批次的 Prompt 中显式指定目标版本号（例如 `v0.3.0`），触发 `AGENTS.md` 的发版规范：
   - 同步更新全部版本号文件；
   - 完成 PR + CI + squash-merge；
   - 待 `origin/main` 的 `ci.yml` 绿灯后执行 `./scripts/wt.sh tag vX.Y.Z` 推送带注释 tag。
2. 主会话在最后一个批次通过三重门禁后，通过后台运行 `gh run watch <release-run-id>`（同样零 token 等待）盯完 `.github/workflows/release.yml`，确认 Linux（amd64/arm64）、Windows（Portable/NSIS/MSI）及 `SHA256SUMS.txt` 全部构建发布成功且 `Latest` 指针正确，被唤醒后向用户交付全流程战报。

---

## 三、快速自检清单（新建编排任务时对照）

- [ ] 主会话已完成全量排查并把问题清单提交到 `dev-docs/`？（纯文档 PR 自动触发 `Detect Changes` 跳过重型 CI，数秒合并）
- [ ] 各批次之间文件修改范围已尽量解耦，且中间批次 Prompt 未夹带发版版本号？
- [ ] 启动前已检查 `git worktree list` 与 `gh pr list --state open`，确保无冲突并行改动？
- [ ] 已确认子会话使用的 CLI profile（如 `agy4`）配置了正确模型、`trustedWorkspaces` 与 `toolPermission`？
- [ ] 已使用零 token 后台脚本（而非高频 `schedule` cron）监听子会话终态与异常 Fail-Closed 唤醒？
