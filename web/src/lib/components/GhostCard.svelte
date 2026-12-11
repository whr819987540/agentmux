<script lang="ts">
  import { appStore } from '../stores/app.svelte';
  import type { TreeNode } from '../types';

  let { node }: { node: TreeNode } = $props();

  let reviving = $state(false);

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

  async function handleRevive(): Promise<void> {
    reviving = true;
    try {
      await appStore.reviveGhostNode(node);
    } finally {
      reviving = false;
    }
  }
</script>

<div class="ghost-wrap">
  <div class="ghost-card">
    <div class="ghost-header">
      <span class="ghost-pill">历史骨架节点 (Ghost)</span>
      <span class="profile-pill" style="--badge-color: {node.profile_color || '#64748B'}">
        {node.profile_id || node.agent_type}
      </span>
      {#if node.project}
        <span class="project-pill">{node.project}</span>
      {/if}
    </div>

    <h2 class="ghost-title">{node.title || node.av_session_id || node.node_key}</h2>

    <div class="meta-grid">
      <div class="meta-item">
        <span class="meta-label">AgentsView 会话 ID</span>
        <code class="meta-value">{node.av_session_id || '—'}</code>
      </div>
      <div class="meta-item">
        <span class="meta-label">工作目录</span>
        <code class="meta-value">{node.cwd || '—'}</code>
      </div>
      <div class="meta-item">
        <span class="meta-label">开始时间</span>
        <span class="meta-value">{formatTime(node.started_at)}</span>
      </div>
      <div class="meta-item">
        <span class="meta-label">结束时间</span>
        <span class="meta-value">{formatTime(node.ended_at)}</span>
      </div>
      <div class="meta-item">
        <span class="meta-label">消息数量</span>
        <span class="meta-value">{node.message_count ?? 0} 条</span>
      </div>
      <div class="meta-item">
        <span class="meta-label">树关系概览</span>
        <span class="meta-value">
          前驱: {parentNode ? parentNode.title || parentNode.node_key : '无 (根节点)'} · 后继子节点: {node.children?.length ?? 0} 个
        </span>
      </div>
    </div>

    {#if node.children?.length}
      <div class="children-summary">
        <span class="meta-label">活跃子分支</span>
        <div class="child-chips">
          {#each node.children as child (child.node_key)}
            <button
              type="button"
              class="child-chip"
              onclick={() => void appStore.selectNode(child)}
            >
              {child.kind === 'live' ? '●' : '○'} {child.title || child.tmux_session_name || child.node_key}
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
        + 从此节点分叉新子会话
      </button>

      <button
        type="button"
        class="btn revive"
        disabled={reviving || !node.raw_cid}
        onclick={handleRevive}
      >
        {reviving ? '正在复活...' : '一键复活终端'}
      </button>

      <button
        type="button"
        class="btn"
        disabled={!node.av_session_id}
        onclick={() => appStore.openInAgentsView(node)}
      >
        在 AgentsView 中打开完整记录 ↗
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
    padding: 28px;
    background: var(--bg-app);
    overflow-y: auto;
  }

  .ghost-card {
    width: 100%;
    max-width: 680px;
    background: var(--bg-panel);
    border: 1px dashed var(--border-color);
    border-radius: 14px;
    padding: 28px;
    display: flex;
    flex-direction: column;
    gap: 18px;
    box-shadow: 0 12px 32px rgba(0, 0, 0, 0.2);
  }

  .ghost-header {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }

  .ghost-pill {
    font-size: 11px;
    font-weight: 600;
    color: var(--text-muted);
    background: var(--bg-chip);
    border: 1px dashed var(--border-color);
    border-radius: 999px;
    padding: 2px 10px;
  }

  .profile-pill {
    font-size: 11px;
    font-weight: 700;
    padding: 2px 8px;
    border-radius: 5px;
    color: var(--badge-color);
    background: color-mix(in srgb, var(--badge-color) 16%, transparent);
  }

  .project-pill {
    font-size: 11px;
    color: var(--text-secondary);
    background: var(--bg-chip);
    padding: 2px 8px;
    border-radius: 5px;
  }

  .ghost-title {
    margin: 0;
    font-size: 20px;
    font-weight: 600;
    color: var(--text-primary);
    line-height: 1.35;
  }

  .meta-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(240px, 1fr));
    gap: 12px;
    background: var(--bg-sidebar);
    border: 1px solid var(--border-color);
    border-radius: 10px;
    padding: 14px;
  }

  .meta-item {
    display: flex;
    flex-direction: column;
    gap: 3px;
  }

  .meta-label {
    font-size: 11px;
    color: var(--text-muted);
    font-weight: 600;
  }

  .meta-value {
    font-size: 12.5px;
    color: var(--text-primary);
    word-break: break-all;
  }

  .children-summary {
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .child-chips {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }

  .child-chip {
    border: 1px solid var(--border-color);
    background: var(--bg-chip);
    color: var(--text-primary);
    border-radius: 6px;
    padding: 4px 10px;
    font-size: 12px;
    cursor: pointer;
  }

  .child-chip:hover {
    border-color: var(--accent);
  }

  .ghost-actions {
    display: flex;
    flex-wrap: wrap;
    gap: 10px;
    padding-top: 6px;
  }

  .btn {
    border: 1px solid var(--border-color);
    background: var(--bg-chip);
    color: var(--text-primary);
    border-radius: 8px;
    padding: 9px 14px;
    font-size: 13px;
    font-weight: 600;
    cursor: pointer;
  }

  .btn.primary {
    background: var(--accent);
    border-color: var(--accent);
    color: #fff;
  }

  .btn.revive {
    background: #0f766e;
    border-color: #0f766e;
    color: #fff;
  }

  .btn:disabled {
    opacity: 0.5;
    cursor: default;
  }
</style>
