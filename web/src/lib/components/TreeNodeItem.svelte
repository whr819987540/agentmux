<script lang="ts">
  import TreeNodeItem from './TreeNodeItem.svelte';
  import { appStore } from '../stores/app.svelte';
  import type { TreeNode } from '../types';

  let {
    node,
    depth = 0,
    openMenuKey = '',
    onToggleMenu,
    onRequestKill,
  }: {
    node: TreeNode;
    depth?: number;
    openMenuKey?: string;
    onToggleMenu: (nodeKey: string) => void;
    onRequestKill: (node: TreeNode) => void;
  } = $props();

  let expanded = $state(true);

  const isSelected = $derived(
    (node.kind === 'live' &&
      Boolean(node.tmux_session_id) &&
      node.tmux_session_id === appStore.selectedTmuxSessionID) ||
      node.node_key === appStore.selectedNodeKey,
  );

  const hasChildren = $derived((node.children?.length ?? 0) > 0);
  const menuOpen = $derived(openMenuKey === node.node_key);

  function badgeColor(n: TreeNode): string {
    if (n.profile_color) return n.profile_color;
    if (n.agent_type === 'claude') return '#D97706';
    if (n.agent_type === 'shell') return '#64748B';
    if (n.agent_type === 'agy') return '#1565C0';
    return '#6B7280';
  }

  function badgeLabel(n: TreeNode): string {
    if (n.profile_id) return n.profile_id;
    if (n.agent_type === 'claude') return 'claude';
    if (n.agent_type === 'shell') return 'sh';
    return n.agent_type || 'term';
  }

  function stateLabel(n: TreeNode): string {
    switch (n.state) {
      case 'working':
        return '运行中';
      case 'waiting_input':
        return '待审批/输入';
      case 'done':
        return '已完成 (未读)';
      case 'idle':
        return '空闲';
      case 'ghost':
        return '历史骨架';
      default:
        return n.state;
    }
  }

  function handleSelect(): void {
    void appStore.selectNode(node);
  }

  function handleContextMenu(e: MouseEvent): void {
    e.preventDefault();
    e.stopPropagation();
    onToggleMenu(node.node_key);
  }

  function handleMenuButton(e: MouseEvent): void {
    e.stopPropagation();
    onToggleMenu(node.node_key);
  }

  function runAction(fn: () => void): void {
    onToggleMenu('');
    fn();
  }
</script>

<div class="tree-branch">
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div
    class="tree-row"
    class:selected={isSelected}
    class:ghost={node.kind === 'ghost'}
    class:waiting={node.kind === 'live' && node.state === 'waiting_input'}
    class:done={node.kind === 'live' && (node.state === 'done' || node.unread_done)}
    style="padding-left: {8 + depth * 14}px"
    onclick={handleSelect}
    oncontextmenu={handleContextMenu}
    role="treeitem"
    aria-selected={isSelected}
    tabindex="0"
    onkeydown={(e) => {
      if (e.key === 'Enter' || e.key === ' ') {
        e.preventDefault();
        handleSelect();
      }
    }}
  >
    <button
      type="button"
      class="chevron-btn"
      class:invisible={!hasChildren}
      onclick={(e) => {
        e.stopPropagation();
        expanded = !expanded;
      }}
      aria-label={expanded ? '折叠子节点' : '展开子节点'}
      tabindex={hasChildren ? 0 : -1}
    >
      {expanded ? '▾' : '▸'}
    </button>

    {#if node.kind === 'live'}
      <span
        class="state-dot state-{node.state}"
        title={stateLabel(node) + (node.state_detail ? `: ${node.state_detail}` : '')}
      ></span>
    {:else}
      <span class="ghost-dot" title="历史骨架节点 (无活跃终端)"></span>
    {/if}

    <span
      class="profile-badge"
      class:ghost-badge={node.kind === 'ghost'}
      style="--badge-color: {badgeColor(node)}"
    >
      {badgeLabel(node)}
    </span>

    <span class="node-title" title={node.title || node.tmux_session_name || node.node_key}>
      {node.title || node.tmux_session_name || node.node_key}
    </span>

    {#if node.pending_sync}
      <span
        class="pending-badge"
        class:failed={node.pending_status === 'failed'}
        title={node.pending_status === 'failed'
          ? '父子关系同步失败，可手动调整'
          : '正在等待 AgentsView 入库同步父子关系'}
      >
        {node.pending_status === 'failed' ? '!' : '↻'}
      </span>
    {/if}

    {#if node.kind === 'live' && node.state === 'waiting_input'}
      <span class="urgent-tag">待处理</span>
    {/if}

    {#if node.project}
      <span
        class="project-tag"
        style={node.project_color ? `--proj-color: ${node.project_color}` : ''}
      >
        {node.project}
      </span>
    {/if}

    <div class="row-actions">
      <button
        type="button"
        class="quick-btn"
        title="+ 续接 / 分叉子会话"
        onclick={(e) => {
          e.stopPropagation();
          appStore.openDeriveModal(node);
        }}
      >
        +
      </button>
      <button
        type="button"
        class="quick-btn"
        title="更多操作"
        aria-expanded={menuOpen}
        onclick={handleMenuButton}
      >
        ⋯
      </button>
    </div>

    {#if menuOpen}
      <!-- svelte-ignore a11y_click_events_have_key_events -->
      <div class="node-menu" role="menu" tabindex="-1" onclick={(e) => e.stopPropagation()}>
        <button
          type="button"
          class="menu-item"
          onclick={() => runAction(() => appStore.openDeriveModal(node))}
        >
          + 续接 / 分叉子会话
        </button>

        {#if node.kind === 'ghost' && node.raw_cid}
          <button
            type="button"
            class="menu-item"
            onclick={() => runAction(() => void appStore.reviveGhostNode(node))}
          >
            一键复活终端
          </button>
        {/if}

        <button
          type="button"
          class="menu-item"
          onclick={() => runAction(() => (appStore.reparentTargetNode = node))}
        >
          设为某节点的子会话...
        </button>

        {#if node.parent_node_key || node.pending_sync}
          <button
            type="button"
            class="menu-item"
            onclick={() => runAction(() => void appStore.unparentNode(node))}
          >
            解除父子关系
          </button>
        {/if}

        {#if node.kind === 'live' && node.tmux_session_id}
          <button
            type="button"
            class="menu-item"
            onclick={() => runAction(() => (appStore.renameTargetNode = node))}
          >
            重命名会话...
          </button>
        {/if}

        {#if node.av_session_id}
          <button
            type="button"
            class="menu-item"
            onclick={() => runAction(() => appStore.openInAgentsView(node))}
          >
            在 AgentsView 中查看 ↗
          </button>
        {/if}

        {#if node.kind === 'live' && node.tmux_session_id}
          <div class="menu-sep"></div>
          <button
            type="button"
            class="menu-item"
            onclick={() => runAction(() => void appStore.collapseNode(node))}
          >
            收起 / 归档
          </button>
          <button
            type="button"
            class="menu-item danger"
            onclick={() => runAction(() => onRequestKill(node))}
          >
            销毁终端 (Kill)
          </button>
        {/if}
      </div>
    {/if}
  </div>

  {#if hasChildren && expanded}
    <div class="tree-children" role="group">
      {#each node.children as child (child.node_key)}
        <TreeNodeItem
          node={child}
          depth={depth + 1}
          {openMenuKey}
          {onToggleMenu}
          {onRequestKill}
        />
      {/each}
    </div>
  {/if}
</div>

<style>
  .tree-branch {
    position: relative;
  }

  .tree-row {
    position: relative;
    display: flex;
    align-items: center;
    gap: 5px;
    min-height: 30px;
    padding: 4px 8px 4px 8px;
    border-radius: 6px;
    margin: 1px 4px;
    cursor: pointer;
    user-select: none;
    font-size: 12.5px;
    color: var(--text-primary);
    transition: background-color 0.12s ease;
  }

  .tree-row:hover {
    background: var(--bg-hover);
  }

  .tree-row.selected {
    background: var(--bg-selected);
    box-shadow: inset 2px 0 0 var(--accent);
  }

  .tree-row.waiting {
    background: rgba(249, 115, 22, 0.12);
  }

  .tree-row.waiting.selected {
    background: rgba(249, 115, 22, 0.22);
    box-shadow: inset 2px 0 0 #f97316;
  }

  .tree-row.done:not(.selected) {
    background: rgba(34, 197, 94, 0.08);
  }

  .tree-row.ghost {
    color: var(--text-muted);
    opacity: 0.78;
  }

  .tree-row.ghost:hover {
    opacity: 0.96;
  }

  .chevron-btn {
    width: 14px;
    height: 16px;
    padding: 0;
    border: none;
    background: transparent;
    color: var(--text-muted);
    cursor: pointer;
    font-size: 11px;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    flex-shrink: 0;
  }

  .chevron-btn.invisible {
    visibility: hidden;
  }

  .state-dot {
    width: 8px;
    height: 8px;
    border-radius: 50%;
    flex-shrink: 0;
    background: #6e7681;
  }

  .state-dot.state-working {
    background: #06b6d4;
    box-shadow: 0 0 0 0 rgba(6, 182, 212, 0.7);
    animation: pulse-cyan 1.6s infinite;
  }

  .state-dot.state-waiting_input {
    background: #f97316;
    box-shadow: 0 0 0 0 rgba(249, 115, 22, 0.8);
    animation: pulse-orange 1.2s infinite;
  }

  .state-dot.state-done {
    background: #22c55e;
    box-shadow: 0 0 6px rgba(34, 197, 94, 0.7);
  }

  .state-dot.state-idle,
  .state-dot.state-shell,
  .state-dot.state-other {
    background: #64748b;
    opacity: 0.65;
  }

  .ghost-dot {
    width: 8px;
    height: 8px;
    border-radius: 50%;
    border: 1.5px dashed var(--text-muted);
    flex-shrink: 0;
    box-sizing: border-box;
  }

  @keyframes pulse-cyan {
    0% {
      box-shadow: 0 0 0 0 rgba(6, 182, 212, 0.7);
    }
    70% {
      box-shadow: 0 0 0 5px rgba(6, 182, 212, 0);
    }
    100% {
      box-shadow: 0 0 0 0 rgba(6, 182, 212, 0);
    }
  }

  @keyframes pulse-orange {
    0% {
      box-shadow: 0 0 0 0 rgba(249, 115, 22, 0.85);
    }
    70% {
      box-shadow: 0 0 0 6px rgba(249, 115, 22, 0);
    }
    100% {
      box-shadow: 0 0 0 0 rgba(249, 115, 22, 0);
    }
  }

  .profile-badge {
    font-size: 10px;
    font-weight: 700;
    line-height: 1.3;
    padding: 1px 5px;
    border-radius: 4px;
    background: color-mix(in srgb, var(--badge-color) 20%, transparent);
    color: var(--badge-color);
    border: 1px solid color-mix(in srgb, var(--badge-color) 45%, transparent);
    flex-shrink: 0;
  }

  .profile-badge.ghost-badge {
    border-style: dashed;
    opacity: 0.75;
  }

  .node-title {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-weight: 500;
  }

  .pending-badge {
    font-size: 11px;
    color: #38bdf8;
    animation: spin 1.6s linear infinite;
    flex-shrink: 0;
  }

  .pending-badge.failed {
    color: #f87171;
    animation: none;
    font-weight: 700;
  }

  @keyframes spin {
    from {
      transform: rotate(0deg);
    }
    to {
      transform: rotate(360deg);
    }
  }

  .urgent-tag {
    font-size: 10px;
    font-weight: 700;
    color: #fb923c;
    background: rgba(249, 115, 22, 0.18);
    border: 1px solid rgba(249, 115, 22, 0.4);
    border-radius: 4px;
    padding: 0 4px;
    flex-shrink: 0;
  }

  .project-tag {
    font-size: 10px;
    color: var(--proj-color, var(--text-muted));
    background: var(--bg-chip);
    border-radius: 4px;
    padding: 1px 5px;
    max-width: 72px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    flex-shrink: 0;
  }

  .row-actions {
    display: flex;
    align-items: center;
    gap: 2px;
    opacity: 0;
    transition: opacity 0.1s ease;
    flex-shrink: 0;
  }

  .tree-row:hover .row-actions,
  .tree-row.selected .row-actions,
  .row-actions:focus-within {
    opacity: 1;
  }

  .quick-btn {
    width: 20px;
    height: 20px;
    padding: 0;
    border: none;
    border-radius: 4px;
    background: transparent;
    color: var(--text-secondary);
    cursor: pointer;
    font-size: 13px;
    display: inline-flex;
    align-items: center;
    justify-content: center;
  }

  .quick-btn:hover {
    background: var(--bg-chip);
    color: var(--text-primary);
  }

  .node-menu {
    position: absolute;
    right: 8px;
    top: 28px;
    z-index: 60;
    min-width: 185px;
    background: var(--bg-panel);
    border: 1px solid var(--border-color);
    border-radius: 8px;
    box-shadow: 0 12px 30px rgba(0, 0, 0, 0.35);
    padding: 4px;
    display: flex;
    flex-direction: column;
  }

  .menu-item {
    text-align: left;
    border: none;
    background: transparent;
    color: var(--text-primary);
    font-size: 12.5px;
    padding: 6px 10px;
    border-radius: 5px;
    cursor: pointer;
  }

  .menu-item:hover {
    background: var(--bg-hover);
  }

  .menu-item.danger {
    color: #f87171;
  }

  .menu-sep {
    height: 1px;
    background: var(--border-color);
    margin: 4px 0;
  }
</style>
