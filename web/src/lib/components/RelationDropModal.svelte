<script lang="ts">
  import { onMount } from 'svelte';
  import Icon from './Icon.svelte';
  import { appStore } from '../stores/app.svelte';
  import type { TreeNode } from '../types';
  import { canReparentNode } from '../utils/modalsTreeHelpers';
  import { modalShell } from '../utils/modalShell';
  import {
    computeRelationDropOptions,
    relationNodeName,
    type RelationDropOption,
  } from '../utils/relationDrop';

  let { source, target }: { source: TreeNode; target: TreeNode } = $props();

  let submittingId = $state('');
  let errorText = $state('');
  let cardEl = $state<HTMLDivElement | null>(null);

  const options = $derived(computeRelationDropOptions(appStore.tree.roots, source, target));
  const sourceName = $derived(relationNodeName(source));
  const targetName = $derived(relationNodeName(target));

  function close(): void {
    if (submittingId) return;
    appStore.closeRelationDrop();
  }

  async function choose(option: RelationDropOption): Promise<void> {
    if (!option.enabled || submittingId) return;
    submittingId = option.id;
    errorText = '';
    try {
      await appStore.applyRelationDrop(option);
    } catch (err) {
      errorText = err instanceof Error ? err.message : '调整会话关系失败';
    } finally {
      submittingId = '';
    }
  }

  function openManualPicker(): void {
    appStore.closeRelationDrop();
    appStore.reparentTargetNode = source;
  }

  onMount(() => {
    cardEl?.querySelector<HTMLButtonElement>('.option-btn:not([disabled])')?.focus();
  });
</script>

<div
  class="modal-backdrop"
  role="presentation"
  use:modalShell={{ onClose: close, canClose: () => !submittingId }}
>
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div
    class="modal-card"
    bind:this={cardEl}
    onclick={(e) => e.stopPropagation()}
    role="dialog"
    aria-modal="true"
    aria-labelledby="relation-drop-title"
    tabindex="-1"
  >
    <div class="modal-header">
      <h3 id="relation-drop-title">调整会话关系</h3>
      <button
        type="button"
        class="close-btn"
        aria-label="关闭"
        disabled={Boolean(submittingId)}
        onclick={close}
      >
        <Icon name="x" size={16} />
      </button>
    </div>

    <div class="pair">
      <div class="pair-node">
        <span class="pair-label">拖动</span>
        <strong class="pair-name" title={sourceName}>{sourceName}</strong>
      </div>
      <span class="pair-arrow"><Icon name="arrow-right" size={14} /></span>
      <div class="pair-node">
        <span class="pair-label">放到</span>
        <strong class="pair-name" title={targetName}>{targetName}</strong>
      </div>
    </div>

    <div class="options" role="group" aria-label="选择关系">
      {#each options as option (option.id)}
        <button
          type="button"
          class="option-btn"
          data-option={option.id}
          disabled={!option.enabled || Boolean(submittingId)}
          title={option.enabled ? option.description : option.reason}
          onclick={() => void choose(option)}
        >
          <span class="option-icon">
            <Icon
              name={option.id === 'source_beside_target' && !option.parentAvId ? 'unlink' : 'git-branch'}
              size={14}
            />
          </span>
          <span class="option-text">
            <span class="option-title">
              {option.title}
              {#if submittingId === option.id}
                <span class="saving">保存中…</span>
              {/if}
            </span>
            <span class="option-desc" class:reason={!option.enabled}>
              {option.enabled ? option.description : option.reason}
            </span>
          </span>
        </button>
      {/each}
    </div>

    {#if errorText}
      <div class="error-box" role="alert">{errorText}</div>
    {/if}

    <div class="modal-footer">
      {#if canReparentNode(source)}
        <button type="button" class="btn link-btn" onclick={openManualPicker}>
          手动选择父节点…
        </button>
      {/if}
      <span class="spacer"></span>
      <button type="button" class="btn" disabled={Boolean(submittingId)} onclick={close}>取消</button>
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
    max-width: 480px;
    background: var(--surface-panel);
    border-radius: var(--radius-lg);
    padding: 22px;
    box-shadow: var(--shadow-modal);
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

  .options {
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .option-btn {
    display: flex;
    align-items: flex-start;
    gap: 10px;
    text-align: left;
    width: 100%;
    padding: 9px 11px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-strong);
    background: var(--surface-chip);
    color: var(--ink-primary);
    cursor: pointer;
    font: inherit;
  }

  .option-btn:hover:not([disabled]),
  .option-btn:focus-visible {
    border-color: var(--accent);
    background: var(--accent-soft);
    outline: none;
  }

  .option-btn[disabled] {
    cursor: not-allowed;
    opacity: 0.55;
  }

  .option-icon {
    flex: none;
    display: inline-flex;
    margin-top: 1px;
    color: var(--accent);
  }

  .option-text {
    display: flex;
    flex-direction: column;
    gap: 2px;
    min-width: 0;
  }

  .option-title {
    font-size: 13px;
    font-weight: 600;
  }

  .option-desc {
    font-size: 12px;
    color: var(--ink-secondary);
  }

  .option-desc.reason {
    color: var(--ink-muted);
  }

  .saving {
    margin-left: 6px;
    font-size: 11px;
    font-weight: 500;
    color: var(--ink-muted);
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
    padding-top: 6px;
    border-top: 1px solid var(--border-hairline);
  }

  .spacer {
    flex: 1;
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

  .link-btn {
    border-color: transparent;
    background: transparent;
    color: var(--accent);
    padding-left: 4px;
    padding-right: 4px;
  }

  .link-btn:hover {
    text-decoration: underline;
  }
</style>
