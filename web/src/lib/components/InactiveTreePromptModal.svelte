<script lang="ts">
  import Icon from './Icon.svelte';
  import { appStore } from '../stores/app.svelte';
  import type { InactiveWorkspaceTree, TreeNode } from '../types';
  import { modalShell } from '../utils/modalShell';

  let {
    entry,
    totalPending = 1,
  }: {
    entry: InactiveWorkspaceTree;
    totalPending?: number;
  } = $props();

  let busyAction = $state<'keep' | 'remove' | null>(null);
  let errorText = $state('');

  const workspace = $derived(
    appStore.workspaces.find((w) => w.id === entry.workspace_id) ?? null,
  );

  interface PreviewRow {
    key: string;
    title: string;
    depth: number;
    agentType: string;
  }

  const allPreviewRows = $derived.by<PreviewRow[]>(() => {
    const rows: PreviewRow[] = [];
    const walk = (node: TreeNode, depth: number) => {
      rows.push({
        key: node.node_key,
        title: node.title || node.av_session_id || node.node_key,
        depth,
        agentType: node.agent_type || 'other',
      });
      for (const child of node.children ?? []) {
        walk(child, depth + 1);
      }
    };
    walk(entry.root, 0);
    return rows;
  });

  const visiblePreviewRows = $derived(allPreviewRows.slice(0, 5));
  const hiddenRowCount = $derived(Math.max(0, allPreviewRows.length - visiblePreviewRows.length));

  function defer(): void {
    if (busyAction) return;
    appStore.deferInactiveTreePrompt(entry);
  }

  async function handleKeep(): Promise<void> {
    if (busyAction) return;
    busyAction = 'keep';
    errorText = '';
    try {
      const ok = await appStore.keepInactiveWorkspaceTree(entry);
      if (!ok) {
        errorText = appStore.actionError || '保留会话树失败，请重试';
      }
    } catch (err) {
      errorText = err instanceof Error ? err.message : '保留会话树失败，请重试';
    } finally {
      busyAction = null;
    }
  }

  async function handleRemove(): Promise<void> {
    if (busyAction) return;
    busyAction = 'remove';
    errorText = '';
    try {
      const ok = await appStore.removeInactiveWorkspaceTree(entry);
      if (!ok) {
        errorText = appStore.actionError || '移出工作区失败，请重试';
      }
    } catch (err) {
      errorText = err instanceof Error ? err.message : '移出工作区失败，请重试';
    } finally {
      busyAction = null;
    }
  }
</script>

<div
  class="modal-backdrop"
  role="presentation"
  data-testid="inactive-tree-prompt-backdrop"
  use:modalShell={{
    onClose: defer,
    canClose: () => !busyAction,
  }}
>
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div
    class="modal-card"
    onclick={(e) => e.stopPropagation()}
    role="dialog"
    aria-modal="true"
    aria-labelledby="inactive-tree-prompt-title"
    tabindex="-1"
    data-testid="inactive-tree-prompt-modal"
  >
    <div class="modal-header">
      <div class="header-title-wrap">
        <span class="header-icon">
          <Icon name="history" size={16} />
        </span>
        <h3 id="inactive-tree-prompt-title">会话树已全部退出</h3>
        {#if totalPending > 1}
          <span class="pending-badge" data-testid="inactive-tree-pending-count">1 / {totalPending}</span>
        {/if}
      </div>
      <button
        type="button"
        class="close-btn"
        aria-label="稍后决定"
        title="稍后决定（暂时保留在工作区）"
        disabled={Boolean(busyAction)}
        onclick={defer}
      >
        <Icon name="x" size={16} />
      </button>
    </div>

    <div class="modal-body">
      <div class="workspace-line">
        <span class="ws-label">所属工作区</span>
        <span class="ws-pill" data-testid="inactive-tree-ws-name">
          <span
            class="ws-dot"
            style="background: {workspace?.color || '#6e8efb'}"
          ></span>
          <span>{workspace?.name || entry.workspace_id}</span>
        </span>
      </div>

      <div class="tree-summary" data-testid="inactive-tree-summary">
        <div class="summary-head">
          <span class="summary-root-title">{entry.root.title || entry.root.av_session_id || entry.root.node_key}</span>
          <span class="summary-count">共 {allPreviewRows.length} 个会话</span>
        </div>
        <ul class="preview-list">
          {#each visiblePreviewRows as row (row.key)}
            <li class="preview-item" style="--depth: {Math.min(row.depth, 4)}">
              <span class="preview-dot"></span>
              <span class="preview-title">{row.title}</span>
            </li>
          {/each}
          {#if hiddenRowCount > 0}
            <li class="preview-more">…以及其余 {hiddenRowCount} 个会话</li>
          {/if}
        </ul>
      </div>

      <p class="prompt-desc">
        该会话树中的所有会话均已退出。保留后将以历史骨架留在工作区「{workspace?.name || entry.workspace_id}」中，随时可查看对话记录或一键复活；如果之后复活并再次全部退出，会再次询问。
      </p>

      {#if errorText}
        <div class="error-box" role="alert">{errorText}</div>
      {/if}
    </div>

    <div class="modal-footer">
      <button
        type="button"
        class="btn danger-outline"
        data-testid="inactive-tree-remove-btn"
        disabled={Boolean(busyAction)}
        onclick={() => void handleRemove()}
      >
        <Icon name="minus-circle" size={14} />
        <span>{busyAction === 'remove' ? '正在移出...' : '移出工作区'}</span>
      </button>
      <button
        type="button"
        class="btn primary"
        data-testid="inactive-tree-keep-btn"
        disabled={Boolean(busyAction)}
        onclick={() => void handleKeep()}
      >
        <Icon name="check" size={14} />
        <span>{busyAction === 'keep' ? '正在保留...' : '保留在工作区'}</span>
      </button>
    </div>
  </div>
</div>

<style>
  .modal-backdrop {
    position: fixed;
    inset: 0;
    z-index: 220;
    background: var(--backdrop);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 16px;
  }

  .modal-card {
    width: min(460px, 100%);
    max-height: calc(100vh - 32px);
    display: flex;
    flex-direction: column;
    background: var(--bg-elevated);
    border: 1px solid var(--border);
    border-radius: 14px;
    box-shadow: var(--shadow-lg);
    overflow: hidden;
  }

  .modal-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    padding: 14px 18px;
    border-bottom: 1px solid var(--border);
  }

  .header-title-wrap {
    display: flex;
    align-items: center;
    gap: 8px;
    min-width: 0;
  }

  .header-icon {
    width: 28px;
    height: 28px;
    border-radius: 8px;
    background: var(--accent-soft);
    color: var(--accent);
    display: inline-flex;
    align-items: center;
    justify-content: center;
    flex-shrink: 0;
  }

  .modal-header h3 {
    margin: 0;
    font-size: 15px;
    font-weight: 600;
    color: var(--text);
  }

  .pending-badge {
    padding: 2px 7px;
    border-radius: 999px;
    background: var(--bg-soft);
    border: 1px solid var(--border);
    color: var(--text-muted);
    font-size: 11px;
    font-weight: 600;
  }

  .close-btn {
    width: 28px;
    height: 28px;
    border: 0;
    border-radius: 8px;
    background: transparent;
    color: var(--text-muted);
    display: inline-flex;
    align-items: center;
    justify-content: center;
    cursor: pointer;
  }

  .close-btn:hover:not(:disabled) {
    background: var(--bg-hover);
    color: var(--text);
  }

  .modal-body {
    padding: 16px 18px;
    display: flex;
    flex-direction: column;
    gap: 12px;
    overflow-y: auto;
  }

  .workspace-line {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 12.5px;
  }

  .ws-label {
    color: var(--text-muted);
  }

  .ws-pill {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 3px 10px;
    border-radius: 999px;
    background: var(--bg-soft);
    border: 1px solid var(--border);
    color: var(--text);
    font-weight: 600;
    max-width: 100%;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .ws-dot {
    width: 8px;
    height: 8px;
    border-radius: 50%;
    flex-shrink: 0;
  }

  .tree-summary {
    padding: 11px 13px;
    border-radius: 10px;
    background: var(--bg-soft);
    border: 1px solid var(--border);
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .summary-head {
    display: flex;
    align-items: baseline;
    justify-content: space-between;
    gap: 8px;
  }

  .summary-root-title {
    font-size: 13.5px;
    font-weight: 600;
    color: var(--text);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .summary-count {
    font-size: 11.5px;
    color: var(--text-muted);
    flex-shrink: 0;
  }

  .preview-list {
    margin: 0;
    padding: 0;
    list-style: none;
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .preview-item {
    display: flex;
    align-items: center;
    gap: 7px;
    padding-left: calc(var(--depth, 0) * 14px);
    font-size: 12px;
    color: var(--text-secondary, var(--text-muted));
    min-width: 0;
  }

  .preview-dot {
    width: 6px;
    height: 6px;
    border-radius: 50%;
    border: 1.5px solid var(--text-muted);
    opacity: 0.7;
    flex-shrink: 0;
  }

  .preview-title {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .preview-more {
    font-size: 11.5px;
    color: var(--text-muted);
    padding-left: 13px;
  }

  .prompt-desc {
    margin: 0;
    font-size: 12.5px;
    line-height: 1.55;
    color: var(--text-muted);
  }

  .error-box {
    padding: 8px 10px;
    border-radius: 8px;
    background: var(--danger-soft, rgba(239, 68, 68, 0.12));
    color: var(--danger, #ef4444);
    font-size: 12px;
  }

  .modal-footer {
    display: flex;
    align-items: center;
    justify-content: flex-end;
    gap: 10px;
    padding: 12px 18px;
    border-top: 1px solid var(--border);
    background: var(--bg-soft);
  }

  .btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 6px;
    padding: 7px 14px;
    border-radius: 8px;
    font-size: 13px;
    font-weight: 600;
    cursor: pointer;
    border: 1px solid var(--border);
    background: var(--bg-elevated);
    color: var(--text);
    transition: background 0.15s ease, border-color 0.15s ease, opacity 0.15s ease;
  }

  .btn:disabled {
    opacity: 0.6;
    cursor: not-allowed;
  }

  .btn.danger-outline {
    border-color: color-mix(in srgb, var(--danger, #ef4444) 45%, var(--border));
    color: var(--danger, #ef4444);
  }

  .btn.danger-outline:hover:not(:disabled) {
    background: color-mix(in srgb, var(--danger, #ef4444) 10%, var(--bg-elevated));
  }

  .btn.primary {
    background: var(--accent);
    border-color: var(--accent);
    color: #fff;
  }

  .btn.primary:hover:not(:disabled) {
    filter: brightness(1.06);
  }
</style>
