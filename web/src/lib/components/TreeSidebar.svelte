<script lang="ts">
  import { onDestroy, onMount } from 'svelte';
  import Icon from './Icon.svelte';
  import FolderTreeItem from './FolderTreeItem.svelte';
  import TreeNodeItem from './TreeNodeItem.svelte';
  import { appStore, collectTreeProjects, flattenTree } from '../stores/app.svelte';
  import type { AgentTypeFilter, TreeNode } from '../types';
  import { collapsedItemKey, createSidebarResizeController } from '../utils/modalsTreeHelpers';
  import {
    FOLDER_DRAG_MIME,
    collectActivePathKeysWithFolders,
    collectVisibleRowKeysWithFolders,
    treeCanvasMinWidthWithFoldersPx,
  } from '../utils/folderTree';
  import { NODE_DRAG_MIME } from '../utils/relationDrop';
  import {
    isTreeNodeSelected,
    reuseKeySet,
  } from '../utils/treeLayout';
  import { listVisibleTerminals } from '../utils/listNavigation';
  import { isImeComposingKey } from '../utils/modalKeys';
  import { nodeMatchesQuery } from '../utils/treeSearch';
  import { NOTE_DRAFT_HINT, canAnchorToNode, noteDisplayTitle } from '../utils/notesTree';

  let {
    width = 304,
    collapsed = false,
    overlay = false,
    onToggleCollapse,
    onResizeWidth,
    onResizeEnd,
    onRequestKill,
  }: {
    width?: number;
    collapsed?: boolean;
    /** R3-M-12: shown in the narrow layout's drawer (no resize handle; the button closes it). */
    overlay?: boolean;
    onToggleCollapse: () => void;
    onResizeWidth: (w: number) => void;
    /** R3-M-12: a resize drag ended (the width is remembered then). */
    onResizeEnd?: () => void;
    onRequestKill: (node: TreeNode) => void;
  } = $props();

  // R3-M-12: in the drawer the sidebar leaves a strip of the page to tap for closing it.
  const sidebarStyle = $derived(
    overlay ? `width: min(${width}px, calc(100vw - 96px))` : `width: ${width}px`,
  );
  const toggleTitle = $derived(
    (overlay ? '关闭会话列表' : '折叠侧边栏') +
      (appStore.shortcuts.toggle_sidebar ? ` (${appStore.getShortcutLabel('toggle_sidebar')})` : ''),
  );

  let openMenuKey = $state('');
  let collapsedDrawerOpen = $state(false);
  let orphanDrawerOpen = $state(false);
  const orphanNotes = $derived(appStore.noteAnchors.orphans);
  const orphanDrafts = $derived(
    orphanNotes.filter((o) => appStore.noteIdsWithDraft.has(o.note.id)).length,
  );
  const reanchorTarget = $derived(
    appStore.selectedNode && canAnchorToNode(appStore.selectedNode) ? appStore.selectedNode : null,
  );
  let resizing = $state(false);

  const rootLayout = $derived(appStore.folderIndex.rootLayout);
  const rootFolders = $derived(rootLayout.folders);
  const rootUngrouped = $derived(rootLayout.ungrouped);
  const rootSetSize = $derived(rootFolders.length + rootUngrouped.length);
  const hasVisibleTreeContent = $derived(rootSetSize > 0);
  const showRootUngroupZone = $derived(appStore.canDropOnRootCanvas());

  // R3-H-06: an SSE event that leaves the selection path as it was keeps the previous Set, so
  // the rows (which all receive it) do not re-evaluate their guide highlighting.
  let lastActivePathKeys: ReadonlySet<string> = new Set();
  const activePathKeys = $derived.by(() => {
    lastActivePathKeys = reuseKeySet(
      lastActivePathKeys,
      collectActivePathKeysWithFolders(
        appStore.folderIndex,
        appStore.selectedTmuxSessionID,
        // An open note lights the path down to the session it hangs under.
        appStore.selectedNoteId ? appStore.noteParentKey(appStore.selectedNoteId) : appStore.selectedNodeKey,
      ),
    );
    return lastActivePathKeys;
  });

  const canvasMinWidthPx = $derived(
    treeCanvasMinWidthWithFoldersPx(appStore.folderIndex, appStore.visibleFoldedKeys),
  );

  // R3-L-14: one Tab stop for the whole tree (roving tabindex): the row last focused, else
  // the selected one, else the first. The arrow keys move between rows.
  let focusedRowKey = $state('');
  let treeEl = $state<HTMLElement | null>(null);
  let searchEl = $state<HTMLInputElement | null>(null);

  const visibleRowKeys = $derived.by(() =>
    collectVisibleRowKeysWithFolders(appStore.folderIndex, appStore.visibleFoldedKeys),
  );

  const tabStopKey = $derived.by(() => {
    const visible = new Set(visibleRowKeys);
    if (focusedRowKey && visible.has(focusedRowKey)) return focusedRowKey;
    const selected = flattenTree(appStore.filteredRoots).find(
      (n) =>
        visible.has(n.node_key) &&
        isTreeNodeSelected(n, appStore.selectedTmuxSessionID, appStore.selectedNodeKey),
    );
    return selected?.node_key ?? visibleRowKeys[0] ?? '';
  });

  function handleRowFocus(nodeKey: string): void {
    focusedRowKey = nodeKey;
  }

  function treeRows(): HTMLElement[] {
    return treeEl ? Array.from(treeEl.querySelectorAll<HTMLElement>('[role="treeitem"]')) : [];
  }

  function focusRow(row: HTMLElement | undefined): void {
    if (!row) return;
    row.focus();
    row.scrollIntoView?.({ block: 'nearest' });
  }

  /** R3-L-14: tree keyboard navigation (WAI-ARIA tree view pattern). */
  function handleTreeKeyDown(e: KeyboardEvent): void {
    const row = e.target as HTMLElement | null;
    if (!row || row.getAttribute('role') !== 'treeitem') return;
    if (e.altKey || e.ctrlKey || e.metaKey || e.shiftKey || isImeComposingKey(e)) return;
    const rows = treeRows();
    const index = rows.indexOf(row);
    if (index < 0) return;
    const key = row.dataset.nodeKey ?? '';
    const level = Number(row.getAttribute('aria-level') || '1');
    const expanded = row.getAttribute('aria-expanded');
    // Folds are ignored while the name filter is on (every match is shown).
    const canFold = !appStore.treeQueryActive;
    switch (e.key) {
      case 'ArrowDown':
        focusRow(rows[index + 1]);
        break;
      case 'ArrowUp':
        focusRow(rows[index - 1]);
        break;
      case 'Home':
        focusRow(rows[0]);
        break;
      case 'End':
        focusRow(rows[rows.length - 1]);
        break;
      case 'ArrowRight':
        if (expanded === 'false' && canFold) {
          appStore.toggleTreeFold(key);
        } else if (expanded === 'true') {
          const next = rows[index + 1];
          if (next && Number(next.getAttribute('aria-level')) > level) focusRow(next);
        }
        break;
      case 'ArrowLeft':
        if (expanded === 'true' && canFold) {
          appStore.toggleTreeFold(key);
        } else {
          for (let i = index - 1; i >= 0; i -= 1) {
            if (Number(rows[i].getAttribute('aria-level')) < level) {
              focusRow(rows[i]);
              break;
            }
          }
        }
        break;
      default:
        return;
    }
    e.preventDefault();
  }

  /** R3-M-13: keys in the name filter. */
  function handleSearchKeyDown(e: KeyboardEvent): void {
    if (isImeComposingKey(e)) return;
    if (e.key === 'Escape') {
      e.preventDefault();
      if (appStore.treeQuery) {
        appStore.treeQuery = '';
      } else {
        searchEl?.blur();
      }
      return;
    }
    if (e.key === 'Enter') {
      e.preventDefault();
      // The first listed terminal that matches itself (not an ancestor shown for context);
      // the terminal takes focus once it opens.
      const first = listVisibleTerminals(
        appStore.filteredRoots,
        appStore.visibleFoldedKeys,
        appStore.folderIndex,
      ).find((n) => nodeMatchesQuery(n, appStore.treeQuery));
      if (first) {
        searchEl?.blur();
        void appStore.switchToNode(first);
      }
      return;
    }
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      focusRow(treeRows()[0]);
    }
  }

  const quickSwitchLabel = $derived(
    appStore.shortcuts.quick_switch ? appStore.getShortcutLabel('quick_switch') : '',
  );

  function handleToggleExpand(nodeKey: string): void {
    appStore.toggleTreeFold(nodeKey);
  }

  const filterChips: Array<{ id: AgentTypeFilter; label: string }> = [
    { id: 'all', label: '全部' },
    { id: 'agy', label: 'AGY' },
    { id: 'claude', label: 'Claude' },
    { id: 'codex', label: 'Codex' },
    { id: 'other', label: 'Shell' },
  ];

  const activeWs = $derived(appStore.activeWorkspace);

  const wsProjects = $derived.by(() => {
    if (!activeWs) return [] as string[];
    return collectTreeProjects(appStore.workspaceScopedRoots);
  });

  const liveCountsByProject = $derived.by(() => {
    const counts = new Map<string, number>();
    for (const n of flattenTree(appStore.tree.roots)) {
      if (n.kind === 'live' && n.project) {
        counts.set(n.project, (counts.get(n.project) ?? 0) + 1);
      }
    }
    return counts;
  });

  const totalLiveCount = $derived.by(
    () => flattenTree(appStore.filteredRoots).filter((n) => n.kind === 'live').length,
  );

  const highlightedLiveCount = $derived.by(
    () =>
      flattenTree(appStore.filteredRoots).filter(
        (n) => n.kind === 'live' && Boolean(n.highlighted),
      ).length,
  );

  const showProjectTags = $derived(appStore.showProjectTags);

  const projectTagShortcut = $derived(
    appStore.shortcuts.toggle_project_tags
      ? appStore.getShortcutLabel('toggle_project_tags')
      : '',
  );

  const projectTagToggleLabel = $derived(
    showProjectTags ? '隐藏终端末尾项目名，扩大标题空间' : '显示终端末尾项目名',
  );

  const projectTagToggleTitle = $derived(
    `${projectTagToggleLabel}${projectTagShortcut ? ` (${projectTagShortcut})` : ''}` +
      (activeWs ? `，只作用于工作区「${activeWs.name}」` : '，只作用于「全部」视图') +
      '，每个工作区单独记忆',
  );

  const showExitedChildren = $derived(appStore.showExitedChildren);

  const exitedChildrenToggleLabel = $derived(
    showExitedChildren
      ? '隐藏会话树中已退出的历史子节点'
      : '在会话树中保留已退出的历史子节点（以历史骨架展示）',
  );

  const exitedChildrenToggleTitle = $derived(
    `${exitedChildrenToggleLabel}` +
      (activeWs ? `，只作用于工作区「${activeWs.name}」` : '，只作用于「全部」视图') +
      '，每个工作区单独记忆',
  );

  function handleWindowClick(): void {
    if (openMenuKey) openMenuKey = '';
  }

  function handleToggleMenu(nodeKey: string): void {
    openMenuKey = openMenuKey === nodeKey ? '' : nodeKey;
  }

  function isRootUngroupDrag(e: DragEvent): boolean {
    if (!appStore.canDropOnRootCanvas()) return false;
    const types = e.dataTransfer?.types;
    if (!types) return true;
    const list = Array.from(types);
    return list.includes(NODE_DRAG_MIME) || list.includes(FOLDER_DRAG_MIME);
  }

  function handleRootUngroupDragOver(e: DragEvent): void {
    if (!isRootUngroupDrag(e)) return;
    e.preventDefault();
    if (e.dataTransfer) e.dataTransfer.dropEffect = 'move';
    appStore.rootUngroupDropActive = true;
  }

  function handleRootUngroupDragLeave(e: DragEvent): void {
    const el = e.currentTarget as HTMLElement | null;
    const next = e.relatedTarget as Node | null;
    if (el && next && el.contains(next)) return;
    appStore.rootUngroupDropActive = false;
  }

  function handleRootUngroupDrop(e: DragEvent): void {
    if (!isRootUngroupDrag(e)) return;
    e.preventDefault();
    e.stopPropagation();
    appStore.dropOnRootCanvas();
  }

  const resizeController = createSidebarResizeController({
    onResizeWidth: (w) => onResizeWidth(w),
    onResizingChange: (active) => {
      const ended = resizing && !active;
      resizing = active;
      if (ended) onResizeEnd?.();
    },
  });

  function startResize(e: MouseEvent): void {
    resizeController.start(e);
  }

  $effect(() => {
    if (collapsed) {
      resizeController.stop();
    }
  });

  onMount(() => {
    window.addEventListener('click', handleWindowClick);
  });

  onDestroy(() => {
    resizeController.stop();
    window.removeEventListener('click', handleWindowClick);
  });
</script>

{#if !collapsed}
  <aside class="sidebar" class:overlay style={sidebarStyle}>
    <div class="sidebar-header">
      {#if activeWs}
        <div class="scope-head">
          <div class="scope-title-wrap">
            <span class="ws-swatch" style="background: {activeWs.color || '#6e8efb'}"></span>
            <div class="scope-title-col">
              <span class="scope-title" title={activeWs.name}>{activeWs.name}</span>
              <span class="scope-meta">
                {appStore.workspaceScopedRoots.length} 棵树 · {totalLiveCount} 活跃
                {#if wsProjects.length > 0}
                  · {wsProjects.length} 项目
                {/if}
                {#if highlightedLiveCount > 0}
                  · <button
                    type="button"
                    class="meta-highlight-btn"
                    data-testid="sidebar-highlight-jump"
                    title="点击跳转到下一个手动高亮的会话"
                    onclick={() => void appStore.jumpToNextHighlighted()}
                  >
                    {highlightedLiveCount} 高亮
                  </button>
                {/if}
              </span>
            </div>
          </div>

          <div class="header-actions">
            <button
              type="button"
              class="icon-btn"
              title="管理工作区会话树与设置"
              onclick={() => appStore.openEditWorkspaceModal(activeWs.id)}
            >
              <Icon name="sliders" size={14} />
            </button>
            <button
              type="button"
              class="icon-btn"
              title="新建根级文件夹（分类会话树）"
              aria-label="新建根级文件夹"
              data-testid="new-root-folder-btn"
              onclick={() => appStore.openCreateFolderModal()}
            >
              <Icon name="folder-plus" size={14} />
            </button>
            <button
              type="button"
              class="icon-btn primary"
              title="在当前工作区新建根会话"
              onclick={() => appStore.openDeriveModal(null)}
            >
              <Icon name="plus" size={14} strokeWidth={2} />
            </button>
            <button
              type="button"
              class="icon-btn"
              title={toggleTitle}
              aria-label={overlay ? '关闭会话列表' : '折叠侧边栏'}
              data-testid="sidebar-toggle"
              onclick={onToggleCollapse}
            >
              <Icon name={overlay ? 'x' : 'panel-close'} size={14} />
            </button>
          </div>
        </div>

        {#if activeWs.description}
          <p class="ws-desc" title={activeWs.description}>{activeWs.description}</p>
        {/if}

        {#if activeWs.default_project || activeWs.default_cwd}
          <button
            type="button"
            class="ws-defaults-row"
            data-testid="ws-defaults-badge"
            title={[
              activeWs.default_project ? `绑定项目：${activeWs.default_project}` : '',
              activeWs.default_cwd ? `默认目录：${activeWs.default_cwd}` : '',
              '点击编辑工作区配置',
            ]
              .filter(Boolean)
              .join(' · ')}
            onclick={() => appStore.openEditWorkspaceModal(activeWs.id)}
          >
            <Icon name="folder" size={11} />
            {#if activeWs.default_project}
              <span class="ws-default-proj">{activeWs.default_project}</span>
            {/if}
            {#if activeWs.default_cwd}
              <span class="ws-default-cwd">{activeWs.default_cwd}</span>
            {/if}
          </button>
        {/if}

        <div class="ws-action-strip">
          <button
            type="button"
            class="strip-btn"
            onclick={() => appStore.openEditWorkspaceModal(activeWs.id)}
          >
            <Icon name="folder-plus" size={13} />
            <span>拉入 / 移出会话树</span>
          </button>
          <button
            type="button"
            class="strip-icon"
            title="刷新会话树"
            disabled={appStore.loadingTree}
            onclick={() => void appStore.refreshTree(true)}
          >
            <span class:spinning={appStore.loadingTree}>
              <Icon name="refresh" size={13} />
            </span>
          </button>
        </div>
      {:else}
        <div class="scope-head">
          <div class="scope-title-wrap">
            <div class="scope-title-col">
              <span class="scope-title">
                {appStore.projectFilter ? appStore.projectFilter : '全部会话'}
              </span>
              <span class="scope-meta">
                {appStore.filteredRoots.length} 棵树 · {totalLiveCount} 活跃终端
                {#if highlightedLiveCount > 0}
                  · <button
                    type="button"
                    class="meta-highlight-btn"
                    data-testid="sidebar-highlight-jump"
                    title="点击跳转到下一个手动高亮的会话"
                    onclick={() => void appStore.jumpToNextHighlighted()}
                  >
                    {highlightedLiveCount} 高亮
                  </button>
                {/if}
              </span>
            </div>
          </div>

          <div class="header-actions">
            <button
              type="button"
              class="icon-btn"
              title="新建根级文件夹（分类会话树）"
              aria-label="新建根级文件夹"
              data-testid="new-root-folder-btn"
              onclick={() => appStore.openCreateFolderModal()}
            >
              <Icon name="folder-plus" size={14} />
            </button>
            <button
              type="button"
              class="icon-btn primary"
              title="新建根会话"
              onclick={() => appStore.openDeriveModal(null)}
            >
              <Icon name="plus" size={14} strokeWidth={2} />
            </button>
            <button
              type="button"
              class="icon-btn"
              title="刷新会话树"
              disabled={appStore.loadingTree}
              onclick={() => void appStore.refreshTree(true)}
            >
              <span class:spinning={appStore.loadingTree}>
                <Icon name="refresh" size={14} />
              </span>
            </button>
            <button
              type="button"
              class="icon-btn"
              title={toggleTitle}
              aria-label={overlay ? '关闭会话列表' : '折叠侧边栏'}
              data-testid="sidebar-toggle"
              onclick={onToggleCollapse}
            >
              <Icon name={overlay ? 'x' : 'panel-close'} size={14} />
            </button>
          </div>
        </div>

        <div class="project-filter-row">
          <span class="select-icon"><Icon name="folder" size={13} /></span>
          <select
            class="project-select"
            aria-label="按项目筛选"
            bind:value={appStore.projectFilter}
          >
            <option value="">全部项目</option>
            {#each appStore.allProjects as proj (proj)}
              {@const cnt = liveCountsByProject.get(proj) ?? 0}
              <option value={proj}>{proj}{cnt > 0 ? ` (${cnt})` : ''}</option>
            {/each}
          </select>
          {#if appStore.projectFilter}
            <button
              type="button"
              class="clear-proj-btn"
              title="清除项目筛选"
              onclick={() => (appStore.projectFilter = '')}
            >
              <Icon name="x" size={12} />
            </button>
          {/if}
        </div>
      {/if}

      <!-- R3-M-13: find a session by name, project or $ID; ancestors stay for context. -->
      <div class="tree-search-row">
        <span class="search-icon"><Icon name="search" size={13} /></span>
        <input
          bind:this={searchEl}
          type="search"
          class="tree-search"
          placeholder="查找会话：名称 / 项目 / $ID"
          aria-label="按名称、项目或 tmux ID 筛选会话"
          title={quickSwitchLabel
            ? `Enter 打开第一个匹配，↓ 进入列表，Esc 清除；任意位置按 ${quickSwitchLabel} 快速切换`
            : 'Enter 打开第一个匹配，↓ 进入列表，Esc 清除'}
          autocomplete="off"
          spellcheck="false"
          data-testid="tree-search"
          bind:value={appStore.treeQuery}
          onkeydown={handleSearchKeyDown}
        />
        {#if appStore.treeQuery}
          <button
            type="button"
            class="clear-search-btn"
            title="清除名称筛选"
            aria-label="清除名称筛选"
            onclick={() => (appStore.treeQuery = '')}
          >
            <Icon name="x" size={12} />
          </button>
        {/if}
      </div>

      <div class="filter-toolbar-row">
        <div
          class="segmented-filter"
          role="tablist"
          aria-label={activeWs ? `Agent 类型筛选（工作区「${activeWs.name}」）` : 'Agent 类型筛选（全部视图）'}
          title={activeWs
            ? `筛选只作用于工作区「${activeWs.name}」，每个工作区单独记忆`
            : '筛选只作用于「全部」视图，每个工作区单独记忆'}
        >
          {#each filterChips as chip (chip.id)}
            <button
              type="button"
              role="tab"
              aria-selected={appStore.typeFilter === chip.id}
              class="seg-btn"
              class:active={appStore.typeFilter === chip.id}
              onclick={() => (appStore.typeFilter = chip.id)}
            >
              {chip.label}
            </button>
          {/each}
        </div>

        <button
          type="button"
          class="project-tag-toggle"
          class:active={showProjectTags}
          aria-pressed={showProjectTags}
          aria-label={projectTagToggleLabel}
          title={projectTagToggleTitle}
          onclick={() => appStore.toggleProjectTags(true)}
        >
          <Icon name={showProjectTags ? 'tag' : 'tag-off'} size={15} strokeWidth={2} />
        </button>

        <button
          type="button"
          class="exited-children-toggle"
          class:active={showExitedChildren}
          aria-pressed={showExitedChildren}
          aria-label={exitedChildrenToggleLabel}
          title={exitedChildrenToggleTitle}
          data-testid="exited-children-toggle"
          onclick={() => appStore.toggleExitedChildren(true)}
        >
          <Icon name="history" size={15} strokeWidth={2} />
        </button>
      </div>
    </div>

    {#if appStore.dragSourceNode || appStore.dragSourceFolder}
      <!-- Zero-height anchor on the tree's top edge: the hint floats over the filter row
           above it, so no row moves under the cursor when a drag starts and no drop
           target is covered. -->
      <div class="drag-hint-anchor">
        <div class="drag-hint" role="status">
          <Icon name={appStore.dragSourceFolder ? 'folder' : 'git-branch'} size={12} />
          <span>
            {#if appStore.dragSourceFolder}
              拖到同级文件夹边缘排序，拖到文件夹内嵌套，拖到底部/父会话移出上级
            {:else}
              拖到文件夹归类，拖到同级行边缘排序，拖到会话中间改父子关系
            {/if}
          </span>
        </div>
      </div>
    {/if}

    {#if appStore.tree.agentsview_ok === false}
      <!-- R3-M-20: without AgentsView the server cannot link sessions, so the tree looks flat. -->
      <div
        class="av-warning"
        role="status"
        data-testid="agentsview-warning"
        title={appStore.tree.agentsview_error
          ? `AgentsView 不可用：${appStore.tree.agentsview_error}`
          : 'AgentsView 不可用：会话的父子关系、标题与历史骨架暂时无法获取'}
      >
        <Icon name="alert-triangle" size={12} />
        <span>AgentsView 不可用，父子关系暂不完整</span>
      </div>
    {/if}

    <!-- R3-L-14: the rows are the focus stops (roving tabindex), not the tree itself. -->
    <!-- svelte-ignore a11y_interactive_supports_focus -->
    <div
      class="tree-scroll"
      role="tree"
      aria-label="活跃投影树"
      aria-busy={!appStore.treeReady}
      bind:this={treeEl}
      onkeydown={handleTreeKeyDown}
    >
      {#if !appStore.treeReady}
        <!-- R3-L-11: loading and failing are not "no sessions". -->
        {#if appStore.treeLoadError}
          <div class="empty-tree" data-testid="tree-load-error">
            <p class="empty-title">会话树加载失败</p>
            <p class="empty-desc">{appStore.treeLoadError}</p>
            <button
              type="button"
              class="empty-btn"
              disabled={appStore.loadingTree}
              onclick={() => void appStore.refreshTree(false)}
            >
              <Icon name="refresh" size={13} />
              <span>{appStore.loadingTree ? '正在重试…' : '重试'}</span>
            </button>
          </div>
        {:else}
          <div class="tree-skeleton" data-testid="tree-skeleton" aria-label="正在加载会话">
            {#each [0, 1, 2, 3, 4] as i (i)}
              <div class="skeleton-row" style="--skeleton-indent: {i % 3 === 0 ? 0 : 16}px"></div>
            {/each}
          </div>
        {/if}
      {:else if !hasVisibleTreeContent}
        <div class="empty-tree">
          {#if appStore.treeQueryActive}
            <p class="empty-title">没有匹配「{appStore.treeQuery.trim()}」的会话</p>
            <p class="empty-desc">名称筛选只在当前视图和筛选条件内查找。</p>
            <button
              type="button"
              class="empty-btn"
              data-testid="tree-search-clear"
              onclick={() => (appStore.treeQuery = '')}
            >
              <Icon name="x" size={13} />
              <span>清除名称筛选</span>
            </button>
          {:else if activeWs && appStore.workspaceScopedRoots.length === 0}
            <p class="empty-title">工作区还没有会话树</p>
            <p class="empty-desc">从不同项目勾选任意节点即可将整棵会话树拉入此工作区。</p>
            <div class="empty-actions">
              <button
                type="button"
                class="empty-btn primary"
                onclick={() => appStore.openEditWorkspaceModal(activeWs.id)}
              >
                <Icon name="folder-plus" size={13} />
                <span>拉入会话树</span>
              </button>
              <button
                type="button"
                class="empty-btn"
                onclick={() => appStore.openDeriveModal(null)}
              >
                <Icon name="plus" size={13} />
                <span>新建会话</span>
              </button>
            </div>
          {:else}
            <p class="empty-title">没有匹配的活跃会话</p>
            <p class="empty-desc">切换筛选条件，或启动一个新的终端会话。</p>
            <button
              type="button"
              class="empty-btn"
              onclick={() => appStore.openDeriveModal(null)}
            >
              <Icon name="plus" size={13} />
              <span>新建会话</span>
            </button>
          {/if}
        </div>
      {:else}
        <div
          class="tree-canvas"
          style={canvasMinWidthPx > 0 ? `min-width: max(100%, ${canvasMinWidthPx}px)` : undefined}
        >
          {#each rootFolders as fv, fIdx (fv.folder.id)}
            <FolderTreeItem
              folderView={fv}
              depth={0}
              isLastChild={rootUngrouped.length === 0 && fIdx === rootFolders.length - 1}
              {activePathKeys}
              collapsedKeys={appStore.visibleFoldedKeys}
              onToggleExpand={handleToggleExpand}
              {openMenuKey}
              onToggleMenu={handleToggleMenu}
              {onRequestKill}
              prevSiblingFolderId={rootFolders[fIdx - 1]?.folder.id ?? ''}
              nextSiblingFolderId={rootFolders[fIdx + 1]?.folder.id ?? ''}
              posInSet={fIdx + 1}
              setSize={rootSetSize}
              {tabStopKey}
              onRowFocus={handleRowFocus}
            />
          {/each}
          {#each rootUngrouped as root, idx (root.node_key)}
            <TreeNodeItem
              node={root}
              depth={0}
              isLastChild={idx === rootUngrouped.length - 1}
              {activePathKeys}
              collapsedKeys={appStore.visibleFoldedKeys}
              onToggleExpand={handleToggleExpand}
              {openMenuKey}
              onToggleMenu={handleToggleMenu}
              {onRequestKill}
              prevSiblingKey={rootUngrouped[idx - 1]?.node_key ?? ''}
              nextSiblingKey={rootUngrouped[idx + 1]?.node_key ?? ''}
              posInSet={rootFolders.length + idx + 1}
              setSize={rootSetSize}
              {tabStopKey}
              onRowFocus={handleRowFocus}
            />
          {/each}
          {#if showRootUngroupZone}
            <!-- svelte-ignore a11y_no_static_element_interactions -->
            <div
              class="root-ungroup-drop"
              class:active={appStore.rootUngroupDropActive}
              data-testid="root-ungroup-drop"
              ondragenter={handleRootUngroupDragOver}
              ondragover={handleRootUngroupDragOver}
              ondragleave={handleRootUngroupDragLeave}
              ondrop={handleRootUngroupDrop}
            >
              <Icon name="unlink" size={12} />
              <span>{appStore.dragSourceFolder ? '放到此处移出上级文件夹' : '放到此处移出文件夹'}</span>
            </div>
          {/if}
        </div>
      {/if}
    </div>

    {#if appStore.recoverableSessions.length > 0}
      <div class="collapsed-drawer recoverable-drawer">
        <button
          type="button"
          class="drawer-toggle"
          title="随 tmux 服务器一起丢失、可以恢复的会话"
          onclick={() => appStore.openRecoveryModal()}
        >
          <Icon name="rotate-ccw" size={13} />
          <span>可恢复（tmux 重启前的会话）</span>
          <span class="drawer-count warn">{appStore.recoverableSessions.length}</span>
        </button>
      </div>
    {/if}

    {#if orphanNotes.length > 0}
      <div class="collapsed-drawer orphan-drawer" data-testid="orphan-notes">
        <button
          type="button"
          class="drawer-toggle"
          title="所挂会话已不在会话树中的笔记"
          onclick={() => (orphanDrawerOpen = !orphanDrawerOpen)}
        >
          <Icon name={orphanDrawerOpen ? 'chevron-down' : 'chevron-right'} size={13} />
          <span>孤立笔记</span>
          <span class="drawer-count">{orphanNotes.length}</span>
          {#if orphanDrafts > 0 && !orphanDrawerOpen}
            <span class="draft-tag" title="其中 {orphanDrafts} 篇有未保存的草稿">草稿</span>
          {/if}
        </button>

        {#if orphanDrawerOpen}
          <div class="collapsed-list">
            {#if appStore.tree.agentsview_ok === false}
              <div class="collapsed-empty">AgentsView 不可用，部分笔记可能暂时显示为孤立</div>
            {/if}
            {#each orphanNotes as o (o.note.id)}
              <div class="collapsed-item orphan-item" class:selected={appStore.selectedNoteId === o.note.id}>
                <button
                  type="button"
                  class="collapsed-info orphan-open"
                  title="打开笔记"
                  onclick={() => void appStore.selectNote(o.note.id)}
                >
                  <span class="collapsed-title">{noteDisplayTitle(o.note)}</span>
                  {#if appStore.noteIdsWithDraft.has(o.note.id)}
                    <span class="draft-tag" title={NOTE_DRAFT_HINT}>有未保存的草稿</span>
                  {/if}
                  <span class="collapsed-proj">
                    {o.reason === 'collapsed' ? '已收起' : '已退出'}{o.note.anchor.title
                      ? ` · 原挂在：${o.note.anchor.title}`
                      : ''}
                  </span>
                </button>
                <button
                  type="button"
                  class="restore-btn"
                  disabled={!reanchorTarget}
                  title={reanchorTarget
                    ? `挂到当前选中的会话「${reanchorTarget.title || reanchorTarget.tmux_session_name}」`
                    : '先在会话树中选中一个会话'}
                  onclick={() => reanchorTarget && void appStore.reanchorNote(o.note, reanchorTarget)}
                >
                  挂到选中
                </button>
                <button
                  type="button"
                  class="restore-btn danger"
                  title="删除笔记"
                  aria-label="删除笔记"
                  onclick={() => appStore.requestDeleteNote(o.note)}
                >
                  <Icon name="trash" size={12} />
                </button>
              </div>
            {/each}
          </div>
        {/if}
      </div>
    {/if}

    <div class="collapsed-drawer">
      <button
        type="button"
        class="drawer-toggle"
        onclick={() => (collapsedDrawerOpen = !collapsedDrawerOpen)}
      >
        <Icon name={collapsedDrawerOpen ? 'chevron-down' : 'chevron-right'} size={13} />
        <span>已收起</span>
        <span class="drawer-count">{appStore.filteredCollapsed.length}</span>
      </button>

      {#if collapsedDrawerOpen}
        <div class="collapsed-list">
          {#if appStore.filteredCollapsed.length === 0}
            <div class="collapsed-empty">暂无已收起的终端</div>
          {:else}
            {#each appStore.filteredCollapsed as item (collapsedItemKey(item))}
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

    {#if !overlay}
      <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
      <div
        class="resize-handle"
        class:active={resizing}
        onmousedown={startResize}
        role="separator"
        aria-orientation="vertical"
      ></div>
    {/if}
  </aside>
{/if}

<style>
  .sidebar {
    position: relative;
    display: flex;
    flex-direction: column;
    height: 100%;
    flex-shrink: 0;
    background: var(--surface-sidebar);
    border-right: 1px solid var(--border-hairline);
  }


  .sidebar-header {
    padding: 12px 12px 10px;
    border-bottom: 1px solid var(--border-hairline);
    display: flex;
    flex-direction: column;
    gap: 10px;
  }

  .scope-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }

  .scope-title-wrap {
    display: flex;
    align-items: center;
    gap: 8px;
    min-width: 0;
    flex: 1;
  }

  .ws-swatch {
    width: 9px;
    height: 9px;
    border-radius: 3px;
    flex-shrink: 0;
  }

  .scope-title-col {
    display: flex;
    flex-direction: column;
    min-width: 0;
    gap: 1px;
  }

  .scope-title {
    font-size: 13.5px;
    font-weight: 600;
    color: var(--ink-primary);
    letter-spacing: -0.01em;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .scope-meta {
    font-size: 11px;
    color: var(--ink-muted);
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .meta-highlight-btn {
    border: none;
    background: transparent;
    padding: 0 3px;
    margin: 0;
    border-radius: 4px;
    font-size: inherit;
    font-weight: 600;
    color: var(--signal-working-ink);
    cursor: pointer;
  }

  .meta-highlight-btn:hover {
    background: var(--signal-working-bg);
  }

  .ws-desc {
    margin: -4px 0 0;
    font-size: 11.5px;
    color: var(--ink-muted);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .ws-defaults-row {
    display: flex;
    align-items: center;
    gap: 5px;
    width: 100%;
    min-width: 0;
    margin: -2px 0 0;
    padding: 3px 6px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-hairline);
    background: var(--surface-inset);
    color: var(--ink-muted);
    font-size: 11px;
    cursor: pointer;
    text-align: left;
    transition:
      border-color 0.12s ease,
      color 0.12s ease,
      background-color 0.12s ease;
  }

  .ws-defaults-row:hover {
    border-color: var(--border-strong);
    background: var(--surface-hover);
    color: var(--ink-primary);
  }

  .ws-default-proj {
    color: var(--accent);
    background: var(--accent-soft);
    border-radius: 4px;
    padding: 0 5px;
    font-weight: 500;
    flex-shrink: 0;
    max-width: 110px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .ws-default-cwd {
    font-family: var(--font-mono);
    font-size: 10.5px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    min-width: 0;
    flex: 1;
  }

  .header-actions {
    display: flex;
    align-items: center;
    gap: 3px;
    flex-shrink: 0;
  }

  .icon-btn {
    width: 26px;
    height: 26px;
    padding: 0;
    border: 1px solid transparent;
    background: transparent;
    color: var(--ink-secondary);
    border-radius: var(--radius-sm);
    display: inline-flex;
    align-items: center;
    justify-content: center;
    cursor: pointer;
    transition:
      background-color 0.12s ease,
      color 0.12s ease;
  }

  .icon-btn:hover:not(:disabled) {
    background: var(--surface-hover);
    color: var(--ink-primary);
  }

  .icon-btn.primary {
    background: var(--accent);
    color: var(--accent-ink);
  }

  .icon-btn.primary:hover:not(:disabled) {
    background: var(--accent-hover);
    color: var(--accent-ink);
  }

  .icon-btn:disabled {
    opacity: 0.45;
    cursor: default;
  }

  .ws-action-strip {
    display: flex;
    gap: 6px;
    align-items: center;
  }

  .strip-btn {
    flex: 1;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 6px;
    height: 29px;
    padding: 0 10px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    color: var(--ink-primary);
    font-size: 12px;
    font-weight: 500;
    cursor: pointer;
    transition:
      border-color 0.12s ease,
      background-color 0.12s ease;
  }

  .strip-btn:hover {
    border-color: var(--accent-border);
    background: var(--accent-soft);
    color: var(--accent);
  }

  .strip-icon {
    width: 29px;
    height: 29px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    color: var(--ink-secondary);
    display: inline-flex;
    align-items: center;
    justify-content: center;
    cursor: pointer;
    flex-shrink: 0;
  }

  .strip-icon:hover:not(:disabled) {
    background: var(--surface-hover);
    color: var(--ink-primary);
  }

  .project-filter-row {
    position: relative;
    display: flex;
    align-items: center;
  }

  .select-icon {
    position: absolute;
    left: 9px;
    color: var(--ink-muted);
    pointer-events: none;
    display: inline-flex;
  }

  .project-select {
    width: 100%;
    height: 30px;
    padding: 0 26px 0 28px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    color: var(--ink-primary);
    font-size: 12px;
    cursor: pointer;
  }

  .project-select:focus {
    outline: none;
    border-color: var(--accent);
  }

  .clear-proj-btn {
    position: absolute;
    right: 22px;
    width: 18px;
    height: 18px;
    border: none;
    border-radius: 4px;
    background: var(--surface-chip);
    color: var(--ink-secondary);
    display: inline-flex;
    align-items: center;
    justify-content: center;
    cursor: pointer;
    padding: 0;
  }

  .clear-proj-btn:hover {
    color: var(--ink-primary);
  }

  /* R3-M-13: name filter. */
  .tree-search-row {
    position: relative;
    display: flex;
    align-items: center;
  }

  .search-icon {
    position: absolute;
    left: 9px;
    color: var(--ink-muted);
    pointer-events: none;
    display: inline-flex;
  }

  .tree-search {
    width: 100%;
    height: 30px;
    padding: 0 28px 0 28px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    color: var(--ink-primary);
    font-size: 12px;
    font-family: inherit;
  }

  .tree-search::placeholder {
    color: var(--ink-muted);
  }

  /* The browser's own clear button would duplicate ours. */
  .tree-search::-webkit-search-cancel-button {
    display: none;
  }

  .tree-search:focus {
    outline: none;
    border-color: var(--accent);
  }

  .clear-search-btn {
    position: absolute;
    right: 6px;
    width: 18px;
    height: 18px;
    border: none;
    border-radius: 4px;
    background: var(--surface-chip);
    color: var(--ink-secondary);
    display: inline-flex;
    align-items: center;
    justify-content: center;
    cursor: pointer;
    padding: 0;
  }

  .clear-search-btn:hover {
    color: var(--ink-primary);
  }

  .filter-toolbar-row {
    display: flex;
    align-items: stretch;
    gap: 4px;
  }

  .segmented-filter {
    flex: 1;
    min-width: 0;
    display: flex;
    gap: 2px;
    padding: 2px;
    border-radius: 7px;
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
  }

  .seg-btn {
    flex: 1 1 auto;
    min-width: 0;
    white-space: nowrap;
    border: none;
    background: transparent;
    color: var(--ink-muted);
    border-radius: 5px;
    padding: 4px 2px;
    font-size: 11.5px;
    font-weight: 500;
    cursor: pointer;
    transition:
      background-color 0.12s ease,
      color 0.12s ease;
  }

  .seg-btn:hover {
    color: var(--ink-primary);
  }

  .seg-btn.active {
    background: var(--surface-elevated);
    color: var(--ink-primary);
    font-weight: 600;
    box-shadow: 0 1px 2px rgba(0, 0, 0, 0.18);
  }

  .project-tag-toggle,
  .exited-children-toggle {
    width: 30px;
    min-height: 29px;
    padding: 0;
    flex-shrink: 0;
    border-radius: 7px;
    border: 1px solid var(--border-strong);
    background: var(--surface-elevated);
    color: var(--ink-secondary);
    display: inline-flex;
    align-items: center;
    justify-content: center;
    cursor: pointer;
    box-shadow: 0 1px 2px rgba(0, 0, 0, 0.08);
    transition:
      background-color 0.14s ease,
      border-color 0.14s ease,
      color 0.14s ease,
      box-shadow 0.14s ease,
      transform 0.1s ease;
  }

  .project-tag-toggle:hover,
  .exited-children-toggle:hover {
    border-color: var(--accent-border);
    background: var(--accent-soft);
    color: var(--accent);
  }

  .project-tag-toggle:active,
  .exited-children-toggle:active {
    transform: scale(0.96);
  }

  .project-tag-toggle.active,
  .exited-children-toggle.active {
    background: color-mix(in srgb, var(--accent) 16%, var(--surface-elevated));
    border-color: var(--accent);
    color: var(--accent);
    box-shadow: 0 1px 4px color-mix(in srgb, var(--accent) 24%, transparent);
  }

  .project-tag-toggle.active:hover,
  .exited-children-toggle.active:hover {
    background: color-mix(in srgb, var(--accent) 24%, var(--surface-elevated));
    border-color: var(--accent-hover);
    color: var(--accent-hover);
  }

  .spinning {
    display: inline-flex;
    animation: spin 1s linear infinite;
  }

  @keyframes spin {
    from {
      transform: rotate(0deg);
    }
    to {
      transform: rotate(360deg);
    }
  }

  .tree-scroll {
    flex: 1;
    overflow: auto;
    padding: 8px 4px;
  }

  .tree-canvas {
    min-width: 100%;
  }

  .root-ungroup-drop {
    display: flex;
    align-items: center;
    justify-content: center;
    gap: 6px;
    margin: 8px 6px 4px;
    padding: 8px 10px;
    border-radius: var(--radius-sm);
    border: 1.5px dashed var(--border-strong);
    color: var(--ink-muted);
    font-size: 11.5px;
    transition:
      border-color 0.12s ease,
      background-color 0.12s ease,
      color 0.12s ease;
  }

  .root-ungroup-drop.active {
    border-color: var(--accent);
    background: var(--accent-soft);
    color: var(--accent);
  }

  .av-warning {
    display: flex;
    align-items: center;
    gap: 6px;
    margin: 8px 10px 0;
    padding: 5px 8px;
    border-radius: var(--radius-sm);
    font-size: 11.5px;
    color: var(--signal-waiting);
    background: var(--signal-waiting-bg);
    border: 1px solid var(--signal-waiting-border);
  }

  .tree-skeleton {
    display: flex;
    flex-direction: column;
    gap: 9px;
    padding: 12px 10px;
  }

  .skeleton-row {
    height: 14px;
    margin-left: var(--skeleton-indent);
    border-radius: 5px;
    background: var(--surface-hover);
    opacity: 0.7;
  }

  .empty-tree {
    padding: 32px 18px;
    text-align: center;
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 6px;
  }

  .empty-title {
    margin: 0;
    font-size: 13px;
    font-weight: 500;
    color: var(--ink-secondary);
  }

  .empty-desc {
    margin: 0;
    font-size: 12px;
    color: var(--ink-muted);
    line-height: 1.5;
  }

  .empty-actions {
    display: flex;
    gap: 6px;
    margin-top: 8px;
    flex-wrap: wrap;
    justify-content: center;
  }

  .empty-btn {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    margin-top: 6px;
    border: 1px solid var(--border-strong);
    background: var(--surface-chip);
    color: var(--ink-primary);
    padding: 6px 11px;
    border-radius: var(--radius-sm);
    font-size: 12px;
    font-weight: 500;
    cursor: pointer;
  }

  .empty-btn.primary {
    background: var(--accent);
    border-color: var(--accent);
    color: var(--accent-ink);
  }

  .empty-actions .empty-btn {
    margin-top: 0;
  }

  .collapsed-drawer {
    border-top: 1px solid var(--border-hairline);
    background: var(--surface-rail);
  }

  .drawer-toggle {
    width: 100%;
    display: flex;
    align-items: center;
    gap: 6px;
    border: none;
    background: transparent;
    color: var(--ink-secondary);
    font-size: 12px;
    font-weight: 500;
    padding: 9px 12px;
    cursor: pointer;
  }

  .drawer-toggle:hover {
    background: var(--surface-hover);
    color: var(--ink-primary);
  }

  .drawer-count {
    margin-left: auto;
    font-size: 11px;
    font-variant-numeric: tabular-nums;
    color: var(--ink-muted);
    background: var(--surface-chip);
    padding: 1px 6px;
    border-radius: 999px;
  }

  .drawer-count.warn {
    /* R3-L-14: white on amber was 3.2:1. */
    color: #1f1300;
    background: #f59e0b;
  }

  .collapsed-list {
    max-height: 175px;
    overflow-y: auto;
    padding: 0 10px 10px;
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .collapsed-empty {
    font-size: 11.5px;
    color: var(--ink-muted);
    padding: 4px 6px;
  }

  .collapsed-item {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 6px 8px;
    border-radius: var(--radius-sm);
    background: var(--surface-sidebar);
    border: 1px solid var(--border-hairline);
  }

  .collapsed-info {
    display: flex;
    flex-direction: column;
    min-width: 0;
  }

  .collapsed-title {
    font-size: 12px;
    color: var(--ink-primary);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .collapsed-proj {
    font-size: 10.5px;
    color: var(--ink-muted);
  }

  .restore-btn {
    border: 1px solid var(--border-strong);
    background: var(--surface-chip);
    color: var(--ink-primary);
    border-radius: 5px;
    padding: 2px 8px;
    font-size: 11px;
    font-weight: 500;
    cursor: pointer;
    flex-shrink: 0;
  }

  .restore-btn:hover {
    border-color: var(--accent-border);
    color: var(--accent);
  }

  .restore-btn:disabled {
    opacity: 0.5;
    cursor: default;
  }

  .restore-btn.danger {
    display: inline-flex;
    align-items: center;
    padding: 3px 6px;
  }

  .restore-btn.danger:hover {
    border-color: var(--signal-danger);
    color: var(--signal-danger);
  }

  .orphan-item {
    gap: 6px;
  }

  .draft-tag {
    font-size: 10.5px;
    color: var(--signal-waiting);
  }

  .orphan-item.selected {
    border-color: var(--accent-border);
  }

  .orphan-open {
    flex: 1;
    border: none;
    background: transparent;
    padding: 0;
    text-align: left;
    cursor: pointer;
    color: inherit;
    font: inherit;
  }

  .orphan-open .collapsed-proj {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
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
    opacity: 0.45;
  }

  .drag-hint-anchor {
    position: relative;
    height: 0;
    flex-shrink: 0;
    z-index: 5;
    pointer-events: none;
  }

  .drag-hint {
    position: absolute;
    bottom: 4px;
    left: 8px;
    right: 8px;
    display: flex;
    align-items: center;
    gap: 6px;
    padding: 5px 9px;
    border-radius: 6px;
    font-size: 11.5px;
    color: var(--accent);
    /* Opaque so the row underneath does not show through the text. */
    background: color-mix(in srgb, var(--accent) 12%, var(--surface-sidebar));
    border: 1px dashed var(--accent-border);
    box-shadow: var(--shadow-popover);
    pointer-events: none;
  }

  /* R3-M-12: bigger targets for fingers in the header (touch screens only). */
  @media (pointer: coarse) {
    .icon-btn {
      width: 34px;
      height: 34px;
    }

    .project-select,
    .tree-search {
      height: 36px;
    }

    .seg-btn {
      padding: 7px 2px;
      font-size: 12.5px;
    }

    .drawer-toggle {
      padding: 12px;
    }

    .restore-btn {
      padding: 6px 12px;
    }
  }
</style>
