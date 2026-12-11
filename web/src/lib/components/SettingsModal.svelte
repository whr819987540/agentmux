<script lang="ts">
  import { clearStoredToken, getStoredToken, setStoredToken } from '../api';
  import { appStore } from '../stores/app.svelte';
  import type { Preferences } from '../types';

  let form = $state<Preferences>({ ...appStore.preferences });
  let localToken = $state(getStoredToken());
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
        onclick={() => (appStore.settingsModalOpen = false)}
      >
        ✕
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
        <label for="pref-theme">界面主题</label>
        <select id="pref-theme" bind:value={form.theme}>
          <option value="dark">深色 (Dark)</option>
          <option value="light">浅色 (Light)</option>
        </select>
      </div>
    </div>

    <div class="field">
      <label for="pref-font-size">终端字号 ({form.font_size}px)</label>
      <input
        id="pref-font-size"
        type="range"
        min="10"
        max="24"
        bind:value={form.font_size}
      />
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
        <span>等待审批 / 输入 (`waiting_input`) 时推送通知</span>
      </label>
      <label class="checkbox-row">
        <input type="checkbox" bind:checked={form.notify_on_done} />
        <span>本轮完成 (`done`) 时推送通知</span>
      </label>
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
      <label for="local-token">本地 Access Token</label>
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
    background: rgba(9, 13, 20, 0.72);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 16px;
  }

  .modal-card {
    width: 100%;
    max-width: 540px;
    background: var(--bg-panel);
    border: 1px solid var(--border-color);
    border-radius: 12px;
    padding: 20px;
    box-shadow: 0 20px 50px rgba(0, 0, 0, 0.45);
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
    color: var(--text-primary);
  }

  .close-btn {
    border: none;
    background: transparent;
    color: var(--text-muted);
    font-size: 16px;
    cursor: pointer;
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
    font-weight: 600;
    color: var(--text-secondary);
  }

  .field input:not([type='range']),
  .field select {
    width: 100%;
    box-sizing: border-box;
    padding: 8px 10px;
    border-radius: 7px;
    border: 1px solid var(--border-color);
    background: var(--bg-input);
    color: var(--text-primary);
    font-size: 13px;
  }

  .checks {
    display: flex;
    flex-direction: column;
    gap: 6px;
    background: var(--bg-sidebar);
    border: 1px solid var(--border-color);
    border-radius: 8px;
    padding: 10px;
  }

  .checkbox-row {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 12.5px;
    color: var(--text-primary);
    cursor: pointer;
  }

  .notif-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    font-size: 12px;
    color: var(--text-secondary);
  }

  .token-row {
    display: flex;
    gap: 8px;
  }

  .error-box {
    font-size: 12px;
    color: #ff7b72;
    background: rgba(248, 81, 73, 0.12);
    border: 1px solid rgba(248, 81, 73, 0.35);
    border-radius: 6px;
    padding: 8px 10px;
  }

  .modal-footer {
    display: flex;
    justify-content: flex-end;
    gap: 8px;
  }

  .btn {
    border: 1px solid var(--border-color);
    background: var(--bg-chip);
    color: var(--text-primary);
    border-radius: 7px;
    padding: 8px 14px;
    font-size: 13px;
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
    color: #fff;
    font-weight: 600;
  }

  .btn.danger {
    color: #f87171;
    border-color: rgba(248, 113, 113, 0.35);
  }
</style>
