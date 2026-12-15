<script lang="ts">
  import { untrack } from 'svelte';
  import Icon from './Icon.svelte';
  import { appStore } from '../stores/app.svelte';
  import { listSessionAgents } from '../api';
  import { modalShell } from '../utils/modalShell';
  import type { RenamePlan, SessionAgent, TreeNode } from '../types';

  let { node }: { node: TreeNode } = $props();

  let tmuxName = $state('');
  let initialTmuxName = '';
  let fullName = $state(false);

  let agentsLoading = $state(true);
  let agentsLoadError = $state('');
  let agentsViewError = $state('');
  let agents = $state<SessionAgent[]>([]);
  /** null: the user has not chosen yet; '': leave agent names alone; else the AgentsView id. */
  let agentChoice = $state<string | null>(null);
  let agentName = $state('');
  let initialAgentName = '';

  let submitting = $state(false);
  let errorText = $state('');
  let inputEl: HTMLInputElement | undefined = $state();
  let loadSeq = 0;

  const renamable = (a: SessionAgent): boolean => Boolean(a.av_session_id) && a.in_agentsview;
  const multipleAgents = $derived(agents.length > 1);
  const chosenAgent = $derived(
    agentChoice ? (agents.find((a) => a.av_session_id === agentChoice) ?? null) : null,
  );

  // Re-initialise whenever another node is targeted; untrack keeps the writes
  // (and the agent load) from subscribing this effect to the form's own state.
  $effect(() => {
    const name = node.tmux_session_name || node.title || '';
    const tmuxId = node.tmux_session_id || '';
    untrack(() => {
      tmuxName = name;
      initialTmuxName = name.trim();
      fullName = false;
      errorText = '';
      void loadAgents(tmuxId);
    });
  });

  $effect(() => {
    inputEl?.focus();
  });

  async function loadAgents(tmuxId: string): Promise<void> {
    const seq = ++loadSeq;
    agentsLoading = true;
    agentsLoadError = '';
    agentsViewError = '';
    agents = [];
    agentChoice = null;
    agentName = '';
    initialAgentName = '';
    if (!tmuxId) {
      agentsLoading = false;
      agentChoice = '';
      return;
    }
    try {
      const res = await listSessionAgents(tmuxId);
      if (seq !== loadSeq) return;
      agents = res.agents ?? [];
      agentsViewError = res.agentsview_error ?? '';
      const usable = agents.filter(renamable);
      if (agents.length === 1 && usable.length === 1) {
        chooseAgent(usable[0].av_session_id ?? '');
      } else if (usable.length === 0) {
        agentChoice = '';
      }
    } catch (err) {
      if (seq !== loadSeq) return;
      agentsLoadError = err instanceof Error ? err.message : '读取失败';
      agentChoice = '';
    } finally {
      if (seq === loadSeq) agentsLoading = false;
    }
  }

  function chooseAgent(avId: string): void {
    agentChoice = avId;
    const a = agents.find((x) => x.av_session_id === avId);
    agentName = a?.display_name ?? '';
    initialAgentName = agentName.trim();
    errorText = '';
  }

  function agentLabel(a: SessionAgent): string {
    if (a.agent_type === 'claude') return 'Claude';
    if (a.agent_type === 'codex') return 'Codex';
    if (a.agent_type === 'agy') return (a.profile_id || 'agy').toUpperCase();
    return a.agent_type;
  }

  function agentTitle(a: SessionAgent): string {
    return a.display_name || a.detected_title || a.first_message || '（未命名）';
  }

  function cwdTail(cwd?: string): string {
    if (!cwd) return '';
    const parts = cwd.split('/').filter(Boolean);
    return parts.length > 0 ? parts[parts.length - 1] : cwd;
  }

  // R3-M-10: no closing while saving (the error would vanish with the dialog).
  function close(): void {
    if (submitting) return;
    appStore.renameTargetNode = null;
  }

  async function handleSubmit(e: Event): Promise<void> {
    e.preventDefault();
    if (submitting || agentsLoading) return;
    const tmuxTrim = tmuxName.trim();
    if (!tmuxTrim) {
      errorText = 'tmux 会话名不能为空';
      return;
    }
    if (agentChoice === null) {
      errorText = '此终端中有多个 agent 会话，请选择要重命名哪一个（或选择「不重命名 agent 会话」）';
      return;
    }

    const plan: RenamePlan = {};
    if (tmuxTrim !== initialTmuxName || fullName) {
      plan.tmux = { name: tmuxTrim, full: fullName };
    }
    const agentTrim = agentName.trim();
    if (chosenAgent?.av_session_id && agentTrim !== initialAgentName) {
      plan.agent = { avSessionId: chosenAgent.av_session_id, name: agentTrim };
    }

    submitting = true;
    errorText = '';
    try {
      await appStore.renameNode(node, plan);
    } catch (err) {
      errorText = err instanceof Error ? err.message : '重命名失败';
    } finally {
      submitting = false;
    }
  }
</script>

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
        <h3>重命名会话</h3>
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

      <div class="field">
        <label for="rename-input">tmux 会话名</label>
        <input id="rename-input" bind:this={inputEl} bind:value={tmuxName} />
      </div>

      <label class="checkbox-row">
        <input type="checkbox" bind:checked={fullName} />
        <span>完整替换会话名（不自动追加项目前缀）</span>
      </label>

      <div class="section" data-testid="rename-agent-section">
        <div class="section-title">Agent 会话名<span class="muted">（同步到 AgentsView）</span></div>

        {#if agentsLoading}
          <div class="note">正在读取此终端中的 agent 会话...</div>
        {:else if agentsLoadError}
          <div class="note warn">读取 agent 会话失败：{agentsLoadError}</div>
        {:else if agents.length === 0}
          <div class="note">此终端中没有检测到 agent 会话</div>
        {:else}
          {#if agentsViewError}
            <div class="note warn">AgentsView 暂不可用，无法重命名 agent 会话：{agentsViewError}</div>
          {/if}

          {#if multipleAgents}
            <div class="note">此终端中有 {agents.length} 个 agent 会话，请选择要重命名的一个：</div>
            <div class="agent-list" role="radiogroup" aria-label="选择要重命名的 agent 会话">
              {#each agents as a (a.pane_id)}
                <label class="agent-option" class:disabled={!renamable(a)}>
                  <input
                    type="radio"
                    name="rename-agent"
                    value={a.av_session_id}
                    checked={agentChoice === a.av_session_id}
                    disabled={!renamable(a)}
                    onchange={() => chooseAgent(a.av_session_id ?? '')}
                  />
                  <span class="agent-text">
                    <span class="agent-line">
                      <span class="agent-badge">{agentLabel(a)}</span>
                      <span class="agent-name">{agentTitle(a)}</span>
                    </span>
                    <span class="agent-meta" title={a.cwd}>
                      {a.pane_id}{#if a.cwd} · {cwdTail(a.cwd)}{/if}{#if a.pane_id === node.agent_pane_id} · 树中显示{/if}{#if a.active} · 当前窗格{/if}{#if !renamable(a)} · AgentsView 尚未收录{/if}
                    </span>
                  </span>
                </label>
              {/each}
              <label class="agent-option">
                <input
                  type="radio"
                  name="rename-agent"
                  value=""
                  checked={agentChoice === ''}
                  onchange={() => {
                    agentChoice = '';
                    errorText = '';
                  }}
                />
                <span class="agent-text"><span class="agent-name">不重命名 agent 会话</span></span>
              </label>
            </div>
          {:else if !renamable(agents[0])}
            <div class="note">
              {agentLabel(agents[0])} 会话尚未被 AgentsView 收录，暂时无法重命名
            </div>
          {/if}

          {#if chosenAgent}
            <div class="field">
              {#if !multipleAgents}
                <label for="rename-agent-input">
                  <span class="agent-badge">{agentLabel(chosenAgent)}</span>
                  <span class="muted">{chosenAgent.pane_id}</span>
                </label>
              {/if}
              <input
                id="rename-agent-input"
                bind:value={agentName}
                placeholder="留空则恢复 agent 自身标题"
                aria-label="agent 会话名"
              />
            </div>
          {/if}
        {/if}
      </div>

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
        <button type="submit" class="btn primary" disabled={submitting || agentsLoading}>
          {submitting ? '保存中...' : '保存名称'}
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
    max-height: calc(100vh - 32px);
    max-height: calc(100dvh - 32px); /* R3-M-12: what a phone shows (vh includes its hidden toolbars) */
    overflow-y: auto;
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

  .field {
    display: flex;
    flex-direction: column;
    gap: 5px;
  }

  .field label {
    font-size: 12px;
    font-weight: 500;
    color: var(--ink-secondary);
    display: flex;
    align-items: center;
    gap: 6px;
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

  .checkbox-row {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 12.5px;
    color: var(--ink-primary);
    cursor: pointer;
  }

  .section {
    display: flex;
    flex-direction: column;
    gap: 8px;
    padding-top: 11px;
    border-top: 1px solid var(--border-hairline);
  }

  .section-title {
    font-size: 12px;
    font-weight: 500;
    color: var(--ink-secondary);
  }

  .muted {
    color: var(--ink-muted);
    font-weight: 400;
  }

  .note {
    font-size: 12px;
    color: var(--ink-muted);
    line-height: 1.5;
  }

  .note.warn {
    color: var(--signal-danger);
  }

  .agent-list {
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .agent-option {
    display: flex;
    align-items: flex-start;
    gap: 8px;
    padding: 7px 9px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-hairline);
    cursor: pointer;
  }

  .agent-option:hover {
    background: var(--surface-hover);
  }

  .agent-option.disabled {
    opacity: 0.55;
    cursor: not-allowed;
  }

  .agent-option input {
    margin-top: 2px;
  }

  .agent-text {
    display: flex;
    flex-direction: column;
    gap: 2px;
    min-width: 0;
  }

  .agent-line {
    display: flex;
    align-items: center;
    gap: 6px;
    min-width: 0;
  }

  .agent-name {
    font-size: 12.5px;
    color: var(--ink-primary);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .agent-meta {
    font-size: 11.5px;
    color: var(--ink-muted);
  }

  .agent-badge {
    flex: none;
    font-size: 10.5px;
    font-weight: 600;
    padding: 1px 6px;
    border-radius: 999px;
    background: var(--surface-chip);
    color: var(--ink-secondary);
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

  .btn:disabled {
    opacity: 0.6;
    cursor: not-allowed;
  }
</style>
