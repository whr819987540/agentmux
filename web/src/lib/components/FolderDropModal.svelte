<script lang="ts">
  import { onMount } from 'svelte';
  import Icon from './Icon.svelte';
  import { appStore, type FolderDropConfirmState } from '../stores/app.svelte';
  import { modalShell } from '../utils/modalShell';
  import { relationNodeName } from '../utils/relationDrop';

  let { pending }: { pending: FolderDropConfirmState } = $props();

  let submitting = $state(false);
  let errorText = $state('');
  let confirmBtnEl = $state<HTMLButtonElement | null>(null);

  const sourceName = $derived(relationNodeName(pending.source));
  const folderName = $derived(pending.targetFolder.name);

  function close(): void {
    if (submitting) return;
    appStore.closeFolderDropConfirm();
  }

  async function confirm(): Promise<void> {
    if (submitting) return;
    submitting = true;
    errorText = '';
    try {
      await appStore.confirmFolderDrop();
    } catch (err) {
      errorText = err instanceof Error ? err.message : '跨层级移入文件夹失败';
    } finally {
      submitting = false;
    }
  }

  onMount(() => {
    confirmBtnEl?.focus();
  });
</script>

<div
  class="modal-backdrop"
  role="presentation"
  use:modalShell={{ onClose: close, canClose: () => !submitting }}
>
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div
    class="modal-card"
    onclick={(e) => e.stopPropagation()}
    role="dialog"
    aria-modal="true"
    aria-labelledby="folder-drop-title"
    tabindex="-1"
    data-testid="folder-drop-modal"
  >
    <div class="modal-header">
      <h3 id="folder-drop-title">跨层级移入文件夹？</h3>
      <button type="button" class="close-btn" aria-label="关闭" disabled={submitting} onclick={close}>
        <Icon name="x" size={16} />
      </button>
    </div>

    <div class="pair">
      <div class="pair-node">
        <span class="pair-label">拖动会话</span>
        <strong class="pair-name" title={sourceName}>{sourceName}</strong>
      </div>
      <span class="pair-arrow"><Icon name="arrow-right" size={14} /></span>
      <div class="pair-node">
        <span class="pair-label">目标文件夹</span>
        <strong class="pair-name" title={folderName}>
          <Icon name="folder" size={12} />
          {folderName}
        </strong>
      </div>
    </div>

    <p class="desc">{pending.description}</p>

    <p class="sub-hint">
      此操作会同步更新 AgentsView 中的会话父子关系，不会中断运行中的终端。
    </p>

    {#if errorText}
      <div class="error-box" role="alert">{errorText}</div>
    {/if}

    <div class="modal-footer">
      <button type="button" class="btn" disabled={submitting} onclick={close}>取消</button>
      <button
        bind:this={confirmBtnEl}
        type="button"
        class="btn primary"
        disabled={submitting}
        data-testid="folder-drop-confirm-btn"
        onclick={() => void confirm()}
      >
        {submitting ? '正在调整…' : '确认调整并移入'}
      </button>
    </div>
  </div>
</div>

<style>
  .modal-backdrop {
    position: fixed;
    inset: 0;
    z-index: 210;
    background: var(--backdrop);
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
    padding: 20px 22px;
    box-shadow: var(--shadow-modal);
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

  .pair {
    display: flex;
    align-items: center;
    gap: 10px;
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-md);
    padding: 9px 11px;
  }

  .pair-node {
    display: flex;
    flex-direction: column;
    gap: 2px;
    min-width: 0;
    flex: 1;
  }

  .pair-label {
    font-size: 11px;
    color: var(--ink-muted);
  }

  .pair-name {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    font-size: 12.5px;
    color: var(--ink-primary);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .pair-arrow {
    flex: none;
    color: var(--ink-muted);
    display: inline-flex;
  }

  .desc {
    margin: 0;
    font-size: 13px;
    color: var(--ink-primary);
    line-height: 1.5;
  }

  .sub-hint {
    margin: 0;
    font-size: 12px;
    color: var(--ink-muted);
    line-height: 1.45;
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
    border-color: var(--accent);
    background: var(--accent);
    color: #fff;
  }

  .btn.primary:hover:not(:disabled) {
    background: var(--accent-hover);
  }

  .btn:disabled {
    opacity: 0.6;
    cursor: not-allowed;
  }
</style>
