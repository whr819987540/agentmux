<script lang="ts">
  import Icon from './Icon.svelte';
  import { appStore } from '../stores/app.svelte';
  import type { InactiveWorkspaceTree, TreeNode } from '../types';
  import { modalShell } from '../utils/modalShell';
  import { badgeColor, badgeLabel } from '../utils/profileBadge';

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
  const workspaceName = $derived(workspace?.name || entry.workspace_id);

  interface PreviewRow {
    key: string;
    title: string;
    depth: number;
    badge: string;
    badgeColor: string;
  }

  const allPreviewRows = $derived.by<PreviewRow[]>(() => {
    const rows: PreviewRow[] = [];
    const walk = (node: TreeNode, depth: number) => {
      rows.push({
        key: node.node_key,
        title: node.title || node.av_session_id || node.node_key,
        depth,
        badge: badgeLabel(node),
        badgeColor: badgeColor(node),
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
    errorText = ''; // the next queued tree reuses this dialog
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
    unsolicited: true,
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
    data-autofocus
    data-testid="inactive-tree-prompt-modal"
  >
    <div class="modal-header">
      <span class="header-icon">
        <Icon name="history" size={16} />
      </span>
      <div class="header-text">
        <div class="title-line">
          <h3 id="inactive-tree-prompt-title">会话树已全部退出</h3>
          {#if totalPending > 1}
            <span
              class="pending-badge"
              title="共 {totalPending} 棵会话树等待处理"
              data-testid="inactive-tree-pending-count">1 / {totalPending}</span>
          {/if}
        </div>
        <p class="header-subtitle" data-testid="inactive-tree-ws-name">
          <span>工作区</span>
          <span class="ws-dot" style="background: {workspace?.color || '#6e8efb'}"></span>
          <span class="ws-name" title={workspaceName}>{workspaceName}</span>
        </p>
      </div>
      <button
        type="button"
        class="close-btn"
        aria-label="关闭"
        title="稍后决定（暂时保留在工作区）"
        disabled={Boolean(busyAction)}
        onclick={defer}
      >
        <Icon name="x" size={16} />
      </button>
    </div>

    <div class="modal-body">
      <div class="tree-summary" data-testid="inactive-tree-summary">
        <ul class="preview-list">
          {#each visiblePreviewRows as row (row.key)}
            <li
              class="preview-item"
              class:root={row.depth === 0}
              style="--depth: {Math.min(row.depth, 4)}"
            >
              <span class="ghost-dot"></span>
              <span class="profile-badge" style="--badge-color: {row.badgeColor}">{row.badge}</span>
              <span class="preview-title" title={row.title}>{row.title}</span>
            </li>
          {/each}
        </ul>
        {#if allPreviewRows.length > 1}
          <div class="summary-count">
            共 {allPreviewRows.length} 个会话{hiddenRowCount > 0 ? `，另有 ${hiddenRowCount} 个未列出` : ''}
          </div>
        {/if}
      </div>

      <dl class="choices">
        <dt>保留</dt>
        <dd>以历史骨架留在工作区，可随时查看对话记录或一键复活；复活后再次全部退出时会再询问。</dd>
        <dt>移出</dt>
        <dd>仅从该工作区移除，不会删除对话记录。</dd>
      </dl>

      {#if errorText}
        <div class="error-box" role="alert">{errorText}</div>
      {/if}
    </div>

    <div class="modal-footer">
      <button
        type="button"
        class="btn link-btn"
        data-testid="inactive-tree-defer-btn"
        disabled={Boolean(busyAction)}
        onclick={defer}
      >
        稍后决定
      </button>
      <span class="spacer"></span>
      <button
        type="button"
        class="btn danger"
        data-testid="inactive-tree-remove-btn"
        disabled={Boolean(busyAction)}
        onclick={() => void handleRemove()}
      >
        <Icon name="minus-circle" size={14} />
        <span>{busyAction === 'remove' ? '正在移出…' : '移出工作区'}</span>
      </button>
      <button
        type="button"
        class="btn primary"
        data-testid="inactive-tree-keep-btn"
        disabled={Boolean(busyAction)}
        onclick={() => void handleKeep()}
      >
        <Icon name="check" size={14} />
        <span>{busyAction === 'keep' ? '正在保留…' : '保留在工作区'}</span>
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
    width: 100%;
    max-width: 480px;
    max-height: 92vh;
    max-height: 92dvh;
    display: flex;
    flex-direction: column;
    gap: 14px;
    background: var(--surface-panel);
    border-radius: var(--radius-lg);
    padding: 20px 22px;
    box-shadow: var(--shadow-modal);
  }

  .modal-card:focus {
    outline: none;
  }

  .modal-header {
    display: flex;
    align-items: flex-start;
    gap: 10px;
  }

  .header-icon {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    flex-shrink: 0;
    width: 26px;
    height: 26px;
    border-radius: 7px;
    color: var(--accent);
    background: var(--accent-soft);
    border: 1px solid var(--accent-border);
  }

  .header-text {
    flex: 1;
    min-width: 0;
  }

  .title-line {
    display: flex;
    align-items: center;
    gap: 8px;
    min-height: 26px;
  }

  .modal-header h3 {
    margin: 0;
    font-size: 16px;
    font-weight: 600;
    color: var(--ink-primary);
  }

  .pending-badge {
    flex-shrink: 0;
    padding: 1px 7px;
    border-radius: 999px;
    background: var(--surface-chip);
    color: var(--ink-secondary);
    font-size: 11px;
    font-weight: 600;
    font-variant-numeric: tabular-nums;
  }

  .header-subtitle {
    margin: 2px 0 0;
    display: flex;
    align-items: center;
    gap: 6px;
    font-size: 12px;
    line-height: 1.45;
    color: var(--ink-muted);
  }

  .header-subtitle > span:first-child {
    flex-shrink: 0;
  }

  .ws-dot {
    width: 8px;
    height: 8px;
    border-radius: 50%;
    flex-shrink: 0;
  }

  .ws-name {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-weight: 600;
    color: var(--ink-secondary);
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
    flex-shrink: 0;
  }

  .close-btn:hover:not(:disabled) {
    background: var(--surface-hover);
    color: var(--ink-primary);
  }

  .modal-body {
    display: flex;
    flex-direction: column;
    gap: 12px;
    min-height: 0;
    overflow-y: auto;
  }

  .tree-summary {
    flex-shrink: 0;
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-md);
    padding: 10px 12px;
  }

  .preview-list {
    margin: 0;
    padding: 0;
    list-style: none;
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .preview-item {
    display: flex;
    align-items: center;
    gap: 7px;
    min-width: 0;
    padding-left: calc(var(--depth, 0) * 14px);
    font-size: 12.5px;
    color: var(--ink-secondary);
  }

  .preview-item.root {
    font-size: 13px;
    font-weight: 600;
    color: var(--ink-primary);
  }

  /* Same marks as an exited session in the tree sidebar. */
  .ghost-dot {
    width: 7px;
    height: 7px;
    border-radius: 50%;
    border: 1.4px dashed var(--ink-muted);
    flex-shrink: 0;
  }

  .profile-badge {
    font-size: 10px;
    font-weight: 600;
    line-height: 1.25;
    padding: 1px 5px;
    border-radius: 4px;
    background: color-mix(in srgb, var(--badge-color) 16%, transparent);
    color: var(--badge-color);
    border: 1px dashed color-mix(in srgb, var(--badge-color) 32%, transparent);
    flex-shrink: 0;
  }

  .preview-title {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .summary-count {
    margin-top: 8px;
    padding-top: 7px;
    border-top: 1px solid var(--border-hairline);
    font-size: 11.5px;
    color: var(--ink-muted);
  }

  .choices {
    margin: 0;
    display: grid;
    grid-template-columns: auto 1fr;
    gap: 5px 10px;
    font-size: 12.5px;
    line-height: 1.55;
  }

  .choices dt {
    font-weight: 600;
    color: var(--ink-primary);
  }

  .choices dd {
    margin: 0;
    color: var(--ink-secondary);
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
    align-items: center;
    gap: 8px;
    padding-top: 12px;
    border-top: 1px solid var(--border-hairline);
  }

  .spacer {
    flex: 1;
  }

  .btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 6px;
    border: 1px solid var(--border-strong);
    background: var(--surface-chip);
    color: var(--ink-primary);
    border-radius: var(--radius-sm);
    padding: 7px 14px;
    font-size: 12.5px;
    font-weight: 500;
    white-space: nowrap;
    cursor: pointer;
  }

  .btn:disabled {
    opacity: 0.52;
    cursor: default;
  }

  .btn.primary {
    background: var(--accent);
    border-color: var(--accent);
    color: var(--accent-ink);
    font-weight: 600;
  }

  .btn.primary:hover:not(:disabled) {
    background: var(--accent-hover);
    border-color: var(--accent-hover);
  }

  .btn.danger {
    background: transparent;
    border-color: var(--signal-danger-border);
    color: var(--signal-danger);
  }

  .btn.danger:hover:not(:disabled) {
    background: var(--signal-danger-bg);
  }

  .btn.link-btn {
    border-color: transparent;
    background: transparent;
    color: var(--ink-secondary);
    padding-left: 4px;
    padding-right: 4px;
  }

  .btn.link-btn:hover:not(:disabled) {
    color: var(--ink-primary);
    text-decoration: underline;
  }

  @media (max-width: 420px) {
    .modal-card {
      padding: 18px 16px;
    }

    .modal-footer {
      flex-wrap: wrap;
    }

    .spacer {
      display: none;
    }

    .btn.danger,
    .btn.primary {
      flex: 1;
    }

    .btn.link-btn {
      order: 1;
      flex-basis: 100%;
    }
  }
</style>
