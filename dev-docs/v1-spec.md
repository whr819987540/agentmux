# 活跃会话树形终端驾驶舱（v1 需求与架构设计）

> [!NOTE]
> 本文档沉淀了前期调研与 Step 0（`xterm.js` + `tmux` + `agy`）手感验证后的最终需求与架构决策，供进入实现前确认。

## 1. 产品定位与核心原则

| 维度 | AgentsView（已有） | 本工具：活跃会话驾驶舱（新建） |
|---|---|---|
| **定位** | 历史档案馆（全量检索、复盘、统计、完整谱系） | **活跃驾驶舱（注意力保护、实时终端操控、任务树推进）** |
| **可见范围** | 全量历史会话 | 仅展示**当前活跃 `tmux` 会话** + **支撑树结构所必需的完整灰显祖先链** |
| **架构关系** | 单一事实来源（Source of Truth） | **独立伴生服务**（独立仓库，零侵入 `agentsview` fork，不影响合并 upstream） |
| **底层保活** | — | 直接复用远端 `whr-pc-ubuntu` 上的 **`tmux`**（关窗/休眠保活、零迁移成本、随时可 SSH `tmux attach` 兜底） |
| **客户端形态** | 浏览器 / Tauri | **Windows Tauri 薄客户端**为主（独占快捷键、系统托盘、原生提醒），**浏览器访问兜底** |

---

## 2. 系统总体架构

```mermaid
flowchart LR
    subgraph Win["Windows 本机"]
        Tauri["Tauri v2 薄客户端 (WebView2)<br/>快捷键透传 / 系统托盘 / 原生 Toast / 任务栏闪烁"]
        Browser["浏览器兜底 (Edge/Chrome)"]
    end

    subgraph Ubuntu["whr-pc-ubuntu (Tailscale)"]
        Caddy["现有 Caddy HTTPS<br/>仅 https://av.whrpc/term/"]
        App["伴生 Go 服务 (systemd --user)<br/>WebUI + PTY/WS + 状态聚合 + 树投影"]
        LocalDB[("伴生 SQLite<br/>hidden_sessions / pending_continuations / prefs")]
        Tmux["tmux Server<br/>agy / agy2~4 / claude / shell"]
        Adapters["Agent Provider 适配器<br/>v1: AGY Hooks + /proc fd 探测<br/>后续可扩展 Claude / Codex 等"]
        AV["AgentsView API<br/>127.0.0.1:22000"]
    end

    Tauri -->|Tailscale HTTPS + WSS| Caddy
    Browser -->|Tailscale HTTPS + WSS| Caddy
    Caddy -->|handle_path /term/*| App
    App -->|creack/pty attach| Tmux
    App --> LocalDB
    Adapters -->|HTTP 事件 + fd 扫描| App
    App <-->|REST API 读写树与 continuations| AV
```

### 关键架构决策
1. **统一 C/S 前端**：前端（Svelte/TS + `@xterm/xterm` WebGL）内嵌在远端 Go 服务中；Windows Tauri 薄客户端直接加载 `https://av.whrpc/term/`，日常迭代 UI/树逻辑**无需重新编译 Windows `.exe`**。
2. **多 Agent 通用底座（v1 先落地 AGY Provider）**：服务端按 `AgentProvider` 接口抽象进程识别、会话 ID 解析、Hook 事件接入、启动/复活命令生成与配色徽标；v1 优先完整实现 AGY（含多 profile `agy1~4`），后续接入 Claude / Codex / 其他 CLI 只需新增 Provider 即可复用整套树与终端能力。
3. **复用现有接入层**：仅在 `~/.agentsview/caddy/Caddyfile` 的 `https://av.whrpc` 块中通过 `handle_path /term/*` 反代到本服务（如 `127.0.0.1:22180`），不暴露到 `whrpc.searobin-alpha.ts.net`，自动复用现有 Tailscale 网段白名单与 OpenWrt LAN CA 证书。
4. **鉴权复用**：伴生服务在同用户下运行，调用本地 AgentsView API 时读取本机配置鉴权；伴生服务自身对外支持独立 Token 校验（首次在 Tauri / 浏览器保存）。

---

## 3. 核心功能需求（v1）

### 3.1 左侧「活跃投影树」

#### 可见性与筛选规则
- **全量 `tmux` 可见 + 类型筛选**：默认纳入远端全部活跃 `tmux` 会话（不漏掉非 AGY 会话），顶部提供紧凑类型筛选芯片：**`全部` / `AGY` / `Claude` / `Shell及其他`**，以及按项目筛选（复用 `~/.cc/projects.toml` 与 `@cc_project`）。
- **活跃投影算法（完整保留骨架祖先）**：
  1. 收集所有未被「收起/归档」的活跃 `tmux` 会话，通过 `/proc/<pid>/fd` 扫描 `presence/<cid>.lock` 精确映射为 AgentsView 会话 ID（`antigravity-cli:<cid>`），并识别 `agy` / `agy2` / `agy3` / `agy4` 账号与配色（沿用 `ccpick` 配色方案）。
  2. 从 AgentsView 拉取逻辑续接边（`GET /api/v1/session-continuations`）与原生父子关系（`parent_session_id`），合并本地尚未同步完成的 `pending_continuations`。
  3. 对每一个活跃节点向上回溯至根节点，**完整保留路径上的全部祖先节点**（不压缩中间层）。
  4. **剪枝**：既不活跃、子树中也没有任何活跃后代的历史节点**彻底不显示**。
  5. 尚未关联父节点的活跃 `tmux` 会话作为独立根节点展示。

#### 节点形态与操作
- **活跃节点（Live Node）**：
  - 展示：会话标题（优先 AGY 标题 / `tmux` 自定义名）、`agy1~4` 彩色徽标、实时状态点、项目标签。
  - 操作菜单：
    - **+ 续接 / 分叉子会话**（核心动作）
    - **设为某节点的子会话 / 解除父子关系**（手动调整树结构，同步写回 AgentsView）
    - **重命名会话**（同步 `tmux` 会话名）
    - **在 AgentsView 中查看**（新窗口/浏览器打开对应会话详情）
    - **收起 / 归档（不杀 `tmux`）**：将 `tmux` 会话移入「已收起」折叠区，移出活跃树视野但后台继续运行；可随时一键取消收起恢复到树中
    - **销毁终端（kill `tmux`）**：结束 `tmux` 会话使其退场（历史保留在 AgentsView；若其无活跃子节点，自身及不再需要的骨架祖先自动从驾驶舱消失）
- **骨架祖先节点（Ghost Node）**：
  - 视觉上灰显弱化（无活跃终端指示）。
  - 点击后右侧不占 PTY，展示**轻量上下文卡**：会话标题、项目、起止时间、前驱/后继概览，提供三个按钮：
    1. **+ 从此节点分叉新子会话**
    2. **一键复活终端**（新开 `tmux` 执行对应 profile 的 `agy --resume <cid>`，瞬间从 Ghost 变回 Live）
    3. **在 AgentsView 中打开完整记录**

---

### 3.2 派生子会话（续接 / 分叉）与父会话上下文注入

点击任意节点（Live 或 Ghost）的 **「+ 续接 / 分叉子会话」** 时：

1. **目录与账号继承**：
   - 自动继承父节点的工作目录与项目归属（`@cc_project`），允许在弹窗中临时修改；
   - `agy` 账号（`agy` / `agy2` / `agy3` / `agy4`）支持在设置中配置默认策略（继承父账号或指定默认账号），弹窗可临时切换。
2. **两种启动模式（用户可配置默认项 + 弹窗可临时覆盖）**：
   - **直启模式**：创建 `tmux` 后直接启动选定的 `agy` / `agy2~4`；
   - **Shell 先行模式**：创建 `tmux` 落入项目目录 shell（与 `ccnew` 习惯一致），手动启动 `agy` 后后端自动通过 `presence/<cid>.lock` 认领绑定。
3. **可选：自动携带父会话 ID 作为初始提示 / 参考**：
   - 弹窗提供可配置勾选开关（如 `携带父会话上下文参考`）+ 可编辑提示词模板（默认模板示例：`前序会话 ID: {{parent_cid}}，请结合该会话上下文继续后续任务：`）：
     - **若在弹窗中同时填了首句任务**：直启模式可直接用 `agy -i "<合成提示词>"`（`--prompt-interactive`）一步启动并开跑；
     - **若只勾选参考、想进终端自己补充内容**：启动交互式 `agy` 后将参考前缀文本填入输入框（不自动发送回车），方便直接续写。
4. **零延迟建树 & 延迟自动落库（应对 30s 同步窗口）**：
   - 点击创建的瞬间，伴生服务在本地 SQLite 写入一条 `pending_continuations` 记录（绑定 `tmux_session_id -> parent_session_id`），**左侧树 0ms 立即长出子节点**；
   - 后端后台轮询/监听 `/proc/<pid>/fd` 拿到新会话的 `cid` 后，待 AgentsView（`agy-reader` 30s 周期）入库 `antigravity-cli:<cid>`，自动调用 `PUT /api/v1/sessions/{id}/continuation` 完成持久化落库并清理 pending 记录。

---

### 3.3 状态高亮与注意力提醒（聚焦 AGY）

#### 状态定义
| 状态 | 含义 | 视觉与提醒行为 |
|---|---|---|
| `working` | AGY 正在思考或执行工具 | 蓝色/青色动态指示点 |
| `waiting_input` | 等待权限审批、确认或提问 | **橙色脉冲高亮** + 顶部未处理计数 + **原生 Windows Toast + 任务栏闪烁** |
| `done` | 本轮执行完成、用户尚未切入查看 | **绿色未读高亮** + 顶部未处理计数 + 可选 Toast；**切入该节点后自动清为 `idle`** |
| `idle` | 空闲已读 | 静默灰点 |
| `shell` / `other` | 普通 shell 或非 AGY 进程 | 中性标识 |
| `ghost` | 已关闭骨架祖先 | 灰显弱化样式 |

#### 三层状态检测策略（通用事件总线 + Agent Provider 适配）
1. **Agent 原生 Hooks（主信号，毫秒级）**：
   - 伴生服务提供通用事件接口 `127.0.0.1:22180/api/hooks/{agent}`（超时 `<200ms`、失败静默忽略，绝不阻塞 CLI）；
   - v1 优先为 `agy`（及 `agy2~4` profile，配合 `~/.local/bin/agy-sync-config` 同步策略）配置 `SessionStart`、`PreInvocation`、`PreToolUse`、`PostToolUse`、`PostInvocation`、`Stop` 钩子：`PreInvocation`/`PreToolUse`/`PostToolUse` → `working`，`Stop` → `done`（若当前已聚焦此节点则直接 `idle`）；后续 Claude Code 等只需对接同一 `/api/hooks/claude` 入口。
2. **`tmux` 响铃与终端通知（精准捕获 `waiting_input`）**：
   - 复用 `~/.tmux.cc.conf` 已启用的 `monitor-bell on` 与 `allow-passthrough on`：监听 `tmux` 的 `#{window_bell_flag}` 变化以及 PTY 流中的 `BEL (\x07)` / `OSC 9/99/777/7501`；
   - 当会话处于 `working`（如 `PreToolUse` 已触发但未收到 `PostToolUse`）且收到 `BEL`/通知，或输出静默超时且屏幕出现审批/交互提示时，立即升格为 `waiting_input`。
3. **PTY 活跃度兜底**：
   - 对未配置 hook 的进程或其他工具，结合 PTY 输出节流活动与静默时间提供基础活跃提示。

#### 快捷跳转
- 全局快捷键（如 `Alt+N` / `Ctrl+Shift+U`）一键跳转到下一个最紧急节点（优先级：`waiting_input` > `done`）。

---

### 3.4 右侧单焦点终端区

- 不做多节点同屏分屏，保持单焦点全屏大视野。
- 复用并打磨 Step 0 已验证的 `xterm.js` 配置：WebGL + Unicode 11 + Fit + OSC 52 + `Shift+Enter`（CSI u）+ 智能 `Ctrl+C` / `Ctrl+V`（含剪贴板截图上传粘贴远端路径）+ 浅色/深色主题 + 字号持久化。
- 顶部紧凑状态栏：当前节点面包屑路径（可直接点父节点切换）、账号徽标、连接状态、跳转 AgentsView、收起/销毁快捷按钮。

---

### 3.5 Windows Tauri v2 薄客户端

利用本机已有的 Rust/Cargo 环境构建极薄的 Windows 客户端（~5–10 MB），专注解决浏览器 4 项短板：

1. **独占快捷键透传**：拦截浏览器默认行为，使 `Ctrl+W`（终端删词）、`Ctrl+T`、`Ctrl+N`、`Ctrl+Tab` 等快捷键完整送达应用/终端，永不误关窗口。
2. **系统托盘常驻**：点击右上角关闭按钮默认最小化到托盘（托盘菜单提供「打开」「退出」），后台保持对远端 SSE 状态事件流的轻量订阅。
3. **原生提醒与任务栏高亮**：收到 `waiting_input`（及可选 `done`）事件且窗口不在前台时，触发 Windows 原生 Toast 通知 + Win32 任务栏闪烁（`FlashWindowEx`）；点击通知直接拉起窗口并聚焦到对应树节点。
4. **轻量配置层**：首次启动或设置页配置远端地址（默认 `https://av.whrpc/term/`）与 Auth Token。

---

## 4. 数据存储与接口草案

伴生服务本地仅维护一个极轻量的 SQLite 数据库（如 `~/.local/share/<project-name>/state.db`），不复制 AgentsView 历史数据：

- `pending_continuations`：`tmux_session_id`, `tmux_session_name`, `agent_type`, `child_cid`, `parent_av_session_id`, `status (pending|synced|failed)`, `created_at`, `synced_at`
- `hidden_sessions`：`tmux_session_id`, `tmux_created_at`, `hidden_at`（用 `session_id + created_at` 防止重启后同名误匹配）
- `runtime_states`：`session_key`, `agent_type`, `state`, `detail`, `updated_at`, `unread_done`（也可放内存 + 轻量快照）
- `preferences`：默认启动模式（`direct` / `shell`）、默认 Agent/profile、是否默认携带父会话 ID、提示词模板、主题/字号

---

## 5. 分阶段实施路线

| 阶段 | 目标与交付物 | 验收标准 |
|---|---|---|
| **Phase 1：远端服务 + 活跃投影树 + 基础终端闭环** | 搭建独立 Go + Web 项目部署至 `whr-pc-ubuntu`（`systemd --user` + Caddy `https://av.whrpc/term/`）：抽象 `AgentProvider`（v1 实现 AGY）、全量 `tmux` 列表 + 类型/项目筛选、AgentsView 树拉取与完整骨架祖先投影、收起/恢复与销毁、派生子会话（直启/Shell 可配 + 可选父会话 ID 注入 + `pending_continuations` 自动落库）、`xterm.js` 单焦点终端。 | 浏览器打开 `https://av.whrpc/term/` 即可日常使用，树形关系与 AgentsView 双向一致。 |
| **Phase 2：状态机与注意力提醒** | 接入通用 `/api/hooks/{agent}`（v1 落 AGY Hooks）+ `tmux` bell/OSC 检测，完成 `working` / `waiting_input` / `done` / `idle` 状态流（SSE 推送）、未读计数、一键跳待处理节点快捷键、Web 通知。 | 等待审批时秒级橙色高亮，完成后绿色未读高亮，切入自动消红。 |
| **Phase 3：Windows Tauri 薄客户端** | 构建 Windows Tauri v2 薄壳 `.exe`：加载 `https://av.whrpc/term/`、快捷键独占透传、系统托盘常驻、Windows 原生 Toast（点击定位节点）+ 任务栏闪烁。 | 替代 Windows Terminal 成为主力入口，关窗最小化到托盘，无误关快捷键与漏提醒。 |

---

## 6. 待确认项

1. **最终项目名**（不限定 `agy`，面向多 Agent 工具）：例如 `agentsterm`（与 `agentsview` 对仗）、`agenttree`、`agentmux` 或你偏好的名字？
2. **确认后是否直接开工 Phase 1**？
