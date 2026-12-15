<script lang="ts">
  import { onMount } from 'svelte';
  import Icon from './Icon.svelte';
  import { listDirectories } from '../api';
  import {
    appStore,
    chooseDefaultProfile,
    interpolateContextPrompt,
  } from '../stores/app.svelte';
  import type { FsDirEntry, FsDirsResponse, ProjectInfo, TreeNode } from '../types';
  import { decideDeriveModalKeyAction } from '../utils/deriveModalKeys';
  import { resolveDeriveProfileSelection } from '../utils/modalsTreeHelpers';
  import { modalShell } from '../utils/modalShell';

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
  let lastAutoProject = '';

  // Inline server-side directory browser state
  let browserOpen = $state(false);
  let browserLoading = $state(false);
  let browserError = $state('');
  let browserFilter = $state('');
  let showHidden = $state(false);
  let fsData = $state<FsDirsResponse | null>(null);
  let browseSeq = 0;

  const activeWs = $derived(appStore.activeWorkspace);

  const quickProjects = $derived.by<ProjectInfo[]>(() => {
    const byName = new Map<string, ProjectInfo>();
    for (const p of appStore.configuredProjects) {
      if (p.name) byName.set(p.name, p);
    }
    return Array.from(byName.values()).sort((a, b) => a.name.localeCompare(b.name));
  });

  const filteredBrowserEntries = $derived.by<FsDirEntry[]>(() => {
    if (!fsData) return [];
    const q = browserFilter.trim().toLowerCase();
    if (!q) return fsData.entries;
    return fsData.entries.filter(
      (entry) =>
        entry.name.toLowerCase().includes(q) ||
        (entry.project_name && entry.project_name.toLowerCase().includes(q)),
    );
  });

  function findConfiguredProject(projName: string): ProjectInfo | undefined {
    const trimmed = projName.trim();
    if (!trimmed) return undefined;
    return (
      appStore.configuredProjects.find((item) => item.name === trimmed) ??
      appStore.configuredProjects.find(
        (item) => item.name.toLowerCase() === trimmed.toLowerCase(),
      )
    );
  }

  function extractBaseName(pathStr: string): string {
    const cleaned = pathStr.trim().replace(/\/+$/, '');
    if (!cleaned || cleaned === '~' || cleaned === '/') return '';
    const idx = cleaned.lastIndexOf('/');
    const base = idx >= 0 ? cleaned.slice(idx + 1) : cleaned;
    return base && base !== '~' ? base : '';
  }

  function normalizeComparePath(p: string): string {
    return p.trim().replace(/\/+$/, '');
  }

  function isSameDir(a: string, b: string, altB = ''): boolean {
    const na = normalizeComparePath(a);
    if (!na) return false;
    if (b && na === normalizeComparePath(b)) return true;
    if (altB && na === normalizeComparePath(altB)) return true;
    return false;
  }

  function initForm(): void {
    const p = parent;
    const prefs = appStore.preferences;

    let initProj = p?.project ?? appStore.projectFilter ?? '';
    let initCwd = p?.cwd ?? '';

    if (!p && !initProj && appStore.activeWorkspace?.name) {
      const wsMatch = findConfiguredProject(appStore.activeWorkspace.name);
      if (wsMatch) {
        initProj = wsMatch.name;
      }
    }

    if (!p && initProj && !initCwd) {
      const found = findConfiguredProject(initProj);
      if (found?.path) {
        initCwd = found.path;
      }
    }

    project = initProj;
    cwd = initCwd;
    lastAutoProject = initProj;
    lastAutoCwd = initCwd;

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

  function handleProjectInput(nextProj: string): void {
    project = nextProj;
    if (!parent) {
      const canAutoUpdateCwd = !cwd.trim() || cwd === lastAutoCwd;
      if (canAutoUpdateCwd) {
        const found = findConfiguredProject(nextProj);
        if (found?.path) {
          cwd = found.path;
          lastAutoCwd = found.path;
        }
      }
    }
  }

  function handleCwdInput(nextCwd: string): void {
    cwd = nextCwd;
    if (!parent && (!project.trim() || project === lastAutoProject)) {
      const matched = appStore.configuredProjects.find(
        (p) =>
          (p.path && isSameDir(nextCwd, p.path, p.expanded_path)) ||
          (p.expanded_path && isSameDir(nextCwd, p.expanded_path, p.path)),
      );
      if (matched) {
        project = matched.name;
        lastAutoProject = matched.name;
      }
    }
  }

  function selectQuickProject(proj: ProjectInfo): void {
    project = proj.name;
    lastAutoProject = proj.name;
    if (proj.path || proj.expanded_path) {
      const target = proj.path || proj.expanded_path || '';
      cwd = target;
      lastAutoCwd = target;
      if (browserOpen) {
        void loadDirectory(target);
      }
    }
  }

  async function loadDirectory(targetPath?: string): Promise<void> {
    const seq = ++browseSeq;
    browserLoading = true;
    browserError = '';
    try {
      const res = await listDirectories(targetPath ?? '', showHidden);
      if (seq !== browseSeq) return;
      fsData = res;
      browserFilter = '';
    } catch (err) {
      if (seq !== browseSeq) return;
      browserError = err instanceof Error ? err.message : '读取目录失败';
    } finally {
      if (seq === browseSeq) {
        browserLoading = false;
      }
    }
  }

  function toggleBrowser(): void {
    browserOpen = !browserOpen;
    if (browserOpen) {
      void loadDirectory(cwd.trim() || '');
    }
  }

  function toggleHiddenDirs(): void {
    showHidden = !showHidden;
    void loadDirectory(fsData?.path || cwd.trim() || '');
  }

  function applyChosenDirectory(displayPath: string, fullPath: string, projectName?: string): void {
    const nextCwd = displayPath || fullPath;
    cwd = nextCwd;
    lastAutoCwd = nextCwd;

    if (!parent && (!project.trim() || project === lastAutoProject)) {
      const inferred = projectName || extractBaseName(fullPath);
      if (inferred) {
        project = inferred;
        lastAutoProject = inferred;
      }
    }
  }

  function handleSelectEntry(entry: FsDirEntry): void {
    applyChosenDirectory(entry.display_path, entry.path, entry.project_name);
  }

  function handleEnterEntry(entry: FsDirEntry): void {
    applyChosenDirectory(entry.display_path, entry.path, entry.project_name);
    void loadDirectory(entry.path);
  }

  function handleUseCurrentDir(): void {
    if (!fsData) return;
    const matched = appStore.configuredProjects.find(
      (p) =>
        (p.expanded_path && isSameDir(fsData!.path, p.expanded_path, p.path)) ||
        (p.path && isSameDir(fsData!.display_path, p.path, p.expanded_path)),
    );
    applyChosenDirectory(fsData.display_path, fsData.path, matched?.name);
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
          <div class="dir-browser">
            <div class="browser-toolbar">
              <div class="shortcut-pills">
                {#if fsData?.shortcuts?.length}
                  {#each fsData.shortcuts as sc (sc.path)}
                    <button
                      type="button"
                      class="shortcut-pill"
                      class:active={fsData?.path === sc.path}
                      onclick={() => void loadDirectory(sc.path)}
                    >
                      {sc.label}
                    </button>
                  {/each}
                {/if}
              </div>

              <div class="browser-tools-right">
                <div class="browser-search">
                  <span class="browser-search-icon"><Icon name="search" size={12} /></span>
                  <input
                    type="text"
                    placeholder="筛选子目录..."
                    bind:value={browserFilter}
                  />
                </div>
                <button
                  type="button"
                  class="hidden-toggle"
                  class:active={showHidden}
                  title={showHidden ? '隐藏以 . 开头的目录' : '显示隐藏目录'}
                  onclick={toggleHiddenDirs}
                >
                  .*
                </button>
              </div>
            </div>

            <div class="browser-pathbar">
              <button
                type="button"
                class="up-btn"
                title="返回上级目录"
                disabled={!fsData?.parent || browserLoading}
                onclick={() => fsData?.parent && void loadDirectory(fsData.parent)}
              >
                <Icon name="arrow-up" size={13} />
                <span>上级</span>
              </button>
              <code class="current-path" title={fsData?.path || ''}>
                {fsData?.display_path || '加载中...'}
              </code>
              <button
                type="button"
                class="use-here-btn"
                disabled={!fsData || browserLoading}
                onclick={handleUseCurrentDir}
              >
                选定此目录
              </button>
            </div>

            {#if fsData && !fsData.exists}
              <div class="browser-notice">
                输入的路径暂不存在，以下展示最近的可浏览目录：
              </div>
            {/if}

            {#if browserError}
              <div class="browser-error">{browserError}</div>
            {:else if browserLoading && !fsData}
              <div class="browser-empty">正在读取服务器目录...</div>
            {:else if filteredBrowserEntries.length === 0}
              <div class="browser-empty">
                {browserFilter.trim()
                  ? '没有匹配的子目录'
                  : '当前目录下没有子目录，可直接点击「选定此目录」'}
              </div>
            {:else}
              <div class="browser-list" role="listbox" aria-label="服务器目录列表">
                {#each filteredBrowserEntries as entry (entry.path)}
                  {@const isChosen = isSameDir(cwd, entry.display_path, entry.path)}
                  <div
                    class="dir-row"
                    class:selected={isChosen}
                    role="option"
                    aria-selected={isChosen}
                    tabindex="0"
                    onclick={() => handleSelectEntry(entry)}
                    ondblclick={() => handleEnterEntry(entry)}
                    onkeydown={(e) => {
                      if (
                        e.key === 'Enter' &&
                        !e.ctrlKey &&
                        !e.metaKey &&
                        !e.altKey &&
                        !e.shiftKey
                      ) {
                        e.preventDefault();
                        handleEnterEntry(entry);
                      } else if (e.key === ' ') {
                        e.preventDefault();
                        handleSelectEntry(entry);
                      }
                    }}
                  >
                    <span class="dir-icon">
                      <Icon name="folder" size={13} />
                    </span>
                    {#if entry.project_color}
                      <span class="entry-dot" style="background: {entry.project_color}"></span>
                    {/if}
                    <span class="dir-name" title={entry.path}>{entry.name}</span>
                    {#if entry.is_git}
                      <span class="git-pill">git</span>
                    {/if}
                    {#if isChosen}
                      <span class="chosen-mark" title="已选中">
                        <Icon name="check" size={12} strokeWidth={2.3} />
                      </span>
                    {/if}
                    <button
                      type="button"
                      class="enter-dir-btn"
                      title="进入子目录 {entry.name}"
                      onclick={(e) => {
                        e.stopPropagation();
                        handleEnterEntry(entry);
                      }}
                    >
                      <Icon name="chevron-right" size={13} />
                    </button>
                  </div>
                {/each}
              </div>
            {/if}
          </div>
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

  .dir-browser {
    margin-top: 4px;
    border: 1px solid var(--border-strong);
    border-radius: var(--radius-md);
    background: var(--surface-inset);
    overflow: hidden;
    display: flex;
    flex-direction: column;
  }

  .browser-toolbar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 7px 9px;
    border-bottom: 1px solid var(--border-hairline);
    background: var(--surface-sidebar);
    flex-wrap: wrap;
  }

  .shortcut-pills {
    display: flex;
    align-items: center;
    gap: 4px;
    flex-wrap: wrap;
  }

  .shortcut-pill {
    border: 1px solid var(--border-hairline);
    background: var(--surface-inset);
    color: var(--ink-secondary);
    border-radius: 5px;
    padding: 2px 7px;
    font-size: 11px;
    font-family: var(--font-mono);
    cursor: pointer;
  }

  .shortcut-pill:hover {
    color: var(--ink-primary);
    border-color: var(--border-strong);
  }

  .shortcut-pill.active {
    background: var(--accent-soft);
    border-color: var(--accent-border);
    color: var(--accent);
    font-weight: 600;
  }

  .browser-tools-right {
    display: flex;
    align-items: center;
    gap: 5px;
    flex: 1;
    justify-content: flex-end;
    min-width: 150px;
  }

  .browser-search {
    position: relative;
    display: flex;
    align-items: center;
    flex: 1;
    max-width: 190px;
  }

  .browser-search-icon {
    position: absolute;
    left: 7px;
    color: var(--ink-muted);
    display: inline-flex;
    pointer-events: none;
  }

  .browser-search input {
    padding: 4px 7px 4px 24px;
    font-size: 11.5px;
    border-radius: 5px;
  }

  .hidden-toggle {
    border: 1px solid var(--border-hairline);
    background: var(--surface-inset);
    color: var(--ink-muted);
    border-radius: 5px;
    padding: 3px 6px;
    font-size: 11px;
    font-family: var(--font-mono);
    cursor: pointer;
    flex-shrink: 0;
  }

  .hidden-toggle.active {
    border-color: var(--accent-border);
    background: var(--accent-soft);
    color: var(--accent);
    font-weight: 600;
  }

  .browser-pathbar {
    display: flex;
    align-items: center;
    gap: 7px;
    padding: 6px 9px;
    border-bottom: 1px solid var(--border-hairline);
  }

  .up-btn {
    display: inline-flex;
    align-items: center;
    gap: 3px;
    border: 1px solid var(--border-hairline);
    background: var(--surface-chip);
    color: var(--ink-primary);
    border-radius: 5px;
    padding: 3px 7px;
    font-size: 11.5px;
    cursor: pointer;
    flex-shrink: 0;
  }

  .up-btn:disabled {
    opacity: 0.4;
    cursor: default;
  }

  .current-path {
    flex: 1;
    min-width: 0;
    font-size: 11.5px;
    color: var(--ink-secondary);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .use-here-btn {
    border: 1px solid var(--accent-border);
    background: var(--accent-soft);
    color: var(--accent);
    border-radius: 5px;
    padding: 3px 8px;
    font-size: 11.5px;
    font-weight: 600;
    cursor: pointer;
    flex-shrink: 0;
  }

  .use-here-btn:hover:not(:disabled) {
    background: var(--accent);
    color: var(--accent-ink);
  }

  .browser-notice {
    padding: 6px 10px;
    font-size: 11.5px;
    color: var(--signal-waiting);
    background: var(--signal-waiting-bg);
    border-bottom: 1px solid var(--border-hairline);
  }

  .browser-error {
    padding: 12px;
    font-size: 12px;
    color: var(--signal-danger);
  }

  .browser-empty {
    padding: 18px 12px;
    text-align: center;
    font-size: 12px;
    color: var(--ink-muted);
  }

  .browser-list {
    max-height: 196px;
    overflow-y: auto;
    padding: 4px;
    display: flex;
    flex-direction: column;
    gap: 2px;
  }

  .dir-row {
    display: flex;
    align-items: center;
    gap: 6px;
    padding: 5px 7px;
    border-radius: 5px;
    cursor: pointer;
    color: var(--ink-primary);
    font-size: 12.5px;
    user-select: none;
  }

  .dir-row:hover {
    background: var(--surface-hover);
  }

  .dir-row.selected {
    background: var(--accent-soft);
    color: var(--accent);
    font-weight: 500;
  }

  .dir-icon {
    color: var(--ink-muted);
    display: inline-flex;
    flex-shrink: 0;
  }

  .dir-row.selected .dir-icon {
    color: var(--accent);
  }

  .entry-dot {
    width: 6px;
    height: 6px;
    border-radius: 50%;
    flex-shrink: 0;
  }

  .dir-name {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .git-pill {
    font-size: 10px;
    font-family: var(--font-mono);
    color: var(--ink-muted);
    background: var(--surface-chip);
    border-radius: 4px;
    padding: 0 5px;
    line-height: 1.5;
    flex-shrink: 0;
  }

  .chosen-mark {
    color: var(--accent);
    display: inline-flex;
    flex-shrink: 0;
  }

  .enter-dir-btn {
    border: none;
    background: transparent;
    color: var(--ink-muted);
    width: 22px;
    height: 22px;
    border-radius: 4px;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    cursor: pointer;
    flex-shrink: 0;
  }

  .enter-dir-btn:hover {
    background: var(--surface-chip);
    color: var(--ink-primary);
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
