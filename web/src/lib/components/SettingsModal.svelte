<script lang="ts">
  import { onMount } from 'svelte';
  import Icon from './Icon.svelte';
  import { clearStoredToken, getStoredToken, setStoredToken } from '../api';
  import { appStore } from '../stores/app.svelte';
  import type { Preferences } from '../types';

  interface DesktopUpdateSnapshot {
    current_version?: string;
    latest_version?: string | null;
    update_available?: boolean;
    phase?: string;
    can_auto_install?: boolean;
    last_error?: string | null;
  }

  type TauriInvokeFn = (cmd: string, args?: Record<string, unknown>) => Promise<unknown>;

  function getTauriInvoke(): TauriInvokeFn | null {
    if (typeof window === 'undefined') return null;
    const win = window as unknown as {
      __TAURI__?: { core?: { invoke?: TauriInvokeFn } };
      __TAURI_INTERNALS__?: { invoke?: TauriInvokeFn };
    };
    return win.__TAURI__?.core?.invoke ?? win.__TAURI_INTERNALS__?.invoke ?? null;
  }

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

  // Optional Windows Tauri desktop client update state (shown only when running inside Tauri)
  let hasDesktopBridge = $state(false);
  let desktopUpdate = $state<DesktopUpdateSnapshot | null>(null);
  let checkingDesktop = $state(false);
  let sendingTestNotif = $state(false);

  const serverBusy = $derived(
    appStore.applyingUpdate ||
      appStore.restartingAfterUpdate ||
      appStore.updateStatus?.state === 'downloading' ||
      appStore.updateStatus?.state === 'installing' ||
      appStore.updateStatus?.state === 'restarting',
  );

  onMount(() => {
    const invoke = getTauriInvoke();
    if (!invoke) return;
    hasDesktopBridge = true;
    void invoke('get_update_status')
      .then((snap) => {
        if (snap && typeof snap === 'object') {
          desktopUpdate = snap as DesktopUpdateSnapshot;
        }
      })
      .catch(() => {
        // ignore if desktop client is older and doesn't expose updater commands yet
      });
  });

  async function requestNotificationPermission(): Promise<void> {
    if (typeof Notification === 'undefined') return;
    try {
      notifPermission = await Notification.requestPermission();
    } catch {
      // ignore
    }
  }

  async function handleServerAutoUpdate(): Promise<void> {
    if (serverBusy) {
      appStore.settingsModalOpen = false;
      appStore.openUpdateModal();
      return;
    }
    if (appStore.hasAvailableUpdate) {
      appStore.settingsModalOpen = false;
      appStore.openUpdateModal();
      if (appStore.updateStatus?.can_self_update) {
        void appStore.applyUpdate();
      }
      return;
    }
    const status = await appStore.checkForUpdates(false);
    if (status?.update_available) {
      appStore.settingsModalOpen = false;
      appStore.openUpdateModal();
    }
  }

  async function handleDesktopCheckUpdate(): Promise<void> {
    const invoke = getTauriInvoke();
    if (!invoke || checkingDesktop) return;
    checkingDesktop = true;
    try {
      const snap = (await invoke('check_for_updates', {
        openDialogIfAvailable: false,
      })) as DesktopUpdateSnapshot;
      desktopUpdate = snap;
      if (snap?.update_available && snap?.latest_version) {
        appStore.showToast(`发现桌面客户端新版本 ${snap.latest_version}`);
      } else {
        appStore.showToast(`桌面客户端已是最新版本 (${snap?.current_version || 'v0.1.4'})`);
      }
    } catch (err) {
      appStore.showToast(`检查桌面客户端更新失败: ${err instanceof Error ? err.message : String(err)}`);
    } finally {
      checkingDesktop = false;
    }
  }

  async function handleDesktopAutoUpdate(): Promise<void> {
    const invoke = getTauriInvoke();
    if (!invoke) return;
    try {
      await invoke('open_update_dialog');
      if (desktopUpdate?.update_available && desktopUpdate?.can_auto_install) {
        await invoke('start_desktop_update');
      } else {
        const snap = (await invoke('check_for_updates', {
          openDialogIfAvailable: false,
        })) as DesktopUpdateSnapshot;
        desktopUpdate = snap;
      }
    } catch (err) {
      appStore.showToast(`桌面客户端更新失败: ${err instanceof Error ? err.message : String(err)}`);
    }
  }

  async function handleDesktopTestNotification(): Promise<void> {
    const invoke = getTauriInvoke();
    if (!invoke || sendingTestNotif) return;
    sendingTestNotif = true;
    try {
      await invoke('send_test_notification');
      appStore.showToast('已发送 Windows 测试通知，请查看系统右下角/通知中心');
    } catch (err) {
      appStore.showToast(`测试通知失败: ${err instanceof Error ? err.message : String(err)}`);
    } finally {
      sendingTestNotif = false;
    }
  }

  async function handleOpenDesktopSettings(): Promise<void> {
    const invoke = getTauriInvoke();
    if (!invoke) return;
    try {
      await invoke('open_settings_dialog');
    } catch (err) {
      appStore.showToast(`无法打开客户端设置: ${err instanceof Error ? err.message : String(err)}`);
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
        <div class="header-title">
          <span class="header-icon">
            <Icon name="settings" size={16} />
          </span>
          <div>
            <h3 id="settings-modal-title">驾驶舱设置</h3>
            <p class="header-subtitle">终端外观、派生行为、提醒与版本更新</p>
          </div>
        </div>
        <button
          type="button"
          class="close-btn"
          aria-label="关闭"
          onclick={() => (appStore.settingsModalOpen = false)}
        >
          <Icon name="x" size={16} />
        </button>
      </div>

      <div class="modal-body">
        <section class="settings-section">
          <div class="section-head">
            <Icon name="download" size={14} />
            <h4>版本与自动更新</h4>
          </div>

          <div class="section-card update-card">
            <div class="update-row">
              <div class="update-meta">
                <span class="update-target">Linux 服务端</span>
                <code class="ver-chip">{appStore.updateStatus?.current_version || 'v0.1.4'}</code>
                {#if appStore.hasAvailableUpdate && appStore.updateStatus?.latest_version}
                  <span class="version-badge available">可更新至 {appStore.updateStatus.latest_version}</span>
                {:else if appStore.updateStatus?.state === 'up_to_date'}
                  <span class="version-badge ok">已是最新</span>
                {:else if serverBusy}
                  <span class="version-badge available">更新中...</span>
                {/if}
              </div>
              <div class="update-actions">
                <button
                  type="button"
                  class="btn small"
                  disabled={appStore.checkingUpdates || serverBusy}
                  onclick={() => void appStore.checkForUpdates(false)}
                >
                  {appStore.checkingUpdates ? '检查中...' : '检查更新'}
                </button>
                <button
                  type="button"
                  class="btn small primary"
                  disabled={appStore.checkingUpdates}
                  onclick={() => void handleServerAutoUpdate()}
                >
                  <Icon name="download" size={12} />
                  <span>
                    {#if serverBusy}
                      查看进度
                    {:else if appStore.hasAvailableUpdate && appStore.updateStatus?.latest_version}
                      自动更新 ({appStore.updateStatus.latest_version})
                    {:else}
                      自动更新
                    {/if}
                  </span>
                </button>
              </div>
            </div>

            {#if hasDesktopBridge}
              <div class="section-divider"></div>
              <div class="update-row">
                <div class="update-meta">
                  <span class="update-target">桌面客户端</span>
                  <code class="ver-chip">{desktopUpdate?.current_version || 'v0.1.4'}</code>
                  {#if desktopUpdate?.update_available && desktopUpdate?.latest_version}
                    <span class="version-badge available">可更新至 {desktopUpdate.latest_version}</span>
                  {:else if desktopUpdate?.phase === 'up_to_date'}
                    <span class="version-badge ok">已是最新</span>
                  {/if}
                </div>
                <div class="update-actions">
                  <button
                    type="button"
                    class="btn small"
                    disabled={checkingDesktop}
                    onclick={() => void handleDesktopCheckUpdate()}
                  >
                    {checkingDesktop ? '检查中...' : '检查更新'}
                  </button>
                  <button
                    type="button"
                    class="btn small primary"
                    disabled={checkingDesktop}
                    onclick={() => void handleDesktopAutoUpdate()}
                  >
                    <Icon name="download" size={12} />
                    <span>
                      {desktopUpdate?.update_available && desktopUpdate?.latest_version
                        ? `自动更新 (${desktopUpdate.latest_version})`
                        : '自动更新'}
                    </span>
                  </button>
                </div>
              </div>
            {/if}

            <div class="section-divider"></div>
            <label class="checkbox-row">
              <input type="checkbox" bind:checked={form.auto_check_updates} />
              <span>启动时自动检测 GitHub Releases 新版本（发现后由用户选择是否更新）</span>
            </label>
          </div>
        </section>

        <section class="settings-section">
          <div class="section-head">
            <Icon name="sliders" size={14} />
            <h4>外观与终端</h4>
          </div>

          <div class="section-card">
            <div class="form-grid">
              <div class="field">
                <label for="pref-theme">整体界面外观</label>
                <select id="pref-theme" bind:value={form.theme}>
                  <option value="dark">深色石墨 (Dark)</option>
                  <option value="light">浅色工作室 (Light)</option>
                </select>
              </div>

              <div class="field">
                <label for="pref-terminal-theme">终端配色主题</label>
                <select id="pref-terminal-theme" bind:value={form.terminal_theme}>
                  <option value="almond">护眼米黄 · Windows Terminal 同款</option>
                  <option value="follow">跟随界面外观 (Follow UI)</option>
                  <option value="dark">深色石墨 (Dark)</option>
                  <option value="light">浅色纯白 (Light)</option>
                </select>
              </div>
            </div>

            <div class="field">
              <div class="range-header">
                <label for="pref-font-size">终端字号（快捷键 Ctrl+ / Ctrl-）</label>
                <span class="range-val">{form.font_size}px</span>
              </div>
              <input
                id="pref-font-size"
                type="range"
                min="10"
                max="24"
                bind:value={form.font_size}
              />
            </div>

            <label class="checkbox-row">
              <input type="checkbox" bind:checked={form.detach_other_clients} />
              <span>打开终端时断开其他 tmux 客户端（关闭则支持与 Windows Terminal 同时查看）</span>
            </label>
          </div>
        </section>

        <section class="settings-section">
          <div class="section-head">
            <Icon name="terminal" size={14} />
            <h4>会话派生与提醒</h4>
          </div>

          <div class="section-card">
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
                {#if hasDesktopBridge}
                  <span class="field-caption">Windows 桌面通知</span>
                  <div class="perm-inline">
                    <button
                      type="button"
                      class="btn small"
                      disabled={sendingTestNotif}
                      onclick={() => void handleDesktopTestNotification()}
                    >
                      {sendingTestNotif ? '发送中...' : '发送测试通知'}
                    </button>
                    <button
                      type="button"
                      class="btn small"
                      onclick={() => void handleOpenDesktopSettings()}
                    >
                      客户端设置
                    </button>
                  </div>
                {:else}
                  <span class="field-caption">浏览器桌面通知权限</span>
                  <div class="perm-inline">
                    <span class="perm-state">{notifPermission}</span>
                    {#if typeof Notification !== 'undefined' && notifPermission !== 'granted'}
                      <button type="button" class="btn small" onclick={requestNotificationPermission}>
                        授权通知
                      </button>
                    {/if}
                  </div>
                {/if}
              </div>
            </div>

            <div class="field">
              <label for="pref-template">父会话上下文提示词模板</label>
              <input id="pref-template" bind:value={form.context_prompt_template} />
            </div>

            <div class="check-stack">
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
            </div>
          </div>
        </section>

        <section class="settings-section">
          <div class="section-head">
            <Icon name="link" size={14} />
            <h4>访问凭证</h4>
          </div>

          <div class="section-card">
            <div class="field">
              <label for="local-token">本地访问令牌</label>
              <div class="token-row">
                <input id="local-token" type="password" bind:value={localToken} />
                <button type="button" class="btn danger" onclick={handleLogout}>退出登录</button>
              </div>
            </div>
          </div>
        </section>

        {#if errorText}
          <div class="error-box" role="alert">{errorText}</div>
        {/if}
      </div>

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
    max-width: 600px;
    max-height: 90vh;
    background: var(--surface-panel);
    border: 1px solid var(--border-strong);
    border-radius: var(--radius-lg);
    box-shadow: var(--shadow-modal);
    display: flex;
    flex-direction: column;
    overflow: hidden;
  }

  .modal-form {
    display: flex;
    flex-direction: column;
    min-height: 0;
    max-height: 90vh;
  }

  .modal-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 16px 20px 14px;
    border-bottom: 1px solid var(--border-hairline);
    flex-shrink: 0;
  }

  .header-title {
    display: flex;
    align-items: center;
    gap: 10px;
  }

  .header-icon {
    width: 32px;
    height: 32px;
    border-radius: 9px;
    background: var(--accent-soft);
    border: 1px solid var(--accent-border);
    color: var(--accent);
    display: inline-flex;
    align-items: center;
    justify-content: center;
    flex-shrink: 0;
  }

  .modal-header h3 {
    margin: 0;
    font-size: 15.5px;
    font-weight: 600;
    color: var(--ink-primary);
  }

  .header-subtitle {
    margin: 2px 0 0;
    font-size: 11.5px;
    color: var(--ink-muted);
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

  .modal-body {
    flex: 1;
    min-height: 0;
    overflow-y: auto;
    padding: 16px 20px;
    display: flex;
    flex-direction: column;
    gap: 16px;
  }

  .settings-section {
    display: flex;
    flex-direction: column;
    gap: 7px;
  }

  .section-head {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    color: var(--ink-secondary);
    padding-left: 2px;
  }

  .section-head h4 {
    margin: 0;
    font-size: 12px;
    font-weight: 600;
    letter-spacing: 0.01em;
    color: var(--ink-secondary);
  }

  .section-card {
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-md);
    padding: 13px 14px;
    display: flex;
    flex-direction: column;
    gap: 12px;
  }

  .update-card {
    border-color: var(--border-strong);
  }

  .update-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    flex-wrap: wrap;
  }

  .update-meta {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }

  .update-target {
    font-size: 12.5px;
    font-weight: 600;
    color: var(--ink-primary);
  }

  .ver-chip {
    font-size: 11.5px;
    font-weight: 600;
    padding: 1px 7px;
    border-radius: 5px;
    background: var(--surface-chip);
    border: 1px solid var(--border-strong);
    color: var(--ink-primary);
  }

  .update-actions {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    flex-shrink: 0;
  }

  .section-divider {
    height: 1px;
    background: var(--border-hairline);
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

  .field label,
  .field-caption {
    font-size: 12px;
    font-weight: 500;
    color: var(--ink-secondary);
  }

  .range-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }

  .range-val {
    font-size: 12px;
    font-weight: 600;
    font-variant-numeric: tabular-nums;
    color: var(--ink-primary);
  }

  .field input:not([type='range']),
  .field select {
    width: 100%;
    padding: 7px 10px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-strong);
    background: var(--surface-panel);
    color: var(--ink-primary);
    font-size: 12.5px;
  }

  .field input[type='range'] {
    width: 100%;
    accent-color: var(--accent);
  }

  .perm-inline {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 6px 10px;
    min-height: 33px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-strong);
    background: var(--surface-panel);
  }

  .perm-state {
    font-size: 12px;
    font-weight: 500;
    color: var(--ink-primary);
  }

  .check-stack {
    display: flex;
    flex-direction: column;
    gap: 8px;
    padding-top: 2px;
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
    padding: 13px 20px;
    border-top: 1px solid var(--border-hairline);
    background: var(--surface-panel);
    flex-shrink: 0;
  }

  .btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 5px;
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

  .btn:hover:not(:disabled) {
    background: var(--surface-hover);
  }

  .btn:disabled {
    opacity: 0.55;
    cursor: not-allowed;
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

  .btn.primary:hover:not(:disabled) {
    background: var(--accent-hover);
    border-color: var(--accent-hover);
  }

  .btn.danger {
    color: var(--signal-danger);
    border-color: var(--signal-danger-border);
    background: var(--signal-danger-bg);
  }

  @media (max-width: 560px) {
    .form-grid {
      grid-template-columns: 1fr;
    }
  }
</style>
