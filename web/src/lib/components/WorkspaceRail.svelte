<script lang="ts">
  import Icon from './Icon.svelte';
  import { appStore } from '../stores/app.svelte';
  import type { Workspace } from '../types';
  import { longPress } from '../utils/longPress';

  let {
    sidebarCollapsed = false,
    onExpandSidebar,
  }: {
    sidebarCollapsed?: boolean;
    onExpandSidebar: () => void;
  } = $props();

  // R3-H-06: every count below comes from the store's single-pass workspace index; each
  // workspace used to re-walk the whole tree three times per SSE event.
  const outsideActiveWsUnread = $derived.by(() => {
    const activeWs = appStore.activeWorkspace;
    if (!activeWs) return appStore.tree.unread_count;
    const index = appStore.workspaceIndex;
    const total = Math.max(appStore.tree.unread_count, index.totalUnread);
    const inActive = index.byId.get(activeWs.id)?.unread ?? 0;
    return Math.max(0, total - inActive);
  });

  // R3-M-09: the global dot is orange only while a session outside the active workspace waits
  // for input; finished-but-unread sessions alone make it green, as on the workspace icons.
  const outsideActiveWsWaiting = $derived.by(() => {
    const index = appStore.workspaceIndex;
    const activeWs = appStore.activeWorkspace;
    const inActive = activeWs ? (index.byId.get(activeWs.id)?.waitingCount ?? 0) : 0;
    return Math.max(0, index.totalWaiting - inActive);
  });

  function monogram(name: string): string {
    const trimmed = name.trim();
    if (!trimmed) return 'W';
    // Check if CJK characters appear first -> take up to 2 chars; otherwise up to 2 initials
    if (/[\u4e00-\u9fff]/.test(trimmed[0])) {
      return Array.from(trimmed).slice(0, 2).join('');
    }
    const words = trimmed.split(/[\s\-_/]+/).filter(Boolean);
    if (words.length >= 2) {
      return (words[0][0] + words[1][0]).toUpperCase();
    }
    return trimmed.slice(0, 2).toUpperCase();
  }

  function handleSelectAll(): void {
    appStore.selectAllScope('');
    if (sidebarCollapsed) onExpandSidebar();
  }

  function handleSelectWorkspace(ws: Workspace): void {
    appStore.selectWorkspace(ws.id);
    if (sidebarCollapsed) onExpandSidebar();
  }

  function handleWorkspaceContextMenu(e: MouseEvent, ws: Workspace): void {
    e.preventDefault();
    appStore.openEditWorkspaceModal(ws.id);
  }
</script>

<nav class="scope-rail" aria-label="视图与工作区切换">
  <div class="rail-top">
    <button
      type="button"
      class="rail-item brand-item"
      class:active={!appStore.activeWorkspaceId}
      title="全部会话与项目视图"
      onclick={handleSelectAll}
    >
      <span class="active-bar"></span>
      <span class="rail-glyph">
        <Icon name="logo" size={19} strokeWidth={1.7} />
      </span>
      {#if outsideActiveWsUnread > 0}
        <span
          class="rail-dot"
          class:dot-waiting={outsideActiveWsWaiting > 0}
          class:dot-done={outsideActiveWsWaiting === 0}
          title={appStore.activeWorkspaceId
            ? `其他会话中有 ${outsideActiveWsUnread} 个等待输入或未读`
            : `${outsideActiveWsUnread} 个会话等待输入或未读`}
        ></span>
      {/if}
    </button>

    <div class="rail-divider"></div>

    <div class="ws-stack" role="list" aria-label="自定义工作区">
      {#each appStore.workspaces as ws (ws.id)}
        {@const isActive = appStore.activeWorkspaceId === ws.id}
        {@const summary = appStore.workspaceIndex.byId.get(ws.id)}
        {@const unread = summary?.unread ?? 0}
        {@const waiting = summary?.waiting ?? false}
        {@const waitingCount = summary?.waitingCount ?? 0}
        {@const treeCount = summary?.roots.length ?? 0}
        {@const defaultHint = [ws.default_project, ws.default_cwd].filter(Boolean).join(' · ')}
        <button
          type="button"
          class="rail-item ws-item"
          class:active={isActive}
          style="--ws-color: {ws.color || '#6e8efb'}"
          title="{ws.name}{defaultHint ? ` · ${defaultHint}` : ''}（{treeCount} 棵活跃树 · {appStore.touchInput ? '长按' : '右键'}编辑）"
          onclick={() => handleSelectWorkspace(ws)}
          oncontextmenu={(e) => handleWorkspaceContextMenu(e, ws)}
          use:longPress={{
            enabled: appStore.touchInput,
            onLongPress: () => appStore.openEditWorkspaceModal(ws.id),
          }}
        >
          <span class="active-bar"></span>
          <span class="ws-monogram">{monogram(ws.name)}</span>
          {#if unread > 0}
            <span
              class="rail-dot"
              class:dot-waiting={waiting}
              class:dot-done={!waiting}
              title="{waitingCount} 个等待输入，{unread - waitingCount} 个未读"
            ></span>
          {/if}
        </button>
      {/each}

      <button
        type="button"
        class="rail-item add-ws-item"
        title="新建工作区（跨项目组合会话树）"
        onclick={() => appStore.openCreateWorkspaceModal(null)}
      >
        <Icon name="plus" size={16} strokeWidth={1.8} />
      </button>
    </div>
  </div>

  <div class="rail-bottom">
    {#if sidebarCollapsed}
      <button
        type="button"
        class="rail-util"
        title="展开会话侧边栏{appStore.shortcuts.toggle_sidebar ? ` (${appStore.getShortcutLabel('toggle_sidebar')})` : ''}"
        onclick={onExpandSidebar}
      >
        <Icon name="panel-open" size={16} />
      </button>
    {/if}

    <button
      type="button"
      class="rail-util"
      title={appStore.preferences.theme === 'dark' ? '切换浅色外观' : '切换深色外观'}
      onclick={() => void appStore.toggleTheme()}
    >
      <Icon name={appStore.preferences.theme === 'dark' ? 'sun' : 'moon'} size={16} />
    </button>

    <button
      type="button"
      class="rail-util"
      title="驾驶舱设置"
      aria-label="设置"
      onclick={() => appStore.openSettings()}
    >
      <Icon name="settings" size={16} />
    </button>
  </div>
</nav>

<style>
  .scope-rail {
    width: 52px;
    height: 100%;
    flex-shrink: 0;
    background: var(--surface-rail);
    border-right: 1px solid var(--border-hairline);
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: space-between;
    padding: 10px 0 12px;
    user-select: none;
  }

  .rail-top {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 8px;
    width: 100%;
    min-height: 0;
    flex: 1;
  }

  .ws-stack {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 8px;
    width: 100%;
    overflow-y: auto;
    scrollbar-width: none;
    padding: 2px 0;
  }

  .ws-stack::-webkit-scrollbar {
    display: none;
  }

  .rail-divider {
    width: 22px;
    height: 1px;
    background: var(--border-strong);
    margin: 2px 0;
    flex-shrink: 0;
  }

  .rail-item {
    position: relative;
    width: 36px;
    height: 36px;
    border-radius: 10px;
    border: 1px solid transparent;
    background: transparent;
    color: var(--ink-secondary);
    display: inline-flex;
    align-items: center;
    justify-content: center;
    cursor: pointer;
    padding: 0;
    flex-shrink: 0;
    transition:
      background-color 0.14s ease,
      border-color 0.14s ease,
      color 0.14s ease;
  }

  .rail-item:hover {
    background: var(--surface-hover);
    color: var(--ink-primary);
  }

  .active-bar {
    position: absolute;
    left: -8px;
    top: 50%;
    transform: translateY(-50%) scaleY(0);
    width: 3px;
    height: 18px;
    border-radius: 0 3px 3px 0;
    background: var(--ws-color, var(--accent));
    transition: transform 0.16s ease;
  }

  .rail-item.active .active-bar {
    transform: translateY(-50%) scaleY(1);
  }

  .brand-item.active {
    background: var(--accent-soft);
    border-color: var(--accent-border);
    color: var(--accent);
  }

  .ws-item {
    background: color-mix(in srgb, var(--ws-color) 11%, transparent);
    border-color: color-mix(in srgb, var(--ws-color) 24%, transparent);
    color: var(--ws-color);
  }

  .ws-item:hover {
    background: color-mix(in srgb, var(--ws-color) 18%, transparent);
    border-color: color-mix(in srgb, var(--ws-color) 42%, transparent);
    color: var(--ws-color);
  }

  .ws-item.active {
    background: color-mix(in srgb, var(--ws-color) 22%, transparent);
    border-color: var(--ws-color);
    color: var(--ink-primary);
  }

  .ws-monogram {
    font-size: 11.5px;
    font-weight: 700;
    letter-spacing: -0.02em;
    line-height: 1;
  }

  .add-ws-item {
    border: 1px dashed var(--border-strong);
    color: var(--ink-muted);
  }

  .add-ws-item:hover {
    border-style: solid;
    border-color: var(--accent-border);
    color: var(--accent);
    background: var(--accent-soft);
  }

  .rail-dot {
    position: absolute;
    top: -2px;
    right: -2px;
    width: 9px;
    height: 9px;
    border-radius: 50%;
    border: 2px solid var(--surface-rail);
  }

  .rail-dot.dot-waiting {
    background: var(--signal-waiting);
  }

  .rail-dot.dot-done {
    background: var(--signal-done);
  }

  .rail-bottom {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 6px;
    padding-top: 8px;
    border-top: 1px solid var(--border-hairline);
    width: 100%;
  }

  .rail-util {
    width: 34px;
    height: 34px;
    border-radius: 8px;
    border: none;
    background: transparent;
    color: var(--ink-muted);
    display: inline-flex;
    align-items: center;
    justify-content: center;
    cursor: pointer;
    transition:
      background-color 0.12s ease,
      color 0.12s ease;
  }

  .rail-util:hover {
    background: var(--surface-hover);
    color: var(--ink-primary);
  }

  /* R3-M-12: a long press edits the workspace; no iOS callout or text selection on it. */
  @media (pointer: coarse) {
    .rail-item,
    .rail-util {
      -webkit-touch-callout: none;
      -webkit-user-select: none;
      user-select: none;
    }

    .rail-util {
      width: 40px;
      height: 40px;
    }
  }
</style>
