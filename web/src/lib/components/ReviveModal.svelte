<script lang="ts">
  import { onMount } from 'svelte';
  import Icon from './Icon.svelte';
  import { appStore } from '../stores/app.svelte';
  import type { Profile, TreeNode } from '../types';
  import { decideDeriveModalKeyAction } from '../utils/deriveModalKeys';
  import { modalShell } from '../utils/modalShell';
  import {
    buildDefaultReviveCommand,
    buildReviveProfileOptions,
    extractNodeReviveCid,
    resolveInitialReviveSelection,
    type ReviveAgentType,
  } from '../utils/reviveHelpers';

  let { node }: { node: TreeNode } = $props();

  let modalCardEl: HTMLDivElement | undefined = $state();

  let agentType = $state<ReviveAgentType>('agy');
  let profileId = $state('agy');
  let matchedFromDisk = $state(false);
  let launchMode = $state<'direct' | 'shell'>('direct');
  let command = $state('');
  let commandCustomized = $state(false);
  let name = $state('');
  let submitting = $state(false);
  let errorText = $state('');

  const profileOptions = $derived.by<Profile[]>(() =>
    buildReviveProfileOptions(node, appStore.agyProfiles),
  );

  const rawCid = $derived(extractNodeReviveCid(node, agentType));

  const defaultCommand = $derived(buildDefaultReviveCommand(agentType, profileId, rawCid));

  const isCommandModified = $derived(
    command.trim() !== '' && command.trim() !== defaultCommand.trim(),
  );

  function initForm(): void {
    const initial = resolveInitialReviveSelection(node, appStore.preferences, appStore.agyProfiles);
    agentType = initial.agentType;
    profileId = initial.profileId;
    matchedFromDisk = initial.matchedFromDisk;
    launchMode = 'direct';
    command = initial.defaultCommand;
    commandCustomized = false;
    name = '';
    errorText = '';
  }

  onMount(() => {
    initForm();
    modalCardEl?.focus({ preventScroll: true });
  });

  function selectProfile(prof: Profile): void {
    const nextAgent: ReviveAgentType =
      prof.agent_type === 'claude' || prof.id === 'claude'
        ? 'claude'
        : prof.agent_type === 'codex' || prof.id === 'codex'
          ? 'codex'
          : 'agy';
    agentType = nextAgent;
    profileId = prof.id;
    const nextCid = extractNodeReviveCid(node, nextAgent);
    const nextDefault = buildDefaultReviveCommand(nextAgent, prof.id, nextCid);
    if (!commandCustomized) {
      command = nextDefault;
    }
    errorText = '';
  }

  function handleCommandInput(val: string): void {
    command = val;
    commandCustomized = val.trim() !== defaultCommand.trim();
    if (errorText) errorText = '';
  }

  function resetToDefaultCommand(): void {
    command = defaultCommand;
    commandCustomized = false;
    errorText = '';
  }

  async function submitForm(): Promise<void> {
    if (submitting) return;
    if (!command.trim()) {
      errorText = '执行命令不能为空';
      return;
    }
    submitting = true;
    errorText = '';
    try {
      await appStore.submitRevive({
        node,
        agentType,
        profileId,
        launchMode,
        command,
        name,
        workspaceId: appStore.activeWorkspace?.id,
      });
    } catch (err) {
      errorText = err instanceof Error ? err.message : '复活终端失败';
    } finally {
      submitting = false;
    }
  }

  function handleSubmit(e: Event): void {
    e.preventDefault();
    void submitForm();
  }

  // R2-L-25: no closing while the revive request is in flight, otherwise its error
  // would land in an unmounted modal and vanish.
  function close(): void {
    if (submitting) return;
    appStore.closeReviveModal();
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
    aria-labelledby="revive-modal-title"
    tabindex="-1"
  >
    <form class="modal-form" onsubmit={handleSubmit}>
      <div class="modal-header">
        <div class="header-title-wrap">
          <span class="header-icon">
            <Icon name="zap" size={16} />
          </span>
          <h3 id="revive-modal-title">复活历史会话终端</h3>
        </div>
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

      <div class="session-summary">
        <div class="summary-title">{node.title || node.av_session_id || node.node_key}</div>
        <div class="summary-meta">
          <span class="meta-item">
            <span class="meta-k">会话 ID</span>
            <code>{node.av_session_id || node.raw_cid || '—'}</code>
          </span>
          {#if node.cwd}
            <span class="meta-item">
              <span class="meta-k">目录</span>
              <code>{node.cwd}</code>
            </span>
          {/if}
        </div>

        {#if node.agent_type !== 'claude' && node.agent_type !== 'codex'}
          {#if matchedFromDisk}
            <div class="detect-banner detected">
              <Icon name="check" size={13} strokeWidth={2.3} />
              <span>
                已根据本地 <code>conversations/{rawCid}.db</code> 自动识别账号：<strong>{node.profile_id}</strong>
              </span>
            </div>
          {:else}
            <div class="detect-banner warn">
              <span>
                未在本地账号目录检测到该会话的 <code>conversations/{rawCid}.db</code>，请确认启动账号或手动修改执行命令
              </span>
            </div>
          {/if}
        {/if}
      </div>

      <div class="field">
        <div class="field-label-row">
          <span class="field-title">启动账号 / Agent</span>
          <span class="field-hint">点选切换账号将同步更新默认 resume 命令</span>
        </div>
        <div class="profile-pills" role="group" aria-label="选择启动账号">
          {#each profileOptions as prof (prof.id)}
            {@const selected =
              (agentType === 'claude' && prof.id === 'claude') ||
              (agentType === 'codex' && prof.id === 'codex') ||
              (agentType === 'agy' && prof.id === profileId)}
            {@const isDetectedMatch =
              matchedFromDisk &&
              node.agent_type !== 'claude' &&
              node.agent_type !== 'codex' &&
              prof.id === node.profile_id}
            <button
              type="button"
              class="profile-pill-btn"
              class:selected
              aria-pressed={selected}
              style="--pill-color: {prof.color || '#748094'}"
              onclick={() => selectProfile(prof)}
            >
              <span class="pill-dot"></span>
              <span class="pill-label">{prof.label}</span>
              {#if isDetectedMatch}
                <span class="pill-badge">自动识别</span>
              {/if}
            </button>
          {/each}
        </div>
      </div>

      <div class="field">
        <div class="field-label-row">
          <label for="revive-command">执行命令</label>
          {#if isCommandModified}
            <button
              type="button"
              class="reset-link"
              data-enter-native="true"
              onclick={resetToDefaultCommand}
            >
              按所选账号重置为默认
            </button>
          {:else}
            <span class="field-hint">可直接编辑以追加参数或自定义启动命令</span>
          {/if}
        </div>
        <input
          id="revive-command"
          class="mono-input"
          value={command}
          oninput={(e) => handleCommandInput((e.target as HTMLInputElement).value)}
          placeholder="例如 agy4 --resume <cid> 或 codex resume <cid>"
          spellcheck="false"
        />
      </div>

      <div class="form-grid">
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
              直启恢复
            </button>
            <button
              type="button"
              class="mode-btn"
              class:active={launchMode === 'shell'}
              aria-pressed={launchMode === 'shell'}
              onclick={() => (launchMode = 'shell')}
            >
              Shell 预填
            </button>
          </div>
        </div>

        <div class="field">
          <label for="revive-name">自定义 tmux 会话名（可选）</label>
          <input
            id="revive-name"
            bind:value={name}
            placeholder="留空则按项目规则自动命名"
          />
        </div>
      </div>

      {#if errorText}
        <div class="error-box" role="alert">{errorText}</div>
      {/if}

      <div class="modal-footer">
        <span class="footer-hint">Enter 确认复活 · Esc 取消</span>
        <div class="footer-actions">
          <button
            type="button"
            class="btn"
            data-enter-native="true"
            onclick={close}
            disabled={submitting}
          >
            取消
          </button>
          <button type="submit" class="btn revive-primary" disabled={submitting}>
            <Icon name="zap" size={14} />
            <span>{submitting ? '正在复活...' : '确认复活终端'}</span>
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
    z-index: 210;
    background: var(--backdrop);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 16px;
  }

  .modal-card {
    width: 100%;
    max-width: 580px;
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
    gap: 14px;
  }

  .modal-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
  }

  .header-title-wrap {
    display: inline-flex;
    align-items: center;
    gap: 8px;
  }

  .header-icon {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 26px;
    height: 26px;
    border-radius: 7px;
    color: var(--signal-done);
    background: var(--signal-done-bg);
    border: 1px solid var(--signal-done-border);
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

  .session-summary {
    display: flex;
    flex-direction: column;
    gap: 8px;
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-md);
    padding: 11px 13px;
  }

  .summary-title {
    font-size: 13.5px;
    font-weight: 600;
    color: var(--ink-primary);
    line-height: 1.35;
    word-break: break-word;
  }

  .summary-meta {
    display: flex;
    flex-direction: column;
    gap: 4px;
    font-size: 11.5px;
    color: var(--ink-secondary);
  }

  .meta-item {
    display: flex;
    align-items: baseline;
    gap: 7px;
    min-width: 0;
  }

  .meta-k {
    color: var(--ink-muted);
    flex-shrink: 0;
  }

  .meta-item code {
    font-size: 11px;
    color: var(--ink-primary);
    word-break: break-all;
  }

  .detect-banner {
    display: flex;
    align-items: flex-start;
    gap: 6px;
    font-size: 11.5px;
    line-height: 1.45;
    border-radius: var(--radius-sm);
    padding: 7px 9px;
  }

  .detect-banner code {
    font-size: 11px;
    word-break: break-all;
  }

  .detect-banner.detected {
    background: var(--signal-done-bg);
    border: 1px solid var(--signal-done-border);
    color: var(--signal-done);
  }

  .detect-banner.warn {
    background: color-mix(in srgb, #d97706 10%, transparent);
    border: 1px solid color-mix(in srgb, #d97706 32%, transparent);
    color: var(--ink-secondary);
  }

  .field {
    display: flex;
    flex-direction: column;
    gap: 6px;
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

  .reset-link {
    border: none;
    background: transparent;
    padding: 0;
    font-size: 11.5px;
    font-weight: 500;
    color: var(--accent);
    cursor: pointer;
  }

  .reset-link:hover {
    text-decoration: underline;
  }

  .profile-pills {
    display: flex;
    flex-wrap: wrap;
    gap: 7px;
  }

  .profile-pill-btn {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 6px 11px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    color: var(--ink-primary);
    font-size: 12.5px;
    font-weight: 500;
    cursor: pointer;
    transition:
      border-color 0.12s ease,
      background-color 0.12s ease;
  }

  .profile-pill-btn:hover {
    border-color: var(--pill-color);
  }

  .profile-pill-btn.selected {
    border-color: var(--pill-color);
    background: color-mix(in srgb, var(--pill-color) 16%, transparent);
    color: var(--pill-color);
    font-weight: 600;
  }

  .pill-dot {
    width: 7px;
    height: 7px;
    border-radius: 50%;
    background: var(--pill-color);
    flex-shrink: 0;
  }

  .pill-badge {
    font-size: 10px;
    font-weight: 600;
    padding: 1px 5px;
    border-radius: 4px;
    background: color-mix(in srgb, var(--pill-color) 18%, transparent);
    color: var(--pill-color);
  }

  .field input {
    padding: 8px 10px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    color: var(--ink-primary);
    font-size: 12.5px;
  }

  .field input.mono-input {
    font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
    font-size: 12px;
  }

  .field input:focus {
    outline: none;
    border-color: var(--accent);
  }

  .form-grid {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 12px;
  }

  .mode-toggle {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 6px;
  }

  .mode-btn {
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    color: var(--ink-secondary);
    border-radius: var(--radius-sm);
    padding: 7px 10px;
    font-size: 12.5px;
    font-weight: 500;
    cursor: pointer;
  }

  .mode-btn.active {
    border-color: var(--accent);
    background: var(--accent-soft);
    color: var(--accent);
    font-weight: 600;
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
    padding-top: 8px;
    border-top: 1px solid var(--border-hairline);
  }

  .footer-hint {
    font-size: 11px;
    color: var(--ink-muted);
  }

  .footer-actions {
    display: flex;
    align-items: center;
    gap: 8px;
  }

  .btn {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    border: 1px solid var(--border-strong);
    background: var(--surface-chip);
    color: var(--ink-primary);
    border-radius: var(--radius-sm);
    padding: 7px 14px;
    font-size: 12.5px;
    font-weight: 500;
    cursor: pointer;
  }

  .btn.revive-primary {
    background: var(--signal-done);
    border-color: var(--signal-done);
    /* R3-L-14: dark ink on the dark theme's light green, white on the light theme's dark green. */
    color: var(--accent-ink);
    font-weight: 600;
  }

  .btn:disabled {
    opacity: 0.52;
    cursor: default;
  }

  @media (max-width: 560px) {
    .form-grid {
      grid-template-columns: 1fr;
    }

    .modal-footer {
      flex-direction: column;
      align-items: stretch;
    }

    .footer-actions {
      justify-content: flex-end;
    }
  }
</style>
