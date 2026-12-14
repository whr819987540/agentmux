<script lang="ts">
  import Icon from './Icon.svelte';
  import { appStore } from '../stores/app.svelte';
  import type { ProjectInfo, TreeNode } from '../types';
  import { projectForCwd } from '../utils/projectMatch';
  import { modalShell } from '../utils/modalShell';

  let { node }: { node: TreeNode } = $props();

  let project = $state('');
  let renameAutoName = $state(true);
  let submitting = $state(false);
  let errorText = $state('');
  let inputEl: HTMLInputElement | undefined = $state();
  let initializedFor = '';

  // Initialize once per target node so background tree refreshes (SSE) never
  // clobber what the user is typing.
  $effect(() => {
    if (initializedFor === node.node_key) return;
    initializedFor = node.node_key;
    project = node.project || '';
    renameAutoName = true;
    errorText = '';
    inputEl?.focus();
    inputEl?.select();
  });

  const quickProjects = $derived.by<ProjectInfo[]>(() => {
    const byName = new Map<string, ProjectInfo>();
    for (const p of appStore.configuredProjects) {
      if (p.name) byName.set(p.name, p);
    }
    return Array.from(byName.values()).sort((a, b) => a.name.localeCompare(b.name));
  });

  const cwdProject = $derived(projectForCwd(node.cwd || '', appStore.configuredProjects));

  const terminalLabel = $derived(node.tmux_session_name || node.title || node.tmux_session_id || '');

  // R3-M-10: no closing while saving (the error would vanish with the dialog).
  function close(): void {
    if (submitting) return;
    appStore.projectTargetNode = null;
  }

  async function handleSubmit(e: Event): Promise<void> {
    e.preventDefault();
    if (submitting) return;
    submitting = true;
    errorText = '';
    try {
      await appStore.changeNodeProject(node, project.trim(), renameAutoName);
    } catch (err) {
      errorText = err instanceof Error ? err.message : '修改项目失败';
    } finally {
      submitting = false;
    }
  }
</script>

<!-- R3-M-10: Esc goes through isModalEscapeKey (the bare check closed the dialog on the Esc
     that cancels an IME candidate list). -->
<div
  class="modal-backdrop"
  role="presentation"
  use:modalShell={{
    onClose: close,
    canClose: () => !submitting,
    onBackdropRefused: () => appStore.hintUnsavedModalInput(),
  }}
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
        <h3>修改所属项目</h3>
        <button
          type="button"
          class="close-btn"
          aria-label="关闭"
          disabled={submitting}
          onclick={close}
        >
          <Icon name="x" size={16} />
        </button>
      </div>

      <div class="meta">
        <div class="meta-row">
          <span class="meta-label">终端</span>
          <span class="meta-value">{terminalLabel}</span>
        </div>
        <div class="meta-row">
          <span class="meta-label">当前项目</span>
          <span class="meta-value">{node.project || '（无）'}</span>
        </div>
        {#if node.cwd}
          <div class="meta-row">
            <span class="meta-label">工作目录</span>
            <span class="meta-value mono" title={node.cwd}>{node.cwd}</span>
          </div>
        {/if}
      </div>

      <div class="field">
        <label for="project-input">项目归属 (@cc_project)</label>
        <input
          id="project-input"
          bind:this={inputEl}
          bind:value={project}
          list="agentmux-project-modal-list"
          placeholder="留空则按工作目录自动推断"
        />
        <datalist id="agentmux-project-modal-list">
          {#each appStore.allProjects as proj (proj)}
            <option value={proj}></option>
          {/each}
        </datalist>
      </div>

      {#if cwdProject && cwdProject.name !== project.trim()}
        <button
          type="button"
          class="cwd-suggest"
          title={cwdProject.expanded_path || cwdProject.path || ''}
          onclick={() => (project = cwdProject.name)}
        >
          <Icon name="folder" size={13} />
          <span>按工作目录：<strong>{cwdProject.name}</strong></span>
        </button>
      {/if}

      {#if quickProjects.length > 0}
        <div class="quick-projects" aria-label="快捷项目">
          {#each quickProjects as proj (proj.name)}
            {@const selected = project.trim() === proj.name}
            <button
              type="button"
              class="proj-chip"
              class:selected
              aria-pressed={selected}
              title="{proj.name} ({proj.path || proj.expanded_path || ''})"
              onclick={() => (project = proj.name)}
            >
              {#if proj.color}
                <span class="chip-dot" style="background: {proj.color}"></span>
              {:else}
                <span class="chip-dot discovered"></span>
              {/if}
              <span>{proj.name}</span>
            </button>
          {/each}
        </div>
      {/if}

      <label class="checkbox-row">
        <input type="checkbox" bind:checked={renameAutoName} />
        <span>若会话名是自动生成的（如 agentmux-1），同步改为新项目前缀</span>
      </label>

      {#if errorText}
        <div class="error-box" role="alert">{errorText}</div>
      {/if}

      <div class="modal-footer">
        <button
          type="button"
          class="btn"
          disabled={submitting}
          onclick={close}
        >
          取消
        </button>
        <button type="submit" class="btn primary" disabled={submitting}>
          {submitting ? '保存中...' : project.trim() ? '保存项目' : '改为自动推断'}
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
    max-width: 440px;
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

  .meta {
    display: flex;
    flex-direction: column;
    gap: 4px;
    font-size: 12px;
    padding: 8px 10px;
    border-radius: var(--radius-sm);
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
  }

  .meta-row {
    display: flex;
    gap: 8px;
    min-width: 0;
  }

  .meta-label {
    flex-shrink: 0;
    width: 56px;
    color: var(--ink-muted);
  }

  .meta-value {
    color: var(--ink-primary);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .meta-value.mono {
    font-family: var(--font-mono, ui-monospace, monospace);
    font-size: 11.5px;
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

  .cwd-suggest {
    align-self: flex-start;
    display: inline-flex;
    align-items: center;
    gap: 6px;
    border: 1px dashed var(--accent-border);
    background: var(--accent-soft);
    color: var(--accent);
    border-radius: var(--radius-sm);
    padding: 4px 10px;
    font-size: 12px;
    cursor: pointer;
  }

  .quick-projects {
    display: flex;
    flex-wrap: wrap;
    gap: 5px;
    max-height: 96px;
    overflow-y: auto;
  }

  .proj-chip {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    border: 1px solid var(--border-hairline);
    background: var(--surface-inset);
    color: var(--ink-secondary);
    border-radius: 999px;
    padding: 3px 9px;
    font-size: 11.5px;
    cursor: pointer;
    transition:
      background-color 0.12s ease,
      border-color 0.12s ease,
      color 0.12s ease;
  }

  .proj-chip:hover {
    background: var(--surface-hover);
    border-color: var(--border-strong);
    color: var(--ink-primary);
  }

  .proj-chip.selected {
    background: var(--accent-soft);
    border-color: var(--accent-border);
    color: var(--accent);
    font-weight: 600;
  }

  .chip-dot {
    width: 6px;
    height: 6px;
    border-radius: 50%;
    flex-shrink: 0;
  }

  .chip-dot.discovered {
    background: var(--ink-muted);
    opacity: 0.65;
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
