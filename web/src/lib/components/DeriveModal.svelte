<script lang="ts">
  import { onMount, untrack } from 'svelte';
  import DirectoryBrowser from './DirectoryBrowser.svelte';
  import Icon from './Icon.svelte';
  import {
    appStore,
    chooseDefaultProfile,
    interpolateContextPrompt,
  } from '../stores/app.svelte';
  import type { ProjectInfo, TreeNode } from '../types';
  import { decideDeriveModalKeyAction } from '../utils/deriveModalKeys';
  import { resolveDeriveProfileSelection } from '../utils/modalsTreeHelpers';
  import { modalShell } from '../utils/modalShell';
  import {
    fillCwdFromProject,
    findConfiguredProject,
    findConfiguredProjectByPath,
    isSameDir,
    resolveWorkspaceDefaults,
  } from '../utils/workspaceDefaults';

  let { parent }: { parent: TreeNode | null } = $props();

  let modalCardEl: HTMLDivElement | undefined = $state();

  let project = $state('');
  let cwd = $state('');
  let agentType = $state('agy');
  let profileId = $state('agy');
  let lastAgyProfileId = $state('agy');
  let launchMode = $state<'direct' | 'shell'>('direct');
  let name = $state('');
  let injectContext = $state(false);
  let contextPrompt = $state('');
  let initialTask = $state('');
  let joinActiveWorkspace = $state(true);
  let submitting = $state(false);
  let errorText = $state('');

  // Track auto-filled values so switching projects or picking dirs updates cleanly
  // without clobbering manual user edits.
  let lastAutoCwd = '';
  let replacedCwd: string | null = null;
  let lastAutoProject = '';
  let userEditedCwd = false;
  let userEditedProject = false;
  let initialized = false;

  // Inline server-side directory browser state
  let browserOpen = $state(false);
  let browserRef: { loadDirectory: (targetPath?: string) => Promise<void> } | undefined = $state();

  const activeWs = $derived(appStore.activeWorkspace);

  const quickProjects = $derived.by<ProjectInfo[]>(() => {
    const byName = new Map<string, ProjectInfo>();
    for (const p of appStore.configuredProjects) {
      if (p.name) byName.set(p.name, p);
    }
    return Array.from(byName.values()).sort((a, b) => a.name.localeCompare(b.name));
  });

  function extractBaseName(pathStr: string): string {
    const cleaned = pathStr.trim().replace(/\/+$/, '');
    if (!cleaned || cleaned === '~' || cleaned === '/') return '';
    const idx = cleaned.lastIndexOf('/');
    const base = idx >= 0 ? cleaned.slice(idx + 1) : cleaned;
    return base && base !== '~' ? base : '';
  }

  function resolveInitialRootDefaults(configured: ProjectInfo[]): { project: string; cwd: string } {
    let initProj = appStore.projectFilter ?? '';
    let initCwd = '';

    if (!initProj && appStore.activeWorkspace) {
      const wsDefaults = resolveWorkspaceDefaults(appStore.activeWorkspace, configured);
      initProj = wsDefaults.project;
      initCwd = wsDefaults.cwd;
    }

    if (initProj && !initCwd) {
      const found = findConfiguredProject(initProj, configured);
      if (found) {
        initCwd = found.path || found.expanded_path || '';
      }
    }

    return { project: initProj, cwd: initCwd };
  }

  function initForm(): void {
    const p = parent;
    const prefs = appStore.preferences;

    let initProj = p?.project ?? '';
    let initCwd = p?.cwd ?? '';
    if (!p) {
      const defaults = resolveInitialRootDefaults(appStore.configuredProjects);
      initProj = defaults.project;
      initCwd = defaults.cwd;
    }

    project = initProj;
    cwd = initCwd;
    lastAutoProject = initProj;
    lastAutoCwd = initCwd;
    userEditedProject = false;
    userEditedCwd = false;
    initialized = true;

    const agyProfiles = appStore.agyProfiles;
    const defaultAgyProfile = chooseDefaultProfile(p, prefs, agyProfiles);
    lastAgyProfileId = defaultAgyProfile;

    if (p?.agent_type === 'claude') {
      agentType = 'claude';
      profileId = 'claude';
    } else if (p?.agent_type === 'codex') {
      agentType = 'codex';
      profileId = 'codex';
    } else {
      agentType = 'agy';
      profileId = defaultAgyProfile;
    }
    launchMode = prefs.launch_mode || 'direct';
    name = '';

    const hasParentAV = Boolean(p?.av_session_id);
    injectContext = hasParentAV && Boolean(prefs.inject_parent_context);
    contextPrompt = hasParentAV
      ? interpolateContextPrompt(prefs.context_prompt_template || '', p)
      : '';
    initialTask = '';
    joinActiveWorkspace = Boolean(appStore.activeWorkspace);
    errorText = '';
  }

  onMount(() => {
    initForm();
    // R3-L-12: start in a field, not on the card: the task for a child session, the
    // directory for a new root one.
    const first = modalCardEl?.querySelector<HTMLElement>(parent ? '#derive-task' : '#derive-cwd');
    (first ?? modalCardEl)?.focus({ preventScroll: true });
  });

  // R3-M-10: no closing while the request is in flight: its error would land in an
  // unmounted dialog and vanish.
  function close(): void {
    if (submitting) return;
    appStore.closeDeriveModal();
  }

  $effect(() => {
    const agyList = appStore.agyProfiles;
    if (agentType === 'agy' && agyList.length > 0 && !agyList.some((p) => p.id === profileId)) {
      const fallback =
        (lastAgyProfileId && agyList.some((p) => p.id === lastAgyProfileId) && lastAgyProfileId) ||
        agyList[0].id;
      profileId = fallback;
      lastAgyProfileId = fallback;
    }
  });

  // If refreshProjects() finishes after onMount and the user has not edited the fields yet,
  // fill any still-empty project/cwd resolved from the newly loaded project registry.
  $effect(() => {
    const configured = appStore.configuredProjects;
    if (!initialized || parent || configured.length === 0) return;
    untrack(() => {
      if (userEditedProject || userEditedCwd) return;
      const defaults = resolveInitialRootDefaults(configured);
      if (!project.trim() && defaults.project) {
        project = defaults.project;
        lastAutoProject = defaults.project;
      }
      if (!cwd.trim() && defaults.cwd) {
        cwd = defaults.cwd;
        lastAutoCwd = defaults.cwd;
      }
    });
  });

  function handleProjectInput(nextProj: string): void {
    userEditedProject = true;
    project = nextProj;
    if (!parent) {
      const next = fillCwdFromProject(
        { cwd, autoCwd: lastAutoCwd, replacedCwd },
        nextProj,
        appStore.configuredProjects,
      );
      cwd = next.cwd;
      lastAutoCwd = next.autoCwd;
      replacedCwd = next.replacedCwd;
    }
  }

  function handleCwdInput(nextCwd: string): void {
    userEditedCwd = true;
    cwd = nextCwd;
    // Typed by hand, even when it equals what was filled in before: never replaced from here on.
    lastAutoCwd = '';
    replacedCwd = null;
    if (!parent && (!project.trim() || project === lastAutoProject)) {
      const matched = findConfiguredProjectByPath(nextCwd, appStore.configuredProjects);
      if (matched) {
        project = matched.name;
        lastAutoProject = matched.name;
      }
    }
  }

  function selectQuickProject(proj: ProjectInfo): void {
    userEditedProject = true;
    userEditedCwd = true;
    project = proj.name;
    lastAutoProject = proj.name;
    if (proj.path || proj.expanded_path) {
      const target = proj.path || proj.expanded_path || '';
      cwd = target;
      lastAutoCwd = target;
      replacedCwd = null;
      if (browserOpen) {
        void browserRef?.loadDirectory(target);
      }
    }
  }

  function toggleBrowser(): void {
    browserOpen = !browserOpen;
  }

  function applyChosenDirectory(displayPath: string, fullPath: string, projectName?: string): void {
    userEditedCwd = true;
    const nextCwd = displayPath || fullPath;
    cwd = nextCwd;
    lastAutoCwd = nextCwd;
    replacedCwd = null;

    if (!parent && (!project.trim() || project === lastAutoProject)) {
      const inferred = projectName || extractBaseName(fullPath);
      if (inferred) {
        project = inferred;
        lastAutoProject = inferred;
      }
    }
  }

  function handleConfirmBrowserDir(
    displayPath: string,
    fullPath: string,
    projectName?: string,
  ): void {
    applyChosenDirectory(displayPath, fullPath, projectName);
    browserOpen = false;
    modalCardEl?.focus({ preventScroll: true });
  }

  async function submitForm(): Promise<void> {
    if (submitting) return;
    submitting = true;
    errorText = '';
    try {
      await appStore.submitDerive({
        parent,
        project,
        cwd,
        agentType,
        profileId,
        launchMode,
        name,
        injectContext,
        contextPrompt,
        initialTask,
        workspaceId: !parent && joinActiveWorkspace && activeWs ? activeWs.id : undefined,
      });
    } catch (err) {
      errorText = err instanceof Error ? err.message : '创建会话失败';
    } finally {
      submitting = false;
    }
  }

  function handleSubmit(e: Event): void {
    e.preventDefault();
    void submitForm();
  }

  function handleWindowKeyDown(e: KeyboardEvent): void {
    if (appStore.authLocked) return;
    const action = decideDeriveModalKeyAction(e, { submitting });
    if (action === 'close') {
      e.preventDefault();
      close();
      return;
    }
    if (action === 'prevent') {
      e.preventDefault();
      return;
    }
    if (action === 'submit') {
      e.preventDefault();
      void submitForm();
    }
  }
</script>

<svelte:window onkeydown={handleWindowKeyDown} />

<div
  class="modal-backdrop"
  role="presentation"
  use:modalShell={{
    onClose: close,
    canClose: () => !submitting,
    escape: false,
    onBackdropRefused: () => appStore.hintUnsavedModalInput(),
  }}
>
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div
    class="modal-card"
    bind:this={modalCardEl}
    onclick={(e) => e.stopPropagation()}
    role="dialog"
    aria-modal="true"
    aria-labelledby="derive-modal-title"
    tabindex="-1"
  >
    <form class="modal-form" onsubmit={handleSubmit}>
      <div class="modal-header">
        <h3 id="derive-modal-title">
          {parent ? '续接 / 分叉子会话' : '新建根会话'}
        </h3>
        <button
          type="button"
          class="close-btn"
          aria-label="关闭"
          data-enter-native="true"
          disabled={submitting}
          onclick={close}
        >
          <Icon name="x" size={16} />
        </button>
      </div>

      {#if parent}
        <div class="parent-summary">
          <span class="label">父节点</span>
          <strong>{parent.title || parent.tmux_session_name || parent.node_key}</strong>
          {#if parent.av_session_id}
            <code>{parent.av_session_id}</code>
          {:else}
            <span class="warn-hint">无 AgentsView 会话 ID，将创建独立 tmux 会话</span>
          {/if}
        </div>
      {/if}

      <div class="field">
        <div class="field-label-row">
          <label for="derive-cwd">工作目录 (CWD)</label>
          <span class="field-hint">支持任意本机路径，或点击右侧浏览目录</span>
        </div>
        <div class="cwd-input-row">
          <input
            id="derive-cwd"
            value={cwd}
            oninput={(e) => handleCwdInput((e.target as HTMLInputElement).value)}
            placeholder="例如 ~/projects/agentmux（留空继承父目录或 HOME）"
          />
          <button
            type="button"
            class="browse-btn"
            class:active={browserOpen}
            aria-expanded={browserOpen}
            onclick={toggleBrowser}
          >
            <Icon name={browserOpen ? 'folder-open' : 'folder'} size={14} />
            <span>{browserOpen ? '收起目录' : '浏览目录'}</span>
          </button>
        </div>

        {#if !parent && quickProjects.length > 0}
          <div class="quick-projects" aria-label="快捷项目目录">
            {#each quickProjects as proj (proj.name)}
              {@const selected =
                project === proj.name ||
                isSameDir(cwd, proj.path || '', proj.expanded_path || '')}
              <button
                type="button"
                class="proj-chip"
                class:selected
                aria-pressed={selected}
                title="{proj.name} ({proj.path || proj.expanded_path || ''})"
                onclick={() => selectQuickProject(proj)}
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

        {#if browserOpen}
          <DirectoryBrowser
            bind:this={browserRef}
            selectedCwd={cwd}
            initialPath={cwd}
            configuredProjects={appStore.configuredProjects}
            onSelect={applyChosenDirectory}
            onConfirmCurrent={handleConfirmBrowserDir}
          />
        {/if}
      </div>

      <div class="form-grid">
        <div class="field">
          <label for="derive-project">项目归属 (@cc_project)</label>
          <input
            id="derive-project"
            list="agentmux-project-list"
            value={project}
            oninput={(e) => handleProjectInput((e.target as HTMLInputElement).value)}
            placeholder="可选，例如 agentmux"
          />
          <datalist id="agentmux-project-list">
            {#each appStore.allProjects as proj (proj)}
              <option value={proj}></option>
            {/each}
          </datalist>
        </div>

        <div class="field">
          <label for="derive-name">自定义 tmux 会话名（可选）</label>
          <input
            id="derive-name"
            bind:value={name}
            placeholder="留空则按项目规则自动命名"
          />
        </div>
      </div>

      <div class="form-grid">
        <div class="field">
          <label for="derive-profile">Agent / Profile</label>
          <select
            id="derive-profile"
            value={agentType === 'agy' ? profileId : agentType}
            onchange={(e) => {
              const next = resolveDeriveProfileSelection(
                (e.target as HTMLSelectElement).value,
                lastAgyProfileId,
                appStore.agyProfiles,
              );
              agentType = next.agentType;
              profileId = next.profileId;
              lastAgyProfileId = next.lastAgyProfileId;
            }}
          >
            {#each appStore.agyProfiles as prof (prof.id)}
              <option value={prof.id}>{prof.label} (AGY)</option>
            {/each}
            <option value="claude">claude</option>
            <option value="codex">codex</option>
            <option value="shell">仅 Shell</option>
          </select>
        </div>

        <div class="field">
          <span class="field-title">启动模式</span>
          <div class="mode-toggle">
            <button
              type="button"
              class="mode-btn"
              class:active={launchMode === 'direct'}
              aria-pressed={launchMode === 'direct'}
              onclick={() => (launchMode = 'direct')}
            >
              直启 Agent
            </button>
            <button
              type="button"
              class="mode-btn"
              class:active={launchMode === 'shell'}
              aria-pressed={launchMode === 'shell'}
              onclick={() => (launchMode = 'shell')}
            >
              Shell 先行
            </button>
          </div>
        </div>
      </div>

      {#if !parent && activeWs}
        <label class="checkbox-card">
          <input type="checkbox" bind:checked={joinActiveWorkspace} />
          <span>创建后自动加入当前工作区「{activeWs.name}」</span>
        </label>
      {/if}

      {#if parent?.av_session_id}
        <div class="context-box">
          <label class="checkbox-row">
            <input type="checkbox" bind:checked={injectContext} />
            <span>携带父会话上下文参考</span>
          </label>
          {#if injectContext}
            <input
              class="context-input"
              bind:value={contextPrompt}
              placeholder="前序会话参考提示词..."
            />
          {/if}
        </div>
      {/if}

      <div class="field">
        <div class="field-label-row">
          <label for="derive-task">首句任务（可选；留空则仅预填提示词等待确认）</label>
          <span class="field-hint">Enter 创建，Shift+Enter 换行</span>
        </div>
        <textarea
          id="derive-task"
          rows="2"
          bind:value={initialTask}
          placeholder="输入要让子会话立即开始执行的任务..."
        ></textarea>
      </div>

      {#if errorText}
        <div class="error-box" role="alert">{errorText}</div>
      {/if}

      <div class="modal-footer">
        <button
          type="button"
          class="btn"
          data-enter-native="true"
          disabled={submitting}
          onclick={close}
        >
          取消
        </button>
        <button type="submit" class="btn primary" disabled={submitting}>
          {submitting ? '正在创建...' : '创建并进入终端'}
        </button>
      </div>
    </form>
  </div>
</div>

<style>
  .modal-backdrop {
    position: fixed;
    inset: 0;
    z-index: 200;
    background: var(--backdrop);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 16px;
  }

  .modal-card {
    width: 100%;
    max-width: 600px;
    max-height: 92vh;
    max-height: 92dvh; /* R3-M-12: what a phone shows (vh includes its hidden toolbars) */
    overflow-y: auto;
    background: var(--surface-panel);
    border-radius: var(--radius-lg);
    padding: 20px 22px;
    box-shadow: var(--shadow-modal);
  }

  .modal-card:focus {
    outline: none;
  }

  .modal-form {
    display: flex;
    flex-direction: column;
    gap: 13px;
  }

  .modal-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
  }

  .modal-header h3 {
    margin: 0;
    font-size: 16px;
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

  .parent-summary {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 7px;
    font-size: 12px;
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-md);
    padding: 9px 11px;
    color: var(--ink-secondary);
  }

  .parent-summary code {
    font-size: 11px;
    color: var(--accent);
  }

  .warn-hint {
    color: var(--ink-muted);
  }

  .form-grid {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 12px;
  }

  .field {
    display: flex;
    flex-direction: column;
    gap: 5px;
  }

  .field-label-row {
    display: flex;
    align-items: baseline;
    justify-content: space-between;
    gap: 8px;
  }

  .field label,
  .field-title {
    font-size: 12px;
    font-weight: 500;
    color: var(--ink-secondary);
  }

  .field-hint {
    font-size: 11px;
    color: var(--ink-muted);
  }

  .field input,
  .field select,
  .field textarea,
  .context-input {
    width: 100%;
    padding: 8px 10px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    color: var(--ink-primary);
    font-size: 13px;
  }

  .field input:focus,
  .field select:focus,
  .field textarea:focus,
  .context-input:focus {
    outline: none;
    border-color: var(--accent);
  }

  .cwd-input-row {
    display: flex;
    gap: 7px;
    align-items: stretch;
  }

  .cwd-input-row input {
    flex: 1;
    min-width: 0;
    font-family: var(--font-mono);
    font-size: 12.5px;
  }

  .browse-btn {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    padding: 0 11px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-strong);
    background: var(--surface-chip);
    color: var(--ink-primary);
    font-size: 12px;
    font-weight: 500;
    cursor: pointer;
    flex-shrink: 0;
    white-space: nowrap;
  }

  .browse-btn:hover {
    border-color: var(--accent-border);
    color: var(--accent);
  }

  .browse-btn.active {
    background: var(--accent-soft);
    border-color: var(--accent-border);
    color: var(--accent);
  }

  .quick-projects {
    display: flex;
    flex-wrap: wrap;
    gap: 5px;
    margin-top: 2px;
    max-height: 76px;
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

  .mode-toggle {
    display: grid;
    grid-template-columns: 1fr 1fr;
    padding: 2px;
    gap: 2px;
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    border-radius: var(--radius-sm);
  }

  .mode-btn {
    border: none;
    background: transparent;
    color: var(--ink-secondary);
    padding: 6px;
    border-radius: 4px;
    font-size: 12.5px;
    font-weight: 500;
    cursor: pointer;
  }

  .mode-btn.active {
    background: var(--accent);
    color: var(--accent-ink);
    font-weight: 600;
  }

  .checkbox-card,
  .context-box {
    display: flex;
    flex-direction: column;
    gap: 8px;
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-md);
    padding: 10px 12px;
  }

  .checkbox-card {
    flex-direction: row;
    align-items: center;
    font-size: 12.5px;
    color: var(--ink-primary);
    cursor: pointer;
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
    padding-top: 8px;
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
