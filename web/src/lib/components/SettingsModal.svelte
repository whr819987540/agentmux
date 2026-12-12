<script lang="ts">
  import Icon from './Icon.svelte';
  import { clearStoredToken, getStoredToken, setStoredToken } from '../api';
  import { appStore } from '../stores/app.svelte';
  import type { Preferences } from '../types';

  let form = $state<Preferences>({ ...appStore.preferences });
  let syncedFontSize = appStore.preferences.font_size;
  let localToken = $state(getStoredToken());

  $effect(() => {
    const latest = appStore.preferences.font_size;
    if (latest !== syncedFontSize) {
      syncedFontSize = latest;
      form.font_size = latest;
    }
  });
  let notifPermission = $state<NotificationPermission>(
    typeof Notification !== 'undefined' ? Notification.permission : 'default',
  );
  let saving = $state(false);
  let errorText = $state('');

  async function requestNotificationPermission(): Promise<void> {
    if (typeof Notification === 'undefined') return;
    try {
      notifPermission = await Notification.requestPermission();
    } catch {
      // ignore
    }
  }

  async function handleSave(e: Event): Promise<void> {
    e.preventDefault();
    saving = true;
    errorText = '';
    try {
      await appStore.savePreferences(form);
      if (localToken.trim() && localToken.trim() !== getStoredToken()) {
        setStoredToken(localToken.trim());
        appStore.connectSSE();
      }
      appStore.settingsModalOpen = false;
      appStore.showToast('设置已保存');
    } catch (err) {
      errorText = err instanceof Error ? err.message : '保存设置失败';
    } finally {
      saving = false;
    }
  }

  function handleLogout(): void {
    clearStoredToken();
    appStore.disconnectSSE();
    window.location.reload();
  }
</script>

<svelte:window
  onkeydown={(e) => {
    if (e.key === 'Escape') appStore.settingsModalOpen = false;
  }}
/>

<div
  class="modal-backdrop"
  onclick={() => (appStore.settingsModalOpen = false)}
  role="presentation"
>
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div
    class="modal-card"
    onclick={(e) => e.stopPropagation()}
    role="dialog"
    aria-modal="true"
    aria-labelledby="settings-modal-title"
    tabindex="-1"
  >
    <form class="modal-form" onsubmit={handleSave}>
      <div class="modal-header">
        <h3 id="settings-modal-title">驾驶舱设置</h3>
        <button
          type="button"
          class="close-btn"
          aria-label="关闭"
          onclick={() => (appStore.settingsModalOpen = false)}
        >
          <Icon name="x" size={16} />
        </button>
      </div>

      <div class="form-grid">
        <div class="field">
          <label for="pref-launch-mode">默认派生启动模式</label>
          <select id="pref-launch-mode" bind:value={form.launch_mode}>
            <option value="direct">直启 Agent (direct)</option>
            <option value="shell">Shell 先行 (shell)</option>
          </select>
        </div>

        <div class="field">
          <label for="pref-profile-strategy">子会话账号策略</label>
          <select id="pref-profile-strategy" bind:value={form.profile_strategy}>
            <option value="inherit">继承父节点账号</option>
            <option value="fixed">固定使用默认账号</option>
          </select>
        </div>
      </div>

      <div class="form-grid">
        <div class="field">
          <label for="pref-default-profile">默认 AGY 账号</label>
          <select id="pref-default-profile" bind:value={form.default_profile}>
            {#each appStore.profiles as prof (prof.id)}
              <option value={prof.id}>{prof.label}</option>
            {/each}
          </select>
        </div>

        <div class="field">
          <label for="pref-theme">整体界面外观</label>
          <select id="pref-theme" bind:value={form.theme}>
            <option value="dark">深色石墨 (Dark)</option>
            <option value="light">浅色工作室 (Light)</option>
          </select>
        </div>
      </div>

      <div class="form-grid">
        <div class="field">
          <label for="pref-terminal-theme">终端配色主题</label>
          <select id="pref-terminal-theme" bind:value={form.terminal_theme}>
            <option value="almond">护眼米黄 · Windows Terminal 同款（默认）</option>
            <option value="follow">跟随界面外观 (Follow UI)</option>
            <option value="dark">深色石墨 (Dark)</option>
            <option value="light">浅色纯白 (Light)</option>
          </select>
        </div>

        <div class="field">
          <label for="pref-font-size">终端字号 ({form.font_size}px · Ctrl+ / Ctrl-)</label>
          <input
            id="pref-font-size"
            type="range"
            min="10"
            max="24"
            bind:value={form.font_size}
          />
        </div>
      </div>

      <div class="field">
        <label for="pref-template">父会话上下文提示词模板</label>
        <input id="pref-template" bind:value={form.context_prompt_template} />
      </div>

      <div class="checks">
        <label class="checkbox-row">
          <input type="checkbox" bind:checked={form.inject_parent_context} />
          <span>派生时默认勾选「携带父会话上下文参考」</span>
        </label>
        <label class="checkbox-row">
          <input type="checkbox" bind:checked={form.notify_on_waiting} />
          <span>等待审批 / 输入时发送提醒</span>
        </label>
        <label class="checkbox-row">
          <input type="checkbox" bind:checked={form.notify_on_done} />
          <span>本轮完成时发送提醒</span>
        </label>
        <label class="checkbox-row">
          <input type="checkbox" bind:checked={form.detach_other_clients} />
          <span>打开终端时断开其他 tmux 客户端（关闭则支持与 Windows Terminal 同时查看）</span>
        </label>
        <label class="checkbox-row">
          <input type="checkbox" bind:checked={form.auto_check_updates} />
          <span>自动检测 GitHub Releases 新版本（发现新版本后由用户选择是否更新）</span>
        </label>
      </div>

      <div class="version-row">
        <div class="version-info">
          <span>
            服务端版本:
            <strong>{appStore.updateStatus?.current_version || 'v0.1.3'}</strong>
          </span>
          {#if appStore.hasAvailableUpdate && appStore.updateStatus?.latest_version}
            <span class="version-badge available">可更新至 {appStore.updateStatus.latest_version}</span>
          {:else if appStore.updateStatus?.state === 'up_to_date'}
            <span class="version-badge ok">已是最新</span>
          {/if}
        </div>
        <div class="version-actions">
          {#if appStore.hasAvailableUpdate}
            <button
              type="button"
              class="btn small primary"
              onclick={() => {
                appStore.settingsModalOpen = false;
                appStore.openUpdateModal();
              }}
            >
              查看更新
            </button>
          {/if}
          <button
            type="button"
            class="btn small"
            disabled={appStore.checkingUpdates}
            onclick={() => void appStore.checkForUpdates(false)}
          >
            {appStore.checkingUpdates ? '检查中...' : '检查更新'}
          </button>
        </div>
      </div>

      <div class="notif-row">
        <span>浏览器桌面通知权限: <strong>{notifPermission}</strong></span>
        {#if typeof Notification !== 'undefined' && notifPermission !== 'granted'}
          <button type="button" class="btn small" onclick={requestNotificationPermission}>
            授权桌面通知
          </button>
        {/if}
      </div>

      <div class="field">
        <label for="local-token">本地访问令牌</label>
        <div class="token-row">
          <input id="local-token" type="password" bind:value={localToken} />
          <button type="button" class="btn danger" onclick={handleLogout}>退出登录</button>
        </div>
      </div>

      {#if errorText}
        <div class="error-box" role="alert">{errorText}</div>
      {/if}

      <div class="modal-footer">
        <button
          type="button"
          class="btn"
          onclick={() => (appStore.settingsModalOpen = false)}
        >
          取消
        </button>
        <button type="submit" class="btn primary" disabled={saving}>
          {saving ? '保存中...' : '保存设置'}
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
    backdrop-filter: blur(8px);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 16px;
  }

  .modal-card {
    width: 100%;
    max-width: 540px;
    background: var(--surface-panel);
    border-radius: var(--radius-lg);
    padding: 22px;
    box-shadow: var(--shadow-modal);
    max-height: 90vh;
    overflow-y: auto;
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

  .field label {
    font-size: 12px;
    font-weight: 500;
    color: var(--ink-secondary);
  }

  .field input:not([type='range']),
  .field select {
    width: 100%;
    padding: 8px 10px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    color: var(--ink-primary);
    font-size: 13px;
  }

  .field input[type='range'] {
    accent-color: var(--accent);
  }

  .checks {
    display: flex;
    flex-direction: column;
    gap: 8px;
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-md);
    padding: 11px 12px;
  }

  .checkbox-row {
    display: flex;
    align-items: flex-start;
    gap: 8px;
    font-size: 12.5px;
    color: var(--ink-primary);
    cursor: pointer;
    line-height: 1.4;
  }

  .checkbox-row input {
    margin-top: 2px;
    accent-color: var(--accent);
  }

  .notif-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    font-size: 12px;
    color: var(--ink-secondary);
  }

  .version-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding: 9px 11px;
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-sm);
    font-size: 12px;
    color: var(--ink-secondary);
  }

  .version-info {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }

  .version-badge {
    font-size: 11px;
    font-weight: 600;
    padding: 1px 7px;
    border-radius: 999px;
  }

  .version-badge.available {
    color: var(--accent);
    background: var(--accent-soft);
    border: 1px solid var(--accent-border);
  }

  .version-badge.ok {
    color: var(--signal-done);
    background: var(--signal-done-bg);
    border: 1px solid var(--signal-done-border);
  }

  .version-actions {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    flex-shrink: 0;
  }

  .token-row {
    display: flex;
    gap: 8px;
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
    flex-shrink: 0;
  }

  .btn.small {
    padding: 4px 10px;
    font-size: 12px;
  }

  .btn.primary {
    background: var(--accent);
    border-color: var(--accent);
    color: var(--accent-ink);
    font-weight: 600;
  }

  .btn.danger {
    color: var(--signal-danger);
    border-color: var(--signal-danger-border);
    background: var(--signal-danger-bg);
  }
</style>
