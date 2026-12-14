<script lang="ts">
  import Icon from './Icon.svelte';
  import { appStore, isNodePending } from '../stores/app.svelte';
  import type { TreeNode } from '../types';
  import { describeDesktopChannel, openDesktopSettings } from '../utils/desktopBridge';
  import { serverUpdateProgressPercent } from '../utils/modalsTreeHelpers';

  let {
    onRequestKill,
  }: {
    onRequestKill: (node: TreeNode) => void;
  } = $props();

  const active = $derived(appStore.selectedNode);
  const activeIsPending = $derived(isNodePending(active) && Boolean(active?.tmux_session_id));
  const crumbs = $derived(appStore.breadcrumbs);
  const activeWs = $derived(appStore.activeWorkspace);
  const backTarget = $derived(appStore.backHistoryTarget);
  const forwardTarget = $derived(appStore.forwardHistoryTarget);

  const backTitle = $derived.by(() => {
    const keyHint = appStore.shortcuts.nav_back ? ` (${appStore.getShortcutLabel('nav_back')})` : '';
    if (!backTarget) return `返回上一个终端${keyHint}`;
    const name = backTarget.node.title || backTarget.node.tmux_session_name || backTarget.node.node_key;
    return `返回上一个终端: ${name}${keyHint}`;
  });

  const forwardTitle = $derived.by(() => {
    const keyHint = appStore.shortcuts.nav_forward
      ? ` (${appStore.getShortcutLabel('nav_forward')})`
      : '';
    if (!forwardTarget) return `前进到下一个终端${keyHint}`;
    const name =
      forwardTarget.node.title || forwardTarget.node.tmux_session_name || forwardTarget.node.node_key;
    return `前进到下一个终端: ${name}${keyHint}`;
  });

  // With the sidebar folded away, the main way back must sit where the eye already is
  // (top left, next to where the fold button was): the rail's own expand button is a small
  // icon at the bottom, and its "all sessions" entry also leaves the current workspace.
  const expandSidebarTitle = $derived.by(() => {
    const keyHint = appStore.shortcuts.toggle_sidebar
      ? ` (${appStore.getShortcutLabel('toggle_sidebar')})`
      : '';
    return activeWs
      ? `展开工作区「${activeWs.name}」的会话侧边栏${keyHint}`
      : `展开会话侧边栏${keyHint}`;
  });

  const jumpKeyHint = $derived(
    appStore.shortcuts.jump_urgent ? appStore.getShortcutLabel('jump_urgent') : '',
  );

  // R3-M-09: waiting for input and finished-but-unread are counted (and colored) apart; only
  // a session that waits for input turns the button orange.
  const attention = $derived(appStore.attentionCounts);
  const jumpTitle = $derived.by(() => {
    const keyHint = jumpKeyHint ? ` (${jumpKeyHint})` : '';
    return (
      `${attention.waiting} 个会话等待输入 / 审批，${attention.unread} 个会话已完成未读。` +
      `点击跳到下一个（等待输入优先）${keyHint}`
    );
  });

  // R3-H-04 (Web): the desktop client's notification channel is down (desktop client only).
  const desktopChannelAlert = $derived(appStore.desktopChannel?.alert === true);
  const zoomInHint = $derived(
    appStore.shortcuts.font_zoom_in ? ` (${appStore.getShortcutLabel('font_zoom_in')})` : '',
  );
  const zoomOutHint = $derived(
    appStore.shortcuts.font_zoom_out ? ` (${appStore.getShortcutLabel('font_zoom_out')})` : '',
  );

  function wsLabel(): string {
    if (!active || active.kind !== 'live') return '无终端';
    switch (appStore.wsStatus) {
      case 'connected':
        return '已连接';
      case 'connecting':
        return '连接中';
      case 'reconnecting':
        return '重连中';
      default:
        return '已断开';
    }
  }
</script>

<header class="topbar">
  <div class="topbar-left">
    {#if appStore.sidebarCollapsed}
      <button
        type="button"
        class="sidebar-expand-btn"
        onclick={() => appStore.setSidebarCollapsed(false)}
        aria-label="展开会话侧边栏"
        title={expandSidebarTitle}
      >
        <Icon name="panel-open" size={14} />
      </button>
    {/if}

    <div class="nav-history-group" role="group" aria-label="终端访问历史导航">
      <button
        type="button"
        class="nav-hist-btn"
        disabled={!appStore.canNavigateBack}
        onclick={() => void appStore.navigateBack()}
        aria-label="返回上一个终端"
        title={backTitle}
      >
        <Icon name="arrow-left" size={13} />
      </button>
      <button
        type="button"
        class="nav-hist-btn"
        disabled={!appStore.canNavigateForward}
        onclick={() => void appStore.navigateForward()}
        aria-label="前进到下一个终端"
        title={forwardTitle}
      >
        <Icon name="arrow-right" size={13} />
      </button>
    </div>

    {#if activeWs}
      {#if appStore.sidebarCollapsed}
        <!-- Clicking the workspace name reopens its list without leaving the workspace. -->
        <button
          type="button"
          class="ws-context-pill clickable"
          style="--ws-color: {activeWs.color || '#6e8efb'}"
          title={expandSidebarTitle}
          onclick={() => appStore.setSidebarCollapsed(false)}
        >
          <span class="ws-pill-dot"></span>
          <span>{activeWs.name}</span>
        </button>
      {:else}
        <span
          class="ws-context-pill"
          style="--ws-color: {activeWs.color || '#6e8efb'}"
          title="当前工作区: {activeWs.name}"
        >
          <span class="ws-pill-dot"></span>
          <span>{activeWs.name}</span>
        </span>
      {/if}
    {/if}

    <div class="breadcrumbs" aria-label="会话祖先路径">
      {#if crumbs.length === 0}
        <span class="crumb-empty">从左侧选择一个会话开始工作</span>
      {:else}
        {#each crumbs as crumb, idx (crumb.node_key)}
          {#if idx > 0}
            <span class="crumb-sep"><Icon name="chevron-right" size={12} /></span>
          {/if}
          <button
            type="button"
            class="crumb-btn"
            class:current={idx === crumbs.length - 1}
            class:ghost={crumb.kind === 'ghost'}
            onclick={() => void appStore.selectNode(crumb)}
            title={crumb.title || crumb.tmux_session_name || crumb.node_key}
          >
            {crumb.title || crumb.tmux_session_name || crumb.node_key}
          </button>
        {/each}
      {/if}
    </div>
  </div>

  <div class="topbar-right">
    {#if desktopChannelAlert && appStore.desktopChannel}
      <button
        type="button"
        class="desktop-channel-pill"
        data-testid="desktop-channel-alert"
        title="{describeDesktopChannel(appStore.desktopChannel)}。点击打开客户端设置"
        onclick={() => void openDesktopSettings()}
      >
        <Icon name="bell" size={12} />
        <span>桌面通知离线</span>
      </button>
    {/if}
    {#if appStore.sseLost}
      <!-- R3-H-03: the live event stream is down: states and badges may be stale. -->
      <span
        class="sse-lost-pill"
        role="status"
        data-testid="sse-lost"
        title="实时事件通道已断开：会话状态、等待输入与未读提醒可能不是最新的。正在自动重连"
      >
        <span class="ws-dot"></span>
        <span>实时通道断开</span>
      </span>
    {/if}
    {#if active}
      {#if active.tmux_session_id}
        <code class="tmux-id-chip" title="tmux 会话 ID ({active.tmux_session_name || ''})">
          {active.tmux_session_id}
        </code>
      {/if}

      <span
        class="active-badge"
        style="--badge-color: {active.profile_color || '#748094'}"
      >
        {active.profile_id || active.agent_type}
      </span>

      {#if active.kind === 'live'}
        <span
          class="ws-pill ws-{appStore.wsStatus}"
          title={appStore.sseConnected ? 'SSE 实时通道已连接' : 'SSE 连接重连中'}
        >
          <span class="ws-dot"></span>
          <span>{wsLabel()}</span>
        </span>
      {:else}
        <span class="ws-pill ws-ghost">历史骨架</span>
      {/if}
    {/if}

    {#if appStore.updateInProgress && !appStore.updateModalOpen}
      <!-- R3-M-10: the collapsed update dialog. -->
      {@const pct = serverUpdateProgressPercent(appStore.updateStatus, appStore.restartingAfterUpdate)}
      {@const restarting =
        appStore.restartingAfterUpdate || appStore.updateStatus?.state === 'restarting'}
      <button
        type="button"
        class="update-pill-btn update-progress-pill"
        data-testid="update-progress-pill"
        onclick={() => appStore.openUpdateModal()}
        title="服务端正在更新，点击查看进度"
      >
        <Icon name="download" size={12} />
        <span>
          {restarting ? '正在重启…' : pct > 0 && pct < 100 ? `更新中 ${pct}%` : '更新中…'}
        </span>
      </button>
    {:else if appStore.hasAvailableUpdate && appStore.updateStatus?.latest_version}
      <button
        type="button"
        class="update-pill-btn"
        onclick={() => appStore.openUpdateModal()}
        title="发现新版本 {appStore.updateStatus.latest_version}，点击查看更新"
      >
        <Icon name="download" size={12} />
        <span>{appStore.updateStatus.latest_version}</span>
      </button>
    {/if}

    <button
      type="button"
      class="jump-btn"
      class:has-waiting={attention.waiting > 0}
      class:has-unread={attention.waiting === 0 && attention.unread > 0}
      data-testid="attention-jump"
      onclick={() => void appStore.jumpToNextUrgent()}
      title={jumpTitle}
      aria-label="跳到下一个提醒：{attention.waiting} 个等待输入，{attention.unread} 个未读"
    >
      <Icon name="bell" size={13} />
      <span class="attn-seg" class:attn-waiting={attention.waiting > 0} data-testid="attention-waiting">
        等待 <span class="unread-count">{attention.waiting}</span>
      </span>
      <span class="attn-sep" aria-hidden="true">|</span>
      <span class="attn-seg" class:attn-unread={attention.unread > 0} data-testid="attention-unread">
        未读 <span class="unread-count">{attention.unread}</span>
      </span>
      {#if jumpKeyHint}
        <kbd class="kbd-hint">{jumpKeyHint}</kbd>
      {/if}
    </button>

    <!-- R3-M-06: the shortcut cheat sheet (bindings were only listed in an empty state). -->
    <button
      type="button"
      class="seg-tool shortcuts-help-btn"
      data-testid="shortcuts-help"
      aria-label="查看快捷键"
      title="快捷键一览"
      onclick={() => appStore.openShortcutsHelp()}
    >
      <Icon name="keyboard" size={14} />
    </button>

    <div class="divider"></div>

    <div
      class="font-controls"
      title="调整终端字号{zoomInHint || zoomOutHint ? ` (${appStore.getShortcutLabel('font_zoom_in')} / ${appStore.getShortcutLabel('font_zoom_out')})` : ''}"
    >
      <button
        type="button"
        class="seg-tool"
        onclick={() => appStore.adjustFontSize(-1)}
        aria-label="减小字号"
        title="减小字号{zoomOutHint}"
      >
        A-
      </button>
      <span class="font-val">{appStore.preferences.font_size}</span>
      <button
        type="button"
        class="seg-tool"
        onclick={() => appStore.adjustFontSize(1)}
        aria-label="增大字号"
        title="增大字号{zoomInHint}"
      >
        A+
      </button>
    </div>

    {#if active?.av_session_id}
      <button
        type="button"
        class="tool-btn"
        onclick={() => appStore.openInAgentsView(active)}
        title="在 AgentsView 中打开完整记录"
      >
        <Icon name="external-link" size={13} />
        <span>AV</span>
      </button>
    {/if}

    {#if active?.kind === 'live' && active.tmux_session_id}
      {#if activeIsPending}
        <button
          type="button"
          class="tool-btn clear-pending-btn"
          onclick={() => void appStore.clearPendingNode(active)}
          title="清除当前终端的提醒（等待输入 / 未读）"
        >
          <Icon name="check" size={13} strokeWidth={2.1} />
          <span>清除提醒</span>
        </button>
      {:else}
        <button
          type="button"
          class="tool-btn mark-unread-btn"
          onclick={() => void appStore.markUnreadNode(active)}
          title="将当前终端设为未读（未读 +1）"
        >
          <Icon name="mail-unread" size={13} />
          <span>设为未读</span>
        </button>
      {/if}
      <button
        type="button"
        class="tool-btn"
        onclick={() => void appStore.collapseNode(active)}
        title="收起/归档此终端（保留 tmux 会话）"
      >
        <Icon name="archive" size={13} />
        <span>收起</span>
      </button>
      <button
        type="button"
        class="tool-btn danger"
        onclick={() => onRequestKill(active)}
        title="销毁 tmux 终端"
      >
        <Icon name="trash" size={13} />
        <span>销毁</span>
      </button>
    {/if}
  </div>
</header>

<style>
  .topbar {
    height: 44px;
    flex-shrink: 0;
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    padding: 0 14px;
    background: var(--surface-panel);
    border-bottom: 1px solid var(--border-hairline);
  }

  .topbar-left {
    display: flex;
    align-items: center;
    gap: 8px;
    min-width: 0;
    flex: 1;
  }

  .nav-history-group {
    display: inline-flex;
    align-items: center;
    gap: 1px;
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-sm);
    padding: 1px;
    flex-shrink: 0;
  }

  .nav-hist-btn {
    border: none;
    background: transparent;
    color: var(--ink-secondary);
    width: 24px;
    height: 22px;
    border-radius: 4px;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    cursor: pointer;
    transition:
      background-color 0.12s ease,
      color 0.12s ease,
      opacity 0.12s ease;
  }

  .nav-hist-btn:hover:not(:disabled) {
    background: var(--surface-hover);
    color: var(--ink-primary);
  }

  .nav-hist-btn:disabled {
    opacity: 0.34;
    cursor: default;
  }

  .ws-context-pill {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 3px 8px;
    border-radius: 6px;
    font-size: 11.5px;
    font-weight: 600;
    color: var(--ink-primary);
    background: color-mix(in srgb, var(--ws-color) 16%, transparent);
    border: 1px solid color-mix(in srgb, var(--ws-color) 34%, transparent);
    flex-shrink: 0;
    max-width: 140px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .ws-context-pill.clickable {
    font-family: inherit;
    cursor: pointer;
    transition: background-color 0.12s ease;
  }

  .ws-context-pill.clickable:hover {
    background: color-mix(in srgb, var(--ws-color) 28%, transparent);
  }

  .sidebar-expand-btn {
    width: 28px;
    height: 26px;
    flex-shrink: 0;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    border: 1px solid var(--accent-border);
    border-radius: var(--radius-sm);
    background: var(--accent-soft);
    color: var(--accent);
    cursor: pointer;
    transition:
      background-color 0.12s ease,
      color 0.12s ease;
  }

  .sidebar-expand-btn:hover {
    background: color-mix(in srgb, var(--accent) 22%, transparent);
  }

  .ws-pill-dot {
    width: 7px;
    height: 7px;
    border-radius: 2px;
    background: var(--ws-color);
    flex-shrink: 0;
  }

  .breadcrumbs {
    display: flex;
    align-items: center;
    gap: 3px;
    min-width: 0;
    overflow-x: auto;
    scrollbar-width: none;
  }

  .breadcrumbs::-webkit-scrollbar {
    display: none;
  }

  .crumb-empty {
    font-size: 12.5px;
    color: var(--ink-muted);
  }

  .crumb-sep {
    color: var(--ink-muted);
    display: inline-flex;
    flex-shrink: 0;
    opacity: 0.7;
  }

  .crumb-btn {
    border: none;
    background: transparent;
    color: var(--ink-secondary);
    font-size: 12.5px;
    padding: 3px 6px;
    border-radius: 5px;
    cursor: pointer;
    max-width: 220px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    flex-shrink: 0;
  }

  .crumb-btn:hover {
    background: var(--surface-hover);
    color: var(--ink-primary);
  }

  .crumb-btn.ghost {
    color: var(--ink-muted);
    font-style: italic;
  }

  .crumb-btn.current {
    color: var(--ink-primary);
    font-weight: 600;
    font-style: normal;
  }

  .topbar-right {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-shrink: 0;
  }

  .tmux-id-chip {
    font-size: 11px;
    color: var(--ink-muted);
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
    padding: 2px 6px;
    border-radius: 5px;
  }

  .active-badge {
    font-size: 11px;
    font-weight: 600;
    padding: 2px 7px;
    border-radius: 5px;
    color: var(--badge-color);
    background: color-mix(in srgb, var(--badge-color) 15%, transparent);
    border: 1px solid color-mix(in srgb, var(--badge-color) 32%, transparent);
  }

  .ws-pill {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    font-size: 11px;
    font-weight: 500;
    padding: 2px 8px;
    border-radius: 999px;
    border: 1px solid var(--border-hairline);
    color: var(--ink-secondary);
    background: var(--surface-inset);
  }

  .ws-dot {
    width: 6px;
    height: 6px;
    border-radius: 50%;
    background: var(--signal-idle);
  }

  .ws-pill.ws-connected {
    color: var(--signal-done);
    border-color: var(--signal-done-border);
    background: var(--signal-done-bg);
  }

  .ws-pill.ws-connected .ws-dot {
    background: var(--signal-done);
  }

  .sse-lost-pill {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    font-size: 11px;
    font-weight: 500;
    padding: 2px 8px;
    border-radius: 999px;
    white-space: nowrap;
    color: var(--signal-waiting);
    border: 1px solid var(--signal-waiting-border);
    background: var(--signal-waiting-bg);
  }

  .sse-lost-pill .ws-dot {
    background: var(--signal-waiting);
  }

  .ws-pill.ws-reconnecting {
    color: var(--signal-waiting);
    border-color: var(--signal-waiting-border);
    background: var(--signal-waiting-bg);
  }

  .ws-pill.ws-reconnecting .ws-dot {
    background: var(--signal-waiting);
  }

  /* R3-L-13: a terminal being opened is not "已断开" (red). */
  .ws-pill.ws-connecting {
    color: var(--ink-secondary);
    border-color: var(--border-strong);
    background: var(--surface-inset);
  }

  .ws-pill.ws-connecting .ws-dot {
    background: var(--ink-muted);
  }

  .jump-btn {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    color: var(--ink-secondary);
    border-radius: var(--radius-sm);
    padding: 4px 8px;
    font-size: 12px;
    font-weight: 500;
    cursor: pointer;
    transition:
      background-color 0.12s ease,
      border-color 0.12s ease,
      color 0.12s ease;
  }

  .jump-btn:hover {
    background: var(--surface-hover);
    color: var(--ink-primary);
  }

  .jump-btn.has-waiting {
    border-color: var(--signal-waiting-border);
    background: var(--signal-waiting-bg);
    color: var(--signal-waiting);
    font-weight: 600;
  }

  .jump-btn.has-unread {
    border-color: var(--signal-done-border);
    background: var(--signal-done-bg);
    color: var(--signal-done);
    font-weight: 600;
  }

  .attn-seg {
    display: inline-flex;
    align-items: center;
    gap: 3px;
  }

  .attn-sep {
    opacity: 0.45;
  }

  .desktop-channel-pill {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    font-size: 11px;
    font-weight: 600;
    padding: 2px 8px;
    border-radius: 999px;
    white-space: nowrap;
    cursor: pointer;
    color: var(--signal-danger);
    border: 1px solid var(--signal-danger-border);
    background: var(--signal-danger-bg);
  }

  .update-pill-btn {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    border: 1px solid var(--accent-border);
    background: var(--accent-soft);
    color: var(--accent);
    border-radius: var(--radius-sm);
    padding: 4px 8px;
    font-size: 11.5px;
    font-weight: 600;
    cursor: pointer;
    transition:
      background-color 0.12s ease,
      border-color 0.12s ease;
  }

  .update-pill-btn:hover {
    background: color-mix(in srgb, var(--accent) 22%, transparent);
    border-color: var(--accent);
  }

  .unread-count {
    font-weight: 700;
    font-variant-numeric: tabular-nums;
    padding: 0 5px;
    border-radius: 999px;
    background: rgba(0, 0, 0, 0.2);
    font-size: 11px;
  }

  .kbd-hint {
    font-size: 10px;
    color: var(--ink-muted);
    background: var(--surface-chip);
    border: 1px solid var(--border-hairline);
    border-radius: 4px;
    padding: 0 4px;
    line-height: 1.45;
  }

  .jump-btn.has-waiting .kbd-hint {
    color: var(--signal-waiting);
    border-color: var(--signal-waiting-border);
    background: transparent;
  }

  .jump-btn.has-unread .kbd-hint {
    color: var(--signal-done);
    border-color: var(--signal-done-border);
    background: transparent;
  }

  .divider {
    width: 1px;
    height: 18px;
    background: var(--border-hairline);
    margin: 0 2px;
  }

  .font-controls {
    display: inline-flex;
    align-items: center;
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-sm);
    padding: 1px;
  }

  .seg-tool {
    border: none;
    background: transparent;
    color: var(--ink-secondary);
    border-radius: 4px;
    padding: 2px 6px;
    font-size: 11px;
    font-weight: 500;
    cursor: pointer;
  }

  .seg-tool:hover {
    background: var(--surface-hover);
    color: var(--ink-primary);
  }

  .shortcuts-help-btn {
    display: inline-flex;
    align-items: center;
    padding: 4px 6px;
  }

  .font-val {
    font-size: 11px;
    color: var(--ink-muted);
    font-variant-numeric: tabular-nums;
    min-width: 19px;
    text-align: center;
  }

  .tool-btn {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    border: 1px solid transparent;
    background: transparent;
    color: var(--ink-secondary);
    border-radius: var(--radius-sm);
    padding: 4px 7px;
    font-size: 12px;
    font-weight: 500;
    cursor: pointer;
    transition:
      background-color 0.12s ease,
      color 0.12s ease;
  }

  .tool-btn:hover {
    background: var(--surface-hover);
    color: var(--ink-primary);
  }

  .tool-btn.danger:hover {
    background: var(--signal-danger-bg);
    color: var(--signal-danger);
  }

  .tool-btn.clear-pending-btn {
    border-color: var(--signal-waiting-border);
    background: var(--signal-waiting-bg);
    color: var(--signal-waiting);
    font-weight: 600;
  }

  .tool-btn.clear-pending-btn:hover {
    background: color-mix(in srgb, var(--signal-waiting) 20%, transparent);
    border-color: var(--signal-waiting);
    color: var(--signal-waiting);
  }

  .tool-btn.mark-unread-btn:hover {
    background: var(--signal-done-bg);
    border-color: var(--signal-done-border);
    color: var(--signal-done);
  }

  @media (max-width: 960px) {
    .kbd-hint,
    .tmux-id-chip {
      display: none;
    }
  }
</style>
