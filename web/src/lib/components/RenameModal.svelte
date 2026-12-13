<script lang="ts">
  import Icon from './Icon.svelte';
  import { appStore } from '../stores/app.svelte';
  import { isModalEscapeKey } from '../utils/modalKeys';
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

<svelte:window
  onkeydown={(e) => {
    if (appStore.authLocked) return;
    if (isModalEscapeKey(e)) appStore.renameTargetNode = null;
  }}
/>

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
          aria-label="关闭"
          onclick={() => (appStore.renameTargetNode = null)}
        >
          <Icon name="x" size={16} />
        </button>
      </div>

      <div class="field">
        <label for="rename-input">新名称</label>
        <input id="rename-input" bind:this={inputEl} bind:value={newName} />
      </div>

      <label class="checkbox-row">
        <input type="checkbox" bind:checked={fullName} />
        <span>完整替换会话名（不自动追加项目前缀）</span>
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
          {submitting ? '保存中...' : '保存名称'}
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
    max-width: 400px;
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

  .checkbox-row {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 12.5px;
    color: var(--ink-primary);
    cursor: pointer;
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
