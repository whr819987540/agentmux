<script lang="ts">
  import Icon from './Icon.svelte';
  import { appStore } from '../stores/app.svelte';
  import type { TreeNode } from '../types';

  let { node }: { node: TreeNode } = $props();

  const parentNode = $derived.by(() => {
    const crumbs = appStore.breadcrumbs;
    if (crumbs.length >= 2) {
      return crumbs[crumbs.length - 2];
    }
    return null;
  });

  function formatTime(iso?: string): string {
    if (!iso) return '—';
    try {
      return new Date(iso).toLocaleString();
    } catch {
      return iso;
    }
  }

  function handleRevive(): void {
    appStore.openReviveModal(node);
  }
</script>

<div class="ghost-wrap">
  <div class="ghost-sheet">
    <div class="ghost-top">
      <span class="ghost-tag">历史骨架节点</span>
      <span
        class="profile-pill"
        style="--badge-color: {node.profile_color || '#748094'}"
        title={node.agent_type === 'agy'
          ? node.profile_detected
            ? '已根据本地 conversations/<cid>.db 自动识别账号'
            : '未在本地检测到会话文件，复活时可手动选择账号'
          : undefined}
      >
        {node.profile_id || node.agent_type}
      </span>
      {#if node.project}
        <span class="project-pill">{node.project}</span>
      {/if}
    </div>

    <h2 class="ghost-title">{node.title || node.av_session_id || node.node_key}</h2>

    <div class="meta-table">
      <div class="meta-row">
        <span class="meta-label">AgentsView 会话 ID</span>
        <code class="meta-value">{node.av_session_id || '—'}</code>
      </div>
      <div class="meta-row">
        <span class="meta-label">工作目录</span>
        <code class="meta-value">{node.cwd || '—'}</code>
      </div>
      <div class="meta-row">
        <span class="meta-label">时间范围</span>
        <span class="meta-value">{formatTime(node.started_at)} — {formatTime(node.ended_at)}</span>
      </div>
      <div class="meta-row">
        <span class="meta-label">记录规模</span>
        <span class="meta-value">
          {node.message_count ?? 0} 条消息，前驱为
          {parentNode ? parentNode.title || parentNode.node_key : '无（根节点）'}
        </span>
      </div>
    </div>

    {#if node.children?.length}
      <div class="children-section">
        <span class="section-label">下属子分支 ({node.children.length})</span>
        <div class="child-chips">
          {#each node.children as child (child.node_key)}
            <button
              type="button"
              class="child-chip"
              onclick={() => void appStore.selectNode(child)}
            >
              <span class="chip-dot kind-{child.kind}"></span>
              <span>{child.title || child.tmux_session_name || child.node_key}</span>
            </button>
          {/each}
        </div>
      </div>
    {/if}

    <div class="ghost-actions">
      <button
        type="button"
        class="btn primary"
        onclick={() => appStore.openDeriveModal(node)}
      >
        <Icon name="git-branch" size={14} />
        <span>从此分叉子会话</span>
      </button>

      <button
        type="button"
        class="btn revive"
        disabled={!node.raw_cid}
        onclick={handleRevive}
      >
        <Icon name="zap" size={14} />
        <span>一键复活终端</span>
      </button>

      <button
        type="button"
        class="btn"
        disabled={!node.av_session_id}
        onclick={() => appStore.openInAgentsView(node)}
      >
        <Icon name="external-link" size={14} />
        <span>在 AgentsView 中查看</span>
      </button>
    </div>
  </div>
</div>

<style>
  .ghost-wrap {
    flex: 1;
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 32px 24px;
    background: var(--surface-canvas);
    overflow-y: auto;
  }

  .ghost-sheet {
    width: 100%;
    max-width: 640px;
    background: var(--surface-panel);
    border: 1px solid var(--border-strong);
    border-left: 3px solid var(--ink-muted);
    border-radius: var(--radius-lg);
    padding: 26px 28px;
    display: flex;
    flex-direction: column;
    gap: 18px;
  }

  .ghost-top {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }

  .ghost-tag {
    font-size: 11.5px;
    font-weight: 500;
    color: var(--ink-muted);
    background: var(--surface-inset);
    border: 1px dashed var(--border-strong);
    border-radius: 5px;
    padding: 2px 8px;
  }

  .profile-pill {
    font-size: 11px;
    font-weight: 600;
    padding: 2px 8px;
    border-radius: 5px;
    color: var(--badge-color);
    background: color-mix(in srgb, var(--badge-color) 16%, transparent);
  }

  .project-pill {
    font-size: 11px;
    color: var(--ink-secondary);
    background: var(--surface-chip);
    padding: 2px 8px;
    border-radius: 5px;
  }

  .ghost-title {
    margin: 0;
    font-size: 19px;
    font-weight: 600;
    letter-spacing: -0.02em;
    color: var(--ink-primary);
    line-height: 1.35;
  }

  .meta-table {
    display: flex;
    flex-direction: column;
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-md);
    background: var(--surface-inset);
    overflow: hidden;
  }

  .meta-row {
    display: grid;
    grid-template-columns: 140px 1fr;
    gap: 12px;
    padding: 9px 14px;
    border-bottom: 1px solid var(--border-hairline);
    align-items: baseline;
  }

  .meta-row:last-child {
    border-bottom: none;
  }

  .meta-label {
    font-size: 12px;
    color: var(--ink-muted);
  }

  .meta-value {
    font-size: 12.5px;
    color: var(--ink-primary);
    word-break: break-all;
  }

  .children-section {
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .section-label {
    font-size: 12px;
    font-weight: 500;
    color: var(--ink-secondary);
  }

  .child-chips {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }

  .child-chip {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    color: var(--ink-primary);
    border-radius: var(--radius-sm);
    padding: 5px 10px;
    font-size: 12px;
    cursor: pointer;
    transition: border-color 0.12s ease;
  }

  .child-chip:hover {
    border-color: var(--accent);
  }

  .chip-dot {
    width: 6px;
    height: 6px;
    border-radius: 50%;
    flex-shrink: 0;
  }

  .chip-dot.kind-live {
    background: var(--signal-done);
  }

  .chip-dot.kind-ghost {
    border: 1px dashed var(--ink-muted);
  }

  .ghost-actions {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    padding-top: 4px;
  }

  .btn {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    border: 1px solid var(--border-strong);
    background: var(--surface-chip);
    color: var(--ink-primary);
    border-radius: var(--radius-md);
    padding: 8px 14px;
    font-size: 13px;
    font-weight: 500;
    cursor: pointer;
  }

  .btn.primary {
    background: var(--accent);
    border-color: var(--accent);
    color: var(--accent-ink);
    font-weight: 600;
  }

  .btn.revive {
    background: var(--signal-done-bg);
    border-color: var(--signal-done-border);
    color: var(--signal-done);
    font-weight: 600;
  }

  .btn:disabled {
    opacity: 0.48;
    cursor: default;
  }

  @media (max-width: 600px) {
    .meta-row {
      grid-template-columns: 1fr;
      gap: 3px;
    }
  }
</style>
