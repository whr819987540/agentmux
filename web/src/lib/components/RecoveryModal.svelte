<script lang="ts">
  import { onMount, tick } from 'svelte';
  import Icon from './Icon.svelte';
  import { appStore } from '../stores/app.svelte';
  import type { RecoverableSession } from '../types';
  import { modalShell } from '../utils/modalShell';
  import {
    RECOVERY_SCOPE_NOTE,
    buildRestoreRequest,
    describeRestore,
    formatLostAt,
    needsProfileChoice,
    profilesForSession,
    restoreKindLabel,
  } from '../utils/recoveryHelpers';

  let modalCardEl: HTMLDivElement | undefined = $state();
  const sessions = $derived<RecoverableSession[]>(appStore.recoverableSessions);
  // R3-M-11: nothing starts selected ("忽略所选" used to apply to every session at once).
  // Sessions that disappear (restored elsewhere) drop out below.
  let selectedIds = $state<number[]>([]);
  /** R3-M-11: "忽略所选" asks once more, with the count (there is no undo). */
  let confirmingDismiss = $state(false);
  let dismissCancelEl: HTMLButtonElement | undefined = $state();
  let profileChoices = $state<Record<number, string>>(
    Object.fromEntries(appStore.recoverableSessions.map((s) => [s.id, s.profile_id])),
  );
  let errorText = $state('');

  const busy = $derived(appStore.recoveryBusy);
  /** R4F-17: restored, but something of the session did not come along. */
  const warnings = $derived(appStore.recoveryWarnings);
  const selectedCount = $derived(sessions.filter((s) => selectedIds.includes(s.id)).length);
  const allSelected = $derived(sessions.length > 0 && selectedCount === sessions.length);

  // A changed selection needs a new confirmation.
  $effect(() => {
    void selectedCount;
    confirmingDismiss = false;
  });

  $effect(() => {
    const ids = new Set(sessions.map((s) => s.id));
    const kept = selectedIds.filter((id) => ids.has(id));
    if (kept.length !== selectedIds.length) {
      selectedIds = kept;
    }
    for (const s of sessions) {
      if (!(s.id in profileChoices)) {
        profileChoices[s.id] = s.profile_id;
      }
    }
  });

  $effect(() => {
    if (sessions.length === 0 && !busy && warnings.length === 0) {
      appStore.closeRecoveryModal();
    }
  });

  onMount(() => {
    modalCardEl?.focus({ preventScroll: true });
  });

  function toggle(id: number, checked: boolean): void {
    if (checked) {
      if (!selectedIds.includes(id)) selectedIds = [...selectedIds, id];
    } else {
      selectedIds = selectedIds.filter((x) => x !== id);
    }
  }

  function toggleAll(checked: boolean): void {
    selectedIds = checked ? sessions.map((s) => s.id) : [];
  }

  async function restore(which: 'selected' | 'all'): Promise<void> {
    if (busy) return;
    const ids = which === 'all' ? 'all' : selectedIds;
    if (ids !== 'all' && ids.length === 0) {
      errorText = '请先勾选要恢复的会话';
      return;
    }
    errorText = '';
    const res = await appStore.restoreRecoverableSessions(
      buildRestoreRequest(sessions, ids, profileChoices),
    );
    if (!res) {
      errorText = appStore.actionError || '恢复会话失败';
      return;
    }
    const failed = res.results.filter((r) => !r.ok);
    if (failed.length === 0) {
      // The button pressed may be gone; the warnings are read before the dialog is closed.
      if (warnings.length > 0) modalCardEl?.focus({ preventScroll: true });
      else appStore.closeRecoveryModal();
      return;
    }
    errorText = failed
      .map((r) => {
        const name = sessions.find((s) => s.id === r.id)?.session_name || `#${r.id}`;
        return `${name}: ${r.error || '未知错误'}`;
      })
      .join('\n');
    selectedIds = failed.map((r) => r.id);
  }

  function askDismissSelected(): void {
    if (busy) return;
    if (selectedIds.length === 0) {
      errorText = '请先勾选要忽略的会话';
      return;
    }
    errorText = '';
    confirmingDismiss = true;
    // Focus starts on 取消, as in every destructive confirmation.
    void tick().then(() => dismissCancelEl?.focus());
  }

  async function dismissSelected(): Promise<void> {
    if (busy || !confirmingDismiss) return;
    if (selectedIds.length === 0) {
      errorText = '请先勾选要忽略的会话';
      return;
    }
    errorText = '';
    confirmingDismiss = false;
    const ok = await appStore.dismissRecoverableSessions([...selectedIds]);
    if (!ok) {
      errorText = appStore.actionError || '忽略会话失败';
    }
  }

  function close(): void {
    if (busy) return;
    appStore.closeRecoveryModal();
  }

  // Esc / a backdrop click first takes back an open "忽略所选" confirmation.
  function closeOrCancelDismiss(): void {
    if (confirmingDismiss) {
      confirmingDismiss = false;
      return;
    }
    close();
  }

  function agentLabel(s: RecoverableSession): string {
    if (s.agent_type === 'agy') return 'AGY';
    if (s.agent_type === 'claude') return 'Claude';
    if (s.agent_type === 'codex') return 'Codex';
    if (s.agent_type === 'shell') return 'Shell';
    return '其他';
  }
</script>

<div
  class="modal-backdrop"
  role="presentation"
  use:modalShell={{ onClose: closeOrCancelDismiss, canClose: () => !busy }}
>
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div
    class="modal-card"
    bind:this={modalCardEl}
    onclick={(e) => e.stopPropagation()}
    role="dialog"
    aria-modal="true"
    aria-labelledby="recovery-modal-title"
    tabindex="-1"
  >
    <div class="modal-header">
      <div class="header-title-wrap">
        <span class="header-icon">
          <Icon name="rotate-ccw" size={16} />
        </span>
        <div>
          <h3 id="recovery-modal-title">恢复丢失的会话</h3>
          {#if sessions.length > 0}
            <p class="header-subtitle">
              tmux 服务器停止时这些会话随之丢失（{sessions.length} 个）。手动销毁或自行退出的会话不会出现在这里。
            </p>
          {/if}
        </div>
      </div>
      <button type="button" class="close-btn" aria-label="关闭" disabled={busy} onclick={close}>
        <Icon name="x" size={16} />
      </button>
    </div>

    {#if warnings.length > 0}
      <div class="scope-note restore-warnings" role="status" data-testid="recovery-warnings">
        <Icon name="alert-triangle" size={13} />
        <div>
          <strong>这些会话已经恢复，正在运行，只是有部分信息没有跟过来：</strong>
          <ul>
            {#each warnings as w (w.id)}
              {#each w.items as item, i (i)}
                <li><span class="warning-name">{w.name}</span>：{item.text}</li>
              {/each}
            {/each}
          </ul>
          <details>
            <summary>详情</summary>
            <code>{warnings.flatMap((w) => w.items.map((item) => `${w.name}: ${item.raw}`)).join('\n')}</code>
          </details>
          <button type="button" class="btn" onclick={() => (appStore.recoveryWarnings = [])}>知道了</button>
        </div>
      </div>
    {/if}

    {#if sessions.length > 0}
      <div class="scope-note" data-testid="recovery-scope-note">
        <Icon name="alert-triangle" size={13} />
        <span>{RECOVERY_SCOPE_NOTE}</span>
      </div>

      <label class="select-all">
        <input
          type="checkbox"
          checked={allSelected}
          indeterminate={selectedCount > 0 && !allSelected}
          disabled={busy}
          onchange={(e) => toggleAll((e.target as HTMLInputElement).checked)}
        />
        <span>全选（已选 {selectedCount} / {sessions.length}）</span>
      </label>
    {/if}

    <ul class="session-list">
      {#each sessions as s (s.id)}
        {@const options = profilesForSession(s, appStore.profiles)}
        {@const showPicker = s.restore_kind !== 'shell' && s.agent_type === 'agy' && options.length > 1}
        {@const choice = profileChoices[s.id] ?? s.profile_id}
        <li class="session-row" class:checked={selectedIds.includes(s.id)}>
          <input
            type="checkbox"
            aria-label={`选择 ${s.session_name}`}
            checked={selectedIds.includes(s.id)}
            disabled={busy}
            onchange={(e) => toggle(s.id, (e.target as HTMLInputElement).checked)}
          />
          <div class="row-body">
            <div class="row-head">
              <span class="row-name">{s.session_name || s.tmux_session_id}</span>
              <span class="chip agent">{agentLabel(s)}</span>
              <span class="chip kind" class:resume={s.restore_kind === 'resume'}>
                {restoreKindLabel(s.restore_kind)}
              </span>
              {#if s.hidden}
                <span class="chip">已收起</span>
              {/if}
              {#if s.project}
                <span class="row-project">{s.project}</span>
              {/if}
              {#if s.lost_at}
                <span class="row-time" title={s.lost_at}>{formatLostAt(s.lost_at)} 丢失</span>
              {/if}
            </div>
            <div class="row-line">
              <span class="line-k">恢复为</span>
              <code class="line-v">{describeRestore(s)}</code>
            </div>
            {#if showPicker}
              <div class="row-line">
                <label class="line-k" for={`recovery-profile-${s.id}`}>账号</label>
                <select
                  id={`recovery-profile-${s.id}`}
                  value={choice}
                  disabled={busy}
                  onchange={(e) => (profileChoices[s.id] = (e.target as HTMLSelectElement).value)}
                >
                  {#if !options.some((p) => p.id === choice)}
                    <option value={choice}>{choice || '未知'}</option>
                  {/if}
                  {#each options as p (p.id)}
                    <option value={p.id}>{p.label}</option>
                  {/each}
                </select>
                {#if needsProfileChoice(s, appStore.profiles)}
                  <span class="line-warn">未识别账号：恢复时会按本地会话文件自动匹配，也可手动指定</span>
                {:else if choice !== s.profile_id}
                  <span class="line-hint">改用 {choice} 账号 --resume</span>
                {/if}
              </div>
            {/if}
            {#if s.cwd && s.restore_kind !== 'shell'}
              <div class="row-line">
                <span class="line-k">目录</span>
                <code class="line-v">{s.cwd}</code>
              </div>
            {/if}
            {#if s.launch_command}
              <div class="row-line">
                <span class="line-k">原始命令</span>
                <code class="line-v muted" title="仅供参考，恢复时不会执行">{s.launch_command}</code>
              </div>
            {/if}
          </div>
        </li>
      {/each}
    </ul>

    {#if errorText}
      <div class="error-box" role="alert">{errorText}</div>
    {/if}

    {#if confirmingDismiss}
      <div class="dismiss-confirm" role="alert" data-testid="recovery-dismiss-confirm">
        <span>
          确定忽略所选的 <strong>{selectedCount}</strong> 个会话？它们不会被恢复，也不会再出现在这里（忽略后无法撤销）。
        </span>
        <div class="dismiss-confirm-actions">
          <button
            type="button"
            class="btn"
            bind:this={dismissCancelEl}
            disabled={busy}
            onclick={() => (confirmingDismiss = false)}
          >
            取消
          </button>
          <button
            type="button"
            class="btn danger"
            disabled={busy}
            onclick={() => void dismissSelected()}
          >
            确认忽略 {selectedCount} 个
          </button>
        </div>
      </div>
    {/if}

    <div class="modal-footer" class:empty={sessions.length === 0}>
      <button
        type="button"
        class="btn"
        disabled={busy || selectedCount === 0 || confirmingDismiss}
        onclick={askDismissSelected}
        title="不再提示所选会话（不会恢复）"
      >
        忽略所选{selectedCount > 0 ? `（${selectedCount}）` : ''}
      </button>
      <div class="footer-actions">
        <button
          type="button"
          class="btn"
          disabled={busy || selectedCount === 0}
          onclick={() => void restore('selected')}
        >
          恢复所选（{selectedCount}）
        </button>
        <button
          type="button"
          class="btn primary"
          disabled={busy || sessions.length === 0}
          onclick={() => void restore('all')}
        >
          <Icon name="rotate-ccw" size={14} />
          <span>{busy ? '处理中...' : '全部恢复'}</span>
        </button>
      </div>
    </div>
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
    max-width: 680px;
    max-height: 92vh;
    max-height: 92dvh; /* R3-M-12: what a phone shows (vh includes its hidden toolbars) */
    display: flex;
    flex-direction: column;
    gap: 12px;
    background: var(--surface-panel);
    border-radius: var(--radius-lg);
    padding: 20px 22px;
    box-shadow: var(--shadow-modal);
  }

  .modal-card:focus {
    outline: none;
  }

  .modal-header {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 10px;
  }

  .header-title-wrap {
    display: inline-flex;
    align-items: flex-start;
    gap: 9px;
  }

  .header-icon {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    flex-shrink: 0;
    width: 26px;
    height: 26px;
    border-radius: 7px;
    color: var(--accent);
    background: var(--accent-soft);
    border: 1px solid var(--accent-border);
  }

  .modal-header h3 {
    margin: 0;
    font-size: 16px;
    font-weight: 600;
    color: var(--ink-primary);
  }

  .header-subtitle {
    margin: 3px 0 0;
    font-size: 12px;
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

  .scope-note {
    display: flex;
    align-items: flex-start;
    gap: 7px;
    font-size: 12px;
    line-height: 1.5;
    color: var(--ink-secondary);
    background: color-mix(in srgb, #d97706 10%, transparent);
    border: 1px solid color-mix(in srgb, #d97706 32%, transparent);
    border-radius: var(--radius-sm);
    padding: 8px 10px;
  }

  .scope-note :global(svg) {
    flex-shrink: 0;
    margin-top: 2px;
    color: #d97706;
  }

  .restore-warnings ul {
    margin: 4px 0 6px;
    padding-left: 18px;
  }

  .restore-warnings strong {
    font-weight: 600;
    color: var(--ink-primary);
  }

  .warning-name {
    color: var(--ink-primary);
  }

  .restore-warnings summary {
    cursor: pointer;
    color: var(--ink-muted);
  }

  .restore-warnings code {
    display: block;
    margin-top: 4px;
    font-size: 11px;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }

  .restore-warnings .btn {
    margin-top: 8px;
  }

  .select-all {
    display: inline-flex;
    align-items: center;
    gap: 7px;
    font-size: 12px;
    color: var(--ink-secondary);
    cursor: pointer;
  }

  .select-all input,
  .session-row > input {
    accent-color: var(--accent);
  }

  .session-list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 6px;
    overflow-y: auto;
    min-height: 0;
    flex: 1;
  }

  .session-row {
    display: flex;
    align-items: flex-start;
    gap: 9px;
    padding: 9px 11px;
    border-radius: var(--radius-md);
    border: 1px solid var(--border-hairline);
    background: var(--surface-inset);
  }

  .session-row.checked {
    border-color: var(--accent-border);
  }

  .session-row > input {
    margin-top: 3px;
  }

  .row-body {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .row-head {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 6px;
  }

  .row-name {
    font-size: 13px;
    font-weight: 600;
    color: var(--ink-primary);
    word-break: break-all;
  }

  .chip {
    font-size: 10.5px;
    font-weight: 600;
    padding: 1px 6px;
    border-radius: 4px;
    background: var(--surface-chip);
    color: var(--ink-secondary);
  }

  .chip.kind.resume {
    background: var(--signal-done-bg);
    color: var(--signal-done);
  }

  .row-project {
    font-size: 11.5px;
    color: var(--ink-muted);
  }

  .row-time {
    margin-left: auto;
    font-size: 11px;
    color: var(--ink-muted);
    font-variant-numeric: tabular-nums;
  }

  .row-line {
    display: flex;
    align-items: baseline;
    flex-wrap: wrap;
    gap: 7px;
    font-size: 11.5px;
    min-width: 0;
  }

  .line-k {
    flex-shrink: 0;
    width: 52px;
    color: var(--ink-muted);
  }

  .line-v {
    font-size: 11px;
    color: var(--ink-primary);
    word-break: break-all;
    min-width: 0;
    flex: 1;
  }

  .line-v.muted {
    color: var(--ink-muted);
  }

  .row-line select {
    padding: 3px 6px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-strong);
    background: var(--surface-panel);
    color: var(--ink-primary);
    font-size: 12px;
  }

  .line-warn {
    font-size: 11px;
    color: #d97706;
  }

  .line-hint {
    font-size: 11px;
    color: var(--accent);
  }

  .dismiss-confirm {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    flex-wrap: wrap;
    font-size: 12.5px;
    color: var(--ink-primary);
    background: var(--signal-danger-bg);
    border: 1px solid var(--signal-danger-border);
    border-radius: var(--radius-sm);
    padding: 9px 11px;
  }

  .dismiss-confirm-actions {
    display: flex;
    gap: 8px;
    flex-shrink: 0;
  }

  .btn.danger {
    background: var(--signal-danger);
    border-color: var(--signal-danger);
    color: #fff;
    font-weight: 600;
  }

  .error-box {
    font-size: 12px;
    color: var(--signal-danger);
    background: var(--signal-danger-bg);
    border: 1px solid var(--signal-danger-border);
    border-radius: var(--radius-sm);
    padding: 8px 10px;
    white-space: pre-line;
  }

  .modal-footer {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding-top: 10px;
    border-top: 1px solid var(--border-hairline);
  }

  .modal-footer.empty {
    display: none;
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

  .btn.primary {
    background: var(--accent);
    border-color: var(--accent);
    color: var(--accent-ink);
    font-weight: 600;
  }

  .btn:disabled {
    opacity: 0.52;
    cursor: default;
  }

  @media (max-width: 560px) {
    .modal-footer {
      flex-direction: column;
      align-items: stretch;
    }

    .footer-actions {
      justify-content: flex-end;
    }
  }
</style>
