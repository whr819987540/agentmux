<script lang="ts">
  import { onDestroy, onMount } from 'svelte';
  import Icon from './Icon.svelte';
  import { deleteSession } from '../api';
  import { appStore } from '../stores/app.svelte';
  import { modalShell } from '../utils/modalShell';
  import { pageActions, suppressDesktopTokenHandover } from '../utils/desktopAuth';
  import { notificationPermissionLabel } from '../utils/attention';
  import type { Preferences, ShortcutActionId } from '../types';
  import {
    classifyDesktopUpdateBadge,
    classifyServerUpdateBadge,
    formatDesktopCheckUpdateToast,
    normalizeDefaultAgyProfile,
    saveSettingsChanges,
    type DesktopUpdateSnapshot,
  } from '../utils/modalsTreeHelpers';
  import {
    MAX_UPLOAD_MAX_MB,
    MIN_UPLOAD_MAX_MB,
    isValidUploadMaxMb,
  } from '../utils/fileUpload';
  import {
    DEFAULT_SHORTCUTS,
    SHORTCUT_ACTIONS,
    SHORTCUT_ACTION_MAP,
    SHORTCUT_CATEGORIES,
    areShortcutsDefault,
    captureShortcutFromEvent,
    describeTerminalKeyCapture,
    findAppConflicts,
    formatHeldModifiers,
    formatShortcutLabel,
    formatShortcutParts,
    getReservedShortcutWarning,
    handledShortcutEvents,
    mergeShortcuts,
  } from '../utils/shortcuts';

  type SettingsTab = 'general' | 'shortcuts';

  type TauriInvokeFn = (cmd: string, args?: Record<string, unknown>) => Promise<unknown>;

  function getTauriInvoke(): TauriInvokeFn | null {
    if (typeof window === 'undefined') return null;
    const win = window as unknown as {
      __TAURI__?: { core?: { invoke?: TauriInvokeFn } };
      __TAURI_INTERNALS__?: { invoke?: TauriInvokeFn };
    };
    return win.__TAURI__?.core?.invoke ?? win.__TAURI_INTERNALS__?.invoke ?? null;
  }

  // R3-M-06: the cheat sheet's "在设置中修改" opens the shortcuts tab.
  // svelte-ignore state_referenced_locally
  let activeTab = $state<SettingsTab>(appStore.settingsInitialTab);
  appStore.settingsInitialTab = 'general';
  const initialPreferences: Preferences = {
    ...appStore.preferences,
    shortcuts: mergeShortcuts(appStore.preferences.shortcuts),
  };
  const baseline: Preferences = {
    ...initialPreferences,
    shortcuts: { ...initialPreferences.shortcuts },
  };
  let form = $state<Preferences>({
    ...initialPreferences,
    default_profile: normalizeDefaultAgyProfile(
      initialPreferences.default_profile,
      appStore.agyProfiles,
    ),
    shortcuts: { ...initialPreferences.shortcuts },
  });
  // R3-M-10: what the form looked like when the dialog opened (for the backdrop's dirty check).
  const pristineForm = JSON.stringify(form);
  let syncedFontSize = initialPreferences.font_size;
  let loggingOut = $state(false);

  // Shortcut recording state
  let recordingActionId = $state<ShortcutActionId | null>(null);
  let recordingPreview = $state('请按下新快捷键...');
  let recordingErrorActionId = $state<ShortcutActionId | null>(null);
  let recordingErrorText = $state('');

  $effect(() => {
    const latest = appStore.preferences.font_size;
    if (latest !== syncedFontSize) {
      syncedFontSize = latest;
      baseline.font_size = latest;
      form.font_size = latest;
    }
  });

  $effect(() => {
    const normalized = normalizeDefaultAgyProfile(form.default_profile, appStore.agyProfiles);
    if (normalized !== form.default_profile) {
      form.default_profile = normalized;
    }
  });

  $effect(() => {
    if (appStore.authLocked && recordingActionId !== null) {
      stopRecording();
    }
  });

  $effect(() => {
    appStore.shortcutRecordingActive = recordingActionId !== null;
  });

  let notifPermission = $state<NotificationPermission>(
    typeof Notification !== 'undefined' ? Notification.permission : 'default',
  );
  // R3-L-10: the permission in words, with what to do when the browser blocked it.
  const notifPermissionInfo = $derived(
    notificationPermissionLabel(typeof Notification === 'undefined' ? 'unsupported' : notifPermission),
  );
  let saving = $state(false);
  let errorText = $state('');

  // Optional Windows Tauri desktop client update state (shown only when running inside Tauri)
  let hasDesktopBridge = $state(false);
  // Shared with UpdateModal / one-click update (App.svelte follows the desktop updater).
  const desktopUpdate = $derived(appStore.desktopUpdate);
  let checkingDesktop = $state(false);
  let openingDesktopUpdate = $state(false);
  let sendingTestNotif = $state(false);

  const serverBusy = $derived(
    appStore.applyingUpdate ||
      appStore.restartingAfterUpdate ||
      appStore.updateStatus?.state === 'downloading' ||
      appStore.updateStatus?.state === 'installing' ||
      appStore.updateStatus?.state === 'restarting',
  );

  const serverUpdateBadge = $derived(
    classifyServerUpdateBadge(
      appStore.updateStatus,
      appStore.checkingUpdates,
      serverBusy,
      appStore.hasAvailableUpdate,
    ),
  );

  const desktopUpdateBadge = $derived(classifyDesktopUpdateBadge(desktopUpdate, checkingDesktop));

  const appConflicts = $derived.by(() => findAppConflicts(form.shortcuts));
  const conflictCount = $derived(appConflicts.size);
  const shortcutsAllDefault = $derived.by(() => areShortcutsDefault(form.shortcuts));

  const fontSizeShortcutHint = $derived.by(() => {
    const inc = form.shortcuts.font_zoom_in ? formatShortcutLabel(form.shortcuts.font_zoom_in) : '';
    const dec = form.shortcuts.font_zoom_out
      ? formatShortcutLabel(form.shortcuts.font_zoom_out)
      : '';
    if (inc && dec) return `（快捷键 ${inc} / ${dec}）`;
    if (inc) return `（放大 ${inc}）`;
    if (dec) return `（缩小 ${dec}）`;
    return '';
  });

  const projectTagShortcutHint = $derived.by(() => {
    const binding = form.shortcuts.toggle_project_tags
      ? formatShortcutLabel(form.shortcuts.toggle_project_tags)
      : '';
    return binding ? `（快捷键 ${binding}）` : '';
  });

  function stopRecording(): void {
    recordingActionId = null;
    recordingPreview = '请按下新快捷键...';
  }

  function startRecording(actionId: ShortcutActionId): void {
    if (recordingActionId === actionId) {
      stopRecording();
      return;
    }
    recordingActionId = actionId;
    recordingPreview = '请按下新快捷键...';
    recordingErrorActionId = null;
    recordingErrorText = '';
    errorText = '';
  }

  function switchTab(tab: SettingsTab): void {
    if (tab !== activeTab) {
      stopRecording();
      activeTab = tab;
    }
  }

  function clearShortcut(actionId: ShortcutActionId): void {
    if (recordingActionId === actionId) {
      stopRecording();
    }
    if (recordingErrorActionId === actionId) {
      recordingErrorActionId = null;
      recordingErrorText = '';
    }
    form.shortcuts = { ...form.shortcuts, [actionId]: '' };
    errorText = '';
  }

  function resetShortcut(actionId: ShortcutActionId): void {
    if (recordingActionId === actionId) {
      stopRecording();
    }
    if (recordingErrorActionId === actionId) {
      recordingErrorActionId = null;
      recordingErrorText = '';
    }
    form.shortcuts = {
      ...form.shortcuts,
      [actionId]: SHORTCUT_ACTION_MAP[actionId].defaultBinding,
    };
    errorText = '';
  }

  function resetAllShortcuts(): void {
    stopRecording();
    recordingErrorActionId = null;
    recordingErrorText = '';
    form.shortcuts = { ...DEFAULT_SHORTCUTS };
    errorText = '';
  }

  function overrideConflictingActions(keepActionId: ShortcutActionId): void {
    const others = appConflicts.get(keepActionId);
    if (!others || others.length === 0) return;
    const next = { ...form.shortcuts };
    for (const otherId of others) {
      next[otherId] = '';
    }
    form.shortcuts = next;
    errorText = '';
  }

  function handleRecordKeyDown(ev: KeyboardEvent): void {
    if (!recordingActionId || appStore.authLocked) return;
    ev.preventDefault();
    ev.stopPropagation();
    handledShortcutEvents.add(ev);

    const result = captureShortcutFromEvent(ev);
    if (result.kind === 'modifier-only') {
      recordingPreview = formatHeldModifiers(ev);
      return;
    }
    if (result.kind === 'cancelled') {
      recordingErrorActionId = null;
      recordingErrorText = '';
      stopRecording();
      return;
    }
    if (result.kind === 'invalid') {
      recordingErrorActionId = recordingActionId;
      recordingErrorText = result.error || '无效的快捷键组合';
      return;
    }
    if (result.kind === 'captured' && result.shortcut) {
      const targetId = recordingActionId;
      form.shortcuts = { ...form.shortcuts, [targetId]: result.shortcut };
      recordingErrorActionId = null;
      recordingErrorText = '';
      errorText = '';
      stopRecording();
    }
  }

  function handleRecordKeyUp(ev: KeyboardEvent): void {
    if (!recordingActionId || appStore.authLocked) return;
    recordingPreview = formatHeldModifiers(ev);
  }

  function handleWindowBlur(): void {
    if (recordingActionId) {
      stopRecording();
    }
  }

  onMount(() => {
    window.addEventListener('keydown', handleRecordKeyDown, true);
    window.addEventListener('keyup', handleRecordKeyUp, true);
    window.addEventListener('blur', handleWindowBlur);

    const invoke = getTauriInvoke();
    if (!invoke) return;
    hasDesktopBridge = true;
    void invoke('get_update_status')
      .then((snap) => {
        if (snap && typeof snap === 'object') {
          appStore.setDesktopUpdate(snap as DesktopUpdateSnapshot);
        }
      })
      .catch(() => {
        // ignore if desktop client is older and doesn't expose updater commands yet
      });
  });

  onDestroy(() => {
    appStore.shortcutRecordingActive = false;
    window.removeEventListener('keydown', handleRecordKeyDown, true);
    window.removeEventListener('keyup', handleRecordKeyUp, true);
    window.removeEventListener('blur', handleWindowBlur);
  });

  async function requestNotificationPermission(): Promise<void> {
    if (typeof Notification === 'undefined') return;
    try {
      notifPermission = await Notification.requestPermission();
    } catch {
      // ignore
    }
    appStore.syncBrowserNotificationPermission();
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
      appStore.setDesktopUpdate(snap);
      const toastMsg = formatDesktopCheckUpdateToast(snap);
      if (toastMsg) {
        appStore.showToast(toastMsg);
      }
    } catch (err) {
      appStore.showToast(
        `检查桌面客户端更新失败: ${err instanceof Error ? err.message : String(err)}`,
      );
    } finally {
      checkingDesktop = false;
    }
  }

  async function handleDesktopAutoUpdate(): Promise<void> {
    const invoke = getTauriInvoke();
    if (!invoke || openingDesktopUpdate) return;
    openingDesktopUpdate = true;
    try {
      await invoke('open_update_dialog');
      if (desktopUpdate?.update_available && desktopUpdate?.can_auto_install) {
        await invoke('start_desktop_update');
      } else {
        const snap = (await invoke('check_for_updates', {
          openDialogIfAvailable: false,
        })) as DesktopUpdateSnapshot;
        appStore.setDesktopUpdate(snap);
      }
    } catch (err) {
      appStore.showToast(
        `桌面客户端更新失败: ${err instanceof Error ? err.message : String(err)}`,
      );
    } finally {
      openingDesktopUpdate = false;
    }
  }

  // One-click update: the server first, then (after the page reloads) the desktop client.
  const oneClickBlocked = $derived(
    appStore.oneClickBusy || appStore.checkingUpdates || checkingDesktop || openingDesktopUpdate,
  );

  const oneClickLabel = $derived.by(() => {
    if (appStore.oneClickBusy) return '准备中...';
    if (serverBusy) return '查看进度';
    if (appStore.oneClickCoversBoth) return '一键更新全部';
    return '一键检查并更新';
  });

  function handleOneClickUpdate(): void {
    void appStore.startOneClickUpdate();
  }

  async function handleDesktopTestNotification(): Promise<void> {
    const invoke = getTauriInvoke();
    if (!invoke || sendingTestNotif) return;
    sendingTestNotif = true;
    try {
      await invoke('send_test_notification');
      appStore.showToast('已发送测试通知，请查看系统通知/通知中心');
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
    if (recordingActionId) {
      stopRecording();
    }
    if (appConflicts.size > 0) {
      activeTab = 'shortcuts';
      errorText = '存在快捷键冲突，请修改或点击「覆盖原绑定」解决冲突后再保存';
      return;
    }
    // An emptied number input binds to null; never send that (or a fraction) to the server.
    if (!isValidUploadMaxMb(form.upload_max_mb)) {
      activeTab = 'general';
      errorText = `终端上传文件大小上限需为 ${MIN_UPLOAD_MAX_MB}–${MAX_UPLOAD_MAX_MB} 之间的整数 (MB)`;
      return;
    }
    saving = true;
    errorText = '';
    try {
      await saveSettingsChanges({
        baseline,
        draft: { ...form, shortcuts: { ...form.shortcuts } },
        agyProfiles: appStore.agyProfiles,
        savePreferences: (patch) => appStore.savePreferences(patch),
      });

      appStore.settingsModalOpen = false;
      appStore.showToast('设置已保存');
    } catch (err) {
      errorText = err instanceof Error ? err.message : '保存设置失败';
    } finally {
      saving = false;
    }
  }

  // R3-M-10: no closing while saving (the error would vanish with the dialog).
  function close(): void {
    if (saving) return;
    appStore.settingsModalOpen = false;
  }

  async function handleLogout(): Promise<void> {
    if (loggingOut) return;
    loggingOut = true;
    errorText = '';
    try {
      // R2-M-02: the session lives in an HttpOnly cookie that only the server can expire.
      await deleteSession();
    } catch (err) {
      errorText = `退出登录失败: ${err instanceof Error ? err.message : String(err)}`;
      loggingOut = false;
      return;
    }
    // R3-L-03 (Web): the desktop client must not sign straight back in after the reload.
    suppressDesktopTokenHandover();
    appStore.disconnectSSE();
    pageActions.reload();
  }
</script>

<div
  class="modal-backdrop"
  role="presentation"
  use:modalShell={{
    onClose: close,
    canClose: () => !saving,
    escape: () => !recordingActionId,
    dirty: () => JSON.stringify(form) !== pristineForm,
    onBackdropRefused: () => appStore.hintUnsavedModalInput(),
  }}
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
            <p class="header-subtitle">终端外观、快捷键绑定、派生行为与版本更新</p>
          </div>
        </div>
        <button
          type="button"
          class="close-btn"
          aria-label="关闭"
          disabled={saving}
          onclick={close}
        >
          <Icon name="x" size={16} />
        </button>
      </div>

      <div class="settings-layout">
        <nav class="settings-nav" aria-label="设置分类">
          <!-- R3-L-12: the dialog opens on its current section, not inside a form field. -->
          <button
            type="button"
            class="nav-item"
            class:active={activeTab === 'general'}
            aria-current={activeTab === 'general' ? 'page' : undefined}
            data-autofocus={activeTab === 'general' ? '' : undefined}
            onclick={() => switchTab('general')}
          >
            <Icon name="sliders" size={14} />
            <span>常规设置</span>
          </button>
          <button
            type="button"
            class="nav-item"
            class:active={activeTab === 'shortcuts'}
            aria-current={activeTab === 'shortcuts' ? 'page' : undefined}
            data-autofocus={activeTab === 'shortcuts' ? '' : undefined}
            onclick={() => switchTab('shortcuts')}
          >
            <Icon name="keyboard" size={14} />
            <span>快捷键</span>
            {#if conflictCount > 0}
              <span class="nav-conflict-badge" title="存在快捷键冲突">{conflictCount}</span>
            {/if}
          </button>
        </nav>

        <div class="modal-body">
          {#if activeTab === 'general'}
            <section class="settings-section">
              <div class="section-head">
                <Icon name="download" size={14} />
                <h4>版本与自动更新</h4>
              </div>

              <div class="section-card update-card">
                <div class="update-row">
                  <div class="update-meta">
                    <span class="update-target">Linux 服务端</span>
                    <code class="ver-chip">{appStore.updateStatus?.current_version || 'v1.1.0'}</code>
                    {#if serverUpdateBadge}
                      <span
                        class="version-badge"
                        class:available={serverUpdateBadge.variant === 'available'}
                        class:ok={serverUpdateBadge.variant === 'ok'}
                        class:error={serverUpdateBadge.variant === 'error'}
                        class:checking={serverUpdateBadge.variant === 'checking'}
                        title={serverUpdateBadge.title || undefined}
                      >
                        {serverUpdateBadge.label}
                      </span>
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
                      <code class="ver-chip">{desktopUpdate?.current_version || 'v1.1.0'}</code>
                      {#if desktopUpdateBadge}
                        <span
                          class="version-badge"
                          class:available={desktopUpdateBadge.variant === 'available'}
                          class:ok={desktopUpdateBadge.variant === 'ok'}
                          class:error={desktopUpdateBadge.variant === 'error'}
                          class:checking={desktopUpdateBadge.variant === 'checking'}
                          title={desktopUpdateBadge.title || undefined}
                        >
                          {desktopUpdateBadge.label}
                        </span>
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
                        disabled={checkingDesktop || openingDesktopUpdate}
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

                {#if hasDesktopBridge}
                  <div class="section-divider"></div>
                  <div class="one-click-row" data-testid="settings-one-click">
                    <div class="one-click-meta">
                      <span class="update-target">一键更新</span>
                      <span class="one-click-hint">
                        并行下载并校验服务端与桌面客户端更新包；服务端重启刷新后，客户端自动完成安装并重启（tmux 会话不中断）
                      </span>
                    </div>
                    <button
                      type="button"
                      class="btn small primary"
                      disabled={oneClickBlocked}
                      onclick={handleOneClickUpdate}
                    >
                      <Icon name="download" size={12} />
                      <span>{oneClickLabel}</span>
                    </button>
                  </div>
                {/if}

                {#if serverUpdateBadge?.variant === 'error' || desktopUpdateBadge?.variant === 'error'}
                  <div class="section-divider"></div>
                  <div class="manual-update-hint" data-testid="settings-manual-update-hint">
                    <div class="manual-update-title">
                      检查更新失败？可手动更新：
                      <a
                        href="https://github.com/whr819987540/agentmux/releases/latest"
                        target="_blank"
                        rel="noopener noreferrer"
                      >
                        打开 GitHub Releases 最新版本页
                      </a>
                    </div>
                    <div class="manual-update-steps">
                      <span>
                        <strong>Linux 服务端</strong>：下载 <code>agentmux_&lt;版本&gt;_linux_&lt;amd64|arm64&gt;.tar.gz</code>，解压替换 <code>~/.local/bin/agentmux</code> 后运行 <code>chmod +x ~/.local/bin/agentmux &amp;&amp; systemctl --user restart agentmux</code>。
                      </span>
                      <span>
                        <strong>Windows 客户端</strong>：下载 <code>-setup.exe</code> / <code>.msi</code> 覆盖安装，或退出便携版后替换 <code>_portable.exe</code>。
                      </span>
                      <span>
                        <strong>Linux 客户端</strong>：下载 <code>AgentMux_&lt;版本&gt;_amd64.deb</code> 后运行 <code>sudo apt install ./AgentMux_&lt;版本&gt;_amd64.deb</code>，或退出后替换 <code>.AppImage</code>。
                      </span>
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

                <div class="form-grid">
                  <div class="field">
                    <label for="pref-selected-row-style">当前会话选中样式</label>
                    <select id="pref-selected-row-style" bind:value={form.selected_row_style}>
                      <option value="solid">实心高反差（主色底 + 反白，默认）</option>
                      <option value="card">浮起卡片（主色外框 + 3px 左条）</option>
                    </select>
                  </div>
                  <p class="setting-note upload-note">
                    用于清晰区分左侧当前打开的终端与手动「高亮」/ 等待输入 / 未读状态行；未选中高亮行仅保留轻底纹与标签。
                  </p>
                </div>

                <div class="field">
                  <div class="range-header">
                    <label for="pref-font-size">终端字号{fontSizeShortcutHint}</label>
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

                <div class="form-grid">
                  <div class="field">
                    <label for="pref-upload-max-mb">终端上传文件大小上限 (MB)</label>
                    <input
                      id="pref-upload-max-mb"
                      type="number"
                      inputmode="numeric"
                      min={MIN_UPLOAD_MAX_MB}
                      max={MAX_UPLOAD_MAX_MB}
                      step="1"
                      bind:value={form.upload_max_mb}
                    />
                  </div>
                  <p class="setting-note upload-note">
                    把文件拖进终端或在终端里粘贴（任意类型，可多选）会上传到服务器的 uploads 目录，并在光标处插入服务器路径；单个文件不得超过此上限，24 小时后自动清理。
                  </p>
                </div>

                <p class="setting-note">
                  侧边栏终端条目末尾的项目名按工作区分别显示 / 隐藏：用筛选栏右侧的标签按钮切换{projectTagShortcutHint}，每个工作区单独记忆。
                </p>

                <div class="check-stack">
                  <label class="checkbox-row">
                    <input type="checkbox" bind:checked={form.type_filter_whole_tree} />
                    <span>
                      按会话类型筛选时对同树节点类型豁免（默认开启；树中只要包含所选类型会话，整棵树都会完整显示，如 AGY 树中的 Claude 会话）
                    </span>
                  </label>
                  <label class="checkbox-row">
                    <input type="checkbox" bind:checked={form.detach_other_clients} />
                    <span>打开终端时断开其他 tmux 客户端（关闭则支持与 Windows Terminal 同时查看）</span>
                  </label>
                </div>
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
                      {#each appStore.agyProfiles as prof (prof.id)}
                        <option value={prof.id}>{prof.label}</option>
                      {/each}
                    </select>
                  </div>

                  <div class="field">
                    {#if hasDesktopBridge}
                      <span class="field-caption">系统桌面通知</span>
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
                        <span
                          class="perm-state"
                          class:denied={notifPermission === 'denied'}
                          data-testid="notification-permission"
                          title={notifPermissionInfo.hint || undefined}
                        >{notifPermissionInfo.text}</span>
                        {#if typeof Notification !== 'undefined' && notifPermission === 'default'}
                          <button type="button" class="btn small" onclick={requestNotificationPermission}>
                            授权通知
                          </button>
                        {/if}
                      </div>
                      {#if notifPermissionInfo.hint}
                        <span class="perm-hint" data-testid="notification-permission-hint">
                          {notifPermissionInfo.hint}
                        </span>
                      {/if}
                    {/if}
                  </div>
                </div>

                <div class="field">
                  <label for="pref-template">父会话上下文提示词模板</label>
                  <input id="pref-template" bind:value={form.context_prompt_template} />
                </div>

                <div class="check-stack">
                  <label class="checkbox-row">
                    <input type="checkbox" bind:checked={form.auto_restore_sessions} />
                    <span>
                      AgentMux 启动时自动恢复随 tmux 服务器一起丢失的会话（默认关闭；只恢复 Agent 所在的
                      pane：Agent 以原账号 --resume，Shell 在原目录新开，其他窗口 / pane 与滚动历史不会恢复）
                    </span>
                  </label>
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
                  <span class="field-caption">浏览器会话</span>
                  <div class="token-row">
                    <p class="session-note">
                      访问令牌只在登录时用于换取 HttpOnly 会话 Cookie，页面不会保存令牌。退出登录会清除此浏览器的会话。
                    </p>
                    <button
                      type="button"
                      class="btn danger"
                      disabled={loggingOut}
                      onclick={() => void handleLogout()}
                    >
                      退出登录
                    </button>
                  </div>
                </div>
              </div>
            </section>
          {:else}
            <div class="shortcuts-header-bar">
              <div>
                <h4 class="shortcuts-title">全局快捷键</h4>
                <p class="shortcuts-desc">
                  点击右侧按键框后直接按下新组合键即可修改；按 <kbd>Esc</kbd> 取消录制，配置将随偏好同步保存。
                </p>
              </div>
              <button
                type="button"
                class="btn small"
                disabled={shortcutsAllDefault}
                onclick={resetAllShortcuts}
              >
                <Icon name="rotate-ccw" size={12} />
                <span>全部恢复默认</span>
              </button>
            </div>

            {#if conflictCount > 0}
              <div class="conflict-summary-banner" role="alert">
                <Icon name="alert-triangle" size={15} />
                <span>
                  检测到 <strong>{conflictCount}</strong> 项快捷键冲突，请重新录制或点击「覆盖原绑定」解决后再保存。
                </span>
              </div>
            {/if}

            {#each SHORTCUT_CATEGORIES as category (category.id)}
              {@const items = SHORTCUT_ACTIONS.filter((a) => a.category === category.id)}
              <section class="settings-section">
                <div class="section-head">
                  <h4>{category.label}</h4>
                </div>

                <div class="section-card shortcut-card">
                  {#each items as action, idx (action.id)}
                    {@const binding = form.shortcuts[action.id] ?? ''}
                    {@const parts = formatShortcutParts(binding)}
                    {@const isRecording = recordingActionId === action.id}
                    {@const conflicts = appConflicts.get(action.id) ?? []}
                    {@const hasConflict = conflicts.length > 0}
                    {@const reservedWarn = !hasConflict ? getReservedShortcutWarning(binding) : null}
                    {@const terminalCapture = describeTerminalKeyCapture(binding)}
                    {@const isModified = binding !== action.defaultBinding}

                    {#if idx > 0}
                      <div class="section-divider"></div>
                    {/if}

                    <div class="shortcut-item" class:has-conflict={hasConflict}>
                      <div class="shortcut-main-row">
                        <div class="shortcut-info">
                          <div class="shortcut-label-row">
                            <span class="shortcut-label">{action.label}</span>
                            {#if isModified}
                              <span class="modified-pill">已自定义</span>
                            {/if}
                            {#if terminalCapture}
                              <span
                                class="terminal-capture-pill"
                                data-testid="terminal-capture-{action.id}"
                                title={terminalCapture}
                              >
                                会截走终端按键
                              </span>
                            {/if}
                          </div>
                          <p class="shortcut-help">{action.description}</p>
                        </div>

                        <div class="shortcut-controls">
                          <button
                            type="button"
                            class="key-recorder"
                            class:recording={isRecording}
                            class:conflict={hasConflict}
                            class:unbound={!binding && !isRecording}
                            onclick={() => startRecording(action.id)}
                            title={isRecording
                              ? '正在录制，按下新组合键或按 Esc 取消'
                              : '点击修改快捷键'}
                          >
                            {#if isRecording}
                              <span class="recording-dot"></span>
                              <span class="recording-text">{recordingPreview}</span>
                            {:else if parts.length > 0}
                              <span class="keycap-group">
                                {#each parts as part, partIdx (`${part}-${partIdx}`)}
                                  {#if partIdx > 0}
                                    <span class="key-plus">+</span>
                                  {/if}
                                  <kbd class="keycap">{part}</kbd>
                                {/each}
                              </span>
                            {:else}
                              <span class="unbound-label">未绑定</span>
                            {/if}
                          </button>

                          <button
                            type="button"
                            class="mini-icon-btn"
                            title="清空绑定（禁用此快捷键）"
                            aria-label="清空 {action.label} 快捷键"
                            disabled={!binding}
                            onclick={() => clearShortcut(action.id)}
                          >
                            <Icon name="x" size={13} />
                          </button>

                          <button
                            type="button"
                            class="mini-icon-btn"
                            title="恢复默认 ({formatShortcutLabel(action.defaultBinding)})"
                            aria-label="恢复 {action.label} 默认快捷键"
                            disabled={!isModified}
                            onclick={() => resetShortcut(action.id)}
                          >
                            <Icon name="rotate-ccw" size={13} />
                          </button>
                        </div>
                      </div>

                      {#if recordingErrorActionId === action.id && recordingErrorText}
                        <div class="shortcut-feedback error" role="alert">
                          <Icon name="alert-triangle" size={12} />
                          <span>{recordingErrorText}</span>
                        </div>
                      {/if}

                      {#if hasConflict}
                        <div class="shortcut-feedback conflict" role="alert">
                          <div class="feedback-left">
                            <Icon name="alert-triangle" size={12} />
                            <span>
                              与「{conflicts
                                .map((id) => SHORTCUT_ACTION_MAP[id].label)
                                .join('、')}」冲突
                            </span>
                          </div>
                          <button
                            type="button"
                            class="override-btn"
                            onclick={() => overrideConflictingActions(action.id)}
                          >
                            覆盖原绑定
                          </button>
                        </div>
                      {:else if reservedWarn}
                        <div
                          class="shortcut-feedback"
                          class:warn={reservedWarn.severity === 'warning'}
                          class:info={reservedWarn.severity === 'info'}
                        >
                          <Icon name="alert-triangle" size={12} />
                          <span>{reservedWarn.message}</span>
                        </div>
                      {:else if terminalCapture}
                        <div class="shortcut-feedback info">
                          <Icon name="alert-triangle" size={12} />
                          <span>{terminalCapture}（快捷键先于终端处理）</span>
                        </div>
                      {/if}
                    </div>
                  {/each}
                </div>
              </section>
            {/each}
          {/if}

          {#if errorText}
            <div class="error-box" role="alert">{errorText}</div>
          {/if}
        </div>
      </div>

      <div class="modal-footer">
        <button
          type="button"
          class="btn"
          disabled={saving}
          onclick={close}
        >
          取消
        </button>
        <button
          type="submit"
          class="btn primary"
          disabled={saving || conflictCount > 0}
          title={conflictCount > 0 ? '请先解决快捷键冲突' : undefined}
        >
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
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 16px;
  }

  .modal-card {
    width: 100%;
    max-width: 760px;
    max-height: 90vh;
    max-height: 90dvh; /* R3-M-12: what a phone shows (vh includes its hidden toolbars) */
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
    max-height: 90dvh; /* R3-M-12: what a phone shows (vh includes its hidden toolbars) */
  }

  .modal-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 15px 20px 13px;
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

  .settings-layout {
    display: flex;
    flex: 1;
    min-height: 0;
    overflow: hidden;
  }

  .settings-nav {
    width: 156px;
    flex-shrink: 0;
    padding: 14px 10px;
    border-right: 1px solid var(--border-hairline);
    background: var(--surface-sidebar);
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .nav-item {
    display: flex;
    align-items: center;
    gap: 8px;
    width: 100%;
    padding: 8px 10px;
    border-radius: var(--radius-sm);
    border: 1px solid transparent;
    background: transparent;
    color: var(--ink-secondary);
    font-size: 12.5px;
    font-weight: 500;
    cursor: pointer;
    text-align: left;
    transition:
      background-color 0.12s ease,
      color 0.12s ease,
      border-color 0.12s ease;
  }

  .nav-item:hover {
    background: var(--surface-hover);
    color: var(--ink-primary);
  }

  .nav-item.active {
    background: var(--accent-soft);
    border-color: var(--accent-border);
    color: var(--accent);
    font-weight: 600;
  }

  .nav-conflict-badge {
    margin-left: auto;
    font-size: 10.5px;
    font-weight: 700;
    line-height: 1;
    padding: 2px 6px;
    border-radius: 999px;
    color: #fff;
    background: var(--signal-danger);
  }

  .modal-body {
    flex: 1;
    min-height: 0;
    min-width: 0;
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

  .manual-update-hint {
    display: flex;
    flex-direction: column;
    gap: 5px;
    font-size: 11.5px;
    line-height: 1.5;
    color: var(--ink-secondary);
    background: var(--signal-danger-bg);
    border: 1px solid var(--signal-danger-border);
    border-radius: var(--radius-sm);
    padding: 9px 11px;
  }

  .manual-update-title {
    color: var(--ink-primary);
    font-weight: 500;
  }

  .manual-update-title a {
    color: var(--accent);
    text-decoration: underline;
    margin-left: 4px;
  }

  .manual-update-steps {
    display: flex;
    flex-direction: column;
    gap: 3px;
  }

  .manual-update-steps code {
    font-size: 11px;
    padding: 1px 4px;
    border-radius: 4px;
    background: var(--surface-chip);
    color: var(--ink-primary);
  }

  .shortcut-card {
    gap: 10px;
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

  .one-click-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    flex-wrap: wrap;
  }

  .one-click-meta {
    display: flex;
    flex-direction: column;
    gap: 3px;
    min-width: 0;
    flex: 1 1 260px;
  }

  .one-click-hint {
    font-size: 11.5px;
    color: var(--ink-muted);
    line-height: 1.45;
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

  .perm-state.denied {
    color: var(--signal-danger);
  }

  .perm-hint {
    display: block;
    margin-top: 4px;
    font-size: 11.5px;
    line-height: 1.5;
    color: var(--ink-muted);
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

  .version-badge.error {
    color: var(--signal-danger);
    background: var(--signal-danger-bg);
    border: 1px solid var(--signal-danger-border);
  }

  .version-badge.checking {
    color: var(--ink-secondary);
    background: var(--surface-chip);
    border: 1px solid var(--border-strong);
  }

  .token-row {
    display: flex;
    align-items: center;
    gap: 8px;
  }

  .session-note {
    flex: 1;
    margin: 0;
    font-size: 12px;
    line-height: 1.5;
    color: var(--ink-muted);
  }

  .token-row .btn {
    flex-shrink: 0;
  }

  /* --- Shortcuts Subpage --- */

  .shortcuts-header-bar {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 12px;
    flex-wrap: wrap;
  }

  .shortcuts-title {
    margin: 0;
    font-size: 14px;
    font-weight: 600;
    color: var(--ink-primary);
  }

  .setting-note {
    margin: 0;
    font-size: 12px;
    color: var(--ink-muted);
    line-height: 1.45;
  }

  .upload-note {
    align-self: end;
  }

  .shortcuts-desc {
    margin: 3px 0 0;
    font-size: 12px;
    color: var(--ink-muted);
    line-height: 1.45;
  }

  .shortcuts-desc kbd {
    font-family: var(--font-mono);
    font-size: 11px;
    padding: 1px 5px;
    border-radius: 4px;
    background: var(--surface-chip);
    border: 1px solid var(--border-strong);
    color: var(--ink-secondary);
  }

  .conflict-summary-banner {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 9px 12px;
    border-radius: var(--radius-sm);
    font-size: 12px;
    color: var(--signal-danger);
    background: var(--signal-danger-bg);
    border: 1px solid var(--signal-danger-border);
  }

  .shortcut-item {
    display: flex;
    flex-direction: column;
    gap: 7px;
  }

  .shortcut-main-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
  }

  .shortcut-info {
    min-width: 0;
    flex: 1;
  }

  .shortcut-label-row {
    display: flex;
    align-items: center;
    gap: 6px;
  }

  .shortcut-label {
    font-size: 12.5px;
    font-weight: 600;
    color: var(--ink-primary);
  }

  .terminal-capture-pill {
    font-size: 10px;
    font-weight: 600;
    padding: 1px 6px;
    border-radius: 999px;
    color: var(--signal-waiting);
    background: var(--signal-waiting-bg);
    border: 1px solid var(--signal-waiting-border);
    cursor: help;
  }

  .modified-pill {
    font-size: 10px;
    font-weight: 600;
    padding: 1px 6px;
    border-radius: 999px;
    color: var(--accent);
    background: var(--accent-soft);
    border: 1px solid var(--accent-border);
  }

  .shortcut-help {
    margin: 2px 0 0;
    font-size: 11.5px;
    color: var(--ink-muted);
    line-height: 1.4;
  }

  .shortcut-controls {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    flex-shrink: 0;
  }

  .key-recorder {
    min-width: 132px;
    height: 30px;
    padding: 0 10px;
    border-radius: var(--radius-sm);
    border: 1px solid var(--border-strong);
    background: var(--surface-panel);
    color: var(--ink-primary);
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 6px;
    cursor: pointer;
    font-size: 12px;
    transition:
      border-color 0.14s ease,
      background-color 0.14s ease,
      box-shadow 0.14s ease;
  }

  .key-recorder:hover {
    border-color: var(--accent-border);
    background: var(--surface-elevated);
  }

  .key-recorder.recording {
    border-color: var(--accent);
    background: var(--accent-soft);
    color: var(--accent);
    box-shadow: 0 0 0 2px color-mix(in srgb, var(--accent) 22%, transparent);
  }

  .key-recorder.conflict {
    border-color: var(--signal-danger);
    background: var(--signal-danger-bg);
  }

  .key-recorder.unbound {
    border-style: dashed;
    color: var(--ink-muted);
  }

  .recording-dot {
    width: 7px;
    height: 7px;
    border-radius: 50%;
    background: var(--accent);
    animation: rec-pulse 1s ease-in-out infinite;
    flex-shrink: 0;
  }

  @keyframes rec-pulse {
    0%,
    100% {
      opacity: 1;
      transform: scale(1);
    }
    50% {
      opacity: 0.4;
      transform: scale(0.8);
    }
  }

  .recording-text {
    font-size: 11.5px;
    font-weight: 600;
    white-space: nowrap;
  }

  .keycap-group {
    display: inline-flex;
    align-items: center;
    gap: 3px;
  }

  .keycap {
    font-family: var(--font-mono);
    font-size: 11px;
    font-weight: 600;
    line-height: 1.25;
    padding: 1px 6px;
    border-radius: 4px;
    background: var(--surface-chip);
    border: 1px solid var(--border-strong);
    color: var(--ink-primary);
  }

  .key-plus {
    font-size: 10.5px;
    color: var(--ink-muted);
  }

  .unbound-label {
    font-size: 11.5px;
    color: var(--ink-muted);
  }

  .mini-icon-btn {
    width: 28px;
    height: 28px;
    border-radius: var(--radius-sm);
    border: 1px solid transparent;
    background: transparent;
    color: var(--ink-muted);
    display: inline-flex;
    align-items: center;
    justify-content: center;
    cursor: pointer;
    transition:
      background-color 0.12s ease,
      color 0.12s ease,
      opacity 0.12s ease;
  }

  .mini-icon-btn:hover:not(:disabled) {
    background: var(--surface-hover);
    color: var(--ink-primary);
  }

  .mini-icon-btn:disabled {
    opacity: 0.28;
    cursor: default;
  }

  .shortcut-feedback {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 6px 9px;
    border-radius: var(--radius-sm);
    font-size: 11.5px;
    line-height: 1.4;
  }

  .shortcut-feedback .feedback-left {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    min-width: 0;
  }

  .shortcut-feedback.conflict,
  .shortcut-feedback.error {
    justify-content: space-between;
    color: var(--signal-danger);
    background: var(--signal-danger-bg);
    border: 1px solid var(--signal-danger-border);
  }

  .shortcut-feedback.error {
    justify-content: flex-start;
  }

  .shortcut-feedback.warn {
    justify-content: flex-start;
    color: var(--signal-waiting);
    background: var(--signal-waiting-bg);
    border: 1px solid var(--signal-waiting-border);
  }

  .shortcut-feedback.info {
    justify-content: flex-start;
    color: var(--ink-secondary);
    background: var(--surface-panel);
    border: 1px solid var(--border-hairline);
  }

  .override-btn {
    border: 1px solid var(--signal-danger-border);
    background: var(--surface-panel);
    color: var(--signal-danger);
    border-radius: 5px;
    padding: 2px 8px;
    font-size: 11px;
    font-weight: 600;
    cursor: pointer;
    white-space: nowrap;
    flex-shrink: 0;
  }

  .override-btn:hover {
    background: var(--signal-danger);
    border-color: var(--signal-danger);
    color: #fff;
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

  @media (max-width: 640px) {
    .settings-layout {
      flex-direction: column;
    }

    .settings-nav {
      width: 100%;
      flex-direction: row;
      border-right: none;
      border-bottom: 1px solid var(--border-hairline);
      padding: 10px 14px;
    }

    .nav-item {
      width: auto;
      flex: 1;
      justify-content: center;
    }

    .shortcut-main-row {
      flex-direction: column;
      align-items: flex-start;
    }

    .shortcut-controls {
      width: 100%;
    }

    .key-recorder {
      flex: 1;
    }

    .form-grid {
      grid-template-columns: 1fr;
    }
  }
</style>
