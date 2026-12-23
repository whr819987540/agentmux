<script lang="ts">
  import { untrack } from 'svelte';
  import DirectoryBrowser from './DirectoryBrowser.svelte';
  import Icon from './Icon.svelte';
  import {
    WORKSPACE_COLORS,
    appStore,
    buildWorkspaceMemberForTree,
    buildWorkspaceMembersForTree,
    collectTreeProjects,
    findContainingRoot,
    flattenTree,
    pruneDeadGhostNodes,
    treeContainsMember,
    treeHasLiveNode,
  } from '../stores/app.svelte';
  import type { ProjectInfo, TreeNode, WorkspaceMember } from '../types';
  import { areExitedChildrenShown } from '../utils/exitedChildrenScope';
  import { modalShell } from '../utils/modalShell';
  import {
    fillCwdFromProject,
    findConfiguredProject,
    findConfiguredProjectByPath,
    isSameDir,
  } from '../utils/workspaceDefaults';
  import { chooseTree, isTreeChecked, type TreeChoice } from '../utils/workspaceTreeSelection';

  const editingWorkspace = $derived(
    appStore.editingWorkspaceId
      ? (appStore.workspaces.find((w) => w.id === appStore.editingWorkspaceId) ?? null)
      : null,
  );

  let modalCardEl: HTMLDivElement | undefined = $state();
  let name = $state('');
  let color = $state(WORKSPACE_COLORS[0]);
  let description = $state('');
  let defaultProject = $state('');
  let defaultCwd = $state('');
  let lastAutoProject = '';
  let lastAutoCwd = '';
  let replacedCwd: string | null = null;
  let browserOpen = $state(false);
  let browserRef: { loadDirectory: (targetPath?: string) => Promise<void> } | undefined = $state();
  /** R4-webui-04: the trees the user ticked or unticked (newest first), and only those. */
  let treeChoices = $state.raw<TreeChoice[]>([]);
  /** The workspace's members at opening, kept for a workspace deleted elsewhere meanwhile. */
  let openedMembers = $state.raw<WorkspaceMember[]>([]);
  /** R4-webui-08: the form as it was opened. */
  let opened = {
    name: '',
    color: '',
    description: '',
    defaultProject: '',
    defaultCwd: '',
    treeChoices: [] as TreeChoice[],
  };
  /** The exited tree a new workspace is created from: `tree.roots` does not contain it. */
  let preselectedInactiveRoot = $state.raw<TreeNode | null>(null);
  let searchQuery = $state('');
  let pickerProject = $state('');
  let saving = $state(false);
  let deleting = $state(false);
  let confirmDelete = $state(false);
  let errorText = $state('');

  const quickProjects = $derived.by<ProjectInfo[]>(() => {
    const byName = new Map<string, ProjectInfo>();
    for (const p of appStore.configuredProjects) {
      if (p.name) byName.set(p.name, p);
    }
    return Array.from(byName.values()).sort((a, b) => a.name.localeCompare(b.name));
  });

  const matchedDefaultProject = $derived(
    findConfiguredProject(defaultProject, appStore.configuredProjects),
  );

  const defaultCwdPlaceholder = $derived(
    matchedDefaultProject?.path || matchedDefaultProject?.expanded_path
      ? `留空自动使用 ${matchedDefaultProject.path || matchedDefaultProject.expanded_path}`
      : '例如 ~/projects/fedlora_sec（可选）',
  );

  const matchedByName = $derived(
    !defaultProject.trim() && !defaultCwd.trim()
      ? findConfiguredProject(name, appStore.configuredProjects)
      : undefined,
  );

  const defaultProjectPlaceholder = $derived(
    matchedByName
      ? `留空将按同名项目匹配「${matchedByName.name}」`
      : '可选，例如 fedlora_sec',
  );

  $effect(() => {
    const isOpen = appStore.workspaceModalOpen;
    const targetWorkspaceId = appStore.editingWorkspaceId;
    if (!isOpen) return;

    untrack(() => {
      const ws = targetWorkspaceId
        ? (appStore.workspaces.find((w) => w.id === targetWorkspaceId) ?? null)
        : null;
      const preselect = appStore.workspacePreselectNode;
      preselectedInactiveRoot = null;
      if (ws) {
        name = ws.name;
        color = ws.color || WORKSPACE_COLORS[0];
        description = ws.description || '';
        defaultProject = ws.default_project || '';
        defaultCwd = ws.default_cwd || '';
        lastAutoProject = defaultProject;
        lastAutoCwd = defaultCwd;
        openedMembers = ws.members;
        treeChoices = [];
      } else {
        name = '';
        color = WORKSPACE_COLORS[appStore.workspaces.length % WORKSPACE_COLORS.length];
        description = '';
        defaultProject = '';
        defaultCwd = '';
        lastAutoProject = '';
        lastAutoCwd = '';
        openedMembers = [];
        treeChoices = [];
        if (preselect) {
          const root = findContainingRoot(appStore.allSelectableRoots, preselect) ?? preselect;
          treeChoices = [chooseTree(root, true)];
          if (!appStore.tree.roots.some((r) => r.node_key === root.node_key)) {
            preselectedInactiveRoot = root;
          }
        }
      }
      replacedCwd = null;
      opened = { name, color, description, defaultProject, defaultCwd, treeChoices };
      browserOpen = false;
      searchQuery = '';
      pickerProject = '';
      confirmDelete = false;
      errorText = '';
    });
  });

  function handleDefaultProjectInput(nextProj: string): void {
    defaultProject = nextProj;
    const next = fillCwdFromProject(
      { cwd: defaultCwd, autoCwd: lastAutoCwd, replacedCwd },
      nextProj,
      appStore.configuredProjects,
    );
    defaultCwd = next.cwd;
    lastAutoCwd = next.autoCwd;
    replacedCwd = next.replacedCwd;
  }

  function handleDefaultCwdInput(nextCwd: string): void {
    defaultCwd = nextCwd;
    // Typed by hand, even when it equals what was filled in before: never replaced from here on.
    lastAutoCwd = '';
    replacedCwd = null;
    if (!defaultProject.trim() || defaultProject === lastAutoProject) {
      const matched = findConfiguredProjectByPath(nextCwd, appStore.configuredProjects);
      if (matched) {
        defaultProject = matched.name;
        lastAutoProject = matched.name;
      }
    }
  }

  function selectQuickProject(proj: ProjectInfo): void {
    defaultProject = proj.name;
    lastAutoProject = proj.name;
    const target = proj.path || proj.expanded_path || '';
    if (target) {
      defaultCwd = target;
      lastAutoCwd = target;
      replacedCwd = null;
      if (browserOpen) {
        void browserRef?.loadDirectory(target);
      }
    }
  }

  function applyChosenDirectory(displayPath: string, fullPath: string, projectName?: string): void {
    const nextCwd = displayPath || fullPath;
    defaultCwd = nextCwd;
    lastAutoCwd = nextCwd;
    replacedCwd = null;

    if (!defaultProject.trim() || defaultProject === lastAutoProject) {
      const matched =
        projectName ||
        findConfiguredProjectByPath(fullPath, appStore.configuredProjects)?.name ||
        findConfiguredProjectByPath(nextCwd, appStore.configuredProjects)?.name ||
        '';
      defaultProject = matched;
      lastAutoProject = matched;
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

  function clearDefaults(): void {
    defaultProject = '';
    defaultCwd = '';
    lastAutoProject = '';
    lastAutoCwd = '';
    replacedCwd = null;
    browserOpen = false;
  }

  interface TreeEntry {
    root: TreeNode;
    nodes: TreeNode[];
    liveCount: number;
    projects: string[];
  }

  function withPreselectedRoot(roots: TreeNode[]): TreeNode[] {
    const extra = preselectedInactiveRoot;
    if (!extra) return roots;
    // Revived meanwhile, it is in the tree again, maybe under another node_key.
    const anchor = [buildWorkspaceMemberForTree([extra], extra)];
    return roots.some((r) => treeContainsMember(r, anchor)) ? roots : [extra, ...roots];
  }

  const workspaceMembers = $derived(editingWorkspace?.members ?? openedMembers);

  // Judged on whole trees: the picker may show them without their exited children.
  const selectedRootKeys = $derived(
    new Set(
      withPreselectedRoot(appStore.tree.roots)
        .filter((root) => isTreeChecked(root, treeChoices, workspaceMembers))
        .map((root) => root.node_key),
    ),
  );

  /** R4-webui-08: compared with the opened form; picks and clicks fire no input event. */
  function hasUnsavedChanges(): boolean {
    return (
      name !== opened.name ||
      color !== opened.color ||
      description !== opened.description ||
      defaultProject !== opened.defaultProject ||
      defaultCwd !== opened.defaultCwd ||
      withPreselectedRoot(appStore.tree.roots).some(
        (root) =>
          isTreeChecked(root, opened.treeChoices, workspaceMembers) !==
          selectedRootKeys.has(root.node_key),
      )
    );
  }

  const allEntries = $derived.by<TreeEntry[]>(() => {
    const scopeId = editingWorkspace?.id ?? appStore.activeWorkspace?.id;
    const roots = areExitedChildrenShown(appStore.exitedChildrenScopes, scopeId)
      ? appStore.tree.roots
      : pruneDeadGhostNodes(appStore.tree.roots);
    return withPreselectedRoot(roots).map((root) => {
      const nodes = flattenTree([root]);
      const liveCount = nodes.filter((n) => n.kind === 'live').length;
      const projects = collectTreeProjects([root]);
      return { root, nodes, liveCount, projects };
    });
  });

  const filteredEntries = $derived.by(() => {
    const q = searchQuery.trim().toLowerCase();
    return allEntries.filter((entry) => {
      if (pickerProject && !entry.projects.includes(pickerProject)) {
        return false;
      }
      if (!q) return true;
      return entry.nodes.some((n) => {
        const hay = `${n.title || ''} ${n.tmux_session_name || ''} ${n.project || ''} ${n.profile_id || ''} ${n.cwd || ''}`.toLowerCase();
        return hay.includes(q);
      });
    });
  });

  const selectedSummary = $derived.by(() => {
    let treeCount = 0;
    let nodeCount = 0;
    const projSet = new Set<string>();
    for (const entry of allEntries) {
      if (selectedRootKeys.has(entry.root.node_key)) {
        treeCount += 1;
        nodeCount += entry.nodes.length;
        for (const p of entry.projects) projSet.add(p);
      }
    }
    return { treeCount, nodeCount, projectCount: projSet.size };
  });

  function toggleTree(rootKey: string): void {
    const root = withPreselectedRoot(appStore.tree.roots).find((r) => r.node_key === rootKey);
    if (!root) return;
    treeChoices = [chooseTree(root, !selectedRootKeys.has(rootKey)), ...treeChoices];
  }

  function buildMembersFromSelection(): WorkspaceMember[] {
    const members: WorkspaceMember[] = [];
    const seen = new Set<string>();

    // Preserve members for offline/historical trees that were previously in this workspace
    // and aren't currently present in live roots so user doesn't silently lose them.
    if (editingWorkspace) {
      const currentRoots = appStore.tree.roots;
      for (const m of editingWorkspace.members) {
        const matchesLiveRoot = currentRoots.some((r) => treeContainsMember(r, [m]));
        if (!matchesLiveRoot && !seen.has(m.member_key)) {
          seen.add(m.member_key);
          members.push(m);
        }
      }
    }

    const roots = withPreselectedRoot(appStore.tree.roots);
    for (const root of roots) {
      if (!selectedRootKeys.has(root.node_key)) continue;
      const live = treeHasLiveNode(root);
      for (const member of buildWorkspaceMembersForTree(roots, root)) {
        if (!seen.has(member.member_key)) {
          seen.add(member.member_key);
          // An exited tree was put here on purpose: do not ask whether to keep it.
          members.push(live ? member : { ...member, lifecycle_state: 'retained' });
        }
      }
    }
    return members;
  }

  /** Trees of the edited workspace that were deselected. */
  function deselectedTrees(): TreeNode[] {
    const current = editingWorkspace?.members ?? [];
    return appStore.tree.roots.filter(
      (root) => !selectedRootKeys.has(root.node_key) && treeContainsMember(root, current),
    );
  }

  async function handleSubmit(e: Event): Promise<void> {
    e.preventDefault();
    const trimmedName = name.trim();
    if (!trimmedName) {
      errorText = '请输入工作区名称';
      return;
    }
    saving = true;
    errorText = '';
    try {
      const members = buildMembersFromSelection();
      if (editingWorkspace) {
        await appStore.saveUpdatedWorkspace(editingWorkspace.id, {
          name: trimmedName,
          color,
          description: description.trim(),
          default_project: defaultProject.trim(),
          default_cwd: defaultCwd.trim(),
          members,
        }, deselectedTrees());
      } else {
        await appStore.saveNewWorkspace({
          name: trimmedName,
          color,
          description: description.trim(),
          default_project: defaultProject.trim(),
          default_cwd: defaultCwd.trim(),
          members,
        });
      }
    } catch (err) {
      errorText = err instanceof Error ? err.message : '保存工作区失败';
    } finally {
      saving = false;
    }
  }

  async function handleDelete(): Promise<void> {
    if (!editingWorkspace) return;
    deleting = true;
    try {
      await appStore.removeWorkspace(editingWorkspace.id);
    } finally {
      deleting = false;
    }
  }

  function renderDepthLines(node: TreeNode, depth = 0): Array<{ node: TreeNode; depth: number }> {
    const list: Array<{ node: TreeNode; depth: number }> = [{ node, depth }];
    for (const c of node.children ?? []) {
      list.push(...renderDepthLines(c, depth + 1));
    }
    return list;
  }

  // R3-M-10: no closing while saving (the error would vanish with the dialog).
  function close(): void {
    if (saving) return;
    appStore.closeWorkspaceModal();
  }
</script>

<div
  class="modal-backdrop"
  role="presentation"
  use:modalShell={{
    onClose: close,
    canClose: () => !saving,
    dirty: hasUnsavedChanges,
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
    aria-labelledby="workspace-modal-title"
    tabindex="-1"
  >
    <form class="modal-form" onsubmit={handleSubmit}>
      <div class="modal-header">
        <div>
          <h3 id="workspace-modal-title">
            {editingWorkspace ? '管理工作区与会话树' : '新建工作区'}
          </h3>
          <p class="header-sub">
            跨项目自由组合会话；勾选任意节点即拉入整棵会话树，原有父子层级保持不变。
          </p>
        </div>
        <button
          type="button"
          class="close-btn"
          aria-label="关闭"
          disabled={saving}
          onclick={close}
        >
          <Icon name="x" size={16} />
        </button>
      </div>

      <div class="modal-body">
      <div class="meta-row">
        <div class="field name-field">
          <label for="ws-name">工作区名称</label>
          <input
            id="ws-name"
            bind:value={name}
            placeholder="例如：认证重构联调、前端+后端排障"
            maxlength="48"
          />
        </div>

        <div class="field color-field">
          <span class="field-label">标识色</span>
          <div class="swatch-row">
            {#each WORKSPACE_COLORS as swatch (swatch)}
              <button
                type="button"
                class="swatch"
                class:selected={color === swatch}
                style="--swatch: {swatch}"
                aria-label="选择标识色 {swatch}"
                onclick={() => (color = swatch)}
              ></button>
            {/each}
          </div>
        </div>
      </div>

      <div class="field">
        <label for="ws-desc">备注说明（可选）</label>
        <input
          id="ws-desc"
          bind:value={description}
          placeholder="记录这个工作区的目标或涉及模块"
          maxlength="120"
        />
      </div>

      <div class="defaults-section">
        <div class="defaults-head">
          <div class="defaults-title-group">
            <span class="field-label">默认目录 / 绑定项目（可选）</span>
            <span class="defaults-hint">在此工作区新建终端时自动预填</span>
          </div>
          {#if defaultProject.trim() || defaultCwd.trim()}
            <button
              type="button"
              class="clear-defaults-btn"
              onclick={clearDefaults}
            >
              清空
            </button>
          {/if}
        </div>

        <div class="defaults-grid">
          <div class="field">
            <label for="ws-default-project">绑定项目 (@cc_project)</label>
            <input
              id="ws-default-project"
              list="ws-project-list"
              value={defaultProject}
              oninput={(e) => handleDefaultProjectInput((e.target as HTMLInputElement).value)}
              placeholder={defaultProjectPlaceholder}
              maxlength="128"
            />
            <datalist id="ws-project-list">
              {#each appStore.allProjects as proj (proj)}
                <option value={proj}></option>
              {/each}
            </datalist>
          </div>

          <div class="field">
            <label for="ws-default-cwd">默认工作目录 (CWD)</label>
            <div class="cwd-input-row">
              <input
                id="ws-default-cwd"
                value={defaultCwd}
                oninput={(e) => handleDefaultCwdInput((e.target as HTMLInputElement).value)}
                placeholder={defaultCwdPlaceholder}
              />
              <button
                type="button"
                class="browse-btn"
                class:active={browserOpen}
                aria-expanded={browserOpen}
                onclick={() => (browserOpen = !browserOpen)}
              >
                <Icon name={browserOpen ? 'folder-open' : 'folder'} size={14} />
                <span>{browserOpen ? '收起' : '浏览'}</span>
              </button>
            </div>
          </div>
        </div>

        {#if quickProjects.length > 0}
          <div class="quick-projects" aria-label="快捷绑定项目">
            {#each quickProjects as proj (proj.name)}
              {@const selected =
                defaultProject === proj.name ||
                (!defaultProject.trim() &&
                  isSameDir(defaultCwd, proj.path || '', proj.expanded_path || ''))}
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
            selectedCwd={defaultCwd}
            initialPath={defaultCwd}
            configuredProjects={appStore.configuredProjects}
            onSelect={applyChosenDirectory}
            onConfirmCurrent={handleConfirmBrowserDir}
          />
        {/if}
      </div>

      <div class="picker-section">
        <div class="picker-toolbar">
          <div class="search-wrap">
            <span class="search-icon"><Icon name="search" size={14} /></span>
            <input
              type="text"
              class="search-input"
              placeholder="搜索会话标题、目录路径、tmux 名称或项目..."
              bind:value={searchQuery}
              onkeydown={(e) => {
                // R4-webui-07: Enter in the search box must not submit the form.
                if (e.key === 'Enter') e.preventDefault();
              }}
            />
          </div>

          <select
            class="picker-project-select"
            aria-label="按项目筛选可选会话"
            bind:value={pickerProject}
          >
            <option value="">全部项目 ({allEntries.length} 棵树)</option>
            {#each appStore.allProjects as proj (proj)}
              <option value={proj}>{proj}</option>
            {/each}
          </select>
        </div>

        <div class="tree-picker-list" role="listbox" aria-multiselectable="true">
          {#if filteredEntries.length === 0}
            <div class="picker-empty">
              没有找到匹配的会话树。你可以先创建空工作区，稍后再从左侧或新建会话加入。
            </div>
          {:else}
            {#each filteredEntries as entry (entry.root.node_key)}
              {@const checked = selectedRootKeys.has(entry.root.node_key)}
              {@const flatRows = renderDepthLines(entry.root)}
              <div
                class="picker-tree-card"
                class:checked
                role="option"
                aria-selected={checked}
                tabindex="0"
                onclick={() => toggleTree(entry.root.node_key)}
                onkeydown={(e) => {
                  if (e.key === 'Enter' || e.key === ' ') {
                    e.preventDefault();
                    toggleTree(entry.root.node_key);
                  }
                }}
              >
                <div class="picker-tree-top">
                  <span class="check-box" class:checked>
                    {#if checked}
                      <Icon name="check" size={12} strokeWidth={2.4} />
                    {/if}
                  </span>

                  <div class="picker-tree-meta">
                    <span
                      class="picker-root-title"
                      title={entry.root.cwd
                        ? `${entry.root.title || entry.root.tmux_session_name || entry.root.node_key} · ${entry.root.cwd}`
                        : entry.root.title || entry.root.tmux_session_name || entry.root.node_key}
                    >
                      {entry.root.title || entry.root.tmux_session_name || entry.root.node_key}
                    </span>
                    <div class="picker-badges">
                      {#each entry.projects as proj (proj)}
                        <span class="proj-pill">{proj}</span>
                      {/each}
                      <span class="count-pill">
                        {entry.nodes.length > 1
                          ? `整树 ${entry.nodes.length} 节点 (${entry.liveCount} 活跃)`
                          : entry.root.kind === 'live'
                            ? '单会话'
                            : '骨架'}
                      </span>
                    </div>
                  </div>
                </div>

                {#if flatRows.length > 1}
                  <div class="picker-subnodes">
                    {#each flatRows.slice(1) as sub (sub.node.node_key)}
                      <div class="subnode-line" style="padding-left: {(sub.depth - 1) * 14}px">
                        <span class="subnode-elbow">└</span>
                        <span class="subnode-dot kind-{sub.node.kind}"></span>
                        <span class="subnode-name">
                          {sub.node.title || sub.node.tmux_session_name || sub.node.node_key}
                        </span>
                        {#if sub.node.profile_id}
                          <span class="subnode-prof">{sub.node.profile_id}</span>
                        {/if}
                      </div>
                    {/each}
                  </div>
                {/if}
              </div>
            {/each}
          {/if}
        </div>
      </div>
      </div>

      {#if errorText}
        <div class="error-box" role="alert">{errorText}</div>
      {/if}

      <div class="modal-footer">
        <div class="footer-left">
          {#if editingWorkspace}
            {#if confirmDelete}
              <button
                type="button"
                class="btn danger"
                disabled={deleting}
                onclick={handleDelete}
              >
                {deleting ? '删除中...' : '确认删除工作区'}
              </button>
              <button
                type="button"
                class="btn ghost"
                onclick={() => (confirmDelete = false)}
              >
                取消删除
              </button>
            {:else}
              <button
                type="button"
                class="btn ghost danger-text"
                onclick={() => (confirmDelete = true)}
              >
                <Icon name="trash" size={13} />
                <span>删除工作区</span>
              </button>
            {/if}
          {:else}
            <span class="selection-summary">
              已选 {selectedSummary.treeCount} 棵树 · {selectedSummary.nodeCount} 个节点
              {#if selectedSummary.projectCount > 0}
                · 跨 {selectedSummary.projectCount} 个项目
              {/if}
            </span>
          {/if}
        </div>

        <div class="footer-right">
          {#if editingWorkspace}
            <span class="selection-summary compact">
              已选 {selectedSummary.treeCount} 棵树 / {selectedSummary.projectCount} 项目
            </span>
          {/if}
          <button type="button" class="btn" disabled={saving} onclick={close}>
            取消
          </button>
          <button type="submit" class="btn primary" disabled={saving}>
            {saving ? '保存中...' : editingWorkspace ? '保存更改' : '创建工作区'}
          </button>
        </div>
      </div>
    </form>
  </div>
</div>

<style>
  .modal-backdrop {
    position: fixed;
    inset: 0;
    z-index: 220;
    background: var(--backdrop);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 18px;
  }

  .modal-card {
    width: 100%;
    max-width: 660px;
    max-height: 88vh;
    max-height: 88dvh; /* R3-M-12: what a phone shows (vh includes its hidden toolbars) */
    background: var(--surface-panel);
    border-radius: var(--radius-lg);
    box-shadow: var(--shadow-modal);
    display: flex;
    flex-direction: column;
    overflow: hidden;
  }

  .modal-form {
    display: flex;
    flex-direction: column;
    gap: 14px;
    padding: 20px 22px;
    min-height: 0;
    max-height: 88vh;
    max-height: 88dvh; /* R3-M-12: what a phone shows (vh includes its hidden toolbars) */
  }

  .modal-header {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 12px;
    flex-shrink: 0;
  }

  .modal-body {
    flex: 1;
    min-height: 0;
    overflow-y: auto;
    display: flex;
    flex-direction: column;
    gap: 14px;
    padding-right: 2px;
  }

  .modal-header h3 {
    margin: 0;
    font-size: 16px;
    font-weight: 600;
    color: var(--ink-primary);
    letter-spacing: -0.01em;
  }

  .header-sub {
    margin: 4px 0 0;
    font-size: 12.5px;
    color: var(--ink-muted);
    line-height: 1.45;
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
    flex-shrink: 0;
  }

  .close-btn:hover {
    background: var(--surface-hover);
    color: var(--ink-primary);
  }

  .meta-row {
    display: flex;
    gap: 14px;
    align-items: flex-end;
    flex-wrap: wrap;
  }

  .name-field {
    flex: 1;
    min-width: 220px;
  }

  .color-field {
    flex-shrink: 0;
  }

  .field {
    display: flex;
    flex-direction: column;
    gap: 5px;
  }

  .field label,
  .field-label {
    font-size: 12px;
    font-weight: 500;
    color: var(--ink-secondary);
  }

  .field input {
    width: 100%;
    padding: 8px 11px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    color: var(--ink-primary);
    font-size: 13px;
    transition: border-color 0.14s ease;
  }

  .field input:focus {
    outline: none;
    border-color: var(--accent);
  }

  .swatch-row {
    display: flex;
    align-items: center;
    gap: 7px;
    height: 35px;
  }

  .swatch {
    width: 22px;
    height: 22px;
    border-radius: 50%;
    border: 2px solid transparent;
    background: var(--swatch);
    cursor: pointer;
    padding: 0;
    transition: transform 0.12s ease;
  }

  .swatch:hover {
    transform: scale(1.1);
  }

  .swatch.selected {
    border-color: var(--ink-primary);
    box-shadow: 0 0 0 2px var(--surface-panel) inset;
  }

  .defaults-section {
    display: flex;
    flex-direction: column;
    gap: 8px;
    padding: 11px 12px;
    border-radius: var(--radius-md);
    border: 1px solid var(--border-hairline);
    background: var(--surface-inset);
    flex-shrink: 0;
  }

  .defaults-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }

  .defaults-title-group {
    display: flex;
    align-items: baseline;
    gap: 8px;
    flex-wrap: wrap;
  }

  .defaults-hint {
    font-size: 11px;
    color: var(--ink-muted);
  }

  .clear-defaults-btn {
    border: none;
    background: transparent;
    color: var(--ink-muted);
    font-size: 11.5px;
    padding: 2px 6px;
    border-radius: 4px;
    cursor: pointer;
    flex-shrink: 0;
  }

  .clear-defaults-btn:hover {
    background: var(--surface-hover);
    color: var(--ink-primary);
  }

  .defaults-grid {
    display: grid;
    grid-template-columns: minmax(0, 1fr) minmax(0, 1.55fr);
    gap: 10px;
  }

  .defaults-section .field input {
    background: var(--surface-panel);
  }

  .cwd-input-row {
    display: flex;
    gap: 6px;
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
    gap: 4px;
    padding: 0 10px;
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
    max-height: 68px;
    overflow-y: auto;
  }

  .proj-chip {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    border: 1px solid var(--border-hairline);
    background: var(--surface-panel);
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

  @media (max-width: 560px) {
    .defaults-grid {
      grid-template-columns: 1fr;
    }
  }

  .picker-section {
    display: flex;
    flex-direction: column;
    gap: 10px;
    min-height: 0;
    flex: 1 0 auto;
    border-top: 1px solid var(--border-hairline);
    padding-top: 14px;
  }

  .picker-toolbar {
    display: flex;
    gap: 8px;
    align-items: center;
  }

  .search-wrap {
    position: relative;
    flex: 1;
    display: flex;
    align-items: center;
  }

  .search-icon {
    position: absolute;
    left: 10px;
    color: var(--ink-muted);
    pointer-events: none;
    display: inline-flex;
  }

  .search-input {
    width: 100%;
    padding: 7px 10px 7px 31px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    color: var(--ink-primary);
    font-size: 12.5px;
  }

  .search-input:focus {
    outline: none;
    border-color: var(--accent);
  }

  .picker-project-select {
    padding: 7px 10px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    color: var(--ink-primary);
    font-size: 12.5px;
    max-width: 190px;
  }

  .tree-picker-list {
    flex: 1;
    min-height: 150px;
    max-height: 260px;
    overflow-y: auto;
    display: flex;
    flex-direction: column;
    gap: 6px;
    padding-right: 2px;
  }

  .picker-empty {
    padding: 28px 16px;
    text-align: center;
    font-size: 12.5px;
    color: var(--ink-muted);
    background: var(--surface-inset);
    border: 1px dashed var(--border-strong);
    border-radius: var(--radius-md);
  }

  .picker-tree-card {
    display: flex;
    flex-direction: column;
    gap: 6px;
    padding: 9px 11px;
    border-radius: var(--radius-md);
    border: 1px solid var(--border-hairline);
    background: var(--surface-inset);
    cursor: pointer;
    transition:
      border-color 0.12s ease,
      background-color 0.12s ease;
  }

  .picker-tree-card:hover {
    border-color: var(--border-strong);
    background: var(--surface-hover);
  }

  .picker-tree-card.checked {
    border-color: var(--accent-border);
    background: var(--accent-soft);
  }

  .picker-tree-top {
    display: flex;
    align-items: center;
    gap: 10px;
  }

  .check-box {
    width: 18px;
    height: 18px;
    border-radius: 5px;
    border: 1.5px solid var(--border-strong);
    background: var(--surface-panel);
    display: inline-flex;
    align-items: center;
    justify-content: center;
    flex-shrink: 0;
    color: var(--accent-ink);
  }

  .check-box.checked {
    background: var(--accent);
    border-color: var(--accent);
  }

  .picker-tree-meta {
    flex: 1;
    min-width: 0;
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }

  .picker-root-title {
    font-size: 13px;
    font-weight: 500;
    color: var(--ink-primary);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .picker-badges {
    display: flex;
    align-items: center;
    gap: 5px;
    flex-shrink: 0;
  }

  .proj-pill {
    font-size: 11px;
    color: var(--ink-secondary);
    background: var(--surface-chip);
    border-radius: 4px;
    padding: 1px 6px;
    max-width: 110px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .count-pill {
    font-size: 11px;
    color: var(--ink-muted);
    font-variant-numeric: tabular-nums;
  }

  .picker-subnodes {
    display: flex;
    flex-direction: column;
    gap: 3px;
    margin-left: 28px;
    padding-top: 2px;
    border-top: 1px solid var(--border-hairline);
  }

  .subnode-line {
    display: flex;
    align-items: center;
    gap: 6px;
    font-size: 11.5px;
    color: var(--ink-secondary);
  }

  .subnode-elbow {
    color: var(--ink-muted);
    font-family: var(--font-mono);
    font-size: 11px;
  }

  .subnode-dot {
    width: 6px;
    height: 6px;
    border-radius: 50%;
    flex-shrink: 0;
  }

  .subnode-dot.kind-live {
    background: var(--signal-done);
  }

  .subnode-dot.kind-ghost {
    border: 1px dashed var(--ink-muted);
  }

  .subnode-name {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    flex: 1;
    min-width: 0;
  }

  .subnode-prof {
    font-size: 10.5px;
    color: var(--ink-muted);
    flex-shrink: 0;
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
    justify-content: space-between;
    gap: 10px;
    padding-top: 10px;
    border-top: 1px solid var(--border-hairline);
    flex-wrap: wrap;
    flex-shrink: 0;
  }

  .footer-left,
  .footer-right {
    display: flex;
    align-items: center;
    gap: 8px;
  }

  .selection-summary {
    font-size: 12px;
    color: var(--ink-muted);
    font-variant-numeric: tabular-nums;
  }

  .selection-summary.compact {
    margin-right: 4px;
  }

  .btn {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    border: 1px solid var(--border-strong);
    background: var(--surface-chip);
    color: var(--ink-primary);
    border-radius: var(--radius-sm);
    padding: 7px 13px;
    font-size: 12.5px;
    font-weight: 500;
    cursor: pointer;
    transition: background-color 0.12s ease;
  }

  .btn:hover:not(:disabled) {
    background: var(--surface-elevated);
  }

  .btn.ghost {
    border-color: transparent;
    background: transparent;
  }

  .btn.ghost:hover {
    background: var(--surface-hover);
  }

  .btn.danger-text {
    color: var(--signal-danger);
  }

  .btn.primary {
    background: var(--accent);
    border-color: var(--accent);
    color: var(--accent-ink);
    font-weight: 600;
  }

  .btn.primary:hover:not(:disabled) {
    background: var(--accent-hover);
    border-color: var(--accent-hover);
  }

  .btn.danger {
    background: var(--signal-danger);
    border-color: var(--signal-danger);
    color: #fff;
    font-weight: 600;
  }

  .btn:disabled {
    opacity: 0.55;
    cursor: default;
  }
</style>
