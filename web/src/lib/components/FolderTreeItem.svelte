<script lang="ts">
  import Icon from './Icon.svelte';
  import FolderTreeItem from './FolderTreeItem.svelte';
  import TreeNodeItem from './TreeNodeItem.svelte';
  import { appStore } from '../stores/app.svelte';
  import type { TreeNode } from '../types';
  import { countAttention, countHighlighted } from '../utils/attention';
  import { floatingMenu, pointAnchor, type AnchorRect } from '../utils/floatingMenu';
  import {
    FOLDER_DRAG_MIME,
    isRootFolderScope,
    type FolderViewNode,
  } from '../utils/folderTree';
  import { longPress } from '../utils/longPress';
  import { shouldActivateRowFromKey } from '../utils/modalKeys';
  import { NODE_DRAG_MIME } from '../utils/relationDrop';
  import { rowDropZone, type RowDropZone } from '../utils/siblingOrder';
  import {
    elbowLeftPx as computeElbowLeftPx,
    elbowWidthPx as computeElbowWidthPx,
    guideXPx,
    rowPaddingLeftPx as computeRowPaddingLeftPx,
  } from '../utils/treeLayout';

  let {
    folderView,
    depth = 0,
    isLastChild = true,
    parentProject = '',
    activePathKeys,
    upperStemActive = false,
    elbowActive = false,
    lowerStemActive = false,
    collapsedKeys,
    onToggleExpand,
    openMenuKey = '',
    onToggleMenu,
    onRequestKill,
    prevSiblingFolderId = '',
    nextSiblingFolderId = '',
    posInSet = 1,
    setSize = 1,
    tabStopKey = '',
    onRowFocus,
  }: {
    folderView: FolderViewNode;
    depth?: number;
    isLastChild?: boolean;
    parentProject?: string;
    activePathKeys?: ReadonlySet<string>;
    upperStemActive?: boolean;
    elbowActive?: boolean;
    lowerStemActive?: boolean;
    collapsedKeys?: ReadonlySet<string>;
    onToggleExpand?: (key: string) => void;
    openMenuKey?: string;
    onToggleMenu: (key: string) => void;
    onRequestKill: (node: TreeNode) => void;
    prevSiblingFolderId?: string;
    nextSiblingFolderId?: string;
    posInSet?: number;
    setSize?: number;
    tabStopKey?: string;
    onRowFocus?: (key: string) => void;
  } = $props();

  const folder = $derived(folderView.folder);
  const foldKey = $derived(folderView.foldKey);
  const isRootScope = $derived(isRootFolderScope(folder.scope));
  const hasChildren = $derived(
    folderView.subfolders.length > 0 || folderView.sessions.length > 0,
  );
  let localExpanded = $state(true);
  const expanded = $derived(
    onToggleExpand ? !(collapsedKeys?.has(foldKey) ?? false) : localExpanded,
  );

  function toggleExpanded(): void {
    if (appStore.treeQueryActive) return;
    if (onToggleExpand) {
      onToggleExpand(foldKey);
    } else {
      localExpanded = !localExpanded;
    }
  }

  const resolvedActivePath = $derived(activePathKeys ?? new Set<string>());
  const hasActiveDescendant = $derived(resolvedActivePath.has(foldKey));

  const foldedAttention = $derived(
    !expanded && folderView.allSessions.length > 0
      ? countAttention(folderView.allSessions)
      : null,
  );
  const foldedHighlighted = $derived(
    !expanded && folderView.allSessions.length > 0
      ? countHighlighted(folderView.allSessions)
      : 0,
  );
  const foldedBadgeTitle = $derived.by(() => {
    const waiting = foldedAttention?.waiting ?? 0;
    const unread = foldedAttention?.unread ?? 0;
    if (waiting > 0 || unread > 0) {
      const base = `折叠的文件夹中：${waiting} 个等待输入，${unread} 个未读`;
      return foldedHighlighted > 0 ? `${base}，${foldedHighlighted} 个手动高亮` : base;
    }
    if (foldedHighlighted > 0) {
      return `折叠的文件夹中：${foldedHighlighted} 个手动高亮`;
    }
    return '';
  });

  const rowPaddingLeftPx = $derived(computeRowPaddingLeftPx(depth, true));
  const parentGuideX = $derived(depth > 0 ? guideXPx(depth - 1) : 0);
  const elbowLeftPx = $derived(computeElbowLeftPx(depth));
  const elbowWidthPx = $derived(computeElbowWidthPx(depth, true));

  const totalChildCount = $derived(
    folderView.subfolders.length + folderView.sessions.length,
  );

  const lastActiveChildIndex = $derived.by(() => {
    const subLen = folderView.subfolders.length;
    for (let i = folderView.sessions.length - 1; i >= 0; i -= 1) {
      if (resolvedActivePath.has(folderView.sessions[i].node_key)) {
        return subLen + i;
      }
    }
    for (let i = subLen - 1; i >= 0; i -= 1) {
      if (resolvedActivePath.has(folderView.subfolders[i].foldKey)) {
        return i;
      }
    }
    return -1;
  });

  let rowEl = $state<HTMLElement | null>(null);
  let menuAnchor = $state<AnchorRect | null>(null);
  let hovered = $state(false);
  let focusWithin = $state(false);
  const touchInput = $derived(appStore.touchInput);
  const menuOpen = $derived(openMenuKey === foldKey);
  const showActions = $derived(!touchInput && (hovered || focusWithin || menuOpen));

  $effect(() => {
    if (!menuOpen) menuAnchor = null;
  });

  function openMenu(anchor: AnchorRect): void {
    menuAnchor = anchor;
    if (!menuOpen) onToggleMenu(foldKey);
  }

  function rowAnchor(): AnchorRect {
    const rect = rowEl?.getBoundingClientRect();
    if (!rect) return pointAnchor(0, 0);
    return { left: rect.left, right: rect.right, top: rect.top, bottom: rect.bottom };
  }

  function handleContextMenu(e: MouseEvent): void {
    e.preventDefault();
    e.stopPropagation();
    openMenu(pointAnchor(e.clientX, e.clientY));
  }

  function handleMenuButton(e: MouseEvent): void {
    e.stopPropagation();
    if (menuOpen) {
      onToggleMenu('');
      return;
    }
    const rect = (e.currentTarget as HTMLElement).getBoundingClientRect();
    openMenu({ left: rect.left, right: rect.right, top: rect.top, bottom: rect.bottom });
  }

  function runAction(fn: () => void): void {
    onToggleMenu('');
    fn();
  }

  function handleFocusOut(e: FocusEvent): void {
    const next = e.relatedTarget as Node | null;
    if (next && (e.currentTarget as HTMLElement).contains(next)) return;
    focusWithin = false;
  }

  function handleRowKeyDown(e: KeyboardEvent): void {
    if (shouldActivateRowFromKey(e)) {
      e.preventDefault();
      toggleExpanded();
      return;
    }
    if (
      e.target === e.currentTarget &&
      (e.key === 'ContextMenu' || (e.key === 'F10' && e.shiftKey && !e.ctrlKey && !e.altKey))
    ) {
      e.preventDefault();
      openMenu(rowAnchor());
    }
  }

  const scopeNodeForSubfolder = $derived.by<TreeNode | null>(() => {
    if (isRootScope) return null;
    const scopeKey = appStore.folderIndex.scopeKeyByFolderId.get(folder.id);
    return scopeKey ? (appStore.folderIndex.scopeNodeByKey.get(scopeKey) ?? null) : null;
  });

  const isDraggable = $derived(!touchInput);
  const isDragging = $derived(appStore.dragSourceFolder?.id === folder.id);
  const dropZone = $derived<RowDropZone>(
    appStore.folderDropTargetId === folder.id ? appStore.folderDropZone : '',
  );

  function isRelevantDrag(e: DragEvent): boolean {
    if (appStore.dragSourceNode) {
      const types = e.dataTransfer?.types;
      return !types || Array.from(types).includes(NODE_DRAG_MIME);
    }
    if (appStore.dragSourceFolder) {
      const types = e.dataTransfer?.types;
      return !types || Array.from(types).includes(FOLDER_DRAG_MIME);
    }
    return false;
  }

  function handleDragStart(e: DragEvent): void {
    if (!isDraggable) {
      e.preventDefault();
      return;
    }
    if (e.dataTransfer) {
      e.dataTransfer.setData(FOLDER_DRAG_MIME, folder.id);
      e.dataTransfer.effectAllowed = 'move';
    }
    if (openMenuKey) onToggleMenu('');
    appStore.beginFolderDrag(folder);
  }

  function dropZoneAt(e: DragEvent): RowDropZone {
    if (appStore.dragSourceNode) {
      const evalRes = appStore.evaluateDropOnFolder(folder);
      return evalRes.allowed ? 'on' : '';
    }
    if (appStore.dragSourceFolder) {
      const rect = rowEl?.getBoundingClientRect();
      const ratio = rect && rect.height > 0 ? (e.clientY - rect.top) / rect.height : 0.5;
      const canReorder = appStore.canReorderFolderOn(folder);
      const canNest = appStore.canNestFolderOn(folder);
      const zone = rowDropZone(ratio, canReorder, canNest);
      const sourceId = appStore.dragSourceFolder.id;
      if (zone === 'before' && sourceId === prevSiblingFolderId) return '';
      if (zone === 'after' && sourceId === nextSiblingFolderId) return '';
      return zone;
    }
    return '';
  }

  function handleDragOver(e: DragEvent): void {
    if (!isRelevantDrag(e)) return;
    const zone = dropZoneAt(e);
    if (zone) {
      e.preventDefault();
      e.stopPropagation();
      if (e.dataTransfer) e.dataTransfer.dropEffect = 'move';
      appStore.setFolderDropTarget(folder.id, zone);
    } else if (appStore.folderDropTargetId === folder.id) {
      appStore.setFolderDropTarget('', '');
    }
  }

  function handleDragLeave(e: DragEvent): void {
    if (appStore.folderDropTargetId !== folder.id) return;
    const slot = e.currentTarget as HTMLElement | null;
    const next = e.relatedTarget as Node | null;
    if (slot && next && slot.contains(next)) return;
    appStore.setFolderDropTarget('', '');
  }

  function handleDrop(e: DragEvent): void {
    if (!isRelevantDrag(e)) return;
    const zone = dropZoneAt(e);
    if (!zone) return;
    e.preventDefault();
    e.stopPropagation();
    appStore.handleDropOnFolder(folder, zone);
  }

  const rowLabel = $derived(
    [
      `文件夹 ${folder.name}`,
      folderView.treeCount > 0 ? `${folderView.treeCount} 项` : '空',
      foldedBadgeTitle,
    ]
      .filter(Boolean)
      .join('，'),
  );
</script>

<div
  class="folder-branch"
  class:last-child={isLastChild}
  style={depth > 0 ? `--parent-guide-x: ${parentGuideX}px` : undefined}
  data-testid="folder-branch"
  data-folder-id={folder.id}
>
  {#if dropZone === 'before' || dropZone === 'after'}
    <span
      class="insert-line {dropZone}"
      data-testid="folder-insert-line"
      style="left: {rowPaddingLeftPx}px"
      aria-hidden="true"
    ></span>
  {/if}

  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div
    class="folder-row-slot"
    ondragenter={handleDragOver}
    ondragover={handleDragOver}
    ondragleave={handleDragLeave}
    ondrop={handleDrop}
  >
    {#if depth > 0}
      <span class="guide-stem-upper" class:active={upperStemActive} aria-hidden="true"></span>
      {#if !isLastChild}
        <span class="guide-stem-lower" class:active={lowerStemActive} aria-hidden="true"></span>
      {/if}
      <span
        class="guide-elbow"
        class:active={elbowActive}
        style="left: {elbowLeftPx}px; width: {elbowWidthPx}px"
        aria-hidden="true"
      ></span>
    {/if}

    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div
      bind:this={rowEl}
      class="folder-row"
      class:empty={!hasChildren}
      class:dragging={isDragging}
      class:drop-target={dropZone === 'on'}
      class:touch={touchInput}
      style="--depth: {depth}; padding-left: {rowPaddingLeftPx}px"
      draggable={isDraggable ? 'true' : 'false'}
      ondragstart={handleDragStart}
      ondragend={() => appStore.endFolderDrag()}
      onclick={toggleExpanded}
      oncontextmenu={handleContextMenu}
      use:longPress={{
        enabled: touchInput,
        onLongPress: (x, y) => openMenu(pointAnchor(x, y)),
      }}
      onpointerenter={() => (hovered = true)}
      onpointerleave={() => (hovered = false)}
      onfocusin={() => (focusWithin = true)}
      onfocusout={handleFocusOut}
      onfocus={(e) => {
        if (e.target === e.currentTarget) onRowFocus?.(foldKey);
      }}
      role="treeitem"
      data-node-key={foldKey}
      data-folder-id={folder.id}
      data-testid="folder-row"
      aria-selected="false"
      aria-level={depth + 1}
      aria-posinset={posInSet}
      aria-setsize={setSize}
      aria-expanded={expanded}
      aria-label={rowLabel}
      tabindex={foldKey === tabStopKey ? 0 : -1}
      onkeydown={handleRowKeyDown}
    >
      <button
        type="button"
        class="chevron-btn"
        tabindex="-1"
        class:active-ancestor={hasActiveDescendant}
        disabled={appStore.treeQueryActive}
        onclick={(e) => {
          e.stopPropagation();
          toggleExpanded();
        }}
        title={appStore.treeQueryActive
          ? '名称筛选时自动展开'
          : expanded
            ? '折叠文件夹'
            : '展开文件夹'}
        aria-label={expanded ? '折叠文件夹' : '展开文件夹'}
      >
        <Icon name={expanded ? 'chevron-down' : 'chevron-right'} size={11} strokeWidth={2.2} />
      </button>

      <span
        class="folder-icon"
        style={folder.color ? `color: ${folder.color}` : undefined}
        aria-hidden="true"
      >
        <Icon name={expanded ? 'folder-open' : 'folder'} size={13} strokeWidth={1.9} />
      </span>

      <span class="folder-name" title={folder.name}>{folder.name}</span>

      {#if !expanded && ((foldedAttention && (foldedAttention.waiting > 0 || foldedAttention.unread > 0)) || foldedHighlighted > 0)}
        <span class="fold-attention" title={foldedBadgeTitle}>
          {#if foldedAttention && foldedAttention.waiting > 0}
            <span class="fold-waiting">{foldedAttention.waiting}</span>
          {/if}
          {#if foldedAttention && foldedAttention.unread > 0}
            <span class="fold-unread">{foldedAttention.unread}</span>
          {/if}
          {#if foldedHighlighted > 0}
            <span class="fold-highlighted">{foldedHighlighted}</span>
          {/if}
        </span>
      {:else if !showActions}
        <span class="folder-count" class:is-empty={folderView.treeCount === 0}>
          {folderView.treeCount > 0 ? folderView.treeCount : '空'}
        </span>
      {/if}

      {#if touchInput}
        <div class="row-actions" data-testid="folder-row-actions">
          <button
            type="button"
            class="quick-btn menu-btn"
            tabindex="-1"
            title="文件夹操作"
            aria-label="文件夹操作"
            aria-haspopup="menu"
            aria-expanded={menuOpen}
            onclick={handleMenuButton}
          >
            <Icon name="more" size={14} />
          </button>
        </div>
      {:else if showActions}
        <div class="row-actions" data-testid="folder-row-actions">
          <button
            type="button"
            class="quick-btn"
            tabindex="-1"
            title="新建子文件夹"
            aria-label="新建子文件夹"
            onclick={(e) => {
              e.stopPropagation();
              appStore.openCreateFolderModal({
                scopeNode: scopeNodeForSubfolder,
                parentFolderId: folder.id,
              });
            }}
          >
            <Icon name="folder-plus" size={13} />
          </button>
          <button
            type="button"
            class="quick-btn"
            tabindex="-1"
            title="文件夹操作"
            aria-label="文件夹操作"
            aria-haspopup="menu"
            aria-expanded={menuOpen}
            onclick={handleMenuButton}
          >
            <Icon name="more" size={13} />
          </button>
        </div>
      {/if}

      {#if menuOpen}
        <!-- svelte-ignore a11y_click_events_have_key_events -->
        <div
          class="node-menu"
          role="menu"
          tabindex="-1"
          aria-label="文件夹 {folder.name} 的操作"
          data-testid="folder-menu"
          onclick={(e) => e.stopPropagation()}
          use:floatingMenu={{
            anchor: menuAnchor ?? rowAnchor(),
            anchorElement: () => rowEl,
            onClose: () => onToggleMenu(''),
            returnFocus: () => rowEl,
          }}
        >
          <button
            type="button"
            role="menuitem"
            tabindex="-1"
            class="menu-item"
            data-testid="folder-new-subfolder"
            onclick={() =>
              runAction(() =>
                appStore.openCreateFolderModal({
                  scopeNode: scopeNodeForSubfolder,
                  parentFolderId: folder.id,
                }),
              )}
          >
            <Icon name="folder-plus" size={13} />
            <span>新建子文件夹…</span>
          </button>
          <button
            type="button"
            role="menuitem"
            tabindex="-1"
            class="menu-item"
            data-testid="folder-new-session"
            onclick={() => runAction(() => appStore.openDeriveModalInFolder(folder))}
          >
            <Icon name="plus" size={13} />
            <span>{isRootScope ? '在此文件夹新建根会话…' : '在此文件夹新建子会话…'}</span>
          </button>

          <div class="menu-sep" role="separator"></div>

          <button
            type="button"
            role="menuitem"
            tabindex="-1"
            class="menu-item"
            data-testid="folder-edit-item"
            onclick={() => runAction(() => appStore.openEditFolderModal(folder))}
          >
            <Icon name="edit" size={13} />
            <span>重命名 / 颜色…</span>
          </button>

          {#if prevSiblingFolderId}
            <button
              type="button"
              role="menuitem"
              tabindex="-1"
              class="menu-item"
              data-testid="folder-move-up"
              onclick={() =>
                runAction(() => void appStore.moveFolderOrder(folder.id, prevSiblingFolderId, 'before'))}
            >
              <Icon name="arrow-up" size={13} />
              <span>上移</span>
            </button>
          {/if}
          {#if nextSiblingFolderId}
            <button
              type="button"
              role="menuitem"
              tabindex="-1"
              class="menu-item"
              data-testid="folder-move-down"
              onclick={() =>
                runAction(() => void appStore.moveFolderOrder(folder.id, nextSiblingFolderId, 'after'))}
            >
              <Icon name="arrow-down" size={13} />
              <span>下移</span>
            </button>
          {/if}
          {#if folder.parent_folder_id}
            <button
              type="button"
              role="menuitem"
              tabindex="-1"
              class="menu-item"
              data-testid="folder-unnest"
              onclick={() => runAction(() => void appStore.moveFolderToParent(folder.id, ''))}
            >
              <Icon name="arrow-left" size={13} />
              <span>移出上级文件夹</span>
            </button>
          {/if}

          <div class="menu-sep" role="separator"></div>

          <button
            type="button"
            role="menuitem"
            tabindex="-1"
            class="menu-item danger"
            data-testid="folder-delete-item"
            onclick={() => runAction(() => appStore.requestDeleteFolder(folder))}
          >
            <Icon name="trash" size={13} />
            <span>删除文件夹（保留会话）</span>
          </button>
        </div>
      {/if}
    </div>
  </div>

  {#if hasChildren && expanded}
    <div class="folder-subtree">
      {#if depth > 0 && !isLastChild}
        <span class="guide-stem-passthrough" class:active={lowerStemActive} aria-hidden="true"></span>
      {/if}
      <div class="folder-children">
        {#each folderView.subfolders as sub, idx (sub.folder.id)}
          {@const hasActiveSibling = lastActiveChildIndex >= 0}
          <FolderTreeItem
            folderView={sub}
            depth={depth + 1}
            isLastChild={folderView.sessions.length === 0 && idx === folderView.subfolders.length - 1}
            {parentProject}
            activePathKeys={resolvedActivePath}
            upperStemActive={hasActiveSibling && idx <= lastActiveChildIndex}
            elbowActive={resolvedActivePath.has(sub.foldKey)}
            lowerStemActive={hasActiveSibling && idx < lastActiveChildIndex}
            {collapsedKeys}
            {onToggleExpand}
            {openMenuKey}
            {onToggleMenu}
            {onRequestKill}
            prevSiblingFolderId={folderView.subfolders[idx - 1]?.folder.id ?? ''}
            nextSiblingFolderId={folderView.subfolders[idx + 1]?.folder.id ?? ''}
            posInSet={idx + 1}
            setSize={totalChildCount}
            {tabStopKey}
            {onRowFocus}
          />
        {/each}
        {#each folderView.sessions as sess, idx (sess.node_key)}
          {@const combinedIdx = folderView.subfolders.length + idx}
          {@const hasActiveSibling = lastActiveChildIndex >= 0}
          <TreeNodeItem
            node={sess}
            depth={depth + 1}
            isLastChild={idx === folderView.sessions.length - 1}
            {parentProject}
            activePathKeys={resolvedActivePath}
            upperStemActive={hasActiveSibling && combinedIdx <= lastActiveChildIndex}
            elbowActive={resolvedActivePath.has(sess.node_key)}
            lowerStemActive={hasActiveSibling && combinedIdx < lastActiveChildIndex}
            {collapsedKeys}
            {onToggleExpand}
            {openMenuKey}
            {onToggleMenu}
            {onRequestKill}
            prevSiblingKey={folderView.sessions[idx - 1]?.node_key ?? ''}
            nextSiblingKey={folderView.sessions[idx + 1]?.node_key ?? ''}
            posInSet={combinedIdx + 1}
            setSize={totalChildCount}
            {tabStopKey}
            {onRowFocus}
          />
        {/each}
      </div>
    </div>
  {/if}
</div>

<style>
  .folder-branch {
    position: relative;
  }

  .folder-row-slot {
    position: relative;
    padding: 1px 0;
  }

  .folder-subtree {
    position: relative;
  }

  .folder-children {
    position: relative;
    --branch-guide: var(--tree-guide);
  }

  .folder-branch:hover > .folder-subtree > .folder-children {
    --branch-guide: var(--tree-guide-hover);
  }

  .guide-stem-upper,
  .guide-stem-lower,
  .guide-stem-passthrough,
  .guide-elbow {
    position: absolute;
    background: var(--branch-guide, var(--tree-guide));
    pointer-events: none;
    z-index: 1;
    transition: background-color 0.14s ease;
  }

  .guide-stem-upper {
    left: var(--parent-guide-x);
    top: 0;
    height: calc(50% + 1px);
    width: 1px;
  }

  .guide-stem-lower {
    left: var(--parent-guide-x);
    top: calc(50% + 1px);
    bottom: 0;
    width: 1px;
  }

  .guide-stem-passthrough {
    left: var(--parent-guide-x);
    top: 0;
    bottom: 0;
    width: 1px;
  }

  .guide-elbow {
    top: 50%;
    height: 1px;
  }

  .guide-stem-upper.active,
  .guide-stem-lower.active,
  .guide-stem-passthrough.active,
  .guide-elbow.active {
    background: var(--tree-guide-active);
    z-index: 2;
  }

  .folder-row {
    --row-bg: var(--surface-sidebar);
    position: relative;
    display: flex;
    align-items: center;
    gap: 5px;
    min-height: 28px;
    padding: 3px 6px;
    border-radius: 6px;
    cursor: pointer;
    user-select: none;
    font-size: 12.5px;
    color: var(--ink-secondary);
    transition: background-color 0.12s ease, color 0.12s ease;
  }

  .folder-row:hover {
    background: var(--surface-hover);
    --row-bg: color-mix(in srgb, var(--ink-primary) 5.5%, var(--surface-sidebar));
    color: var(--ink-primary);
  }

  .folder-row:focus-visible {
    outline: 2px solid var(--accent);
    outline-offset: -2px;
  }

  .folder-row.dragging {
    opacity: 0.45;
  }

  .folder-row.drop-target,
  .folder-row.drop-target:hover {
    background: var(--accent-soft);
    --row-bg: color-mix(in srgb, var(--accent) 14%, var(--surface-sidebar));
    color: var(--ink-primary);
    box-shadow: inset 0 0 0 1.5px var(--accent);
  }

  .insert-line {
    position: absolute;
    right: 6px;
    height: 2px;
    border-radius: 1px;
    background: var(--accent);
    pointer-events: none;
    z-index: 4;
  }

  .insert-line.before {
    top: -1px;
  }

  .insert-line.after {
    bottom: -1px;
  }

  .chevron-btn {
    width: 12px;
    height: 16px;
    margin-right: -2px;
    padding: 0;
    border: none;
    background: transparent;
    color: var(--ink-muted);
    cursor: pointer;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    flex-shrink: 0;
    border-radius: 3px;
  }

  .chevron-btn.active-ancestor {
    color: var(--tree-guide-active);
  }

  .chevron-btn:hover {
    color: var(--ink-primary);
  }

  .folder-icon {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    color: var(--accent);
    flex-shrink: 0;
  }

  .folder-name {
    flex: 1;
    min-width: 0;
    font-weight: 600;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .folder-row.empty .folder-name {
    font-weight: 500;
  }

  .folder-count {
    font-size: 10.5px;
    color: var(--ink-muted);
    background: var(--surface-chip);
    border-radius: 999px;
    padding: 0 5px;
    line-height: 1.5;
    flex-shrink: 0;
    font-variant-numeric: tabular-nums;
  }

  .folder-count.is-empty {
    background: transparent;
    opacity: 0.7;
  }

  .fold-attention {
    display: inline-flex;
    align-items: center;
    gap: 3px;
    flex-shrink: 0;
  }

  .fold-waiting,
  .fold-unread,
  .fold-highlighted {
    font-size: 10px;
    font-weight: 700;
    line-height: 1.4;
    min-width: 15px;
    padding: 0 4px;
    border-radius: 999px;
    text-align: center;
    font-variant-numeric: tabular-nums;
  }

  .fold-waiting {
    color: var(--signal-waiting);
    background: var(--signal-waiting-bg);
    border: 1px solid var(--signal-waiting-border);
  }

  .fold-unread {
    color: var(--signal-done);
    background: var(--signal-done-bg);
    border: 1px solid var(--signal-done-border);
  }

  .fold-highlighted {
    color: var(--signal-working-ink);
    background: var(--signal-working-bg);
    border: 1px solid var(--signal-working-border);
  }

  .row-actions {
    display: flex;
    align-items: center;
    gap: 1px;
    flex-shrink: 0;
    position: sticky;
    right: 0;
    margin-left: auto;
    border-radius: 5px;
    background: var(--row-bg);
    box-shadow: -8px 0 6px -4px var(--row-bg);
  }

  .quick-btn {
    width: 21px;
    height: 21px;
    padding: 0;
    border: none;
    border-radius: 4px;
    background: transparent;
    color: var(--ink-secondary);
    cursor: pointer;
    display: inline-flex;
    align-items: center;
    justify-content: center;
  }

  .quick-btn.menu-btn {
    width: 30px;
    height: 30px;
  }

  .quick-btn:hover {
    background: var(--surface-chip);
    color: var(--ink-primary);
  }

  .node-menu {
    position: fixed;
    left: 0;
    top: 0;
    overflow-y: auto;
    z-index: 120;
    min-width: 210px;
    max-width: 260px;
    background: var(--surface-elevated);
    border-radius: var(--radius-md);
    box-shadow: var(--shadow-popover);
    padding: 5px;
    display: flex;
    flex-direction: column;
    gap: 1px;
  }

  .menu-item {
    display: flex;
    align-items: center;
    gap: 8px;
    text-align: left;
    border: none;
    background: transparent;
    color: var(--ink-primary);
    font-size: 12.5px;
    padding: 6px 9px;
    border-radius: 5px;
    cursor: pointer;
  }

  .menu-item:hover,
  .menu-item:focus-visible {
    background: var(--surface-hover);
  }

  .menu-item:focus-visible {
    outline: 2px solid var(--accent);
    outline-offset: -2px;
  }

  .menu-item.danger {
    color: var(--signal-danger);
  }

  .menu-sep {
    height: 1px;
    background: var(--border-hairline);
    margin: 4px 2px;
  }

  @media (pointer: coarse) {
    .folder-row {
      min-height: 36px;
      -webkit-user-select: none;
      user-select: none;
      -webkit-touch-callout: none;
    }

    .menu-item {
      padding: 10px 12px;
      font-size: 14px;
    }
  }
</style>
