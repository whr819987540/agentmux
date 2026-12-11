<script lang="ts">
  import { onDestroy, onMount } from 'svelte';
  import TreeNodeItem from './TreeNodeItem.svelte';
  import { appStore } from '../stores/app.svelte';
  import type { AgentTypeFilter, TreeNode } from '../types';

  let {
    width = 310,
    collapsed = false,
    onToggleCollapse,
    onResizeWidth,
    onRequestKill,
  }: {
    width?: number;
    collapsed?: boolean;
    onToggleCollapse: () => void;
    onResizeWidth: (w: number) => void;
    onRequestKill: (node: TreeNode) => void;
  } = $props();

  let openMenuKey = $state('');
  let collapsedDrawerOpen = $state(false);
  let resizing = $state(false);

  const filterChips: Array<{ id: AgentTypeFilter; label: string }> = [
    { id: 'all', label: '全部' },
    { id: 'agy', label: 'AGY' },
    { id: 'claude', label: 'Claude' },
    { id: 'other', label: 'Shell及其他' },
  ];

  function handleWindowClick(): void {
    if (openMenuKey) openMenuKey = '';
  }

  function handleToggleMenu(nodeKey: string): void {
    openMenuKey = openMenuKey === nodeKey ? '' : nodeKey;
  }

  function startResize(e: MouseEvent): void {
    e.preventDefault();
    resizing = true;
    const onMove = (moveEv: MouseEvent) => {
      const clamped = Math.min(540, Math.max(220, moveEv.clientX));
      onResizeWidth(clamped);
    };
    const onUp = () => {
      resizing = false;
      window.removeEventListener('mousemove', onMove);
      window.removeEventListener('mouseup', onUp);
    };
    window.addEventListener('mousemove', onMove);
    window.addEventListener('mouseup', onUp);
  }

  onMount(() => {
    window.addEventListener('click', handleWindowClick);
  });

  onDestroy(() => {
    window.removeEventListener('click', handleWindowClick);
  });
</script>

{#if collapsed}
  <aside class="sidebar-collapsed">
    <button
      type="button"
      class="expand-btn"
      title="展开会话树"
      onclick={onToggleCollapse}
    >
      ▸
    </button>
    <span class="vertical-label">会话树</span>
  </aside>
{:else}
  <aside class="sidebar" style="width: {width}px">
    <div class="sidebar-header">
      <div class="brand-row">
        <span class="brand">AgentMux</span>
        <div class="header-btns">
          <button
            type="button"
            class="icon-btn primary"
            title="新建 / 派生根会话"
            onclick={() => appStore.openDeriveModal(null)}
          >
            + 新建
          </button>
          <button
            type="button"
            class="icon-btn"
            title="刷新会话树"
            disabled={appStore.loadingTree}
            onclick={() => void appStore.refreshTree(true)}
          >
            {appStore.loadingTree ? '…' : '↻'}
          </button>
          <button
            type="button"
            class="icon-btn"
            title="折叠侧边栏"
            onclick={onToggleCollapse}
          >
            ◂
          </button>
        </div>
      </div>

      <div class="filter-chips" role="tablist" aria-label="Agent 类型筛选">
        {#each filterChips as chip (chip.id)}
          <button
            type="button"
            role="tab"
            aria-selected={appStore.typeFilter === chip.id}
            class="chip"
            class:active={appStore.typeFilter === chip.id}
            onclick={() => (appStore.typeFilter = chip.id)}
          >
            {chip.label}
          </button>
        {/each}
      </div>

      <div class="project-row">
        <select
          class="project-select"
          aria-label="按项目筛选"
          bind:value={appStore.projectFilter}
        >
          <option value="">全部项目</option>
          {#each appStore.allProjects as proj (proj)}
            <option value={proj}>{proj}</option>
          {/each}
        </select>
      </div>
    </div>

    <div class="tree-scroll" role="tree" aria-label="活跃投影树">
      {#if appStore.filteredRoots.length === 0}
        <div class="empty-tree">
          <p>暂无匹配的活跃会话</p>
          <button
            type="button"
            class="empty-create"
            onclick={() => appStore.openDeriveModal(null)}
          >
            + 新建会话
          </button>
        </div>
      {:else}
        {#each appStore.filteredRoots as root (root.node_key)}
          <TreeNodeItem
            node={root}
            depth={0}
            {openMenuKey}
            onToggleMenu={handleToggleMenu}
            {onRequestKill}
          />
        {/each}
      {/if}
    </div>

    <div class="collapsed-drawer">
      <button
        type="button"
        class="drawer-toggle"
        onclick={() => (collapsedDrawerOpen = !collapsedDrawerOpen)}
      >
        <span>{collapsedDrawerOpen ? '▾' : '▸'} 已收起 ({appStore.filteredCollapsed.length})</span>
      </button>

      {#if collapsedDrawerOpen}
        <div class="collapsed-list">
          {#if appStore.filteredCollapsed.length === 0}
            <div class="collapsed-empty">暂无已收起的终端</div>
          {:else}
            {#each appStore.filteredCollapsed as item (item.node_key)}
              <div class="collapsed-item">
                <div class="collapsed-info">
                  <span class="collapsed-title" title={item.title || item.tmux_session_name}>
                    {item.title || item.tmux_session_name || item.tmux_session_id}
                  </span>
                  {#if item.project}
                    <span class="collapsed-proj">{item.project}</span>
                  {/if}
                </div>
                <button
                  type="button"
                  class="restore-btn"
                  onclick={() => void appStore.restoreNode(item)}
                >
                  恢复
                </button>
              </div>
            {/each}
          {/if}
        </div>
      {/if}
    </div>

    <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
    <div
      class="resize-handle"
      class:active={resizing}
      onmousedown={startResize}
      role="separator"
      aria-orientation="vertical"
    ></div>
  </aside>
{/if}

<style>
  .sidebar {
    position: relative;
    display: flex;
    flex-direction: column;
    height: 100%;
    flex-shrink: 0;
    background: var(--bg-sidebar);
    border-right: 1px solid var(--border-color);
  }

  .sidebar-collapsed {
    width: 36px;
    height: 100%;
    flex-shrink: 0;
    background: var(--bg-sidebar);
    border-right: 1px solid var(--border-color);
    display: flex;
    flex-direction: column;
    align-items: center;
    padding-top: 10px;
    gap: 12px;
  }

  .expand-btn {
    border: none;
    background: var(--bg-chip);
    color: var(--text-primary);
    border-radius: 5px;
    width: 24px;
    height: 24px;
    cursor: pointer;
  }

  .vertical-label {
    writing-mode: vertical-rl;
    font-size: 12px;
    color: var(--text-muted);
    letter-spacing: 0.1em;
  }

  .sidebar-header {
    padding: 10px 10px 8px;
    border-bottom: 1px solid var(--border-color);
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .brand-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
  }

  .brand {
    font-weight: 700;
    font-size: 14px;
    color: var(--text-primary);
    letter-spacing: 0.02em;
  }

  .header-btns {
    display: flex;
    align-items: center;
    gap: 4px;
  }

  .icon-btn {
    border: 1px solid var(--border-color);
    background: var(--bg-chip);
    color: var(--text-primary);
    border-radius: 6px;
    padding: 3px 8px;
    font-size: 12px;
    cursor: pointer;
  }

  .icon-btn.primary {
    background: var(--accent);
    border-color: var(--accent);
    color: #fff;
    font-weight: 600;
  }

  .icon-btn:hover:not(:disabled) {
    filter: brightness(1.08);
  }

  .filter-chips {
    display: flex;
    gap: 4px;
    flex-wrap: wrap;
  }

  .chip {
    border: 1px solid var(--border-color);
    background: transparent;
    color: var(--text-secondary);
    border-radius: 999px;
    padding: 2px 9px;
    font-size: 11.5px;
    cursor: pointer;
  }

  .chip.active {
    background: var(--accent);
    border-color: var(--accent);
    color: #fff;
    font-weight: 600;
  }

  .project-select {
    width: 100%;
    padding: 5px 8px;
    border-radius: 6px;
    border: 1px solid var(--border-color);
    background: var(--bg-input);
    color: var(--text-primary);
    font-size: 12px;
  }

  .tree-scroll {
    flex: 1;
    overflow-y: auto;
    padding: 6px 0;
  }

  .empty-tree {
    padding: 28px 16px;
    text-align: center;
    color: var(--text-muted);
    font-size: 12.5px;
  }

  .empty-create {
    margin-top: 8px;
    border: 1px solid var(--border-color);
    background: var(--bg-chip);
    color: var(--text-primary);
    padding: 6px 12px;
    border-radius: 6px;
    cursor: pointer;
  }

  .collapsed-drawer {
    border-top: 1px solid var(--border-color);
    background: var(--bg-panel);
  }

  .drawer-toggle {
    width: 100%;
    text-align: left;
    border: none;
    background: transparent;
    color: var(--text-secondary);
    font-size: 12px;
    font-weight: 600;
    padding: 8px 12px;
    cursor: pointer;
  }

  .drawer-toggle:hover {
    background: var(--bg-hover);
  }

  .collapsed-list {
    max-height: 180px;
    overflow-y: auto;
    padding: 0 8px 8px;
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .collapsed-empty {
    font-size: 11.5px;
    color: var(--text-muted);
    padding: 4px 6px;
  }

  .collapsed-item {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 5px 8px;
    border-radius: 6px;
    background: var(--bg-sidebar);
    border: 1px solid var(--border-color);
  }

  .collapsed-info {
    display: flex;
    flex-direction: column;
    min-width: 0;
  }

  .collapsed-title {
    font-size: 12px;
    color: var(--text-primary);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .collapsed-proj {
    font-size: 10.5px;
    color: var(--text-muted);
  }

  .restore-btn {
    border: 1px solid var(--border-color);
    background: var(--bg-chip);
    color: var(--text-primary);
    border-radius: 5px;
    padding: 2px 8px;
    font-size: 11.5px;
    cursor: pointer;
    flex-shrink: 0;
  }

  .resize-handle {
    position: absolute;
    top: 0;
    right: -3px;
    width: 6px;
    height: 100%;
    cursor: col-resize;
    z-index: 20;
  }

  .resize-handle:hover,
  .resize-handle.active {
    background: var(--accent);
    opacity: 0.55;
  }
</style>
