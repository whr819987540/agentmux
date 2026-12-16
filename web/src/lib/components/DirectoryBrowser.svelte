<script lang="ts">
  import { onMount } from 'svelte';
  import Icon from './Icon.svelte';
  import { listDirectories } from '../api';
  import type { FsDirEntry, FsDirsResponse, ProjectInfo } from '../types';
  import { isSameDir } from '../utils/workspaceDefaults';

  let {
    selectedCwd = '',
    initialPath = '',
    configuredProjects = [],
    onSelect,
    onConfirmCurrent,
  }: {
    selectedCwd?: string;
    initialPath?: string;
    configuredProjects?: ProjectInfo[];
    onSelect: (displayPath: string, fullPath: string, projectName?: string) => void;
    onConfirmCurrent?: (displayPath: string, fullPath: string, projectName?: string) => void;
  } = $props();

  let browserLoading = $state(false);
  let browserError = $state('');
  let browserFilter = $state('');
  let showHidden = $state(false);
  let fsData = $state<FsDirsResponse | null>(null);
  let browseSeq = 0;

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

  export async function loadDirectory(targetPath?: string): Promise<void> {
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

  function toggleHiddenDirs(): void {
    showHidden = !showHidden;
    void loadDirectory(fsData?.path || selectedCwd.trim() || '');
  }

  function handleSelectEntry(entry: FsDirEntry): void {
    onSelect(entry.display_path, entry.path, entry.project_name);
  }

  function handleEnterEntry(entry: FsDirEntry): void {
    onSelect(entry.display_path, entry.path, entry.project_name);
    void loadDirectory(entry.path);
  }

  function handleUseCurrentDir(): void {
    if (!fsData) return;
    const matched = configuredProjects.find(
      (p) =>
        (p.expanded_path && isSameDir(fsData!.path, p.expanded_path, p.path)) ||
        (p.path && isSameDir(fsData!.display_path, p.path, p.expanded_path)),
    );
    if (onConfirmCurrent) {
      onConfirmCurrent(fsData.display_path, fsData.path, matched?.name);
    } else {
      onSelect(fsData.display_path, fsData.path, matched?.name);
    }
  }

  onMount(() => {
    void loadDirectory(initialPath.trim());
  });
</script>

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
          onkeydown={(e) => {
            if (e.key === 'Enter' && !e.ctrlKey && !e.metaKey) {
              e.preventDefault();
            }
          }}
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
        {@const isChosen = isSameDir(selectedCwd, entry.display_path, entry.path)}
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

<style>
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
    width: 100%;
    padding: 4px 7px 4px 24px;
    font-size: 11.5px;
    border-radius: 5px;
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    color: var(--ink-primary);
  }

  .browser-search input:focus {
    outline: none;
    border-color: var(--accent);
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
</style>
