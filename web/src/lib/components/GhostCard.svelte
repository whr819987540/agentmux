<script lang="ts">
  import Icon from './Icon.svelte';
  import SessionTranscript from './SessionTranscript.svelte';
  import { appStore } from '../stores/app.svelte';
  import type { TreeNode } from '../types';
  import { formatTranscriptTime } from '../utils/transcriptView';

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
  <section class="ghost-head">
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

    <p class="ghost-summary">
      {#if node.started_at || node.ended_at}
        <span>{formatTranscriptTime(node.started_at) || '—'} — {formatTranscriptTime(node.ended_at) || '—'}</span>
      {/if}
      <span>{node.message_count ?? 0} 条消息</span>
      <span>终端已关闭</span>
    </p>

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

    <details class="ghost-more">
      <summary>
        会话详情{#if node.children?.length}<span class="more-hint"> · {node.children.length} 个子分支</span>{/if}
      </summary>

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
    </details>
  </section>

  {#if node.av_session_id}
    <SessionTranscript
      avSessionId={node.av_session_id}
      agentType={node.agent_type}
      profileId={node.profile_id}
    />
  {:else}
    <div class="no-transcript">这个节点没有 AgentsView 会话 ID，无法显示会话记录。</div>
  {/if}
</div>

<style>
  .ghost-wrap {
    flex: 1;
    min-height: 0;
    display: flex;
    flex-direction: column;
    background: var(--surface-canvas);
  }

  .ghost-head {
    flex-shrink: 0;
    display: flex;
    flex-direction: column;
    gap: 10px;
    padding: 16px 24px 12px;
    background: var(--surface-panel);
    border-bottom: 1px solid var(--border-strong);
    border-left: 3px solid var(--ink-muted);
    max-height: 55%;
    overflow-y: auto;
  }

  .ghost-summary {
    margin: 0;
    display: flex;
    flex-wrap: wrap;
    gap: 4px 14px;
    font-size: 12px;
    color: var(--ink-muted);
  }

  .ghost-more summary {
    cursor: pointer;
    font-size: 12px;
    color: var(--ink-secondary);
    user-select: none;
  }

  .ghost-more[open] summary {
    margin-bottom: 10px;
  }

  .ghost-more[open] {
    display: flex;
    flex-direction: column;
    gap: 12px;
  }

  .more-hint {
    color: var(--ink-muted);
  }

  .no-transcript {
    padding: 28px 20px;
    text-align: center;
    font-size: 13px;
    color: var(--ink-muted);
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
    font-size: 17px;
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
  }

  .btn {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    border: 1px solid var(--border-strong);
    background: var(--surface-chip);
    color: var(--ink-primary);
    border-radius: var(--radius-md);
    padding: 6px 12px;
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
    .ghost-head {
      padding: 12px 12px 10px;
    }

    .meta-row {
      grid-template-columns: 1fr;
      gap: 3px;
    }
  }
</style>
