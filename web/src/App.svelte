<script lang="ts">
  import { onDestroy, onMount } from 'svelte';
  import AuthGate from './lib/components/AuthGate.svelte';
  import Icon from './lib/components/Icon.svelte';
  import LazyLoadError from './lib/components/LazyLoadError.svelte';
  import SidebarDrawer from './lib/components/SidebarDrawer.svelte';
  import TopStatusBar from './lib/components/TopStatusBar.svelte';
  import TreeSidebar from './lib/components/TreeSidebar.svelte';
  import WorkspaceRail from './lib/components/WorkspaceRail.svelte';
  // R3-L-21: the terminal (xterm), ghost transcript (marked), and dialogs are split out of the main bundle.
  import {
    loadGhostCard,
    loadModals,
    loadNotePane,
    loadTerminalPane,
    prefetchAppChunks,
  } from './lib/lazyComponents';
  import { appStore } from './lib/stores/app.svelte';
  import type { TreeNode } from './lib/types';
  import { SHORTCUT_ACTION_MAP, formatShortcutLabel, handleGlobalShortcut } from './lib/utils/shortcuts';
  import {
    handleBrowserNavigationKeyEvent,
    handleMouseNavigationEvent,
  } from './lib/utils/mouseNavigation';
  import { modalShell } from './lib/utils/modalShell';
  import { guardStrayDrop } from './lib/utils/strayDrop';
  import { attentionLevel, buildAttentionFavicon, formatAttentionTitle } from './lib/utils/attention';
  import {
    hasDesktopBridge,
    subscribeDesktopChannelStatus,
    subscribeDesktopUpdateStatus,
  } from './lib/utils/desktopBridge';
  import { watchLayoutMedia } from './lib/utils/responsiveLayout';
  import { installViewportFit } from './lib/utils/viewportFit';

  let killConfirmNode = $state<TreeNode | null>(null);
  let killing = $state(false);

  $effect(() => {
    appStore.killConfirmOpen = Boolean(killConfirmNode);
  });

  // R3-L-21: fetch the split chunks once signed in, so opening a terminal or a dialog does not
  // wait for the network. The login screen never loads them.
  let chunksPrefetched = false;
  $effect(() => {
    if (appStore.authAuthenticated && !chunksPrefetched) {
      chunksPrefetched = true;
      prefetchAppChunks();
    }
  });

  // R3-L-10: the tab title and icon say how many sessions wait for input / are unread, so a
  // background tab still shows that something needs attention.
  $effect(() => {
    const counts = appStore.authAuthenticated
      ? appStore.attentionCounts
      : { waiting: 0, unread: 0 };
    document.title = formatAttentionTitle(counts);
    setFavicon(buildAttentionFavicon(attentionLevel(counts)));
  });

  let faviconHref = '';
  function setFavicon(href: string): void {
    if (href === faviconHref) return;
    faviconHref = href;
    let link = document.querySelector<HTMLLinkElement>('link[rel="icon"]');
    if (!link) {
      link = document.createElement('link');
      link.rel = 'icon';
      document.head.appendChild(link);
    }
    link.type = 'image/svg+xml';
    link.href = href;
  }

  // R3-M-26: root classes the tree's infinite animations key off (see TreeNodeItem.svelte).
  $effect(() => {
    const root = document.documentElement;
    root.classList.toggle('motion-paused', appStore.treeMotionPaused);
    root.classList.toggle('window-inactive', !appStore.windowActive);
  });

  function handleGlobalKeyDown(ev: KeyboardEvent): void {
    if (appStore.authLocked) {
      return;
    }
    handleBrowserNavigationKeyEvent(
      ev,
      {
        onBack: () => void appStore.navigateBack(),
        onForward: () => void appStore.navigateForward(),
      },
      { disabled: appStore.hasBlockingModalOpen },
    );
    if (ev.defaultPrevented) {
      return;
    }
    handleGlobalShortcut(ev, appStore.shortcuts, appStore.buildShortcutHandlers(), {
      disabled: appStore.hasBlockingModalOpen,
    });
  }

  function handleMouseNavigation(ev: MouseEvent): void {
    handleMouseNavigationEvent(
      ev,
      {
        onBack: () => void appStore.navigateBack(),
        onForward: () => void appStore.navigateForward(),
      },
      {
        locked: appStore.authLocked,
        disabled: appStore.hasBlockingModalOpen,
      },
    );
  }

  let deletingNote = $state(false);
  let deletingFolder = $state(false);

  async function confirmDeleteNote(): Promise<void> {
    deletingNote = true;
    try {
      await appStore.confirmDeleteNote();
    } finally {
      deletingNote = false;
    }
  }

  async function confirmDeleteFolder(): Promise<void> {
    deletingFolder = true;
    try {
      await appStore.confirmDeleteFolder();
    } finally {
      deletingFolder = false;
    }
  }

  async function confirmKill(): Promise<void> {
    if (!killConfirmNode) return;
    killing = true;
    try {
      const ok = await appStore.killNode(killConfirmNode);
      if (ok) {
        killConfirmNode = null;
      }
    } finally {
      killing = false;
    }
  }

  // Dropping a file or a link anywhere outside a handler would navigate the page (or the
  // desktop webview, whose native drop handler is disabled to allow tree drag & drop)
  // away. Links dropped into a text field keep their default (inserting the URL).
  function blockStrayFileDrop(ev: DragEvent): void {
    guardStrayDrop(ev);
  }

  // R3-H-04 (Web): follow the desktop client's notification channel (no-op in a browser).
  let stopDesktopChannel: (() => void) | null = null;
  // One-click update: follow the desktop client's own updater (no-op in a browser).
  let stopDesktopUpdate: (() => void) | null = null;
  // R3-M-12: phone / tablet layout and the iOS soft keyboard.
  let stopLayoutMedia: (() => void) | null = null;
  let stopViewportFit: (() => void) | null = null;
  let destroyed = false;

  function handleNotificationPermissionRecheck(): void {
    if (!document.hidden) appStore.syncBrowserNotificationPermission();
  }

  onMount(() => {
    stopLayoutMedia = watchLayoutMedia((media) => appStore.setLayoutMedia(media));
    stopViewportFit = installViewportFit();
    window.addEventListener('keydown', handleGlobalKeyDown);
    window.addEventListener('mousedown', handleMouseNavigation, true);
    window.addEventListener('mouseup', handleMouseNavigation, true);
    window.addEventListener('auxclick', handleMouseNavigation, true);
    window.addEventListener('dragover', blockStrayFileDrop);
    window.addEventListener('drop', blockStrayFileDrop);
    document.addEventListener('visibilitychange', handleNotificationPermissionRecheck);
    void subscribeDesktopChannelStatus((status) => {
      appStore.desktopChannel = status;
    }).then((stop) => {
      if (destroyed) stop();
      else stopDesktopChannel = stop;
    });
    appStore.desktopBridge = hasDesktopBridge();
    void subscribeDesktopUpdateStatus((snap) => appStore.setDesktopUpdate(snap)).then((stop) => {
      if (destroyed) stop();
      else stopDesktopUpdate = stop;
    });
  });

  onDestroy(() => {
    destroyed = true;
    stopLayoutMedia?.();
    stopViewportFit?.();
    stopDesktopChannel?.();
    stopDesktopChannel = null;
    stopDesktopUpdate?.();
    stopDesktopUpdate = null;
    appStore.desktopChannel = null;
    document.removeEventListener('visibilitychange', handleNotificationPermissionRecheck);
    document.title = formatAttentionTitle({ waiting: 0, unread: 0 });
    document.documentElement.classList.remove('motion-paused', 'window-inactive');
    window.removeEventListener('keydown', handleGlobalKeyDown);
    window.removeEventListener('mousedown', handleMouseNavigation, true);
    window.removeEventListener('mouseup', handleMouseNavigation, true);
    window.removeEventListener('auxclick', handleMouseNavigation, true);
    window.removeEventListener('dragover', blockStrayFileDrop);
    window.removeEventListener('drop', blockStrayFileDrop);
    appStore.disconnectSSE();
  });
</script>

{#snippet sessionList(overlay: boolean)}
  <WorkspaceRail
    sidebarCollapsed={!appStore.sidebarShown}
    onExpandSidebar={() => appStore.setSidebarCollapsed(false)}
  />

  <TreeSidebar
    width={overlay ? 320 : appStore.sidebarWidth}
    {overlay}
    collapsed={!appStore.sidebarShown}
    onToggleCollapse={() => appStore.toggleSidebar()}
    onResizeWidth={(w) => appStore.setSidebarWidth(w)}
    onResizeEnd={() => appStore.setSidebarWidth(appStore.sidebarWidth, true)}
    onRequestKill={(node) => (killConfirmNode = node)}
  />
{/snippet}

<AuthGate>
  <div class="cockpit-shell">
    {#if appStore.narrowLayout}
      <!-- R3-M-12: on a phone (or a touch tablet in portrait) the rail and the sidebar are a
           drawer over the terminal instead of 372 px beside it. -->
      {#if appStore.sidebarDrawerOpen}
        <SidebarDrawer onClose={() => appStore.setSidebarCollapsed(true)}>
          {@render sessionList(true)}
        </SidebarDrawer>
      {/if}
    {:else}
      {@render sessionList(false)}
    {/if}

    <main class="main-pane">
      <TopStatusBar onRequestKill={(node) => (killConfirmNode = node)} />

      {#if appStore.showUpdatePromptBanner && appStore.updateStatus}
        <div class="update-strip" role="status">
          <div class="update-strip-text">
            <Icon name="download" size={14} />
            <span>
              发现新版本 <strong>{appStore.updateStatus.latest_version}</strong>（当前
              {appStore.updateStatus.current_version}）{appStore.oneClickCoversBoth
                ? '，服务端与桌面客户端可一键同时更新'
                : ''}，是否立即更新？
            </span>
          </div>
          <div class="update-strip-actions">
            <button
              type="button"
              class="update-strip-btn primary"
              onclick={() => appStore.openUpdateModal()}
            >
              查看并更新
            </button>
            <button
              type="button"
              class="update-strip-btn"
              onclick={() => void appStore.skipLatestUpdate()}
            >
              跳过此版本
            </button>
            <button
              type="button"
              class="update-strip-close"
              aria-label="稍后提醒"
              title="稍后提醒"
              onclick={() => appStore.dismissUpdateBanner()}
            >
              <Icon name="x" size={14} />
            </button>
          </div>
        </div>
      {/if}

      {#if appStore.showRecoveryBanner}
        <div class="recovery-strip" role="status" data-testid="recovery-banner">
          <div class="update-strip-text">
            <Icon name="alert-triangle" size={14} />
            <span>
              有 <strong>{appStore.recoverableSessions.length}</strong>
              个会话在 tmux 服务器停止时丢失，可以恢复（只恢复 Agent 所在的 pane，其他窗口 / pane 和滚动历史不会恢复）。
            </span>
          </div>
          <div class="update-strip-actions">
            <button
              type="button"
              class="update-strip-btn primary"
              disabled={appStore.recoveryBusy}
              onclick={() => void appStore.restoreRecoverableSessions({ all: true })}
            >
              {appStore.recoveryBusy ? '恢复中...' : '全部恢复'}
            </button>
            <button
              type="button"
              class="update-strip-btn"
              disabled={appStore.recoveryBusy}
              onclick={() => appStore.openRecoveryModal()}
            >
              选择恢复...
            </button>
            <button
              type="button"
              class="update-strip-close"
              aria-label="暂不恢复"
              title="暂不恢复（可在侧边栏底部「可恢复」重新打开）"
              onclick={() => appStore.dismissRecoveryBanner()}
            >
              <Icon name="x" size={14} />
            </button>
          </div>
        </div>
      {/if}

      {#if appStore.showNotificationPrompt}
        <!-- R3-L-10: browser notifications are on in the settings but were never granted. -->
        <div class="notify-strip" role="status" data-testid="notification-prompt">
          <div class="update-strip-text">
            <Icon name="bell" size={14} />
            <span>
              有会话在等待输入。允许浏览器通知后，页面在后台时也会弹出提醒。
            </span>
          </div>
          <div class="update-strip-actions">
            <button
              type="button"
              class="update-strip-btn primary"
              onclick={() => void appStore.requestBrowserNotifications()}
            >
              允许通知
            </button>
            <button
              type="button"
              class="update-strip-close"
              aria-label="不再提示"
              title="不再提示（之后可在「设置 → 会话派生与提醒」中授权）"
              onclick={() => appStore.dismissNotificationPrompt()}
            >
              <Icon name="x" size={14} />
            </button>
          </div>
        </div>
      {/if}

      {#if appStore.shortcutDefaultsNotice.length > 0}
        <!-- R3-M-06: once per browser, the defaults that moved off the terminal's keys. -->
        <div class="notify-strip" role="status" data-testid="shortcut-defaults-notice">
          <div class="update-strip-text">
            <Icon name="keyboard" size={14} />
            <span>
              快捷键默认值已改为不占用终端按键的组合：
              {#each appStore.shortcutDefaultsNotice as id, i (id)}
                {#if i > 0}、{/if}{SHORTCUT_ACTION_MAP[id].label}
                <kbd>{formatShortcutLabel(appStore.shortcuts[id])}</kbd>
              {/each}
              。原来的 Ctrl+B（tmux 前缀）、Ctrl+P、Alt+方向键、Alt+N 已交还给终端；想用回旧键位可在设置中修改。
            </span>
          </div>
          <div class="update-strip-actions">
            <button
              type="button"
              class="update-strip-btn primary"
              onclick={() => {
                appStore.dismissShortcutDefaultsNotice();
                appStore.openShortcutsHelp();
              }}
            >
              查看快捷键
            </button>
            <button
              type="button"
              class="update-strip-close"
              aria-label="知道了"
              title="知道了"
              onclick={() => appStore.dismissShortcutDefaultsNotice()}
            >
              <Icon name="x" size={14} />
            </button>
          </div>
        </div>
      {/if}

      {#if appStore.actionError}
        <div class="error-strip">
          <span>{appStore.actionError}</span>
          <button
            type="button"
            aria-label="关闭错误提示"
            onclick={() => (appStore.actionError = '')}
          >
            <Icon name="x" size={14} />
          </button>
        </div>
      {/if}

      {#if appStore.selectedNoteId}
        <!-- A Markdown note hanging under a session: one editor instance per note. -->
        {#key appStore.selectedNoteId}
          {#await loadNotePane() then NotePane}
            <NotePane noteId={appStore.selectedNoteId} />
          {:catch}
            <LazyLoadError what="笔记组件" inline />
          {/await}
        {/key}
      {:else if appStore.selectedNode?.kind === 'live' && appStore.selectedTmuxSessionID}
        <!-- Not mounted while a held shortcut only passes over the session. -->
        {#if !appStore.terminalMountDeferred}
          <!-- R3-M-04: keyed on the session identity, not just `$N` (reused after a tmux restart). -->
          {#key appStore.terminalSessionKey}
            {#await loadTerminalPane() then TerminalPane}
              <TerminalPane
                tmuxSessionId={appStore.selectedTmuxSessionID}
                tmuxCreatedAt={appStore.selectedTmuxCreatedAt}
              />
            {:catch}
              <LazyLoadError what="终端组件" inline />
            {/await}
          {/key}
        {/if}
      {:else if appStore.selectedNode?.kind === 'ghost'}
        {#await loadGhostCard() then GhostCard}
          <GhostCard node={appStore.selectedNode} />
        {:catch}
          <LazyLoadError what="会话记录组件" inline />
        {/await}
      {:else if !appStore.treeReady}
        <!-- R3-L-11: nothing is selected yet because the sessions are still loading. -->
        <div class="empty-focus" data-testid="main-loading">
          <div class="empty-stage">
            {#if appStore.treeLoadError}
              <p class="load-error-text">{appStore.treeLoadError}</p>
              <button type="button" class="cta-btn" onclick={() => void appStore.refreshTree(false)}>
                <Icon name="refresh" size={14} />
                <span>重试</span>
              </button>
            {:else}
              <p>正在加载会话…</p>
            {/if}
          </div>
        </div>
      {:else}
        <div class="empty-focus">
          <div class="empty-stage">
            <div class="empty-emblem">
              <Icon name="logo" size={28} strokeWidth={1.6} />
            </div>
            <h2>
              {appStore.activeWorkspace
                ? appStore.activeWorkspace.name
                : 'AgentMux 终端驾驶舱'}
            </h2>
            <p>
              {#if appStore.activeWorkspace && appStore.workspaceScopedRoots.length === 0}
                当前工作区尚未加入任何会话树。你可以跨项目勾选已有会话树拉入，或直接在此新建会话。
              {:else if appStore.narrowLayout}
                点左上角的会话列表按钮选择任意活跃终端或历史骨架节点，也可以创建新的根会话或跨项目工作区。
              {:else}
                从左侧选择任意活跃终端或历史骨架节点，也可以创建新的根会话或跨项目工作区。
              {/if}
            </p>
            <div class="empty-cta-row">
              {#if appStore.activeWorkspace}
                <button
                  type="button"
                  class="cta-btn primary"
                  onclick={() =>
                    appStore.activeWorkspace &&
                    appStore.openEditWorkspaceModal(appStore.activeWorkspace.id)}
                >
                  <Icon name="folder-plus" size={14} />
                  <span>拉入会话树</span>
                </button>
                <button
                  type="button"
                  class="cta-btn"
                  onclick={() => appStore.openDeriveModal(null)}
                >
                  <Icon name="plus" size={14} />
                  <span>新建根会话</span>
                </button>
              {:else}
                <button
                  type="button"
                  class="cta-btn primary"
                  onclick={() => appStore.openDeriveModal(null)}
                >
                  <Icon name="plus" size={14} />
                  <span>新建根会话</span>
                </button>
                <button
                  type="button"
                  class="cta-btn"
                  onclick={() => appStore.openCreateWorkspaceModal(null)}
                >
                  <Icon name="folder-plus" size={14} />
                  <span>新建工作区</span>
                </button>
              {/if}
            </div>
            <div class="shortcut-row">
              {#if appStore.shortcuts.jump_urgent}
                <span>
                  按 <kbd>{appStore.getShortcutLabel('jump_urgent')}</kbd> 跳到下一个提醒（等待输入优先）
                </span>
              {/if}
              {#if appStore.shortcuts.quick_switch}
                <span class="shortcut-sep">·</span>
                <span><kbd>{appStore.getShortcutLabel('quick_switch')}</kbd> 快速切换终端</span>
              {/if}
              {#if appStore.shortcuts.toggle_sidebar}
                <span class="shortcut-sep">·</span>
                <span><kbd>{appStore.getShortcutLabel('toggle_sidebar')}</kbd> 折叠侧边栏</span>
              {/if}
              {#if appStore.shortcuts.toggle_project_tags}
                <span class="shortcut-sep">·</span>
                <span><kbd>{appStore.getShortcutLabel('toggle_project_tags')}</kbd> 显隐项目名</span>
              {/if}
              {#if appStore.shortcuts.font_zoom_in || appStore.shortcuts.font_zoom_out}
                <span class="shortcut-sep">·</span>
                <span>
                  <kbd>{appStore.getShortcutLabel('font_zoom_in')}</kbd> /
                  <kbd>{appStore.getShortcutLabel('font_zoom_out')}</kbd> 缩放字号
                </span>
              {/if}
              {#if appStore.shortcuts.new_project_terminal}
                <span class="shortcut-sep">·</span>
                <span>
                  <kbd>{appStore.getShortcutLabel('new_project_terminal')}</kbd> 同项目新建终端
                </span>
              {/if}
              <span class="shortcut-sep">·</span>
              <button type="button" class="shortcut-link" onclick={() => appStore.openShortcutsHelp()}>
                全部快捷键
              </button>
            </div>
          </div>
        </div>
      {/if}
    </main>
  </div>

  {#if appStore.deriveModalOpen}
    {#await loadModals() then M}
      <M.DeriveModal parent={appStore.deriveParentNode} />
    {:catch}
      <LazyLoadError what="对话框" />
    {/await}
  {/if}

  {#if appStore.workspaceModalOpen}
    {#await loadModals() then M}
      <M.WorkspaceModal />
    {:catch}
      <LazyLoadError what="对话框" />
    {/await}
  {/if}

  {#if appStore.settingsModalOpen}
    {#await loadModals() then M}
      <M.SettingsModal />
    {:catch}
      <LazyLoadError what="对话框" />
    {/await}
  {/if}

  {#if appStore.updateModalOpen}
    {#await loadModals() then M}
      <M.UpdateModal />
    {:catch}
      <LazyLoadError what="对话框" />
    {/await}
  {/if}

  {#if appStore.reparentTargetNode}
    {#await loadModals() then M}
      <M.ReparentModal childNode={appStore.reparentTargetNode} />
    {:catch}
      <LazyLoadError what="对话框" />
    {/await}
  {/if}

  {#if appStore.relationDrop}
    {#await loadModals() then M}
      <M.RelationDropModal source={appStore.relationDrop.source} target={appStore.relationDrop.target} />
    {:catch}
      <LazyLoadError what="对话框" />
    {/await}
  {/if}

  {#if appStore.folderModal}
    {#await loadModals() then M}
      <M.FolderModal state={appStore.folderModal} />
    {:catch}
      <LazyLoadError what="对话框" />
    {/await}
  {/if}

  {#if appStore.folderDropConfirm}
    {#await loadModals() then M}
      <M.FolderDropModal pending={appStore.folderDropConfirm} />
    {:catch}
      <LazyLoadError what="对话框" />
    {/await}
  {/if}

  {#if appStore.renameTargetNode}
    {#await loadModals() then M}
      <M.RenameModal node={appStore.renameTargetNode} />
    {:catch}
      <LazyLoadError what="对话框" />
    {/await}
  {/if}

  {#if appStore.projectTargetNode}
    {#await loadModals() then M}
      <M.ProjectModal node={appStore.projectTargetNode} />
    {:catch}
      <LazyLoadError what="对话框" />
    {/await}
  {/if}

  {#if appStore.reviveTargetNode}
    {#await loadModals() then M}
      <M.ReviveModal node={appStore.reviveTargetNode} />
    {:catch}
      <LazyLoadError what="对话框" />
    {/await}
  {/if}

  {#if appStore.recoveryModalOpen}
    {#await loadModals() then M}
      <M.RecoveryModal />
    {:catch}
      <LazyLoadError what="对话框" />
    {/await}
  {/if}

  {#if appStore.quickSwitchOpen}
    {#await loadModals() then M}
      <M.QuickSwitchModal />
    {:catch}
      <LazyLoadError what="对话框" />
    {/await}
  {/if}

  {#if appStore.shortcutsHelpOpen}
    {#await loadModals() then M}
      <M.ShortcutsModal />
    {:catch}
      <LazyLoadError what="对话框" />
    {/await}
  {/if}

  {#if appStore.activeInactiveTreePrompt}
    {#await loadModals() then M}
      <M.InactiveTreePromptModal
        entry={appStore.activeInactiveTreePrompt}
        totalPending={appStore.pendingInactiveWorkspaceTrees.length}
      />
    {:catch}
      <LazyLoadError what="对话框" />
    {/await}
  {/if}

  {#if appStore.folderDeleteTarget}
    <div
      class="modal-backdrop"
      role="presentation"
      use:modalShell={{
        onClose: () => appStore.cancelDeleteFolder(),
        canClose: () => !deletingFolder,
      }}
    >
      <!-- svelte-ignore a11y_click_events_have_key_events -->
      <div
        class="confirm-card"
        onclick={(e) => e.stopPropagation()}
        role="alertdialog"
        aria-modal="true"
        aria-labelledby="folder-delete-title"
        tabindex="-1"
        data-testid="folder-delete-confirm"
      >
        <h3 id="folder-delete-title">删除文件夹？</h3>
        <p>
          将删除文件夹 <strong>{appStore.folderDeleteTarget.name}</strong>。文件夹内的会话和子文件夹不会被关闭或删除，将自动移至上一级。
        </p>
        <div class="confirm-actions">
          <button
            type="button"
            class="btn"
            data-autofocus
            onclick={() => appStore.cancelDeleteFolder()}
            disabled={deletingFolder}
          >
            取消
          </button>
          <button
            type="button"
            class="btn danger"
            data-testid="folder-delete-confirm-btn"
            onclick={confirmDeleteFolder}
            disabled={deletingFolder}
          >
            {deletingFolder ? '删除中...' : '确认删除'}
          </button>
        </div>
      </div>
    </div>
  {/if}

  {#if appStore.noteDeleteTarget}
    <div
      class="modal-backdrop"
      role="presentation"
      use:modalShell={{ onClose: () => (appStore.noteDeleteTarget = null), canClose: () => !deletingNote }}
    >
      <!-- svelte-ignore a11y_click_events_have_key_events -->
      <div
        class="confirm-card"
        onclick={(e) => e.stopPropagation()}
        role="alertdialog"
        aria-modal="true"
        aria-labelledby="note-delete-title"
        tabindex="-1"
        data-testid="note-delete-confirm"
      >
        <h3 id="note-delete-title">删除这篇笔记？</h3>
        <p>
          将永久删除笔记
          <strong>{appStore.noteDeleteTarget.title || '未命名笔记'}</strong>，无法恢复。需要保留可先「导出 .md」。
        </p>
        <div class="confirm-actions">
          <button
            type="button"
            class="btn"
            data-autofocus
            onclick={() => (appStore.noteDeleteTarget = null)}
            disabled={deletingNote}
          >
            取消
          </button>
          <button type="button" class="btn danger" onclick={confirmDeleteNote} disabled={deletingNote}>
            {deletingNote ? '删除中...' : '确认删除'}
          </button>
        </div>
      </div>
    </div>
  {/if}

  {#if killConfirmNode}
    <!-- R3-L-12: focus starts on 取消 (Enter cancels; Tab reaches 确认销毁) and returns to
         the terminal afterwards; no closing while the kill is in flight. -->
    <div
      class="modal-backdrop"
      role="presentation"
      use:modalShell={{ onClose: () => (killConfirmNode = null), canClose: () => !killing }}
    >
      <!-- svelte-ignore a11y_click_events_have_key_events -->
      <div
        class="confirm-card"
        onclick={(e) => e.stopPropagation()}
        role="alertdialog"
        aria-modal="true"
        aria-labelledby="kill-confirm-title"
        tabindex="-1"
      >
        <h3 id="kill-confirm-title">销毁这个 tmux 终端？</h3>
        <p>
          将执行 <code>tmux kill-session</code> 结束
          <strong>{killConfirmNode.title || killConfirmNode.tmux_session_name}</strong>
          (<code>{killConfirmNode.tmux_session_id}</code>)。会话历史仍会保留在 AgentsView 中。
        </p>
        <div class="confirm-actions">
          <button
            type="button"
            class="btn"
            data-autofocus
            onclick={() => (killConfirmNode = null)}
            disabled={killing}
          >
            取消
          </button>
          <button
            type="button"
            class="btn danger"
            onclick={confirmKill}
            disabled={killing}
          >
            {killing ? '销毁中...' : '确认销毁'}
          </button>
        </div>
      </div>
    </div>
  {/if}

  {#if appStore.toastMessage}
    <div
      class="toast-pill"
      class:above-keybar={appStore.touchInput || appStore.narrowLayout}
      role="status"
    >
      <span>{appStore.toastMessage}</span>
      {#if appStore.toastAction}
        <button
          type="button"
          class="toast-action"
          data-testid="toast-action"
          onclick={() => appStore.runToastAction()}
        >
          {appStore.toastAction.label}
        </button>
      {/if}
    </div>
  {/if}
</AuthGate>

<style>
  .cockpit-shell {
    display: flex;
    width: 100%;
    height: 100%;
    overflow: hidden;
    background: var(--surface-canvas);
  }

  .main-pane {
    flex: 1;
    min-width: 0;
    height: 100%;
    display: flex;
    flex-direction: column;
    overflow: hidden;
  }

  .error-strip {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 7px 14px;
    font-size: 12.5px;
    color: var(--signal-danger);
    background: var(--signal-danger-bg);
    border-bottom: 1px solid var(--signal-danger-border);
  }

  .error-strip button {
    border: none;
    background: transparent;
    color: inherit;
    cursor: pointer;
    display: inline-flex;
    padding: 2px;
  }

  .update-strip {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    padding: 7px 14px;
    font-size: 12.5px;
    color: var(--ink-primary);
    background: var(--accent-soft);
    border-bottom: 1px solid var(--accent-border);
  }

  .notify-strip {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    padding: 7px 14px;
    font-size: 12.5px;
    color: var(--ink-primary);
    background: var(--signal-waiting-bg);
    border-bottom: 1px solid var(--signal-waiting-border);
  }

  .empty-stage p.load-error-text {
    color: var(--signal-danger);
  }

  .recovery-strip {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    padding: 7px 14px;
    font-size: 12.5px;
    color: var(--ink-primary);
    background: color-mix(in srgb, #d97706 12%, var(--surface-panel));
    border-bottom: 1px solid color-mix(in srgb, #d97706 36%, transparent);
  }

  /* R3-M-12: on a phone the banner text gets the full width; the buttons go below it. */
  @media (max-width: 767px) {
    .update-strip,
    .recovery-strip,
    .notify-strip {
      flex-wrap: wrap;
      row-gap: 6px;
      padding: 7px 12px;
    }

    .update-strip-text {
      flex: 1 1 100%;
    }

    .update-strip-text :global(svg) {
      flex-shrink: 0;
    }

    .update-strip-actions {
      margin-left: auto;
    }
  }

  .update-strip-btn:disabled {
    opacity: 0.55;
    cursor: default;
  }

  .update-strip-text {
    display: inline-flex;
    align-items: center;
    gap: 7px;
    min-width: 0;
  }

  .update-strip-actions {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    flex-shrink: 0;
  }

  .update-strip-btn {
    border: 1px solid var(--border-strong);
    background: var(--surface-panel);
    color: var(--ink-primary);
    border-radius: var(--radius-sm);
    padding: 3px 9px;
    font-size: 12px;
    font-weight: 500;
    cursor: pointer;
  }

  .update-strip-btn.primary {
    background: var(--accent);
    border-color: var(--accent);
    color: var(--accent-ink);
    font-weight: 600;
  }

  .update-strip-close {
    border: none;
    background: transparent;
    color: var(--ink-secondary);
    cursor: pointer;
    display: inline-flex;
    padding: 3px;
    border-radius: 4px;
  }

  .update-strip-close:hover {
    background: var(--surface-hover);
    color: var(--ink-primary);
  }

  .empty-focus {
    flex: 1;
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 28px;
    background: var(--surface-canvas);
  }

  .empty-stage {
    max-width: 460px;
    text-align: center;
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 10px;
  }

  .empty-emblem {
    width: 52px;
    height: 52px;
    border-radius: 14px;
    background: var(--surface-panel);
    border: 1px solid var(--border-strong);
    color: var(--accent);
    display: inline-flex;
    align-items: center;
    justify-content: center;
    margin-bottom: 4px;
  }

  .empty-stage h2 {
    margin: 0;
    font-size: 19px;
    font-weight: 600;
    letter-spacing: -0.02em;
    color: var(--ink-primary);
  }

  .empty-stage p {
    margin: 0;
    font-size: 13px;
    color: var(--ink-muted);
    line-height: 1.6;
    max-width: 44ch;
  }

  .empty-cta-row {
    display: flex;
    gap: 8px;
    margin-top: 8px;
    flex-wrap: wrap;
    justify-content: center;
  }

  .cta-btn {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    border: 1px solid var(--border-strong);
    background: var(--surface-panel);
    color: var(--ink-primary);
    border-radius: var(--radius-md);
    padding: 8px 15px;
    font-size: 13px;
    font-weight: 500;
    cursor: pointer;
    transition:
      background-color 0.12s ease,
      border-color 0.12s ease;
  }

  .cta-btn:hover {
    background: var(--surface-elevated);
  }

  .cta-btn.primary {
    background: var(--accent);
    border-color: var(--accent);
    color: var(--accent-ink);
    font-weight: 600;
  }

  .cta-btn.primary:hover {
    background: var(--accent-hover);
    border-color: var(--accent-hover);
  }

  .shortcut-row {
    margin-top: 14px;
    font-size: 12px;
    color: var(--ink-muted);
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: center;
    gap: 6px;
  }

  .shortcut-link {
    border: none;
    background: transparent;
    padding: 0;
    font: inherit;
    color: var(--accent);
    cursor: pointer;
    text-decoration: underline;
    text-underline-offset: 2px;
  }

  .notify-strip kbd {
    font-family: var(--font-mono, ui-monospace, monospace);
    font-size: 11px;
    padding: 0 4px;
    border-radius: 3px;
    border: 1px solid var(--border-strong);
    background: var(--surface-chip);
  }

  .shortcut-sep {
    opacity: 0.55;
  }

  .shortcut-row kbd {
    font-size: 11px;
    padding: 2px 6px;
    border-radius: 5px;
    background: var(--surface-panel);
    border: 1px solid var(--border-strong);
    color: var(--ink-secondary);
  }

  .modal-backdrop {
    position: fixed;
    inset: 0;
    z-index: 250;
    background: var(--backdrop);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 16px;
  }

  .confirm-card {
    width: 100%;
    max-width: 420px;
    background: var(--surface-panel);
    border-radius: var(--radius-lg);
    box-shadow: var(--shadow-modal);
    padding: 22px;
    display: flex;
    flex-direction: column;
    gap: 12px;
  }

  .confirm-card h3 {
    margin: 0;
    font-size: 15.5px;
    font-weight: 600;
    color: var(--ink-primary);
  }

  .confirm-card p {
    margin: 0;
    font-size: 13px;
    color: var(--ink-secondary);
    line-height: 1.55;
  }

  .confirm-card code {
    font-size: 12px;
    padding: 1px 5px;
    border-radius: 4px;
    background: var(--surface-inset);
    color: var(--ink-primary);
  }

  .confirm-actions {
    display: flex;
    justify-content: flex-end;
    gap: 8px;
    margin-top: 6px;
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

  .btn.danger {
    background: var(--signal-danger);
    border-color: var(--signal-danger);
    color: #fff;
    font-weight: 600;
  }

  .toast-pill {
    position: fixed;
    right: 18px;
    bottom: 18px;
    z-index: 300;
    background: var(--surface-elevated);
    border: 1px solid var(--accent-border);
    color: var(--ink-primary);
    font-size: 12.5px;
    padding: 9px 14px;
    border-radius: var(--radius-md);
    box-shadow: var(--shadow-popover);
    display: flex;
    align-items: center;
    gap: 12px;
    max-width: min(560px, calc(100vw - 36px));
    overflow-wrap: anywhere;
  }

  /* R3-M-12: clear of the terminal key bar and the home indicator; full width on a phone. */
  .toast-pill.above-keybar {
    bottom: calc(60px + env(safe-area-inset-bottom, 0px));
  }

  @media (max-width: 767px) {
    .toast-pill {
      left: 12px;
      right: 12px;
      justify-content: space-between;
    }
  }

  .toast-action {
    border: 1px solid var(--accent-border);
    background: var(--accent-soft);
    color: var(--accent);
    border-radius: var(--radius-sm);
    padding: 3px 10px;
    font-size: 12px;
    font-weight: 600;
    cursor: pointer;
  }

  .toast-action:hover {
    background: var(--accent);
    color: var(--accent-ink);
  }
</style>
