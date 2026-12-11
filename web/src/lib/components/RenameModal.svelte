<script lang="ts">
  import { appStore } from '../stores/app.svelte';
  import type { TreeNode } from '../types';

  let { node }: { node: TreeNode } = $props();

  let newName = $state('');
  let fullName = $state(false);
  let submitting = $state(false);
  let errorText = $state('');
  let inputEl: HTMLInputElement | undefined = $state();

  $effect(() => {
    newName = node.tmux_session_name || node.title || '';
    fullName = false;
    errorText = '';
    inputEl?.focus();
  });

  async function handleSubmit(e: Event): Promise<void> {
    e.preventDefault();
    if (!newName.trim()) {
      errorText = '名称不能为空';
      return;
    }
    submitting = true;
    errorText = '';
    try {
      await appStore.renameNode(node, newName.trim(), fullName);
    } catch (err) {
      errorText = err instanceof Error ? err.message : '重命名失败';
    } finally {
      submitting = false;
    }
  }
</script>

<div
  class="modal-backdrop"
  onclick={() => (appStore.renameTargetNode = null)}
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
      <h3>重命名 tmux 会话</h3>
      <button
        type="button"
        class="close-btn"
        onclick={() => (appStore.renameTargetNode = null)}
      >
        ✕
      </button>
    </div>

    <div class="field">
      <label for="rename-input">新名称</label>
      <input id="rename-input" bind:this={inputEl} bind:value={newName} />
    </div>

    <label class="checkbox-row">
      <input type="checkbox" bind:checked={fullName} />
      <span>完整替换会话名 (不自动追加项目前缀)</span>
    </label>

    {#if errorText}
      <div class="error-box" role="alert">{errorText}</div>
    {/if}

    <div class="modal-footer">
      <button
        type="button"
        class="btn"
        onclick={() => (appStore.renameTargetNode = null)}
      >
        取消
      </button>
      <button type="submit" class="btn primary" disabled={submitting}>
        {submitting ? '保存中...' : '确定'}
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
    max-width: 400px;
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

  .field input {
    padding: 8px 10px;
    border-radius: 7px;
    border: 1px solid var(--border-color);
    background: var(--bg-input);
    color: var(--text-primary);
    font-size: 13px;
  }

  .checkbox-row {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 12.5px;
    color: var(--text-primary);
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
