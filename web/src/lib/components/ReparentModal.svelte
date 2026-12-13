<script lang="ts">
  import Icon from './Icon.svelte';
  import { appStore } from '../stores/app.svelte';
  import type { TreeNode } from '../types';
  import {
    collectExcludedReparentSets,
    filterReparentCandidates,
  } from '../utils/modalsTreeHelpers';

  let { childNode }: { childNode: TreeNode } = $props();

  let selectedParentAvId = $state('');
  let customParentAvId = $state('');
  let submitting = $state(false);
  let errorText = $state('');

  const excludedSets = $derived.by(() =>
    collectExcludedReparentSets(appStore.tree.roots, childNode),
  );

  const candidateParents = $derived.by(() =>
    filterReparentCandidates(appStore.tree.roots, childNode),
  );

  async function handleSubmit(e: Event): Promise<void> {
    e.preventDefault();
    const targetId = (customParentAvId.trim() || selectedParentAvId).trim();
    if (!targetId) {
      errorText = '请选择或输入目标父节点 AgentsView 会话 ID';
      return;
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
</script>

<svelte:window
  onkeydown={(e) => {
    if (appStore.authLocked) return;
    if (e.key === 'Escape') appStore.reparentTargetNode = null;
  }}
/>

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
          aria-label="关闭"
          onclick={() => (appStore.reparentTargetNode = null)}
        >
          <Icon name="x" size={16} />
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
        <label for="reparent-custom">或手动输入父节点 AV Session ID</label>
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
    backdrop-filter: blur(8px);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 16px;
  }

  .modal-card {
    width: 100%;
    max-width: 460px;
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

  .field input,
  .field select {
    padding: 8px 10px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    color: var(--ink-primary);
    font-size: 13px;
  }

  .field input:focus,
  .field select:focus {
    outline: none;
    border-color: var(--accent);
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
