<script lang="ts">
  // R3-M-13: switch to any terminal by name, project or $ID (quick_switch, Ctrl+Shift+K).
  // Waiting sessions come first, then unread ones, then the most recently visited.
  import { tick, untrack } from 'svelte';
  import { appStore, flattenTree } from '../stores/app.svelte';
  import type { TreeNode } from '../types';
  import { isImeComposingKey } from '../utils/modalKeys';
  import { modalShell } from '../utils/modalShell';
  import { rankQuickSwitchNodes } from '../utils/treeSearch';

  let query = $state('');
  // R4-webui-09: the highlighted session, not its position: events re-rank the list while it is
  // open. By tmux id, which a session keeps when its node_key changes.
  let activeKey = $state('');
  let listEl = $state<HTMLElement | null>(null);

  // Most recently visited first.
  const recentKeys = $derived(
    appStore.navHistory
      .slice(0, appStore.navHistoryIndex + 1)
      .reverse()
      .map((entry) => entry.tmuxSessionId),
  );
  const results = $derived(rankQuickSwitchNodes(flattenTree(appStore.tree.roots), query, recentKeys));

  const rowKey = (node: TreeNode | undefined) => node?.tmux_session_id || node?.node_key || '';
  const active = $derived(Math.max(0, results.findIndex((node) => rowKey(node) === activeKey)));

  $effect(() => {
    void query;
    untrack(() => {
      activeKey = rowKey(results[0]);
    });
  });

  $effect(() => {
    const index = active;
    void tick().then(() => {
      listEl?.querySelector<HTMLElement>(`[data-index="${index}"]`)?.scrollIntoView?.({ block: 'nearest' });
    });
  });

  // Chromium sends a mousemove when the list changes under a still pointer: only a real move
  // of the pointer picks the row under it.
  let lastPointer = '';
  function handleMouseMove(e: MouseEvent, node: TreeNode): void {
    const at = `${e.clientX},${e.clientY}`;
    if (at === lastPointer) return;
    lastPointer = at;
    activeKey = rowKey(node);
  }

  function close(): void {
    appStore.closeQuickSwitch();
  }

  function pick(node: TreeNode | undefined): void {
    if (!node) return;
    appStore.closeQuickSwitch();
    void appStore.switchToNode(node);
  }

  function handleKeyDown(e: KeyboardEvent): void {
    if (isImeComposingKey(e)) return;
    const n = results.length;
    switch (e.key) {
      case 'ArrowDown':
        if (n) activeKey = rowKey(results[(active + 1) % n]);
        break;
      case 'ArrowUp':
        if (n) activeKey = rowKey(results[(active - 1 + n) % n]);
        break;
      case 'Enter':
        pick(results[active]);
        break;
      default:
        return;
    }
    e.preventDefault();
  }

  function isCurrent(node: TreeNode): boolean {
    return Boolean(node.tmux_session_id) && node.tmux_session_id === appStore.selectedTmuxSessionID;
  }

  function stateText(node: TreeNode): string {
    if (node.state === 'waiting_input') return '等待输入';
    if (node.state === 'done' || node.unread_done) return '未读';
    if (node.highlighted) return '高亮';
    if (node.state === 'working') return '运行中';
    return '';
  }
</script>

<div class="modal-backdrop" role="presentation" use:modalShell={{ onClose: close }}>
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div
    class="modal-card"
    onclick={(e) => e.stopPropagation()}
    role="dialog"
    aria-modal="true"
    aria-label="快速切换终端"
    tabindex="-1"
    data-testid="quick-switch"
  >
    <input
      class="qs-input"
      type="text"
      role="combobox"
      aria-expanded="true"
      aria-controls="quick-switch-list"
      aria-activedescendant={results[active] ? `quick-switch-${active}` : undefined}
      aria-autocomplete="list"
      placeholder="输入名称、项目或 $ID 切换终端"
      autocomplete="off"
      spellcheck="false"
      data-modal-ignore-dirty
      bind:value={query}
      onkeydown={handleKeyDown}
    />

    {#if results.length > 0}
      <ul class="qs-list" id="quick-switch-list" role="listbox" aria-label="终端" bind:this={listEl}>
        {#each results as node, i (node.node_key)}
          <!-- Keys stay in the input (aria-activedescendant); a click picks too. -->
          <!-- svelte-ignore a11y_click_events_have_key_events -->
          <li
            id="quick-switch-{i}"
            class="qs-item"
            class:active={i === active}
            role="option"
            aria-selected={i === active}
            data-index={i}
            onmousemove={(e) => handleMouseMove(e, node)}
            onclick={() => pick(node)}
          >
            <span
              class="qs-dot state-{node.state}"
              class:highlighted={Boolean(node.highlighted)}
              aria-hidden="true"
            ></span>
            <span class="qs-title">{node.title || node.tmux_session_name || node.node_key}</span>
            <span class="qs-meta">
              {[
                node.tmux_session_name && node.tmux_session_name !== node.title ? node.tmux_session_name : '',
                node.project,
                node.tmux_session_id,
              ]
                .filter(Boolean)
                .join(' · ')}
            </span>
            {#if stateText(node)}
              <span
                class="qs-tag"
                class:waiting={node.state === 'waiting_input'}
                class:unread={node.state !== 'waiting_input' && (node.state === 'done' || node.unread_done)}
                class:highlighted={node.state !== 'waiting_input' &&
                  node.state !== 'done' &&
                  !node.unread_done &&
                  Boolean(node.highlighted)}
              >
                {stateText(node)}
              </span>
            {/if}
            {#if node.highlighted && (node.state === 'waiting_input' || node.state === 'done' || node.unread_done)}
              <span class="qs-tag highlighted">高亮</span>
            {/if}
            {#if isCurrent(node)}
              <span class="qs-current">当前</span>
            {/if}
          </li>
        {/each}
      </ul>
    {:else}
      <p class="qs-empty" role="status">没有匹配「{query.trim()}」的终端</p>
    {/if}

    <div class="qs-footer" aria-hidden="true">↑ ↓ 选择 · Enter 切换 · Esc 关闭</div>
  </div>
</div>

<style>
  .modal-backdrop {
    position: fixed;
    inset: 0;
    z-index: 215;
    background: var(--backdrop);
    display: flex;
    align-items: flex-start;
    justify-content: center;
    padding: 12vh 16px 16px;
    padding: 12dvh 16px 16px; /* R3-M-12: what a phone shows (vh includes its hidden toolbars) */
  }

  .modal-card {
    width: 100%;
    max-width: 560px;
    max-height: 70vh;
    max-height: 70dvh; /* R3-M-12: what a phone shows (vh includes its hidden toolbars) */
    display: flex;
    flex-direction: column;
    background: var(--surface-panel);
    border-radius: var(--radius-lg);
    box-shadow: var(--shadow-modal);
    overflow: hidden;
  }

  .modal-card:focus {
    outline: none;
  }

  .qs-input {
    border: none;
    border-bottom: 1px solid var(--border-hairline);
    background: transparent;
    color: var(--ink-primary);
    font-size: 14px;
    font-family: inherit;
    padding: 14px 16px;
  }

  .qs-input:focus {
    outline: none;
  }

  .qs-input::placeholder {
    color: var(--ink-muted);
  }

  .qs-list {
    list-style: none;
    margin: 0;
    padding: 6px;
    overflow-y: auto;
  }

  .qs-item {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 7px 10px;
    border-radius: var(--radius-sm);
    font-size: 12.5px;
    color: var(--ink-primary);
    cursor: pointer;
  }

  .qs-item.active {
    background: var(--surface-selected);
    box-shadow: inset 2px 0 0 var(--accent);
  }

  .qs-dot {
    width: 7px;
    height: 7px;
    border-radius: 50%;
    flex-shrink: 0;
    box-shadow: inset 0 0 0 1.5px var(--signal-idle);
  }

  .qs-dot.state-working,
  .qs-dot.highlighted:not(.state-waiting_input):not(.state-done) {
    background: var(--signal-working);
    box-shadow: none;
  }

  .qs-dot.state-waiting_input {
    background: var(--signal-waiting);
    box-shadow: none;
  }

  .qs-dot.state-done {
    background: var(--signal-done);
    box-shadow: none;
  }

  .qs-title {
    font-weight: 500;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    min-width: 0;
    flex: 0 1 auto;
  }

  .qs-meta {
    color: var(--ink-muted);
    font-size: 11.5px;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    min-width: 0;
    flex: 1 1 auto;
  }

  .qs-tag {
    font-size: 10px;
    font-weight: 600;
    padding: 0 5px;
    border-radius: 4px;
    flex-shrink: 0;
    color: var(--ink-secondary);
    border: 1px solid var(--border-strong);
  }

  .qs-tag.waiting {
    color: var(--signal-waiting);
    background: var(--signal-waiting-bg);
    border-color: var(--signal-waiting-border);
  }

  .qs-tag.unread {
    color: var(--signal-done);
    background: var(--signal-done-bg);
    border-color: var(--signal-done-border);
  }

  .qs-tag.highlighted {
    color: var(--signal-working-ink);
    background: var(--signal-working-bg);
    border-color: var(--signal-working-border);
  }

  .qs-current {
    font-size: 10.5px;
    color: var(--ink-muted);
    flex-shrink: 0;
  }

  .qs-empty {
    margin: 0;
    padding: 18px 16px;
    font-size: 12.5px;
    color: var(--ink-muted);
  }

  .qs-footer {
    border-top: 1px solid var(--border-hairline);
    padding: 7px 14px;
    font-size: 11px;
    color: var(--ink-muted);
  }
</style>
