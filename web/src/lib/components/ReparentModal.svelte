<script lang="ts">
  import { onMount, tick } from 'svelte';
  import Icon from './Icon.svelte';
  import { appStore } from '../stores/app.svelte';
  import type { TreeNode } from '../types';
  import {
    collectExcludedReparentSets,
    filterReparentCandidates,
  } from '../utils/modalsTreeHelpers';
  import {
    buildReparentSearchItems,
    resolveReparentQuery,
    type ReparentSearchItem,
  } from '../utils/reparentSearch';
  import { decideReparentEnterAction } from '../utils/modalKeys';
  import { modalShell } from '../utils/modalShell';

  let { childNode }: { childNode: TreeNode } = $props();

  let query = $state('');
  // R4-webui-09: the highlighted item, not its position: a tree refresh reorders the list.
  let activeKey = $state('');
  let selectedItem = $state<ReparentSearchItem | null>(null);
  let submitting = $state(false);
  let errorText = $state('');
  let inputEl = $state<HTMLInputElement | null>(null);
  let listEl = $state<HTMLDivElement | null>(null);

  const excludedSets = $derived.by(() =>
    collectExcludedReparentSets(appStore.tree.roots, childNode),
  );

  const candidateParents = $derived.by(() =>
    filterReparentCandidates(appStore.tree.roots, childNode),
  );

  const search = $derived.by(() =>
    buildReparentSearchItems(candidateParents, query, {
      childNode,
      excluded: excludedSets,
    }),
  );

  // R2-L-24: Enter submits the highlighted item only after the user moved to it with the arrow
  // keys. An item that left the list takes the highlight with it.
  const activeIndex = $derived(
    activeKey ? search.items.findIndex((item) => item.key === activeKey) : -1,
  );
  const navigated = $derived(activeIndex >= 0);

  const currentParentKey = $derived(childNode.parent_node_key ?? '');

  function onQueryInput(): void {
    selectedItem = null;
    activeKey = '';
    errorText = '';
  }

  function chooseItem(item: ReparentSearchItem): void {
    if (item.disabledReason) {
      errorText = item.disabledReason;
      return;
    }
    selectedItem = item;
    errorText = '';
  }

  async function scrollActiveIntoView(): Promise<void> {
    await tick();
    const el = listEl?.querySelector<HTMLElement>(`[data-index="${activeIndex}"]`);
    el?.scrollIntoView?.({ block: 'nearest' });
  }

  // Chromium sends mouse events when the list changes under a still pointer: only a real move of
  // the pointer moves an arrow-key cursor that is already showing.
  let lastPointer = '';
  function handleMouseMove(e: MouseEvent, item: ReparentSearchItem): void {
    const at = `${e.clientX},${e.clientY}`;
    if (at === lastPointer) return;
    lastPointer = at;
    if (navigated) activeKey = item.key;
  }

  function handleInputKeydown(e: KeyboardEvent): void {
    const count = search.items.length;
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      if (count > 0) {
        // The first press reveals the cursor on the top item instead of skipping it.
        activeKey = search.items[navigated ? (activeIndex + 1) % count : 0].key;
      }
      void scrollActiveIntoView();
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      if (count > 0) {
        activeKey = search.items[navigated ? (activeIndex - 1 + count) % count : count - 1].key;
      }
      void scrollActiveIntoView();
    } else if (e.key === 'Enter') {
      // Never let Enter fall through to implicit form submission.
      e.preventDefault();
      const action = decideReparentEnterAction(e, {
        submitting,
        hasSelectedItem: Boolean(selectedItem),
        navigated,
        activeIndex,
        items: search.items,
      });
      switch (action.kind) {
        case 'error':
          errorText = action.message;
          return;
        case 'choose-and-submit':
          selectedItem = search.items[action.index];
          void submit();
          return;
        case 'submit-query':
          if (activeKey) {
            // Resolving the query now could submit another match than the one highlighted.
            activeKey = '';
            errorText = '刚才高亮的会话已不在列表中，请重新选择';
            return;
          }
          void submit();
          return;
        case 'submit-selected':
          void submit();
          return;
        default:
          return;
      }
    }
  }

  async function submit(): Promise<void> {
    if (submitting) return;
    let targetId = '';
    if (selectedItem) {
      targetId = selectedItem.avId;
    } else {
      const resolved = resolveReparentQuery(candidateParents, query, {
        childNode,
        excluded: excludedSets,
      });
      if (!resolved.ok) {
        errorText = resolved.error;
        return;
      }
      targetId = resolved.avId;
    }
    if (excludedSets.avIds.has(targetId)) {
      errorText = '不能将当前会话或其子孙会话设为父节点';
      return;
    }
    submitting = true;
    errorText = '';
    try {
      await appStore.reparentNode(childNode, targetId);
    } catch (err) {
      errorText = err instanceof Error ? err.message : '设置父子关系失败';
    } finally {
      submitting = false;
    }
  }

  function handleSubmit(e: Event): void {
    e.preventDefault();
    void submit();
  }

  // R3-M-10: no closing while saving (the error would vanish with the dialog).
  function close(): void {
    if (submitting) return;
    appStore.reparentTargetNode = null;
  }

  onMount(() => {
    inputEl?.focus();
  });
</script>

<div
  class="modal-backdrop"
  role="presentation"
  use:modalShell={{
    onClose: close,
    canClose: () => !submitting,
    onBackdropRefused: () => appStore.hintUnsavedModalInput(),
  }}
>
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div
    class="modal-card"
    onclick={(e) => e.stopPropagation()}
    role="dialog"
    aria-modal="true"
    tabindex="-1"
  >
    <form class="modal-form" onsubmit={handleSubmit}>
      <div class="modal-header">
        <h3>设为某节点的子会话</h3>
        <button
          type="button"
          class="close-btn"
          aria-label="关闭"
          disabled={submitting}
          onclick={close}
        >
          <Icon name="x" size={16} />
        </button>
      </div>

      <div class="target-info">
        子节点: <strong>{childNode.title || childNode.tmux_session_name || childNode.node_key}</strong>
      </div>

      <div class="field">
        <label for="reparent-search">搜索父节点，或输入 AV Session ID</label>
        <div class="search-box">
          <span class="search-icon"><Icon name="search" size={13} /></span>
          <input
            id="reparent-search"
            bind:this={inputEl}
            bind:value={query}
            oninput={onQueryInput}
            onkeydown={handleInputKeydown}
            placeholder="标题 / 会话名 / 项目 / ID 片段，空格分隔多个关键词"
            autocomplete="off"
            spellcheck="false"
            role="combobox"
            aria-expanded="true"
            aria-controls="reparent-results"
            aria-autocomplete="list"
            aria-activedescendant={navigated && search.items[activeIndex]
              ? `reparent-opt-${activeIndex}`
              : undefined}
          />
        </div>

        <div
          class="results"
          id="reparent-results"
          role="listbox"
          aria-label="候选父节点"
          bind:this={listEl}
        >
          {#if search.items.length === 0}
            <div class="results-empty">
              {query.trim()
                ? '没有匹配的节点。可输入完整 AV Session ID（如 antigravity-cli:<uuid> 或 codex:<uuid>）'
                : '当前树中没有可作为父节点的会话'}
            </div>
          {:else}
            {#each search.items as item, i (item.key)}
              <div
                id="reparent-opt-{i}"
                class="result-item"
                class:active={i === activeIndex}
                class:selected={selectedItem?.key === item.key}
                class:disabled={Boolean(item.disabledReason)}
                class:manual={item.source === 'manual'}
                role="option"
                aria-selected={selectedItem?.key === item.key}
                aria-disabled={Boolean(item.disabledReason)}
                tabindex="-1"
                data-index={i}
                title={item.disabledReason || item.avId}
                onmousedown={(e) => e.preventDefault()}
                onmousemove={(e) => handleMouseMove(e, item)}
                onclick={() => chooseItem(item)}
                onkeydown={() => {}}
              >
                <span
                  class="kind-badge"
                  class:live={item.node?.kind === 'live'}
                  class:manual-badge={item.source === 'manual'}
                >
                  {item.source === 'manual' ? '手动' : item.node?.kind === 'live' ? '活跃' : '骨架'}
                </span>
                <span class="result-text">
                  <span class="result-label">
                    {item.label}
                    {#if item.node && item.node.node_key === currentParentKey}
                      <span class="current-tag">当前父节点</span>
                    {/if}
                  </span>
                  {#if item.meta && item.source === 'tree'}
                    <span class="result-meta">{item.meta}</span>
                  {/if}
                  <span class="result-id">{item.disabledReason || item.avId}</span>
                </span>
                {#if selectedItem?.key === item.key}
                  <span class="check"><Icon name="check" size={13} strokeWidth={2.2} /></span>
                {/if}
              </div>
            {/each}
            {#if search.hiddenCount > 0}
              <div class="results-more">还有 {search.hiddenCount} 个匹配，继续输入以缩小范围</div>
            {/if}
          {/if}
        </div>
        <div class="hint">↑ ↓ 选择 · Enter 确认 · 也可以把终端直接拖到另一个终端上</div>
      </div>

      {#if errorText}
        <div class="error-box" role="alert">{errorText}</div>
      {/if}

      <div class="modal-footer">
        <button
          type="button"
          class="btn"
          disabled={submitting}
          onclick={close}
        >
          取消
        </button>
        <button type="submit" class="btn primary" disabled={submitting}>
          {submitting ? '保存中...' : '保存父子关系'}
        </button>
      </div>
    </form>
  </div>
</div>

<style>
  .modal-backdrop {
    position: fixed;
    inset: 0;
    z-index: 210;
    background: var(--backdrop);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 16px;
  }

  .modal-card {
    width: 100%;
    max-width: 520px;
    background: var(--surface-panel);
    border-radius: var(--radius-lg);
    padding: 22px;
    box-shadow: var(--shadow-modal);
  }

  .modal-form {
    display: flex;
    flex-direction: column;
    gap: 13px;
  }

  .modal-header {
    display: flex;
    justify-content: space-between;
    align-items: center;
  }

  .modal-header h3 {
    margin: 0;
    font-size: 15.5px;
    font-weight: 600;
    color: var(--ink-primary);
  }

  .close-btn {
    border: none;
    background: transparent;
    color: var(--ink-muted);
    width: 28px;
    height: 28px;
    border-radius: 6px;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    cursor: pointer;
  }

  .close-btn:hover {
    background: var(--surface-hover);
    color: var(--ink-primary);
  }

  .target-info {
    font-size: 12.5px;
    color: var(--ink-secondary);
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
    padding: 9px 11px;
    border-radius: var(--radius-md);
  }

  .field {
    display: flex;
    flex-direction: column;
    gap: 5px;
  }

  .field label {
    font-size: 12px;
    font-weight: 500;
    color: var(--ink-secondary);
  }

  .field input {
    padding: 8px 10px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    color: var(--ink-primary);
    font-size: 13px;
  }

  .field input:focus {
    outline: none;
    border-color: var(--accent);
  }

  .search-box {
    position: relative;
    display: flex;
    align-items: center;
  }

  .search-icon {
    position: absolute;
    left: 9px;
    display: inline-flex;
    color: var(--ink-muted);
    pointer-events: none;
  }

  .search-box input {
    width: 100%;
    box-sizing: border-box;
    padding-left: 29px;
  }

  .results {
    max-height: 264px;
    overflow-y: auto;
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-sm);
    background: var(--surface-inset);
    padding: 3px;
  }

  .results-empty,
  .results-more {
    font-size: 12px;
    color: var(--ink-muted);
    padding: 10px 9px;
  }

  .results-more {
    padding: 6px 9px;
    text-align: center;
  }

  .result-item {
    display: flex;
    align-items: flex-start;
    gap: 8px;
    padding: 6px 8px;
    border-radius: 5px;
    cursor: pointer;
    border: 1px solid transparent;
  }

  .result-item:hover,
  .result-item.active {
    background: var(--surface-hover);
  }

  .result-item.selected {
    background: var(--accent-soft);
    border-color: var(--accent-border);
  }

  .result-item.disabled {
    cursor: not-allowed;
    opacity: 0.55;
  }

  .kind-badge {
    flex: none;
    margin-top: 1px;
    font-size: 10.5px;
    line-height: 16px;
    padding: 0 5px;
    border-radius: 4px;
    background: var(--surface-chip);
    color: var(--ink-muted);
    border: 1px solid var(--border-hairline);
  }

  .kind-badge.live {
    color: var(--signal-working);
    border-color: currentColor;
  }

  .kind-badge.manual-badge {
    color: var(--accent);
    border-color: var(--accent-border);
  }

  .result-text {
    display: flex;
    flex-direction: column;
    gap: 1px;
    min-width: 0;
    flex: 1;
  }

  .result-label {
    font-size: 12.5px;
    color: var(--ink-primary);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .result-meta {
    font-size: 11.5px;
    color: var(--ink-secondary);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .result-id {
    font-size: 11px;
    font-family: var(--font-mono, ui-monospace, SFMono-Regular, Menlo, monospace);
    color: var(--ink-muted);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .current-tag {
    margin-left: 6px;
    font-size: 10.5px;
    color: var(--ink-muted);
    border: 1px solid var(--border-hairline);
    border-radius: 4px;
    padding: 0 4px;
  }

  .check {
    flex: none;
    color: var(--accent);
    margin-top: 2px;
  }

  .hint {
    font-size: 11px;
    color: var(--ink-muted);
  }

  .error-box {
    font-size: 12px;
    color: var(--signal-danger);
    background: var(--signal-danger-bg);
    border: 1px solid var(--signal-danger-border);
    border-radius: var(--radius-sm);
    padding: 8px 10px;
  }

  .modal-footer {
    display: flex;
    justify-content: flex-end;
    gap: 8px;
    padding-top: 6px;
    border-top: 1px solid var(--border-hairline);
  }

  .btn {
    border: 1px solid var(--border-strong);
    background: var(--surface-chip);
    color: var(--ink-primary);
    border-radius: var(--radius-sm);
    padding: 7px 14px;
    font-size: 12.5px;
    font-weight: 500;
    cursor: pointer;
  }

  .btn.primary {
    background: var(--accent);
    border-color: var(--accent);
    color: var(--accent-ink);
    font-weight: 600;
  }
</style>
