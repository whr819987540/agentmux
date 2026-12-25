<script lang="ts">
  import Icon from './Icon.svelte';
  import FolderTreeItem from './FolderTreeItem.svelte';
  import TreeNodeItem from './TreeNodeItem.svelte';
  import NoteTreeItem from './NoteTreeItem.svelte';
  import { appStore, isNodePending } from '../stores/app.svelte';
  import type { TreeNode } from '../types';
  import { canReparentNode } from '../utils/modalsTreeHelpers';
  import { shouldActivateRowFromKey } from '../utils/modalKeys';
  import {
    FOLDER_DRAG_MIME,
    canAssignToFolder,
    canHostFolders,
  } from '../utils/folderTree';
  import { NODE_DRAG_MIME, findTreeNodeByKey, isRelationDragSource } from '../utils/relationDrop';
  import { rowDropZone, type RowDropZone } from '../utils/siblingOrder';
  import { revealTreeRow } from '../utils/listNavigation';
  import { countAttention, countHighlighted } from '../utils/attention';
  import { canAnchorToNode } from '../utils/notesTree';
  import { floatingMenu, pointAnchor, type AnchorRect } from '../utils/floatingMenu';
  import { longPress } from '../utils/longPress';
  import { terminalInput } from '../utils/terminalFocus';
  import {
    collectActivePathKeys,
    elbowLeftPx as computeElbowLeftPx,
    elbowWidthPx as computeElbowWidthPx,
    findLastActiveChildIndex,
    getChildGuideHighlight,
    guideXPx,
    isTreeNodeSelected,
    rowPaddingLeftPx as computeRowPaddingLeftPx,
    shouldShowProjectTag,
  } from '../utils/treeLayout';
  import { badgeColor, badgeLabel } from '../utils/profileBadge';

  let {
    node,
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
    posInSet = 1,
    setSize = 1,
    prevSiblingKey = '',
    nextSiblingKey = '',
    tabStopKey = '',
    onRowFocus,
  }: {
    node: TreeNode;
    depth?: number;
    isLastChild?: boolean;
    parentProject?: string;
    activePathKeys?: ReadonlySet<string>;
    upperStemActive?: boolean;
    elbowActive?: boolean;
    lowerStemActive?: boolean;
    collapsedKeys?: ReadonlySet<string>;
    onToggleExpand?: (nodeKey: string) => void;
    openMenuKey?: string;
    onToggleMenu: (nodeKey: string) => void;
    onRequestKill: (node: TreeNode) => void;
    /** R3-L-14: position among its siblings (aria-posinset / aria-setsize). */
    posInSet?: number;
    setSize?: number;
    /** The sessions shown directly above / below among its siblings ('' at either end). */
    prevSiblingKey?: string;
    nextSiblingKey?: string;
    /** R3-L-14: the one row in the tree that Tab reaches (roving tabindex). */
    tabStopKey?: string;
    onRowFocus?: (nodeKey: string) => void;
  } = $props();

  let localExpanded = $state(true);
  const expanded = $derived(onToggleExpand ? !(collapsedKeys?.has(node.node_key) ?? false) : localExpanded);

  function toggleExpanded(): void {
    if (onToggleExpand) {
      onToggleExpand(node.node_key);
    } else {
      localExpanded = !localExpanded;
    }
  }

  const isSelected = $derived(
    isTreeNodeSelected(node, appStore.selectedTmuxSessionID, appStore.selectedNodeKey),
  );

  let rowEl = $state<HTMLElement | null>(null);

  // Keep the selected row on screen when the selection moves without a click on it
  // (Alt+Shift+←/→ list navigation, history navigation, jump to urgent).
  $effect(() => {
    if (isSelected && rowEl) revealTreeRow(rowEl);
  });

  const resolvedActivePathKeys = $derived(
    activePathKeys ??
      collectActivePathKeys([node], appStore.selectedTmuxSessionID, appStore.selectedNodeKey),
  );
  const hasActiveDescendant = $derived(
    !isSelected && resolvedActivePathKeys.has(node.node_key),
  );

  // Markdown notes hang under the row before its folders and child sessions (merged in by the store).
  const notes = $derived(appStore.notesFor(node.node_key));
  const childLayout = $derived(appStore.childLayoutFor(node.node_key));
  const childFolders = $derived(childLayout.folders);
  const ungroupedChildren = $derived(childLayout.ungrouped);
  const folderCount = $derived(childFolders.length);
  const ungroupedCount = $derived(ungroupedChildren.length);
  const childCount = $derived(folderCount + ungroupedCount);
  const hasChildren = $derived(childCount > 0 || notes.length > 0);
  const selectedNoteIndex = $derived(
    appStore.selectedNoteId ? notes.findIndex((n) => n.id === appStore.selectedNoteId) : -1,
  );
  // R3-M-07: a folded row says how many sessions under it wait for input / are unread, so
  // folding a subtree never hides that something needs attention.
  const foldedAttention = $derived(
    hasChildren && !expanded ? countAttention(node.children) : null,
  );
  const foldedHighlighted = $derived(
    hasChildren && !expanded ? countHighlighted(node.children) : 0,
  );
  const foldedBadgeTitle = $derived.by(() => {
    const waiting = foldedAttention?.waiting ?? 0;
    const unread = foldedAttention?.unread ?? 0;
    if (waiting > 0 || unread > 0) {
      const base = `折叠的子会话中：${waiting} 个等待输入，${unread} 个未读`;
      return foldedHighlighted > 0 ? `${base}，${foldedHighlighted} 个手动高亮` : base;
    }
    if (foldedHighlighted > 0) {
      return `折叠的子会话中：${foldedHighlighted} 个手动高亮`;
    }
    return '';
  });
  const rowPaddingLeftPx = $derived(computeRowPaddingLeftPx(depth, hasChildren));
  const parentGuideX = $derived(depth > 0 ? guideXPx(depth - 1) : 0);
  const elbowLeftPx = $derived(computeElbowLeftPx(depth));
  const elbowWidthPx = $derived(computeElbowWidthPx(depth, hasChildren));
  const lastActiveChildIndex = $derived.by(() => {
    for (let i = ungroupedChildren.length - 1; i >= 0; i -= 1) {
      if (resolvedActivePathKeys.has(ungroupedChildren[i].node_key)) {
        return folderCount + i;
      }
    }
    for (let i = folderCount - 1; i >= 0; i -= 1) {
      if (resolvedActivePathKeys.has(childFolders[i].foldKey)) {
        return i;
      }
    }
    return -1;
  });
  const canAddNote = $derived(canAnchorToNode(node));
  const canHost = $derived(canHostFolders(node));
  const canAssign = $derived(canAssignToFolder(node));
  const currentFolderId = $derived(appStore.folderIdForNode(node.node_key));
  const parentScopeKey = $derived(node.parent_node_key ?? '');
  const scopeFolderChoices = $derived(appStore.folderChoicesForScope(parentScopeKey));
  const parentScopeNode = $derived(
    parentScopeKey
      ? (appStore.folderIndex.scopeNodeByKey.get(parentScopeKey) ??
          findTreeNodeByKey(appStore.allSelectableRoots, parentScopeKey))
      : null,
  );
  const menuOpen = $derived(openMenuKey === node.node_key);
  const activeWs = $derived(appStore.activeWorkspace);
  const isPending = $derived(isNodePending(node));
  const titleText = $derived(node.title || node.tmux_session_name || node.node_key);
  const titleTooltip = $derived(
    node.cwd
      ? `${titleText} · ${node.cwd}`
      : node.project
        ? `${titleText} · ${node.project}`
        : titleText,
  );
  const showProjectBadge = $derived(
    shouldShowProjectTag({
      showProjectTags: appStore.showProjectTags,
      project: node.project,
      parentProject,
      depth,
      projectFilter: appStore.projectFilter,
      hasActiveWorkspace: Boolean(activeWs),
    }),
  );

  function stateLabel(n: TreeNode): string {
    let base: string;
    switch (n.state) {
      case 'working':
        base = n.unread_done ? '运行中（未读）' : '运行中';
        break;
      case 'waiting_input':
        base = '等待审批或输入';
        break;
      case 'done':
        base = '已完成未读';
        break;
      case 'idle':
        base = n.unread_done ? '未读' : '空闲';
        break;
      case 'shell':
        base = n.unread_done ? 'Shell（未读）' : 'Shell';
        break;
      case 'other':
        base = n.unread_done ? '未读' : '终端';
        break;
      case 'ghost':
        return '历史骨架';
      default:
        base = n.unread_done ? `${n.state}（未读）` : n.state;
        break;
    }
    if (!n.highlighted) return base;
    if (n.state === 'idle' || n.state === 'shell' || n.state === 'other') {
      return n.unread_done ? `${base} · 手动高亮` : '运行中（手动高亮）';
    }
    return `${base} · 手动高亮`;
  }

  function handleSelect(): void {
    void appStore.selectNode(node);
  }

  /**
   * R4-webui-10: a new pane takes the focus when it connects; the row of the terminal already
   * open mounts none, so a mouse click on it hands the focus over here. Not for a tap (it would
   * open the soft keyboard) nor for Enter / Space (the focus stays for the arrow keys).
   */
  function handleRowClick(e: MouseEvent): void {
    const pointerType = (e as PointerEvent).pointerType || 'mouse';
    const byMouse = e.detail > 0 && pointerType === 'mouse' && !touchInput;
    const alreadyOpen = isSelected && node.kind === 'live';
    handleSelect();
    if (byMouse && alreadyOpen) terminalInput()?.focus({ preventScroll: true });
  }

  // R3-L-09: where the menu opens, in window coordinates (the ⋯ button, the pointer, or the
  // row for the keyboard).
  let menuAnchor = $state<AnchorRect | null>(null);
  let wsGroupOpen = $state(false);
  let folderGroupOpen = $state(false);

  $effect(() => {
    if (!menuOpen) menuAnchor = null;
  });

  function openMenu(anchor: AnchorRect): void {
    menuAnchor = anchor;
    wsGroupOpen = false;
    folderGroupOpen = false;
    if (!menuOpen) onToggleMenu(node.node_key);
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

  // R3-L-22: the inline actions are rendered only for the row under the pointer, the row that
  // holds focus and the row whose menu is open (they were in the DOM, hidden, on every row).
  // R3-M-12: a touch screen cannot hover, and a tapped row loses focus to the terminal at once:
  // there every row shows its ⋯ button (one button; everything else is in its menu).
  let hovered = $state(false);
  let focusWithin = $state(false);
  const touchInput = $derived(appStore.touchInput);
  const showActions = $derived(!touchInput && (hovered || focusWithin || menuOpen));

  function handleFocusOut(e: FocusEvent): void {
    const next = e.relatedTarget as Node | null;
    if (next && (e.currentTarget as HTMLElement).contains(next)) return;
    focusWithin = false;
  }

  // R3-L-14: what a screen reader announces for the row (the dot is colour only).
  const rowLabel = $derived(
    [
      titleText,
      node.kind === 'live' ? stateLabel(node) : '历史骨架',
      node.project ? `项目 ${node.project}` : '',
      foldedBadgeTitle,
    ]
      .filter(Boolean)
      .join('，'),
  );

  function handleRowKeyDown(e: KeyboardEvent): void {
    // Keys on inline buttons / menu items keep their native activation (R2-L-19).
    if (shouldActivateRowFromKey(e)) {
      e.preventDefault();
      handleSelect();
      return;
    }
    // R3-L-14: the context-menu key or Shift+F10 opens the row's menu.
    if (
      e.target === e.currentTarget &&
      (e.key === 'ContextMenu' || (e.key === 'F10' && e.shiftKey && !e.ctrlKey && !e.altKey))
    ) {
      e.preventDefault();
      openMenu(rowAnchor());
    }
  }

  // Drag a row onto another row to change their parent/child relation, or onto the top / bottom
  // edge of a sibling to change their order. R3-M-12: not on a touch screen, where a long press
  // opens the menu instead (设为某节点的子会话 / 解除父子关系 / 上移 / 下移 do the same there) and
  // a native touch drag would start on the same gesture.
  const hasSiblings = $derived(Boolean(prevSiblingKey || nextSiblingKey));
  const hasFolderDragTarget = $derived(
    canAssign && (scopeFolderChoices.length > 0 || Boolean(currentFolderId)),
  );
  const isDraggable = $derived(
    (isRelationDragSource(node) || hasSiblings || hasFolderDragTarget) && !touchInput,
  );
  const isDragging = $derived(appStore.dragSourceNode?.node_key === node.node_key);
  const dropZone = $derived<RowDropZone>(
    (appStore.dragSourceNode || appStore.dragSourceFolder) &&
      appStore.dropTargetNodeKey === node.node_key
      ? appStore.dropZone
      : '',
  );

  function isNodeDrag(e: DragEvent): boolean {
    const types = e.dataTransfer?.types;
    if (appStore.dragSourceNode) {
      return !types || Array.from(types).includes(NODE_DRAG_MIME);
    }
    if (appStore.dragSourceFolder && appStore.canUnnestFolderOntoScopeNode(node)) {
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
      e.dataTransfer.setData(NODE_DRAG_MIME, node.node_key);
      e.dataTransfer.effectAllowed = 'move';
    }
    if (openMenuKey) onToggleMenu('');
    appStore.beginNodeDrag(node);
  }

  function dropZoneAt(e: DragEvent): RowDropZone {
    if (appStore.dragSourceFolder) {
      return appStore.canUnnestFolderOntoScopeNode(node) ? 'on' : '';
    }
    const rect = rowEl?.getBoundingClientRect();
    const ratio = rect && rect.height > 0 ? (e.clientY - rect.top) / rect.height : 0.5;
    const zone = rowDropZone(ratio, appStore.canReorderOn(node), appStore.canDropOn(node));
    // Next to where the dragged row already is (in the same folder): nothing would move.
    const sourceKey = appStore.dragSourceNode?.node_key;
    const sameFolder =
      sourceKey !== undefined && appStore.folderIdForNode(sourceKey) === currentFolderId;
    if (sameFolder && zone === 'before' && sourceKey === prevSiblingKey) return '';
    if (sameFolder && zone === 'after' && sourceKey === nextSiblingKey) return '';
    return zone;
  }

  function handleDragOver(e: DragEvent): void {
    if (!isNodeDrag(e)) return;
    const zone = dropZoneAt(e);
    if (zone) {
      e.preventDefault();
      e.stopPropagation();
      if (e.dataTransfer) e.dataTransfer.dropEffect = 'move';
      appStore.setDropTarget(node.node_key, zone);
    } else if (appStore.dropTargetNodeKey === node.node_key) {
      appStore.setDropTarget('', '');
    }
  }

  function handleDragLeave(e: DragEvent): void {
    if (appStore.dropTargetNodeKey !== node.node_key) return;
    const slot = e.currentTarget as HTMLElement | null;
    const next = e.relatedTarget as Node | null;
    if (slot && next && slot.contains(next)) return;
    appStore.setDropTarget('', '');
  }

  function handleDrop(e: DragEvent): void {
    if (!isNodeDrag(e)) return;
    e.preventDefault();
    e.stopPropagation();
    const source = appStore.dragSourceNode;
    const zone = dropZoneAt(e);
    if (source && (zone === 'before' || zone === 'after')) {
      appStore.endNodeDrag();
      void appStore.moveSiblingWithFolder(source, node, zone);
      return;
    }
    appStore.openRelationDrop(node);
  }
</script>

<div
  class="tree-branch"
  class:last-child={isLastChild}
  style={depth > 0 ? `--parent-guide-x: ${parentGuideX}px` : undefined}
>
  {#if dropZone === 'before' || dropZone === 'after'}
    <!-- After a row with visible children the line is below them: that is where it lands. -->
    <span
      class="insert-line {dropZone}"
      data-testid="insert-line"
      style="left: {rowPaddingLeftPx}px"
      aria-hidden="true"
    ></span>
  {/if}
  <!-- The slot, not the row, takes drops: its padding is the gap between two rows, which is
       what one aims at to insert between them. -->
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div
    class="tree-row-slot"
    ondragenter={handleDragOver}
    ondragover={handleDragOver}
    ondragleave={handleDragLeave}
    ondrop={handleDrop}
  >
    {#if depth > 0}
      <span
        class="guide-stem-upper"
        class:active={upperStemActive}
        aria-hidden="true"
      ></span>
      {#if !isLastChild}
        <span
          class="guide-stem-lower"
          class:active={lowerStemActive}
          aria-hidden="true"
        ></span>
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
      class="tree-row"
      class:selected={isSelected}
      class:ghost={node.kind === 'ghost'}
      class:waiting={node.kind === 'live' && node.state === 'waiting_input'}
      class:done={node.kind === 'live' && (node.state === 'done' || node.unread_done)}
      class:highlighted={node.kind === 'live' && Boolean(node.highlighted)}
      class:dragging={isDragging}
      class:drop-target={dropZone === 'on'}
      class:touch={touchInput}
      style="--depth: {depth}; padding-left: {rowPaddingLeftPx}px"
      draggable={isDraggable ? 'true' : 'false'}
      ondragstart={handleDragStart}
      ondragend={() => appStore.endNodeDrag()}
      onclick={handleRowClick}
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
        if (e.target === e.currentTarget) onRowFocus?.(node.node_key);
      }}
      role="treeitem"
      data-node-key={node.node_key}
      aria-selected={isSelected}
      aria-level={depth + 1}
      aria-posinset={posInSet}
      aria-setsize={setSize}
      aria-expanded={hasChildren ? expanded : undefined}
      aria-label={rowLabel}
      tabindex={node.node_key === tabStopKey ? 0 : -1}
      onkeydown={handleRowKeyDown}
    >
      {#if hasChildren}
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
          aria-label={expanded ? '折叠子节点' : '展开子节点'}
          title={appStore.treeQueryActive ? '名称筛选时显示全部匹配，不折叠' : undefined}
        >
          <Icon name={expanded ? 'chevron-down' : 'chevron-right'} size={11} strokeWidth={2.2} />
        </button>
      {/if}

    {#if node.kind === 'live'}
      <span
        class="state-dot state-{node.state}"
        class:highlighted={Boolean(node.highlighted)}
        aria-hidden="true"
        title={stateLabel(node) + (node.state_detail ? `: ${node.state_detail}` : '')}
      ></span>
    {:else}
      <span class="ghost-dot" title="历史骨架节点（无活跃终端）"></span>
    {/if}

    <span
      class="profile-badge"
      class:ghost-badge={node.kind === 'ghost'}
      style="--badge-color: {badgeColor(node)}"
    >
      {badgeLabel(node)}
    </span>

    <span class="node-title" title={titleTooltip}>
      {titleText}
    </span>

    {#if node.pending_sync}
      <span
        class="pending-badge"
        class:failed={node.pending_status === 'failed'}
        title={node.pending_status === 'failed'
          ? `父子关系同步失败：${node.pending_reason || '后台会定期重试'}。可右键「立即同步父子关系」或手动调整`
          : '正在等待 AgentsView 入库同步父子关系'}
      >
        {node.pending_status === 'failed' ? '!' : '↻'}
      </span>
    {/if}

    {#if node.kind === 'live' && node.state === 'waiting_input'}
      <span class="urgent-tag" title="等待审批或输入">等待输入</span>
    {:else if node.kind === 'live' && (node.state === 'done' || node.unread_done)}
      <span class="unread-tag" title="本轮已完成，尚未查看">未读</span>
    {/if}

    {#if node.kind === 'live' && node.highlighted}
      <span
        class="highlight-tag"
        data-testid="highlight-tag"
        title="已手动高亮，标识此会话正在工作"
      >
        高亮
      </span>
    {/if}

    {#if (foldedAttention && (foldedAttention.waiting > 0 || foldedAttention.unread > 0)) || foldedHighlighted > 0}
      <span
        class="fold-attention"
        data-testid="fold-attention"
        title={foldedBadgeTitle}
      >
        {#if foldedAttention && foldedAttention.waiting > 0}
          <span class="fold-waiting">{foldedAttention.waiting}</span>
        {/if}
        {#if foldedAttention && foldedAttention.unread > 0}
          <span class="fold-unread">{foldedAttention.unread}</span>
        {/if}
        {#if foldedHighlighted > 0}
          <span class="fold-highlighted" data-testid="fold-highlighted">{foldedHighlighted}</span>
        {/if}
      </span>
    {/if}

    {#if notes.length > 0 && !expanded}
      <span class="fold-notes" data-testid="fold-notes" title="折叠的笔记：{notes.length} 篇">
        <Icon name="note" size={11} />{notes.length}
      </span>
    {/if}

    {#if showProjectBadge}
      <span class="project-tag" title="项目: {node.project}">
        {#if node.project_color}
          <span class="proj-dot" style="background: {node.project_color}"></span>
        {/if}
        <span class="proj-name">{node.project}</span>
      </span>
    {/if}

    {#if touchInput}
    <!-- R3-M-12: touch screens: the ⋯ button on every row (long-press opens the same menu). -->
    <div class="row-actions touch" data-testid="row-actions">
      <button
        type="button"
        class="quick-btn menu-btn"
        tabindex="-1"
        title="更多操作"
        aria-label="更多操作"
        aria-haspopup="menu"
        aria-expanded={menuOpen}
        onclick={handleMenuButton}
      >
        <Icon name="more" size={15} />
      </button>
    </div>
    {:else if showActions}
    <div class="row-actions" data-testid="row-actions">
      {#if isPending && node.tmux_session_id}
        <button
          type="button"
          class="quick-btn clear-pending-quick"
          tabindex="-1"
          title="清除提醒（等待输入 / 未读）"
          aria-label="清除提醒"
          onclick={(e) => {
            e.stopPropagation();
            void appStore.clearPendingNode(node);
          }}
        >
          <Icon name="check" size={13} strokeWidth={2.2} />
        </button>
      {:else if node.kind === 'live' && node.tmux_session_id}
        <button
          type="button"
          class="quick-btn mark-unread-quick"
          tabindex="-1"
          title="设为未读"
          aria-label="设为未读"
          onclick={(e) => {
            e.stopPropagation();
            void appStore.markUnreadNode(node);
          }}
        >
          <Icon name="mail-unread" size={13} />
        </button>
      {/if}
      {#if node.kind === 'live' && node.tmux_session_id}
        <button
          type="button"
          class="quick-btn highlight-quick"
          class:active={Boolean(node.highlighted)}
          tabindex="-1"
          title={node.highlighted ? '取消手动高亮' : '手动高亮（标识后台运行中）'}
          aria-label={node.highlighted ? '取消高亮' : '手动高亮'}
          aria-pressed={Boolean(node.highlighted)}
          onclick={(e) => {
            e.stopPropagation();
            void appStore.toggleHighlightNode(node);
          }}
        >
          <Icon name="sparkles" size={13} />
        </button>
      {/if}
      <button
        type="button"
        class="quick-btn"
        tabindex="-1"
        title="续接 / 分叉子会话"
        aria-label="续接 / 分叉子会话"
        onclick={(e) => {
          e.stopPropagation();
          appStore.openDeriveModal(node);
        }}
      >
        <Icon name="plus" size={13} strokeWidth={2} />
      </button>
      <button
        type="button"
        class="quick-btn"
        tabindex="-1"
        title="更多操作（Shift+F10）"
        aria-label="更多操作"
        aria-haspopup="menu"
        aria-expanded={menuOpen}
        onclick={handleMenuButton}
      >
        <Icon name="more" size={13} />
      </button>
    </div>
    {/if}

    {#if menuOpen}
      <!-- R3-L-09 / R3-L-14: placed in window coordinates (never cut off by the tree's
           scroll area or the window edge), keyboard-operable, Esc closes it. -->
      <!-- svelte-ignore a11y_click_events_have_key_events -->
      <div
        class="node-menu"
        role="menu"
        tabindex="-1"
        aria-label="{titleText} 的操作"
        data-testid="node-menu"
        onclick={(e) => e.stopPropagation()}
        use:floatingMenu={{
          anchor: menuAnchor ?? rowAnchor(),
          anchorElement: () => rowEl,
          onClose: () => onToggleMenu(''),
          returnFocus: () => rowEl,
        }}
      >
        {#if isPending && node.tmux_session_id}
          <button
            type="button"
            role="menuitem"
            tabindex="-1"
            class="menu-item clear-pending-item"
            onclick={() => runAction(() => void appStore.clearPendingNode(node))}
          >
            <Icon name="check" size={13} strokeWidth={2.2} />
            <span>清除提醒</span>
          </button>
        {:else if node.kind === 'live' && node.tmux_session_id}
          <button
            type="button"
            role="menuitem"
            tabindex="-1"
            class="menu-item mark-unread-item"
            onclick={() => runAction(() => void appStore.markUnreadNode(node))}
          >
            <Icon name="mail-unread" size={13} />
            <span>设为未读</span>
          </button>
        {/if}

        {#if node.kind === 'live' && node.tmux_session_id}
          <button
            type="button"
            role="menuitem"
            tabindex="-1"
            class="menu-item highlight-item"
            class:active={Boolean(node.highlighted)}
            data-testid="toggle-highlight-item"
            onclick={() => runAction(() => void appStore.toggleHighlightNode(node))}
          >
            <Icon name="sparkles" size={13} />
            <span>{node.highlighted ? '取消高亮' : '手动高亮（运行中）'}</span>
          </button>
          <div class="menu-sep" role="separator"></div>
        {/if}

        <button
          type="button"
          role="menuitem"
          tabindex="-1"
          class="menu-item"
          onclick={() => runAction(() => appStore.openDeriveModal(node))}
        >
          <Icon name="git-branch" size={13} />
          <span>续接 / 分叉子会话</span>
        </button>

        {#if canAddNote}
          <button
            type="button"
            role="menuitem"
            tabindex="-1"
            class="menu-item"
            data-testid="add-note-item"
            onclick={() => runAction(() => void appStore.createNoteFor(node))}
          >
            <Icon name="note" size={13} />
            <span>添加笔记</span>
          </button>
        {/if}

        {#if canHost}
          <button
            type="button"
            role="menuitem"
            tabindex="-1"
            class="menu-item"
            data-testid="add-subfolder-item"
            onclick={() => runAction(() => appStore.openCreateFolderModal({ scopeNode: node }))}
          >
            <Icon name="folder-plus" size={13} />
            <span>新建子文件夹…</span>
          </button>
        {/if}

        {#if canAssign}
          {#if scopeFolderChoices.length > 0}
            <button
              type="button"
              role="menuitem"
              tabindex="-1"
              class="menu-item ws-group-toggle"
              aria-haspopup="true"
              aria-expanded={folderGroupOpen}
              data-testid="folder-group-toggle"
              onclick={() => (folderGroupOpen = !folderGroupOpen)}
            >
              <Icon name="folder" size={13} />
              <span class="ws-toggle-name">文件夹归类</span>
              <Icon name={folderGroupOpen ? 'chevron-down' : 'chevron-right'} size={12} />
            </button>
            {#if folderGroupOpen}
              <div class="ws-group" role="group" aria-label="文件夹归类">
                {#each scopeFolderChoices as choice (choice.folder.id)}
                  {@const inFolder = currentFolderId === choice.folder.id}
                  <button
                    type="button"
                    role="menuitemcheckbox"
                    tabindex="-1"
                    aria-checked={inFolder}
                    class="menu-item ws-toggle-item"
                    style="padding-left: {9 + Math.min(choice.depth, 5) * 12}px"
                    data-testid="folder-choice-item"
                    data-folder-id={choice.folder.id}
                    onclick={() =>
                      runAction(() =>
                        void appStore.assignSessionToFolder(node, inFolder ? '' : choice.folder.id),
                      )}
                  >
                    <span
                      class="folder-menu-icon"
                      style={choice.folder.color ? `color: ${choice.folder.color}` : undefined}
                    >
                      <Icon name="folder" size={12} />
                    </span>
                    <span class="ws-toggle-name">{choice.folder.name}</span>
                    {#if inFolder}
                      <span class="ws-checked"><Icon name="check" size={12} strokeWidth={2.2} /></span>
                    {/if}
                  </button>
                {/each}
                {#if currentFolderId}
                  <button
                    type="button"
                    role="menuitem"
                    tabindex="-1"
                    class="menu-item"
                    data-testid="folder-ungroup-item"
                    onclick={() => runAction(() => void appStore.assignSessionToFolder(node, ''))}
                  >
                    <Icon name="unlink" size={12} />
                    <span>移出文件夹</span>
                  </button>
                {/if}
                <button
                  type="button"
                  role="menuitem"
                  tabindex="-1"
                  class="menu-item"
                  data-testid="create-folder-assign-item"
                  onclick={() =>
                    runAction(() =>
                      appStore.openCreateFolderModal({
                        scopeNode: parentScopeNode,
                        assignNode: node,
                      }),
                    )}
                >
                  <Icon name="folder-plus" size={12} />
                  <span>新建文件夹并移入…</span>
                </button>
              </div>
            {/if}
          {:else}
            <button
              type="button"
              role="menuitem"
              tabindex="-1"
              class="menu-item"
              data-testid="create-folder-assign-item"
              onclick={() =>
                runAction(() =>
                  appStore.openCreateFolderModal({
                    scopeNode: parentScopeNode,
                    assignNode: node,
                  }),
                )}
            >
              <Icon name="folder-plus" size={13} />
              <span>归入新文件夹…</span>
            </button>
          {/if}
        {/if}

        {#if node.kind === 'ghost' && node.raw_cid}
          <button
            type="button"
            role="menuitem"
            tabindex="-1"
            class="menu-item"
            onclick={() => runAction(() => appStore.openReviveModal(node))}
          >
            <Icon name="zap" size={13} />
            <span>一键复活终端</span>
          </button>
        {/if}

        <div class="menu-sep" role="separator"></div>

        {#if activeWs}
          <button
            type="button"
            role="menuitem"
            tabindex="-1"
            class="menu-item"
            onclick={() => runAction(() => void appStore.removeTreeFromWorkspace(activeWs.id, node))}
          >
            <Icon name="minus-circle" size={13} />
            <span>从「{activeWs.name}」移出整棵树</span>
          </button>
        {/if}

        {#if appStore.workspaces.length > 0}
          <!-- R3-L-09: one entry that unfolds, instead of one row per workspace in the menu. -->
          <button
            type="button"
            role="menuitem"
            tabindex="-1"
            class="menu-item ws-group-toggle"
            aria-haspopup="true"
            aria-expanded={wsGroupOpen}
            data-testid="ws-group-toggle"
            onclick={() => (wsGroupOpen = !wsGroupOpen)}
          >
            <Icon name="folder" size={13} />
            <span class="ws-toggle-name">工作区归属（整棵树）</span>
            <Icon name={wsGroupOpen ? 'chevron-down' : 'chevron-right'} size={12} />
          </button>
          {#if wsGroupOpen}
            <div class="ws-group" role="group" aria-label="工作区归属">
              {#each appStore.workspaces as ws (ws.id)}
                {@const memberInWs = appStore.isNodeInWorkspace(ws, node)}
                <button
                  type="button"
                  role="menuitemcheckbox"
                  tabindex="-1"
                  aria-checked={memberInWs}
                  class="menu-item ws-toggle-item"
                  onclick={() =>
                    runAction(() => {
                      if (memberInWs) {
                        void appStore.removeTreeFromWorkspace(ws.id, node);
                      } else {
                        void appStore.addTreeToWorkspace(ws.id, node);
                      }
                    })}
                >
                  <span class="ws-mini-dot" style="background: {ws.color || '#6e8efb'}"></span>
                  <span class="ws-toggle-name">{ws.name}</span>
                  {#if memberInWs}
                    <span class="ws-checked"><Icon name="check" size={12} strokeWidth={2.2} /></span>
                  {/if}
                </button>
              {/each}
            </div>
          {/if}
        {/if}

        <button
          type="button"
          role="menuitem"
          tabindex="-1"
          class="menu-item"
          onclick={() => runAction(() => appStore.openCreateWorkspaceModal(node))}
        >
          <Icon name="folder-plus" size={13} />
          <span>新建工作区并拉入整棵树</span>
        </button>

        {#if hasSiblings || node.manual_order}
          <div class="menu-sep" role="separator"></div>
          {#if prevSiblingKey}
            <button
              type="button"
              role="menuitem"
              tabindex="-1"
              class="menu-item"
              data-testid="move-up-item"
              onclick={() =>
                runAction(() => void appStore.moveSibling(node.node_key, prevSiblingKey, 'before'))}
            >
              <Icon name="arrow-up" size={13} />
              <span>上移</span>
            </button>
          {/if}
          {#if nextSiblingKey}
            <button
              type="button"
              role="menuitem"
              tabindex="-1"
              class="menu-item"
              data-testid="move-down-item"
              onclick={() =>
                runAction(() => void appStore.moveSibling(node.node_key, nextSiblingKey, 'after'))}
            >
              <Icon name="arrow-down" size={13} />
              <span>下移</span>
            </button>
          {/if}
          {#if node.manual_order}
            <button
              type="button"
              role="menuitem"
              tabindex="-1"
              class="menu-item"
              data-testid="reset-order-item"
              title="同级会话重新按标题排序"
              onclick={() => runAction(() => void appStore.resetSiblingOrder(node))}
            >
              <Icon name="rotate-ccw" size={13} />
              <span>同级恢复默认排序</span>
            </button>
          {/if}
        {/if}

        {#if canReparentNode(node) || node.parent_node_key || node.pending_sync || (node.kind === 'live' && node.tmux_session_id) || node.av_session_id}
          <div class="menu-sep" role="separator"></div>
        {/if}

        {#if canReparentNode(node)}
          <button
            type="button"
            role="menuitem"
            tabindex="-1"
            class="menu-item"
            onclick={() => runAction(() => (appStore.reparentTargetNode = node))}
          >
            <Icon name="link" size={13} />
            <span>设为某节点的子会话...</span>
          </button>
        {/if}

        {#if node.pending_sync && node.tmux_session_id}
          <button
            type="button"
            role="menuitem"
            tabindex="-1"
            class="menu-item sync-continuation-item"
            data-testid="sync-continuation-item"
            onclick={() => runAction(() => void appStore.syncContinuationNode(node))}
          >
            <Icon name="refresh" size={13} />
            <span>立即同步父子关系</span>
          </button>
        {/if}

        {#if node.parent_node_key || node.pending_sync}
          <button
            type="button"
            role="menuitem"
            tabindex="-1"
            class="menu-item"
            onclick={() => runAction(() => void appStore.unparentNode(node))}
          >
            <Icon name="unlink" size={13} />
            <span>解除父子关系</span>
          </button>
        {/if}

        {#if node.kind === 'live' && node.tmux_session_id}
          <button
            type="button"
            role="menuitem"
            tabindex="-1"
            class="menu-item"
            onclick={() => runAction(() => (appStore.renameTargetNode = node))}
          >
            <Icon name="edit" size={13} />
            <span>重命名会话...</span>
          </button>
          <button
            type="button"
            role="menuitem"
            tabindex="-1"
            class="menu-item"
            onclick={() => runAction(() => (appStore.projectTargetNode = node))}
          >
            <Icon name="tag" size={13} />
            <span>修改所属项目...</span>
          </button>
        {/if}

        {#if node.av_session_id}
          <button
            type="button"
            role="menuitem"
            tabindex="-1"
            class="menu-item"
            onclick={() => runAction(() => appStore.openInAgentsView(node))}
          >
            <Icon name="external-link" size={13} />
            <span>在 AgentsView 中查看</span>
          </button>
        {/if}

        {#if node.kind === 'live' && node.tmux_session_id}
          <div class="menu-sep" role="separator"></div>
          <button
            type="button"
            role="menuitem"
            tabindex="-1"
            class="menu-item"
            onclick={() => runAction(() => void appStore.collapseNode(node))}
          >
            <Icon name="archive" size={13} />
            <span>收起 / 归档</span>
          </button>
          <button
            type="button"
            role="menuitem"
            tabindex="-1"
            class="menu-item danger"
            onclick={() => runAction(() => onRequestKill(node))}
          >
            <Icon name="trash" size={13} />
            <span>销毁终端</span>
          </button>
        {/if}
      </div>
    {/if}
    </div>
  </div>

  {#if hasChildren && expanded}
    <div class="tree-subtree">
      {#if depth > 0 && !isLastChild}
        <span
          class="guide-stem-passthrough"
          class:active={lowerStemActive}
          aria-hidden="true"
        ></span>
      {/if}
      <!-- R3-L-14: the rows carry aria-level / -posinset / -setsize (a flat tree): this
           wrapper is layout only (a role=group outside its treeitem was invalid). -->
      <div class="tree-children">
        {#each notes as n, j (n.id)}
          <NoteTreeItem
            note={n}
            depth={depth + 1}
            isLastChild={childCount === 0 && j === notes.length - 1}
            upperStemActive={lastActiveChildIndex >= 0 || j <= selectedNoteIndex}
            elbowActive={j === selectedNoteIndex}
            lowerStemActive={lastActiveChildIndex >= 0 || j < selectedNoteIndex}
            posInSet={j + 1}
            setSize={notes.length + childCount}
            {openMenuKey}
            {onToggleMenu}
          />
        {/each}
        {#each childFolders as fv, fIdx (fv.folder.id)}
          {@const hasActiveSibling = lastActiveChildIndex >= 0}
          <FolderTreeItem
            folderView={fv}
            depth={depth + 1}
            isLastChild={ungroupedCount === 0 && fIdx === folderCount - 1}
            parentProject={node.project ?? ''}
            activePathKeys={resolvedActivePathKeys}
            upperStemActive={hasActiveSibling && fIdx <= lastActiveChildIndex}
            elbowActive={resolvedActivePathKeys.has(fv.foldKey)}
            lowerStemActive={hasActiveSibling && fIdx < lastActiveChildIndex}
            {collapsedKeys}
            {onToggleExpand}
            {openMenuKey}
            {onToggleMenu}
            {onRequestKill}
            prevSiblingFolderId={childFolders[fIdx - 1]?.folder.id ?? ''}
            nextSiblingFolderId={childFolders[fIdx + 1]?.folder.id ?? ''}
            posInSet={notes.length + fIdx + 1}
            setSize={notes.length + childCount}
            {tabStopKey}
            {onRowFocus}
          />
        {/each}
        {#each ungroupedChildren as child, idx (child.node_key)}
          {@const combinedIdx = folderCount + idx}
          {@const childGuide = getChildGuideHighlight(
            combinedIdx,
            lastActiveChildIndex,
            child.node_key,
            resolvedActivePathKeys,
          )}
          <TreeNodeItem
            node={child}
            depth={depth + 1}
            isLastChild={idx === ungroupedCount - 1}
            parentProject={node.project ?? ''}
            activePathKeys={resolvedActivePathKeys}
            upperStemActive={childGuide.upperStemActive}
            elbowActive={childGuide.elbowActive}
            lowerStemActive={childGuide.lowerStemActive}
            {collapsedKeys}
            {onToggleExpand}
            {openMenuKey}
            {onToggleMenu}
            {onRequestKill}
            prevSiblingKey={ungroupedChildren[idx - 1]?.node_key ?? ''}
            nextSiblingKey={ungroupedChildren[idx + 1]?.node_key ?? ''}
            posInSet={notes.length + combinedIdx + 1}
            setSize={notes.length + childCount}
            {tabStopKey}
            {onRowFocus}
          />
        {/each}
      </div>
    </div>
  {/if}
</div>

<style>
  .tree-branch {
    position: relative;
  }

  .tree-row-slot {
    position: relative;
    padding: 1px 0;
  }

  .tree-subtree {
    position: relative;
  }

  .tree-children {
    position: relative;
    --branch-guide: var(--tree-guide);
  }

  .tree-branch:hover > .tree-subtree > .tree-children {
    --branch-guide: var(--tree-guide-hover);
  }

  /* Precision architectural ├─ / └─ tree guides with active ancestry path highlighting */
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

  .tree-row {
    --row-bg: var(--surface-sidebar);
    position: relative;
    display: flex;
    align-items: center;
    gap: 5px;
    min-height: 30px;
    padding: 4px 6px 4px 6px;
    border-radius: 6px;
    margin: 0;
    cursor: pointer;
    user-select: none;
    font-size: 12.5px;
    color: var(--ink-primary);
    transition: background-color 0.12s ease;
  }

  .tree-row:hover {
    background: var(--surface-hover);
    --row-bg: color-mix(in srgb, var(--ink-primary) 5.5%, var(--surface-sidebar));
  }

  /* R3-L-14: the arrow keys move this ring through the tree. */
  .tree-row:focus-visible {
    outline: 2px solid var(--accent);
    outline-offset: -2px;
  }

  .tree-row.waiting:not(.selected) {
    background: var(--signal-waiting-bg);
    --row-bg: color-mix(in srgb, var(--signal-waiting) 10%, var(--surface-sidebar));
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.waiting:not(.selected) {
    box-shadow: inset 2px 0 0 var(--signal-waiting);
  }

  .tree-row.done:not(.selected) {
    background: var(--signal-done-bg);
    --row-bg: color-mix(in srgb, var(--signal-done) 9%, var(--surface-sidebar));
  }

  .tree-row.highlighted:not(.selected):not(.waiting):not(.done) {
    background: color-mix(in srgb, var(--signal-working) 8.5%, transparent);
    --row-bg: color-mix(in srgb, var(--signal-working) 8.5%, var(--surface-sidebar));
  }

  .tree-row.ghost:not(.selected) {
    color: var(--ink-muted);
  }

  .tree-row.ghost:not(.selected) .node-title {
    font-weight: 400;
  }

  .tree-row.ghost:not(.selected):hover {
    color: var(--ink-secondary);
  }

  /* Selected row — Scheme B (solid, default): high-contrast solid accent pill + inverted ink */
  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected,
  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected:hover {
    background: var(--selected-solid-bg);
    --row-bg: var(--selected-solid-bg);
    color: var(--selected-solid-ink);
    box-shadow: var(--selected-solid-shadow);
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected:focus-visible {
    outline: 2px solid var(--selected-solid-ink);
    outline-offset: -3px;
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .node-title {
    font-weight: 600;
    color: var(--selected-solid-ink);
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .chevron-btn {
    color: rgba(255, 255, 255, 0.88);
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .chevron-btn:hover {
    color: var(--selected-solid-ink);
    background: rgba(255, 255, 255, 0.16);
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .state-dot {
    box-shadow: 0 0 0 1.5px rgba(255, 255, 255, 0.88);
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .state-dot::after {
    background: rgba(255, 255, 255, 0.55);
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .state-dot.state-working,
  :global(:root:not([data-selected-row-style='card']))
    .tree-row.selected
    .state-dot.highlighted:not(.state-waiting_input):not(.state-done) {
    background: #7dd3fc;
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .state-dot.state-waiting_input {
    background: #fbbf24;
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .state-dot.state-done {
    background: #6ee7b7;
    box-shadow: 0 0 0 1.5px rgba(255, 255, 255, 0.88);
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .state-dot.state-idle,
  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .state-dot.state-shell,
  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .state-dot.state-other {
    background: transparent;
    box-shadow: inset 0 0 0 1.5px rgba(255, 255, 255, 0.88);
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .ghost-dot {
    border-color: rgba(255, 255, 255, 0.85);
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .profile-badge {
    background: rgba(255, 255, 255, 0.2);
    color: var(--selected-solid-ink);
    border-color: rgba(255, 255, 255, 0.38);
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .urgent-tag,
  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .unread-tag,
  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .highlight-tag,
  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .fold-waiting,
  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .fold-unread,
  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .fold-highlighted {
    background: rgba(255, 255, 255, 0.2);
    color: var(--selected-solid-ink);
    border-color: rgba(255, 255, 255, 0.4);
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .fold-notes,
  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .pending-badge {
    color: rgba(255, 255, 255, 0.92);
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .pending-badge.failed {
    color: #fecaca;
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .project-tag {
    background: rgba(255, 255, 255, 0.16);
    color: rgba(255, 255, 255, 0.92);
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .quick-btn {
    color: rgba(255, 255, 255, 0.9);
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .quick-btn:hover {
    background: rgba(255, 255, 255, 0.22);
    color: var(--selected-solid-ink);
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .quick-btn.highlight-quick.active {
    background: rgba(255, 255, 255, 0.24);
    color: var(--selected-solid-ink);
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .quick-btn.clear-pending-quick {
    color: #fde68a;
  }

  :global(:root:not([data-selected-row-style='card'])) .tree-row.selected .quick-btn.clear-pending-quick:hover {
    background: rgba(255, 255, 255, 0.22);
    color: var(--selected-solid-ink);
  }

  /* Selected row — Scheme A (card): elevated card + 1px accent outline + 3px accent left bar */
  :global(:root[data-selected-row-style='card']) .tree-row.selected,
  :global(:root[data-selected-row-style='card']) .tree-row.selected:hover {
    background: var(--selected-card-bg);
    --row-bg: var(--selected-card-bg);
    color: var(--ink-primary);
    box-shadow:
      inset 3px 0 0 var(--accent),
      inset 0 0 0 1px var(--selected-card-border),
      var(--selected-card-shadow);
  }

  :global(:root[data-selected-row-style='card']) .tree-row.selected .node-title {
    font-weight: 600;
    color: var(--selected-card-title-ink);
  }

  .tree-row.dragging {
    opacity: 0.45;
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

  :global(:root:not([data-selected-row-style='card'])) .tree-row.drop-target,
  :global(:root:not([data-selected-row-style='card'])) .tree-row.drop-target:hover,
  :global(:root[data-selected-row-style='card']) .tree-row.drop-target,
  :global(:root[data-selected-row-style='card']) .tree-row.drop-target:hover {
    background: var(--accent-soft);
    --row-bg: color-mix(in srgb, var(--accent) 14%, var(--surface-sidebar));
    color: var(--ink-primary);
    box-shadow: inset 0 0 0 1.5px var(--accent);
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

  .state-dot {
    position: relative;
    width: 7px;
    height: 7px;
    border-radius: 50%;
    flex-shrink: 0;
    background: var(--signal-idle);
  }

  /*
   * Pulse ring: a pseudo-element animated ONLY with transform + opacity so Chromium /
   * WebView2 runs it on the compositor. Animating box-shadow (the previous approach)
   * forced a main-thread repaint of every pulsing dot on every frame, which kept the
   * renderer, browser and GPU processes busy whenever the window was visible.
   * Scale = (7px dot + 2 * old spread) / 7px, so the ring reaches the same size.
   */
  .state-dot.state-working::after,
  .state-dot.state-waiting_input::after,
  .state-dot.highlighted:not(.state-waiting_input):not(.state-done)::after {
    content: '';
    position: absolute;
    inset: 0;
    border-radius: 50%;
    pointer-events: none;
    opacity: 0;
  }

  .state-dot.state-working,
  .state-dot.highlighted:not(.state-waiting_input):not(.state-done) {
    background: var(--signal-working);
    box-shadow: none;
  }

  .state-dot.state-working::after,
  .state-dot.highlighted:not(.state-waiting_input):not(.state-done)::after {
    background: color-mix(in srgb, var(--signal-working) 65%, transparent);
    animation: pulse-working 1.8s infinite;
  }

  .state-dot.state-waiting_input {
    background: var(--signal-waiting);
  }

  .state-dot.state-waiting_input::after {
    background: color-mix(in srgb, var(--signal-waiting) 75%, transparent);
    animation: pulse-waiting 1.3s infinite;
  }

  /*
   * R3-M-26: even compositor-only, an infinite animation makes the compositor produce a frame
   * at the display refresh rate. Stop the rings when they carry no information (states frozen
   * or hidden behind an overlay: `motion-paused`), and stop the constant `working` ring while
   * the window is in the background; the `waiting_input` ring keeps asking for attention.
   */
  :global(:root.motion-paused) .state-dot::after,
  :global(:root.window-inactive) .state-dot.state-working::after,
  :global(:root.window-inactive) .state-dot.highlighted:not(.state-waiting_input)::after {
    animation: none;
  }

  @media (prefers-reduced-motion: reduce) {
    .state-dot::after {
      animation: none !important;
    }
  }

  .state-dot.state-done {
    background: var(--signal-done);
    box-shadow: 0 0 6px color-mix(in srgb, var(--signal-done) 65%, transparent);
  }

  /* R3-L-14: idle is a ring, running a filled dot: told apart without colour. */
  .state-dot.state-idle,
  .state-dot.state-shell,
  .state-dot.state-other {
    background: transparent;
    box-shadow: inset 0 0 0 1.5px var(--signal-idle);
  }

  .ghost-dot {
    width: 7px;
    height: 7px;
    border-radius: 50%;
    border: 1.4px dashed var(--ink-muted);
    flex-shrink: 0;
  }

  @keyframes pulse-working {
    0% {
      transform: scale(1);
      opacity: 1;
    }
    70% {
      /* old: box-shadow spread 5px */
      transform: scale(2.43);
      opacity: 0;
    }
    100% {
      transform: scale(1);
      opacity: 0;
    }
  }

  @keyframes pulse-waiting {
    0% {
      transform: scale(1);
      opacity: 1;
    }
    70% {
      /* old: box-shadow spread 6px */
      transform: scale(2.71);
      opacity: 0;
    }
    100% {
      transform: scale(1);
      opacity: 0;
    }
  }

  .profile-badge {
    font-size: 10px;
    font-weight: 600;
    line-height: 1.25;
    padding: 1px 5px;
    border-radius: 4px;
    background: color-mix(in srgb, var(--badge-color) 16%, transparent);
    color: var(--badge-color);
    border: 1px solid color-mix(in srgb, var(--badge-color) 32%, transparent);
    flex-shrink: 0;
  }

  .profile-badge.ghost-badge {
    border-style: dashed;
    opacity: 0.72;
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
    color: var(--signal-working);
    animation: spin 1.6s linear infinite;
    flex-shrink: 0;
  }

  :global(:root.motion-paused) .pending-badge {
    animation-play-state: paused;
  }

  .pending-badge.failed {
    color: var(--signal-danger);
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
    font-weight: 600;
    color: var(--signal-waiting);
    background: var(--signal-waiting-bg);
    border: 1px solid var(--signal-waiting-border);
    border-radius: 4px;
    padding: 0 4px;
    flex-shrink: 0;
  }

  .unread-tag {
    font-size: 10px;
    font-weight: 600;
    color: var(--signal-done);
    background: var(--signal-done-bg);
    border: 1px solid var(--signal-done-border);
    border-radius: 4px;
    padding: 0 4px;
    flex-shrink: 0;
  }

  .highlight-tag {
    font-size: 10px;
    font-weight: 600;
    color: var(--signal-working-ink);
    background: var(--signal-working-bg);
    border: 1px solid var(--signal-working-border);
    border-radius: 4px;
    padding: 0 4px;
    flex-shrink: 0;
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

  .project-tag {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    font-size: 10.5px;
    color: var(--ink-muted);
    background: var(--surface-chip);
    border-radius: 4px;
    padding: 1px 5px;
    max-width: 78px;
    flex-shrink: 0;
  }

  .proj-dot {
    width: 5px;
    height: 5px;
    border-radius: 50%;
    flex-shrink: 0;
  }

  .proj-name {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  /*
   * R3-L-22: rendered only for the hovered / focused / menu row. R3-L-09: sticky to the right
   * edge of the tree's scroll area, so the buttons stay reachable in a deep tree or a narrow
   * sidebar instead of being pushed out of view.
   */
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

  .tree-row:hover .project-tag,
  .tree-row:focus-within .project-tag {
    display: none;
  }

  /*
   * R3-M-12: touch screens. The ⋯ button stays next to the project tag (a tap leaves a sticky
   * :hover behind, which must not hide the tag); rows, the chevron, the ⋯ button and the menu
   * items get finger-sized targets; a long press neither selects text nor shows the iOS callout.
   */
  .tree-row.touch:hover .project-tag,
  .tree-row.touch:focus-within .project-tag {
    display: inline-flex;
  }

  .quick-btn.menu-btn {
    width: 30px;
    height: 30px;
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

  .quick-btn:hover {
    background: var(--surface-chip);
    color: var(--ink-primary);
  }

  .quick-btn.clear-pending-quick {
    color: var(--signal-waiting);
  }

  .quick-btn.clear-pending-quick:hover {
    background: var(--signal-waiting-bg);
    color: var(--signal-waiting);
  }

  .quick-btn.mark-unread-quick:hover {
    background: var(--signal-done-bg);
    color: var(--signal-done);
  }

  .quick-btn.highlight-quick.active {
    color: var(--signal-working-ink);
    background: var(--signal-working-bg);
  }

  .quick-btn.highlight-quick:hover {
    background: var(--signal-working-bg);
    color: var(--signal-working-ink);
  }

  .fold-notes {
    display: inline-flex;
    align-items: center;
    gap: 2px;
    font-size: 10.5px;
    color: var(--ink-muted);
    flex-shrink: 0;
  }

  .node-menu {
    /* R3-L-09: placed by floatingMenu in window coordinates. */
    position: fixed;
    left: 0;
    top: 0;
    overflow-y: auto;
    z-index: 120;
    min-width: 216px;
    max-width: 260px;
    background: var(--surface-elevated);
    border-radius: var(--radius-md);
    box-shadow: var(--shadow-popover);
    padding: 5px;
    display: flex;
    flex-direction: column;
    gap: 1px;
  }

  .menu-group-label {
    font-size: 11px;
    color: var(--ink-muted);
    padding: 4px 9px 2px;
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

  .ws-group-toggle {
    justify-content: flex-start;
  }

  .ws-group {
    display: flex;
    flex-direction: column;
    gap: 1px;
    padding-left: 12px;
  }

  .menu-item.danger {
    color: var(--signal-danger);
  }

  .menu-item.clear-pending-item {
    color: var(--signal-waiting);
    font-weight: 500;
  }

  .menu-item.clear-pending-item:hover {
    background: var(--signal-waiting-bg);
  }

  .menu-item.mark-unread-item {
    color: var(--signal-done);
    font-weight: 500;
  }

  .menu-item.mark-unread-item:hover {
    background: var(--signal-done-bg);
  }

  .menu-item.highlight-item {
    color: var(--signal-working-ink);
    font-weight: 500;
  }

  .menu-item.highlight-item:hover {
    background: var(--signal-working-bg);
  }

  .ws-toggle-item {
    justify-content: flex-start;
  }

  .ws-mini-dot {
    width: 8px;
    height: 8px;
    border-radius: 2.5px;
    flex-shrink: 0;
  }

  .folder-menu-icon {
    display: inline-flex;
    align-items: center;
    color: var(--accent);
    flex-shrink: 0;
  }

  .ws-toggle-name {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .ws-checked {
    color: var(--accent);
    display: inline-flex;
    flex-shrink: 0;
  }

  .menu-sep {
    height: 1px;
    background: var(--border-hairline);
    margin: 4px 2px;
  }

  @media (pointer: coarse) {
    .tree-row {
      min-height: 38px;
      -webkit-user-select: none;
      user-select: none;
      -webkit-touch-callout: none;
    }

    .chevron-btn {
      position: relative;
    }

    /* A wider hit area without moving the tree guides. */
    .chevron-btn::before {
      content: '';
      position: absolute;
      inset: -10px -6px;
    }

    .menu-item {
      padding: 10px 12px;
      font-size: 14px;
    }
  }
</style>
