<script lang="ts">
  import { onMount, untrack } from 'svelte';
  import Icon from './Icon.svelte';
  import { WORKSPACE_COLORS, appStore, type FolderModalState } from '../stores/app.svelte';
  import { modalShell } from '../utils/modalShell';
  import { relationNodeName } from '../utils/relationDrop';

  let { state: modal }: { state: FolderModalState } = $props();

  let name = $state(untrack(() => (modal.mode === 'edit' ? (modal.folder?.name ?? '') : '')));
  let color = $state(untrack(() => (modal.mode === 'edit' ? (modal.folder?.color ?? '') : '')));
  let saving = $state(false);
  let errorText = $state('');
  let nameInputEl = $state<HTMLInputElement | null>(null);

  const isEdit = $derived(modal.mode === 'edit');

  const locationHint = $derived.by(() => {
    if (isEdit) {
      const f = modal.folder;
      if (!f) return '';
      const scopeKey = appStore.folderIndex.scopeKeyByFolderId.get(f.id) ?? '';
      const host = scopeKey ? appStore.folderIndex.scopeNodeByKey.get(scopeKey) : null;
      const parent = f.parent_folder_id ? appStore.folderIndex.folderById.get(f.parent_folder_id) : null;
      const base = host ? `会话「${relationNodeName(host)}」内` : '根级（会话树之间）';
      return parent ? `${base} / 「${parent.name}」` : base;
    }
    const base = modal.scopeNode
      ? `会话「${relationNodeName(modal.scopeNode)}」内`
      : '根级（会话树之间）';
    const parent = modal.parentFolderId
      ? appStore.folderIndex.folderById.get(modal.parentFolderId)
      : null;
    return parent ? `${base} / 「${parent.name}」` : base;
  });

  function close(): void {
    if (saving) return;
    appStore.closeFolderModal();
  }

  async function submit(e: Event): Promise<void> {
    e.preventDefault();
    if (saving) return;
    const trimmed = name.trim();
    if (!trimmed) {
      errorText = '请输入文件夹名称';
      nameInputEl?.focus();
      return;
    }
    saving = true;
    errorText = '';
    try {
      if (isEdit && modal.folder) {
        await appStore.submitUpdateFolder(modal.folder.id, { name: trimmed, color });
      } else {
        await appStore.submitCreateFolder({ name: trimmed, color });
      }
    } catch (err) {
      errorText = err instanceof Error ? err.message : '保存文件夹失败';
    } finally {
      saving = false;
    }
  }

  onMount(() => {
    nameInputEl?.focus();
    nameInputEl?.select();
  });
</script>

<div
  class="modal-backdrop"
  role="presentation"
  use:modalShell={{ onClose: close, canClose: () => !saving }}
>
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div
    class="modal-card"
    onclick={(e) => e.stopPropagation()}
    role="dialog"
    aria-modal="true"
    aria-labelledby="folder-modal-title"
    tabindex="-1"
    data-testid="folder-modal"
  >
    <form class="folder-form" onsubmit={submit}>
    <div class="modal-header">
      <h3 id="folder-modal-title">{isEdit ? '编辑文件夹' : '新建文件夹'}</h3>
      <button type="button" class="close-btn" aria-label="关闭" disabled={saving} onclick={close}>
        <Icon name="x" size={16} />
      </button>
    </div>

    {#if locationHint}
      <div class="location-pill" title={locationHint}>
        <Icon name="folder" size={12} />
        <span>位置：{locationHint}</span>
      </div>
    {/if}

    {#if !isEdit && modal.assignNode}
      <div class="assign-hint">
        创建后将自动把 <strong>{relationNodeName(modal.assignNode)}</strong> 移入此文件夹。
      </div>
    {/if}

    <label class="field">
      <span class="field-label">文件夹名称</span>
      <input
        bind:this={nameInputEl}
        type="text"
        class="text-input"
        placeholder="例如：前端重构、线上排查、实验分支"
        maxlength="120"
        autocomplete="off"
        data-testid="folder-name-input"
        bind:value={name}
        disabled={saving}
      />
    </label>

    <div class="field">
      <span class="field-label">图标颜色（可选）</span>
      <div class="color-row" role="radiogroup" aria-label="文件夹图标颜色">
        <button
          type="button"
          class="color-swatch default-swatch"
          class:selected={color === ''}
          role="radio"
          aria-checked={color === ''}
          title="默认颜色"
          disabled={saving}
          onclick={() => (color = '')}
        >
          <span>默认</span>
        </button>
        {#each WORKSPACE_COLORS as c (c)}
          <button
            type="button"
            class="color-swatch"
            class:selected={color.toLowerCase() === c.toLowerCase()}
            style="--swatch: {c}"
            role="radio"
            aria-checked={color.toLowerCase() === c.toLowerCase()}
            aria-label="颜色 {c}"
            disabled={saving}
            onclick={() => (color = c)}
          ></button>
        {/each}
      </div>
    </div>

    {#if errorText}
      <div class="error-box" role="alert">{errorText}</div>
    {/if}

    <div class="modal-footer">
      <button type="button" class="btn" disabled={saving} onclick={close}>取消</button>
      <button type="submit" class="btn primary" disabled={saving} data-testid="folder-submit-btn">
        {saving ? '保存中…' : isEdit ? '保存' : '创建'}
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
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 16px;
  }

  .modal-card {
    width: 100%;
    max-width: 420px;
    background: var(--surface-panel);
    border-radius: var(--radius-lg);
    padding: 20px 22px;
    box-shadow: var(--shadow-modal);
  }

  .folder-form {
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

  .location-pill {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 12px;
    color: var(--ink-secondary);
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-sm);
    padding: 6px 9px;
    min-width: 0;
  }

  .location-pill span {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .assign-hint {
    font-size: 12px;
    color: var(--ink-secondary);
    line-height: 1.45;
  }

  .field {
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .field-label {
    font-size: 12px;
    font-weight: 500;
    color: var(--ink-secondary);
  }

  .text-input {
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    color: var(--ink-primary);
    border-radius: var(--radius-sm);
    padding: 8px 10px;
    font-size: 13px;
    font-family: inherit;
    outline: none;
  }

  .text-input:focus {
    border-color: var(--accent);
    box-shadow: 0 0 0 2px var(--accent-soft);
  }

  .color-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 7px;
  }

  .color-swatch {
    width: 22px;
    height: 22px;
    border-radius: 999px;
    border: 2px solid transparent;
    background: var(--swatch, var(--surface-chip));
    cursor: pointer;
    padding: 0;
    transition: transform 0.12s ease, border-color 0.12s ease;
  }

  .color-swatch:hover {
    transform: scale(1.08);
  }

  .color-swatch.selected {
    border-color: var(--ink-primary);
    box-shadow: 0 0 0 2px var(--surface-panel);
  }

  .default-swatch {
    width: auto;
    padding: 0 8px;
    font-size: 11px;
    color: var(--ink-secondary);
    border: 1px solid var(--border-strong);
    background: var(--surface-chip);
  }

  .default-swatch.selected {
    border-color: var(--accent);
    color: var(--accent);
    background: var(--accent-soft);
    box-shadow: none;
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
