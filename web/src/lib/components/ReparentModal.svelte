<script lang="ts">
  import { appStore, flattenTree } from '../stores/app.svelte';
  import type { TreeNode } from '../types';

  let { childNode }: { childNode: TreeNode } = $props();

  let selectedParentAvId = $state('');
  let customParentAvId = $state('');
  let submitting = $state(false);
  let errorText = $state('');

  const candidateParents = $derived.by(() =>
    flattenTree(appStore.tree.roots).filter(
      (n) => Boolean(n.av_session_id) && n.node_key !== childNode.node_key,
    ),
  );

  async function handleSubmit(e: Event): Promise<void> {
    e.preventDefault();
    const targetId = (customParentAvId.trim() || selectedParentAvId).trim();
    if (!targetId) {
      errorText = '请选择或输入目标父节点 AgentsView 会话 ID';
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
</script>

<div
  class="modal-backdrop"
  onclick={() => (appStore.reparentTargetNode = null)}
  role="presentation"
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
        onclick={() => (appStore.reparentTargetNode = null)}
      >
        ✕
      </button>
    </div>

    <div class="target-info">
      子节点: <strong>{childNode.title || childNode.tmux_session_name || childNode.node_key}</strong>
    </div>

    <div class="field">
      <label for="reparent-select">从当前树中选择父节点</label>
      <select id="reparent-select" bind:value={selectedParentAvId}>
        <option value="">-- 请选择 --</option>
        {#each candidateParents as cand (cand.node_key)}
          <option value={cand.av_session_id}>
            [{cand.kind === 'live' ? '活跃' : '骨架'}] {cand.title || cand.av_session_id} ({cand.av_session_id})
          </option>
        {/each}
      </select>
    </div>

    <div class="field">
      <label for="reparent-custom">或手动输入父节点 AV Session ID (例如 antigravity-cli:...)</label>
      <input
        id="reparent-custom"
        bind:value={customParentAvId}
        placeholder="antigravity-cli:<uuid>"
      />
    </div>

    {#if errorText}
      <div class="error-box" role="alert">{errorText}</div>
    {/if}

    <div class="modal-footer">
      <button
        type="button"
        class="btn"
        onclick={() => (appStore.reparentTargetNode = null)}
      >
        取消
      </button>
      <button type="submit" class="btn primary" disabled={submitting}>
        {submitting ? '保存中...' : '确认关联'}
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
    background: rgba(9, 13, 20, 0.72);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 16px;
  }

  .modal-card {
    width: 100%;
    max-width: 460px;
    background: var(--bg-panel);
    border: 1px solid var(--border-color);
    border-radius: 12px;
    padding: 20px;
  }

  .modal-form {
    display: flex;
    flex-direction: column;
    gap: 12px;
  }

  .modal-header {
    display: flex;
    justify-content: space-between;
    align-items: center;
  }

  .modal-header h3 {
    margin: 0;
    font-size: 15px;
    color: var(--text-primary);
  }

  .close-btn {
    border: none;
    background: transparent;
    color: var(--text-muted);
    cursor: pointer;
  }

  .target-info {
    font-size: 12.5px;
    color: var(--text-secondary);
    background: var(--bg-sidebar);
    border: 1px solid var(--border-color);
    padding: 8px 10px;
    border-radius: 7px;
  }

  .field {
    display: flex;
    flex-direction: column;
    gap: 5px;
  }

  .field label {
    font-size: 12px;
    font-weight: 600;
    color: var(--text-secondary);
  }

  .field input,
  .field select {
    padding: 8px 10px;
    border-radius: 7px;
    border: 1px solid var(--border-color);
    background: var(--bg-input);
    color: var(--text-primary);
    font-size: 13px;
  }

  .error-box {
    font-size: 12px;
    color: #ff7b72;
    background: rgba(248, 81, 73, 0.12);
    border: 1px solid rgba(248, 81, 73, 0.35);
    border-radius: 6px;
    padding: 8px 10px;
  }

  .modal-footer {
    display: flex;
    justify-content: flex-end;
    gap: 8px;
  }

  .btn {
    border: 1px solid var(--border-color);
    background: var(--bg-chip);
    color: var(--text-primary);
    border-radius: 7px;
    padding: 7px 14px;
    font-size: 13px;
    cursor: pointer;
  }

  .btn.primary {
    background: var(--accent);
    border-color: var(--accent);
    color: #fff;
    font-weight: 600;
  }
</style>
