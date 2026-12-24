<script lang="ts">
  import Icon from './Icon.svelte';
  import { appStore } from '../stores/app.svelte';
  import type { NoteMeta } from '../types';
  import { floatingMenu, pointAnchor, type AnchorRect } from '../utils/floatingMenu';
  import { longPress } from '../utils/longPress';
  import { revealTreeRow } from '../utils/listNavigation';
  import { NOTE_DRAFT_HINT, noteDisplayTitle } from '../utils/notesTree';
  import {
    elbowLeftPx as computeElbowLeftPx,
    elbowWidthPx as computeElbowWidthPx,
    guideXPx,
    rowPaddingLeftPx,
  } from '../utils/treeLayout';

  /**
   * A Markdown note hanging under a session row (a leaf: notes have no children). Rendered by
   * the parent's TreeNodeItem before its child sessions, with the same ├─ / └─ guides.
   */
  let {
    note,
    depth,
    isLastChild = true,
    upperStemActive = false,
    elbowActive = false,
    lowerStemActive = false,
    posInSet = 1,
    setSize = 1,
    openMenuKey = '',
    onToggleMenu,
  }: {
    note: NoteMeta;
    /** Depth of the note row (parent depth + 1). */
    depth: number;
    isLastChild?: boolean;
    upperStemActive?: boolean;
    elbowActive?: boolean;
    lowerStemActive?: boolean;
    posInSet?: number;
    setSize?: number;
    openMenuKey?: string;
    onToggleMenu: (key: string) => void;
  } = $props();

  const rowKey = $derived(`note:${note.id}`);
  const isSelected = $derived(appStore.selectedNoteId === note.id);
  const title = $derived(noteDisplayTitle(note));
  const hasDraft = $derived(appStore.noteIdsWithDraft.has(note.id));
  const menuOpen = $derived(openMenuKey === rowKey);
  const parentGuideX = $derived(guideXPx(depth - 1));
  const elbowLeftPx = $derived(computeElbowLeftPx(depth));
  // Notes are leaves: the elbow reaches the icon like a session row without a chevron.
  const elbowWidthPx = $derived(computeElbowWidthPx(depth, false));
  const updatedLabel = $derived.by(() => {
    const t = Date.parse(note.updated_at);
    return Number.isFinite(t) ? new Date(t).toLocaleString() : '';
  });

  let rowEl = $state<HTMLElement | null>(null);
  let menuAnchor = $state<AnchorRect | null>(null);
  let hovered = $state(false);
  const touchInput = $derived(appStore.touchInput);

  $effect(() => {
    if (isSelected && rowEl) revealTreeRow(rowEl);
  });

  $effect(() => {
    if (!menuOpen) menuAnchor = null;
  });

  function open(): void {
    void appStore.selectNote(note.id);
  }

  function openMenu(anchor: AnchorRect): void {
    menuAnchor = anchor;
    if (!menuOpen) onToggleMenu(rowKey);
  }

  function rowAnchor(): AnchorRect {
    const rect = rowEl?.getBoundingClientRect();
    if (!rect) return pointAnchor(0, 0);
    return { left: rect.left, right: rect.right, top: rect.top, bottom: rect.bottom };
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

  function handleKeyDown(e: KeyboardEvent): void {
    if (e.target !== e.currentTarget) return;
    if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault();
      open();
    } else if (e.key === 'Delete') {
      e.preventDefault();
      appStore.requestDeleteNote(note);
    } else if (e.key === 'ContextMenu' || (e.key === 'F10' && e.shiftKey)) {
      e.preventDefault();
      openMenu(rowAnchor());
    }
  }
</script>

<div class="note-branch" style="--parent-guide-x: {parentGuideX}px">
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

  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div
    bind:this={rowEl}
    class="note-row"
    class:selected={isSelected}
    class:touch={touchInput}
    style="padding-left: {rowPaddingLeftPx(depth, false)}px"
    role="treeitem"
    data-node-key={rowKey}
    data-testid="note-row"
    aria-selected={isSelected}
    aria-level={depth + 1}
    aria-posinset={posInSet}
    aria-setsize={setSize}
    aria-label="笔记：{title}{hasDraft ? '，有未保存的草稿' : ''}"
    tabindex="-1"
    title={updatedLabel ? `${title} · 更新于 ${updatedLabel}` : title}
    onclick={open}
    onkeydown={handleKeyDown}
    oncontextmenu={(e) => {
      e.preventDefault();
      e.stopPropagation();
      openMenu(pointAnchor(e.clientX, e.clientY));
    }}
    use:longPress={{ enabled: touchInput, onLongPress: (x, y) => openMenu(pointAnchor(x, y)) }}
    onpointerenter={() => (hovered = true)}
    onpointerleave={() => (hovered = false)}
  >
    <span class="note-icon" aria-hidden="true"><Icon name="note" size={13} /></span>
    <span class="note-title">{title}</span>
    {#if hasDraft}
      <span class="draft-tag" data-testid="note-draft-tag" title={NOTE_DRAFT_HINT}>草稿</span>
    {/if}
    {#if touchInput || hovered || menuOpen}
      <button
        type="button"
        class="quick-btn"
        tabindex="-1"
        title="笔记操作"
        aria-label="笔记操作"
        aria-haspopup="menu"
        aria-expanded={menuOpen}
        onclick={handleMenuButton}
      >
        <Icon name="more" size={13} />
      </button>
    {/if}

    {#if menuOpen}
      <!-- svelte-ignore a11y_click_events_have_key_events -->
      <div
        class="node-menu"
        role="menu"
        tabindex="-1"
        aria-label="笔记 {title} 的操作"
        data-testid="note-menu"
        onclick={(e) => e.stopPropagation()}
        use:floatingMenu={{
          anchor: menuAnchor ?? rowAnchor(),
          anchorElement: () => rowEl,
          onClose: () => onToggleMenu(''),
          returnFocus: () => rowEl,
        }}
      >
        <button type="button" role="menuitem" tabindex="-1" class="menu-item" onclick={() => runAction(open)}>
          <Icon name="note" size={13} />
          <span>打开笔记</span>
        </button>
        <button
          type="button"
          role="menuitem"
          tabindex="-1"
          class="menu-item"
          onclick={() => runAction(() => void appStore.copyNoteMarkdown(note.id))}
        >
          <Icon name="copy" size={13} />
          <span>复制 Markdown</span>
        </button>
        <button
          type="button"
          role="menuitem"
          tabindex="-1"
          class="menu-item"
          onclick={() => runAction(() => void appStore.exportNote(note.id))}
        >
          <Icon name="download" size={13} />
          <span>导出 .md</span>
        </button>
        <div class="menu-sep" role="separator"></div>
        <button
          type="button"
          role="menuitem"
          tabindex="-1"
          class="menu-item danger"
          data-testid="note-delete-item"
          onclick={() => runAction(() => appStore.requestDeleteNote(note))}
        >
          <Icon name="trash" size={13} />
          <span>删除笔记</span>
        </button>
      </div>
    {/if}
  </div>
</div>

<style>
  .note-branch {
    position: relative;
    padding: 1px 0;
  }

  .guide-stem-upper,
  .guide-stem-lower,
  .guide-elbow {
    position: absolute;
    background: var(--branch-guide, var(--tree-guide));
    pointer-events: none;
    z-index: 1;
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

  .guide-elbow {
    top: 50%;
    height: 1px;
  }

  .guide-stem-upper.active,
  .guide-stem-lower.active,
  .guide-elbow.active {
    background: var(--tree-guide-active);
    z-index: 2;
  }

  .note-row {
    position: relative;
    display: flex;
    align-items: center;
    gap: 6px;
    min-height: 28px;
    padding: 3px 6px;
    border-radius: 6px;
    cursor: pointer;
    user-select: none;
    font-size: 12.5px;
    color: var(--ink-secondary);
    transition: background-color 0.12s ease;
  }

  .note-row:hover {
    background: var(--surface-hover);
    color: var(--ink-primary);
  }

  .note-row:focus-visible {
    outline: 2px solid var(--accent);
    outline-offset: -2px;
  }

  :global(:root:not([data-selected-row-style='card'])) .note-row.selected,
  :global(:root:not([data-selected-row-style='card'])) .note-row.selected:hover {
    background: var(--selected-solid-bg);
    color: var(--selected-solid-ink);
    box-shadow: var(--selected-solid-shadow);
  }

  :global(:root:not([data-selected-row-style='card'])) .note-row.selected:focus-visible {
    outline: 2px solid var(--selected-solid-ink);
    outline-offset: -3px;
  }

  :global(:root:not([data-selected-row-style='card'])) .note-row.selected .note-title {
    font-weight: 600;
  }

  :global(:root:not([data-selected-row-style='card'])) .note-row.selected .note-icon {
    color: var(--selected-solid-ink);
  }

  :global(:root:not([data-selected-row-style='card'])) .note-row.selected .quick-btn {
    color: rgba(255, 255, 255, 0.9);
  }

  :global(:root:not([data-selected-row-style='card'])) .note-row.selected .quick-btn:hover {
    background: rgba(255, 255, 255, 0.22);
    color: var(--selected-solid-ink);
  }

  :global(:root:not([data-selected-row-style='card'])) .note-row.selected .draft-tag {
    color: var(--selected-solid-ink);
  }

  :global(:root[data-selected-row-style='card']) .note-row.selected,
  :global(:root[data-selected-row-style='card']) .note-row.selected:hover {
    background: var(--selected-card-bg);
    color: var(--selected-card-title-ink);
    box-shadow:
      inset 3px 0 0 var(--accent),
      inset 0 0 0 1px var(--selected-card-border),
      var(--selected-card-shadow);
  }

  :global(:root[data-selected-row-style='card']) .note-row.selected .note-title {
    font-weight: 600;
  }

  .note-icon {
    display: inline-flex;
    color: var(--accent);
    flex-shrink: 0;
  }

  .note-title {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .draft-tag {
    flex-shrink: 0;
    font-size: 10.5px;
    color: var(--signal-waiting);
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
    flex-shrink: 0;
  }

  .note-row.touch .quick-btn {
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
    min-width: 180px;
    max-width: 240px;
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
    margin: 3px 4px;
  }
</style>
