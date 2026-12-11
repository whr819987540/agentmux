<script lang="ts">
  import { onDestroy, onMount } from 'svelte';
  import AuthGate from './lib/components/AuthGate.svelte';
  import DeriveModal from './lib/components/DeriveModal.svelte';
  import GhostCard from './lib/components/GhostCard.svelte';
  import RenameModal from './lib/components/RenameModal.svelte';
  import ReparentModal from './lib/components/ReparentModal.svelte';
  import SettingsModal from './lib/components/SettingsModal.svelte';
  import TerminalPane from './lib/components/TerminalPane.svelte';
  import TopStatusBar from './lib/components/TopStatusBar.svelte';
  import TreeSidebar from './lib/components/TreeSidebar.svelte';
  import { appStore } from './lib/stores/app.svelte';
  import type { TreeNode } from './lib/types';
  import { isJumpUrgentShortcut } from './lib/utils/terminalKeys';

  let sidebarWidth = $state(310);
  let sidebarCollapsed = $state(false);
  let killConfirmNode = $state<TreeNode | null>(null);
  let killing = $state(false);

  function handleGlobalKeyDown(ev: KeyboardEvent): void {
    if (isJumpUrgentShortcut(ev)) {
      ev.preventDefault();
      void appStore.jumpToNextUrgent();
    }
  }

  async function confirmKill(): Promise<void> {
    if (!killConfirmNode) return;
    killing = true;
    try {
      await appStore.killNode(killConfirmNode);
      killConfirmNode = null;
    } catch (err) {
      appStore.showToast(err instanceof Error ? err.message : '销毁终端失败');
    } finally {
      killing = false;
    }
  }

  onMount(() => {
    window.addEventListener('keydown', handleGlobalKeyDown);
  });

  onDestroy(() => {
    window.removeEventListener('keydown', handleGlobalKeyDown);
    appStore.disconnectSSE();
  });
</script>

<AuthGate>
  <div class="cockpit-shell">
    <TreeSidebar
      width={sidebarWidth}
      collapsed={sidebarCollapsed}
      onToggleCollapse={() => (sidebarCollapsed = !sidebarCollapsed)}
      onResizeWidth={(w) => (sidebarWidth = w)}
      onRequestKill={(node) => (killConfirmNode = node)}
    />

    <main class="main-pane">
      <TopStatusBar onRequestKill={(node) => (killConfirmNode = node)} />

      {#if appStore.actionError}
        <div class="error-strip">
          <span>{appStore.actionError}</span>
          <button type="button" onclick={() => (appStore.actionError = '')}>✕</button>
        </div>
      {/if}

      {#if appStore.selectedNode?.kind === 'live' && appStore.selectedTmuxSessionID}
        {#key appStore.selectedTmuxSessionID}
          <TerminalPane tmuxSessionId={appStore.selectedTmuxSessionID} />
        {/key}
      {:else if appStore.selectedNode?.kind === 'ghost'}
        <GhostCard node={appStore.selectedNode} />
      {:else}
        <div class="empty-focus">
          <div class="empty-card">
            <h2>AgentMux 活跃会话驾驶舱</h2>
            <p>从左侧选择任意活跃终端或历史骨架节点，或创建一个新会话开始工作。</p>
            <button
              type="button"
              class="create-btn"
              onclick={() => appStore.openDeriveModal(null)}
            >
              + 新建根会话
            </button>
          </div>
        </div>
      {/if}
    </main>
  </div>

  {#if appStore.deriveModalOpen}
    <DeriveModal parent={appStore.deriveParentNode} />
  {/if}

  {#if appStore.settingsModalOpen}
    <SettingsModal />
  {/if}

  {#if appStore.reparentTargetNode}
    <ReparentModal childNode={appStore.reparentTargetNode} />
  {/if}

  {#if appStore.renameTargetNode}
    <RenameModal node={appStore.renameTargetNode} />
  {/if}

  {#if killConfirmNode}
    <div
      class="modal-backdrop"
      onclick={() => (killConfirmNode = null)}
      role="presentation"
    >
      <!-- svelte-ignore a11y_click_events_have_key_events -->
      <div
        class="confirm-card"
        onclick={(e) => e.stopPropagation()}
        role="dialog"
        aria-modal="true"
        tabindex="-1"
      >
        <h3>确认销毁终端？</h3>
        <p>
          将执行 <code>tmux kill-session</code> 结束
          <strong>{killConfirmNode.title || killConfirmNode.tmux_session_name}</strong>
          ({killConfirmNode.tmux_session_id})。历史会话记录仍会保留在 AgentsView 中。
        </p>
        <div class="confirm-actions">
          <button
            type="button"
            class="btn"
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
    <div class="toast-pill" role="status">{appStore.toastMessage}</div>
  {/if}
</AuthGate>

<style>
  .cockpit-shell {
    display: flex;
    width: 100%;
    height: 100%;
    overflow: hidden;
    background: var(--bg-app);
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
    padding: 6px 12px;
    font-size: 12px;
    color: #ff7b72;
    background: rgba(248, 81, 73, 0.14);
    border-bottom: 1px solid rgba(248, 81, 73, 0.35);
  }

  .error-strip button {
    border: none;
    background: transparent;
    color: inherit;
    cursor: pointer;
  }

  .empty-focus {
    flex: 1;
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 24px;
  }

  .empty-card {
    max-width: 420px;
    text-align: center;
    background: var(--bg-panel);
    border: 1px solid var(--border-color);
    border-radius: 14px;
    padding: 28px;
  }

  .empty-card h2 {
    margin: 0 0 8px;
    font-size: 18px;
  }

  .empty-card p {
    margin: 0 0 18px;
    font-size: 13px;
    color: var(--text-muted);
    line-height: 1.5;
  }

  .create-btn {
    border: none;
    background: var(--accent);
    color: #fff;
    border-radius: 8px;
    padding: 9px 18px;
    font-size: 13.5px;
    font-weight: 600;
    cursor: pointer;
  }

  .modal-backdrop {
    position: fixed;
    inset: 0;
    z-index: 250;
    background: rgba(9, 13, 20, 0.72);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 16px;
  }

  .confirm-card {
    width: 100%;
    max-width: 420px;
    background: var(--bg-panel);
    border: 1px solid var(--border-color);
    border-radius: 12px;
    padding: 20px;
    display: flex;
    flex-direction: column;
    gap: 12px;
  }

  .confirm-card h3 {
    margin: 0;
    font-size: 16px;
  }

  .confirm-card p {
    margin: 0;
    font-size: 13px;
    color: var(--text-secondary);
    line-height: 1.5;
  }

  .confirm-actions {
    display: flex;
    justify-content: flex-end;
    gap: 8px;
    margin-top: 4px;
  }

  .btn {
    border: 1px solid var(--border-color);
    background: var(--bg-chip);
    color: var(--text-primary);
    border-radius: 7px;
    padding: 7px 14px;
    font-size: 13px;
    cursor: pointer;
  }

  .btn.danger {
    background: #da3633;
    border-color: #da3633;
    color: #fff;
    font-weight: 600;
  }

  .toast-pill {
    position: fixed;
    right: 18px;
    bottom: 18px;
    z-index: 300;
    background: var(--bg-panel);
    border: 1px solid var(--accent);
    color: var(--text-primary);
    font-size: 12.5px;
    padding: 8px 14px;
    border-radius: 8px;
    box-shadow: 0 12px 28px rgba(0, 0, 0, 0.35);
  }
</style>
