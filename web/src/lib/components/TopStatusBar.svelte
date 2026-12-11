<script lang="ts">
  import { appStore } from '../stores/app.svelte';
  import type { TreeNode } from '../types';

  let {
    onRequestKill,
  }: {
    onRequestKill: (node: TreeNode) => void;
  } = $props();

  const active = $derived(appStore.selectedNode);
  const crumbs = $derived(appStore.breadcrumbs);

  function wsLabel(): string {
    if (!active || active.kind !== 'live') return '无终端';
    switch (appStore.wsStatus) {
      case 'connected':
        return 'Connected';
      case 'reconnecting':
        return 'Reconnecting';
      default:
        return 'Disconnected';
    }
  }
</script>

<header class="topbar">
  <div class="breadcrumbs" aria-label="会话祖先路径">
    {#if crumbs.length === 0}
      <span class="crumb-empty">请选择左侧会话节点</span>
    {:else}
      {#each crumbs as crumb, idx (crumb.node_key)}
        {#if idx > 0}
          <span class="crumb-sep">/</span>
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

  <div class="topbar-right">
    {#if active}
      <span
        class="active-badge"
        style="--badge-color: {active.profile_color || '#64748B'}"
      >
        {active.profile_id || active.agent_type}
      </span>

      {#if active.kind === 'live'}
        <span
          class="ws-pill ws-{appStore.wsStatus}"
          title={appStore.sseConnected ? 'SSE 实时通道已连接' : 'SSE 连接断开重连中'}
        >
          <span class="ws-dot"></span>
          {wsLabel()}
        </span>
      {:else}
        <span class="ws-pill ws-ghost">历史骨架</span>
      {/if}
    {/if}

    <button
      type="button"
      class="jump-btn"
      class:has-unread={appStore.tree.unread_count > 0}
      onclick={() => void appStore.jumpToNextUrgent()}
      title="跳转到下一个待处理会话 (Alt+N / Ctrl+Shift+U)"
    >
      <span class="unread-count">{appStore.tree.unread_count}</span>
      <span>跳至待处理</span>
    </button>

    <div class="divider"></div>

    <div class="font-controls" title="终端字号">
      <button
        type="button"
        class="tool-btn"
        onclick={() => void appStore.adjustFontSize(-1)}
        aria-label="减小字号"
      >
        A-
      </button>
      <span class="font-val">{appStore.preferences.font_size}</span>
      <button
        type="button"
        class="tool-btn"
        onclick={() => void appStore.adjustFontSize(1)}
        aria-label="增大字号"
      >
        A+
      </button>
    </div>

    <button
      type="button"
      class="tool-btn"
      onclick={() => void appStore.toggleTheme()}
      title="切换明/暗主题"
    >
      {appStore.preferences.theme === 'dark' ? '☀' : '☾'}
    </button>

    {#if active?.av_session_id}
      <button
        type="button"
        class="tool-btn"
        onclick={() => appStore.openInAgentsView(active)}
        title="在 AgentsView 中打开"
      >
        AV ↗
      </button>
    {/if}

    {#if active?.kind === 'live' && active.tmux_session_id}
      <button
        type="button"
        class="tool-btn"
        onclick={() => void appStore.collapseNode(active)}
        title="收起/归档此终端 (不杀 tmux)"
      >
        收起
      </button>
      <button
        type="button"
        class="tool-btn danger"
        onclick={() => onRequestKill(active)}
        title="销毁 tmux 终端"
      >
        销毁
      </button>
    {/if}

    <button
      type="button"
      class="tool-btn"
      onclick={() => (appStore.settingsModalOpen = true)}
      title="驾驶舱设置"
      aria-label="设置"
    >
      ⚙
    </button>
  </div>
</header>

<style>
  .topbar {
    height: 42px;
    flex-shrink: 0;
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    padding: 0 12px;
    background: var(--bg-panel);
    border-bottom: 1px solid var(--border-color);
  }

  .breadcrumbs {
    display: flex;
    align-items: center;
    gap: 4px;
    min-width: 0;
    overflow-x: auto;
    scrollbar-width: none;
  }

  .crumb-empty {
    font-size: 12.5px;
    color: var(--text-muted);
  }

  .crumb-sep {
    color: var(--text-muted);
    font-size: 12px;
    flex-shrink: 0;
  }

  .crumb-btn {
    border: none;
    background: transparent;
    color: var(--text-secondary);
    font-size: 12.5px;
    padding: 3px 6px;
    border-radius: 5px;
    cursor: pointer;
    max-width: 210px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    flex-shrink: 0;
  }

  .crumb-btn:hover {
    background: var(--bg-hover);
    color: var(--text-primary);
  }

  .crumb-btn.ghost {
    color: var(--text-muted);
    font-style: italic;
  }

  .crumb-btn.current {
    color: var(--text-primary);
    font-weight: 600;
    font-style: normal;
  }

  .topbar-right {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-shrink: 0;
  }

  .active-badge {
    font-size: 11px;
    font-weight: 700;
    padding: 2px 7px;
    border-radius: 5px;
    color: var(--badge-color);
    background: color-mix(in srgb, var(--badge-color) 16%, transparent);
    border: 1px solid color-mix(in srgb, var(--badge-color) 40%, transparent);
  }

  .ws-pill {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    font-size: 11px;
    padding: 2px 8px;
    border-radius: 999px;
    border: 1px solid var(--border-color);
    color: var(--text-secondary);
  }

  .ws-dot {
    width: 7px;
    height: 7px;
    border-radius: 50%;
    background: #64748b;
  }

  .ws-pill.ws-connected {
    color: #22c55e;
    border-color: rgba(34, 197, 94, 0.35);
    background: rgba(34, 197, 94, 0.1);
  }

  .ws-pill.ws-connected .ws-dot {
    background: #22c55e;
  }

  .ws-pill.ws-reconnecting {
    color: #f59e0b;
    border-color: rgba(245, 158, 11, 0.35);
    background: rgba(245, 158, 11, 0.1);
  }

  .ws-pill.ws-reconnecting .ws-dot {
    background: #f59e0b;
  }

  .jump-btn {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    border: 1px solid var(--border-color);
    background: var(--bg-chip);
    color: var(--text-primary);
    border-radius: 6px;
    padding: 3px 9px;
    font-size: 12px;
    cursor: pointer;
  }

  .jump-btn.has-unread {
    border-color: rgba(249, 115, 22, 0.55);
    background: rgba(249, 115, 22, 0.16);
    color: #fb923c;
    font-weight: 600;
  }

  .unread-count {
    font-weight: 700;
    padding: 0 5px;
    border-radius: 999px;
    background: rgba(0, 0, 0, 0.22);
    font-size: 11px;
  }

  .divider {
    width: 1px;
    height: 18px;
    background: var(--border-color);
    margin: 0 2px;
  }

  .font-controls {
    display: inline-flex;
    align-items: center;
    gap: 2px;
  }

  .font-val {
    font-size: 11px;
    color: var(--text-muted);
    min-width: 18px;
    text-align: center;
  }

  .tool-btn {
    border: 1px solid var(--border-color);
    background: var(--bg-chip);
    color: var(--text-primary);
    border-radius: 6px;
    padding: 3px 7px;
    font-size: 11.5px;
    cursor: pointer;
  }

  .tool-btn:hover {
    background: var(--bg-hover);
  }

  .tool-btn.danger {
    color: #f87171;
    border-color: rgba(248, 113, 113, 0.35);
  }
</style>
