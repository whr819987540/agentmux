<script lang="ts">
  import Icon from './Icon.svelte';
  import { appStore, formatByteSize } from '../stores/app.svelte';
  import {
    classifyServerUpdateModalView,
    desktopUpdateProgressPercent,
    serverUpdateProgressPercent,
  } from '../utils/modalsTreeHelpers';
  import { modalShell } from '../utils/modalShell';

  const status = $derived(appStore.updateStatus);
  const modalView = $derived(classifyServerUpdateModalView(status, appStore.checkingUpdates));
  const isChecking = $derived(appStore.checkingUpdates || status?.state === 'checking');
  const busy = $derived(appStore.updateInProgress);
  // One-click update: inside the desktop client the dialog also covers the client itself.
  const desktop = $derived(appStore.desktopBridge ? appStore.desktopUpdate : null);
  const desktopCanInstall = $derived(
    Boolean(appStore.hasDesktopUpdate && desktop?.can_auto_install),
  );

  const progressPercent = $derived(
    serverUpdateProgressPercent(status, appStore.restartingAfterUpdate),
  );
  const desktopProgressPercent = $derived(desktopUpdateProgressPercent(desktop));
  const desktopStageActive = $derived(
    desktop?.phase === 'downloading' ||
      desktop?.phase === 'verifying' ||
      desktop?.phase === 'ready_to_install' ||
      desktop?.phase === 'installing',
  );

  const safeReleaseUrl = $derived.by(() => {
    const raw = status?.release_url?.trim() || '';
    if (raw.startsWith('https://github.com/')) {
      return raw;
    }
    return 'https://github.com/whr819987540/agentmux/releases/latest';
  });

  function formatPublishedDate(raw?: string): string {
    if (!raw) return '';
    const d = new Date(raw);
    if (Number.isNaN(d.getTime())) return raw;
    return d.toLocaleString('zh-CN', {
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
    });
  }

  function stateLabel(): string {
    if (!status) {
      return appStore.checkingUpdates ? '正在检查 GitHub Releases 最新版本...' : '';
    }
    if (appStore.restartingAfterUpdate || status.state === 'restarting') {
      return `更新完成，服务端正在重启至 ${status.latest_version || '新版本'}，稍后自动刷新页面...`;
    }
    if (appStore.checkingUpdates || status.state === 'checking') {
      return '正在检查 GitHub Releases 最新版本...';
    }
    switch (status.state) {
      case 'downloading': {
        const total = status.total_bytes || status.asset_size || 0;
        const done = status.download_bytes || 0;
        if (total > 0) {
          return `正在下载服务端更新包 (${formatByteSize(done)} / ${formatByteSize(total)}, ${progressPercent}%)...`;
        }
        return `正在下载服务端更新包 (${formatByteSize(done)})...`;
      }
      case 'installing':
        return '正在校验 SHA-256 哈希并原子替换服务端程序...';
      default:
        return appStore.applyingUpdate ? '正在启动服务端更新...' : '';
    }
  }

  function desktopStateLabel(): string {
    const target = desktop?.latest_version || appStore.oneClickDesktopTarget;
    if (!desktop) {
      return appStore.oneClickDesktopTarget
        ? `服务端完成后将自动更新桌面客户端至 ${appStore.oneClickDesktopTarget}`
        : '';
    }
    switch (desktop.phase) {
      case 'downloading': {
        const total = desktop.total_bytes || desktop.asset_size || 0;
        const done = desktop.downloaded_bytes || 0;
        if (total > 0) {
          return `正在并行下载桌面客户端 (${formatByteSize(done)} / ${formatByteSize(total)}, ${desktopProgressPercent}%)...`;
        }
        return `正在并行下载桌面客户端 (${formatByteSize(done)})...`;
      }
      case 'verifying':
        return '正在校验桌面客户端 SHA-256 哈希...';
      case 'ready_to_install':
        return target
          ? `桌面客户端 (${target}) 已下载并校验完成，等待服务端重启后自动安装`
          : '桌面客户端更新包已下载并校验完成，等待服务端重启后自动安装';
      case 'installing':
        return '正在安装桌面客户端并准备重启...';
      case 'error': {
        const detail = desktop.last_error?.trim() || '未知错误';
        return `桌面客户端预下载失败（${detail}），服务端完成后将自动重试`;
      }
      default:
        return appStore.oneClickDesktopTarget
          ? `服务端完成后将自动更新桌面客户端至 ${appStore.oneClickDesktopTarget}`
          : '';
    }
  }
</script>

<!-- R3-M-10: closable at any time; while the update runs, closing only collapses it to the
     progress pill in the top bar. -->
<div
  class="modal-backdrop"
  role="presentation"
  use:modalShell={{ onClose: () => appStore.closeUpdateModal() }}
>
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div
    class="modal-card"
    onclick={(e) => e.stopPropagation()}
    role="dialog"
    aria-modal="true"
    aria-labelledby="update-modal-title"
    tabindex="-1"
  >
    <div class="modal-header">
      <div class="header-title">
        <span class="title-icon">
          <Icon name="download" size={16} />
        </span>
        <h3 id="update-modal-title">
          {status?.update_available ? '发现新版本' : '服务端版本与更新'}
        </h3>
      </div>
      {#if busy}
        <button
          type="button"
          class="collapse-btn"
          data-testid="update-collapse"
          title="收起到顶栏，更新会继续进行"
          onclick={() => appStore.closeUpdateModal()}
        >
          <Icon name="chevron-down" size={14} />
          <span>收起</span>
        </button>
      {:else}
        <button
          type="button"
          class="close-btn"
          aria-label="关闭"
          onclick={() => appStore.closeUpdateModal()}
        >
          <Icon name="x" size={16} />
        </button>
      {/if}
    </div>

    {#if status}
      <div class="version-compare">
        <div class="ver-box">
          <span class="ver-label">{desktop?.current_version ? '服务端当前版本' : '当前版本'}</span>
          <code class="ver-tag">{status.current_version}</code>
        </div>
        {#if status.update_available && status.latest_version}
          <span class="ver-arrow">→</span>
          <div class="ver-box latest">
            <span class="ver-label">最新版本</span>
            <code class="ver-tag accent">{status.latest_version}</code>
          </div>
        {:else if status.latest_version && modalView === 'up_to_date'}
          <span class="ver-arrow">·</span>
          <div class="ver-box">
            <span class="ver-label">远端最新</span>
            <code class="ver-tag ok">{status.latest_version}</code>
          </div>
        {/if}
      </div>

      {#if desktop?.current_version}
        <div class="desktop-line" data-testid="update-desktop-line">
          <span class="desktop-label">桌面客户端</span>
          <code class="ver-tag small">{desktop.current_version}</code>
          {#if appStore.hasDesktopUpdate && desktop.latest_version}
            <span class="ver-arrow small">→</span>
            <code class="ver-tag small accent">{desktop.latest_version}</code>
            {#if desktop.phase === 'ready_to_install'}
              <span class="desktop-note">已下载就绪</span>
            {/if}
          {:else if desktop.phase === 'up_to_date'}
            <span class="desktop-note">已是最新</span>
          {/if}
        </div>
      {/if}

      {#if modalView === 'available'}
        <div class="meta-row">
          {#if status.release_name}
            <span>{status.release_name}</span>
          {/if}
          {#if status.published_at}
            <span>发布于 {formatPublishedDate(status.published_at)}</span>
          {/if}
          {#if status.asset_size}
            <span>包大小 {formatByteSize(status.asset_size)}</span>
          {/if}
        </div>

        {#if status.release_notes}
          <div class="notes-block">
            <div class="notes-label">更新说明</div>
            <pre class="notes-body">{status.release_notes}</pre>
          </div>
        {/if}

        <div class="info-note">
          更新服务端期间所有后台 <code>tmux</code> 会话均保持运行不中断；下载完成后会校验
          <code>SHA256SUMS.txt</code> 并自动重启刷新页面。
          {#if appStore.oneClickOffered}
            「一键更新」会并行下载并校验服务端与桌面客户端更新包；服务端重启并刷新页面后，桌面客户端将立即安装并自动重启。
          {/if}
        </div>

        {#if !status.can_self_update && status.self_update_reason}
          <div class="warn-box">
            当前运行环境不支持一键自动替换：{status.self_update_reason}。请前往 GitHub Release 手动下载更新。
          </div>
        {/if}
      {:else if modalView === 'up_to_date'}
        <div class="uptodate-box">
          <Icon name="check" size={16} />
          <span>当前服务端已是最新版本（{status.current_version}）。</span>
        </div>
      {:else if modalView === 'idle'}
        <div class="neutral-box">
          <span>尚未检查更新，点击下方「重新检查」获取最新版本信息。</span>
        </div>
      {/if}

      {#if busy || isChecking}
        <div class="progress-section">
          <div class="progress-text">{stateLabel()}</div>
          <div class="progress-track">
            <div
              class="progress-bar"
              class:indeterminate={appStore.restartingAfterUpdate ||
                isChecking ||
                status.state !== 'downloading' ||
                progressPercent === 0}
              style={!appStore.restartingAfterUpdate &&
              !isChecking &&
              status.state === 'downloading' &&
              progressPercent > 0
                ? `width: ${progressPercent}%`
                : ''}
            ></div>
          </div>
          {#if appStore.oneClickDesktopTarget || desktopStageActive}
            <div class="progress-text sub" data-testid="update-desktop-queued">
              {desktopStateLabel()}
            </div>
            {#if desktopStageActive}
              <div class="progress-track" data-testid="update-desktop-progress">
                <div
                  class="progress-bar"
                  class:ready={desktop?.phase === 'ready_to_install'}
                  class:indeterminate={desktop?.phase === 'verifying' ||
                    (desktop?.phase === 'downloading' && desktopProgressPercent === 0)}
                  style={desktop?.phase === 'ready_to_install' ||
                  desktop?.phase === 'installing' ||
                  (desktop?.phase === 'downloading' && desktopProgressPercent > 0)
                    ? `width: ${desktopProgressPercent}%`
                    : ''}
                ></div>
              </div>
            {/if}
          {/if}
        </div>
      {/if}

      {#if appStore.updateActionError || status.state === 'error'}
        <div class="error-box" role="alert">
          {appStore.updateActionError || status.last_error || '检查更新失败，请稍后重试'}
        </div>
        <div class="manual-guide-box" data-testid="update-manual-guide">
          <div class="manual-guide-title">手动更新方法</div>
          <ol class="manual-guide-list">
            <li>
              前往
              <a href="https://github.com/whr819987540/agentmux/releases/latest" target="_blank" rel="noopener noreferrer">
                GitHub Releases 最新版本页
              </a>
              查看并下载对应安装包。
            </li>
            <li>
              <strong>Linux 服务端</strong>：下载 <code>agentmux_&lt;版本&gt;_linux_&lt;amd64|arm64&gt;.tar.gz</code>，解压替换 <code>~/.local/bin/agentmux</code> 后执行 <code>chmod +x ~/.local/bin/agentmux &amp;&amp; systemctl --user restart agentmux</code>（所有 tmux 会话不受影响）。
            </li>
            <li>
              <strong>Windows 客户端</strong>：下载 <code>AgentMux_&lt;版本&gt;_x64-setup.exe</code> / <code>.msi</code> 直接覆盖安装，或退出便携版后替换 <code>AgentMux_&lt;版本&gt;_x64_portable.exe</code>。
            </li>
            <li>
              <strong>Linux 客户端</strong>：下载 <code>AgentMux_&lt;版本&gt;_amd64.deb</code> 后运行 <code>sudo apt install ./AgentMux_&lt;版本&gt;_amd64.deb</code>，或退出后替换 <code>AgentMux_&lt;版本&gt;_amd64.AppImage</code>（需 <code>chmod +x</code>）。
            </li>
          </ol>
        </div>
      {/if}

      <div class="modal-footer">
        <a
          class="gh-link"
          href={safeReleaseUrl}
          target="_blank"
          rel="noopener noreferrer"
        >
          <Icon name="external-link" size={13} />
          <span>在 GitHub 查看</span>
        </a>

        <div class="footer-actions">
          {#if status.update_available}
            {#if !busy}
              <button
                type="button"
                class="btn"
                onclick={() => void appStore.skipLatestUpdate()}
              >
                跳过此版本
              </button>
              <button
                type="button"
                class="btn"
                onclick={() => {
                  appStore.dismissUpdateBanner();
                  appStore.closeUpdateModal();
                }}
              >
                稍后提醒
              </button>
            {/if}
            {#if status.can_self_update && appStore.oneClickOffered && !busy}
              <button
                type="button"
                class="btn"
                disabled={appStore.oneClickBusy}
                onclick={() => void appStore.applyUpdate()}
              >
                仅更新服务端
              </button>
              <button
                type="button"
                class="btn primary"
                data-testid="update-one-click"
                disabled={appStore.oneClickBusy}
                onclick={() => void appStore.startOneClickUpdate()}
              >
                {appStore.oneClickBusy ? '准备中...' : '一键更新（服务端 + 客户端）'}
              </button>
            {:else if status.can_self_update}
              <button
                type="button"
                class="btn primary"
                disabled={busy}
                onclick={() => void appStore.applyUpdate()}
              >
                {busy ? '更新中...' : '立即更新'}
              </button>
            {:else}
              <button
                type="button"
                class="btn"
                data-testid="update-recheck"
                disabled={isChecking || busy}
                onclick={() => void appStore.checkForUpdates(false)}
              >
                {isChecking ? '检查中...' : '重新检查'}
              </button>
              <a
                class="btn primary link-btn"
                href={safeReleaseUrl}
                target="_blank"
                rel="noopener noreferrer"
              >
                前往下载
              </a>
            {/if}
          {:else}
            <button
              type="button"
              class="btn"
              disabled={isChecking || busy}
              onclick={() => void appStore.checkForUpdates(false)}
            >
              {isChecking ? '检查中...' : '重新检查'}
            </button>
            {#if desktopCanInstall && !busy}
              <!-- The server is current; one-click then only updates the desktop client. -->
              <button
                type="button"
                class="btn primary"
                data-testid="update-desktop-only"
                disabled={appStore.oneClickBusy}
                onclick={() => void appStore.startOneClickUpdate()}
              >
                {appStore.oneClickBusy ? '准备中...' : `更新桌面客户端 (${desktop?.latest_version})`}
              </button>
            {:else}
              <button
                type="button"
                class="btn primary"
                onclick={() => appStore.closeUpdateModal()}
              >
                关闭
              </button>
            {/if}
          {/if}
        </div>
      </div>
    {:else}
      {#if appStore.checkingUpdates}
        <div class="progress-section">
          <div class="progress-text">正在检查 GitHub Releases 最新版本...</div>
          <div class="progress-track">
            <div class="progress-bar indeterminate"></div>
          </div>
        </div>
      {:else}
        <div class="neutral-box">
          <span>尚未获取版本信息，点击下方按钮检查更新。</span>
        </div>
      {/if}
      {#if appStore.updateActionError}
        <div class="error-box" role="alert">{appStore.updateActionError}</div>
        <div class="manual-guide-box" data-testid="update-manual-guide">
          <div class="manual-guide-title">手动更新方法</div>
          <ol class="manual-guide-list">
            <li>
              前往
              <a href="https://github.com/whr819987540/agentmux/releases/latest" target="_blank" rel="noopener noreferrer">
                GitHub Releases 最新版本页
              </a>
              下载最新安装包。
            </li>
            <li>
              <strong>Linux 服务端</strong>：解压 <code>agentmux_&lt;版本&gt;_linux_&lt;amd64|arm64&gt;.tar.gz</code> 替换 <code>~/.local/bin/agentmux</code> 并执行 <code>chmod +x ~/.local/bin/agentmux &amp;&amp; systemctl --user restart agentmux</code>。
            </li>
            <li>
              <strong>Windows 客户端</strong>：运行 <code>-setup.exe</code> / <code>.msi</code> 覆盖安装，或退出便携版后替换 <code>_portable.exe</code>。
            </li>
            <li>
              <strong>Linux 客户端</strong>：<code>sudo apt install ./AgentMux_&lt;版本&gt;_amd64.deb</code>，或退出后替换 <code>.AppImage</code>。
            </li>
          </ol>
        </div>
      {/if}
      <div class="modal-footer">
        <span></span>
        <div class="footer-actions">
          <button
            type="button"
            class="btn"
            onclick={() => appStore.closeUpdateModal()}
          >
            关闭
          </button>
          <button
            type="button"
            class="btn primary"
            disabled={appStore.checkingUpdates}
            onclick={() => void appStore.checkForUpdates(false)}
          >
            {appStore.checkingUpdates ? '检查中...' : '立即检查'}
          </button>
        </div>
      </div>
    {/if}
  </div>
</div>

<style>
  .modal-backdrop {
    position: fixed;
    inset: 0;
    z-index: 260;
    background: var(--backdrop);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 16px;
  }

  .modal-card {
    width: 100%;
    max-width: 520px;
    background: var(--surface-panel);
    border: 1px solid var(--border-strong);
    border-radius: var(--radius-lg);
    padding: 22px;
    box-shadow: var(--shadow-modal);
    display: flex;
    flex-direction: column;
    gap: 14px;
    max-height: 88vh;
    max-height: 88dvh; /* R3-M-12: what a phone shows (vh includes its hidden toolbars) */
    overflow-y: auto;
  }

  .modal-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
  }

  .header-title {
    display: inline-flex;
    align-items: center;
    gap: 8px;
  }

  .title-icon {
    width: 28px;
    height: 28px;
    border-radius: 8px;
    background: var(--accent-soft);
    border: 1px solid var(--accent-border);
    color: var(--accent);
    display: inline-flex;
    align-items: center;
    justify-content: center;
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

  .collapse-btn {
    border: 1px solid var(--border-hairline);
    background: transparent;
    color: var(--ink-secondary);
    height: 28px;
    padding: 0 10px;
    border-radius: 6px;
    display: inline-flex;
    align-items: center;
    gap: 4px;
    font-size: 12px;
    cursor: pointer;
  }

  .collapse-btn:hover {
    background: var(--surface-hover);
    color: var(--ink-primary);
  }

  .version-compare {
    display: flex;
    align-items: center;
    gap: 12px;
    padding: 12px 14px;
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-md);
  }

  .ver-box {
    display: flex;
    flex-direction: column;
    gap: 3px;
  }

  .ver-label {
    font-size: 11px;
    color: var(--ink-muted);
  }

  .ver-tag {
    font-size: 14px;
    font-weight: 600;
    color: var(--ink-primary);
  }

  .ver-tag.accent {
    color: var(--accent);
  }

  .ver-tag.ok {
    color: var(--signal-done);
  }

  .ver-arrow {
    color: var(--ink-muted);
    font-size: 15px;
  }

  .desktop-line {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 8px;
    padding: 8px 14px;
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-md);
    font-size: 12px;
  }

  .desktop-label {
    color: var(--ink-muted);
  }

  .desktop-note {
    color: var(--signal-done);
  }

  .ver-tag.small {
    font-size: 12px;
  }

  .ver-arrow.small {
    font-size: 12px;
  }

  .meta-row {
    display: flex;
    flex-wrap: wrap;
    gap: 10px;
    font-size: 12px;
    color: var(--ink-muted);
  }

  .notes-block {
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .notes-label {
    font-size: 12px;
    font-weight: 500;
    color: var(--ink-secondary);
  }

  .notes-body {
    margin: 0;
    padding: 10px 12px;
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-sm);
    font-family: inherit;
    font-size: 12px;
    line-height: 1.55;
    color: var(--ink-secondary);
    white-space: pre-wrap;
    word-break: break-word;
    max-height: 190px;
    overflow-y: auto;
  }

  .info-note {
    font-size: 12px;
    line-height: 1.5;
    color: var(--ink-secondary);
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-sm);
    padding: 9px 11px;
  }

  .info-note code {
    font-size: 11.5px;
    padding: 1px 4px;
    border-radius: 4px;
    background: var(--surface-chip);
    color: var(--ink-primary);
  }

  .warn-box {
    font-size: 12px;
    line-height: 1.5;
    color: var(--signal-waiting);
    background: var(--signal-waiting-bg);
    border: 1px solid var(--signal-waiting-border);
    border-radius: var(--radius-sm);
    padding: 9px 11px;
  }

  .uptodate-box {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 13px;
    color: var(--signal-done);
    background: var(--signal-done-bg);
    border: 1px solid var(--signal-done-border);
    border-radius: var(--radius-sm);
    padding: 11px 13px;
  }

  .neutral-box {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 13px;
    color: var(--ink-secondary);
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-sm);
    padding: 11px 13px;
  }

  .progress-section {
    display: flex;
    flex-direction: column;
    gap: 7px;
  }

  .progress-text {
    font-size: 12px;
    color: var(--ink-primary);
  }

  .progress-text.sub {
    color: var(--ink-muted);
  }

  .progress-track {
    width: 100%;
    height: 6px;
    border-radius: 999px;
    background: var(--surface-inset);
    overflow: hidden;
  }

  .progress-bar {
    height: 100%;
    background: var(--accent);
    border-radius: 999px;
    transition: width 0.18s ease;
  }

  .progress-bar.ready {
    background: var(--signal-done);
  }

  .progress-bar.indeterminate {
    width: 40%;
    animation: slide-indet 1.2s ease-in-out infinite;
  }

  @keyframes slide-indet {
    0% {
      transform: translateX(-100%);
    }
    100% {
      transform: translateX(260%);
    }
  }

  .error-box {
    font-size: 12px;
    color: var(--signal-danger);
    background: var(--signal-danger-bg);
    border: 1px solid var(--signal-danger-border);
    border-radius: var(--radius-sm);
    padding: 8px 10px;
  }

  .manual-guide-box {
    font-size: 12px;
    line-height: 1.55;
    color: var(--ink-secondary);
    background: var(--surface-inset);
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-sm);
    padding: 10px 12px;
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .manual-guide-title {
    font-weight: 600;
    color: var(--ink-primary);
  }

  .manual-guide-list {
    margin: 0;
    padding-left: 18px;
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .manual-guide-list a {
    color: var(--accent);
    text-decoration: underline;
  }

  .manual-guide-list code {
    font-size: 11px;
    padding: 1px 4px;
    border-radius: 4px;
    background: var(--surface-chip);
    color: var(--ink-primary);
  }

  .modal-footer {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding-top: 10px;
    border-top: 1px solid var(--border-hairline);
    flex-wrap: wrap;
  }

  .gh-link {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    font-size: 12px;
    color: var(--ink-muted);
    text-decoration: none;
  }

  .gh-link:hover {
    color: var(--accent);
  }

  .footer-actions {
    display: flex;
    align-items: center;
    justify-content: flex-end;
    flex-wrap: wrap;
    gap: 8px;
    margin-left: auto;
  }

  .btn {
    border: 1px solid var(--border-strong);
    background: var(--surface-chip);
    color: var(--ink-primary);
    border-radius: var(--radius-sm);
    padding: 7px 13px;
    font-size: 12.5px;
    font-weight: 500;
    cursor: pointer;
    text-decoration: none;
    white-space: nowrap;
    display: inline-flex;
    align-items: center;
    justify-content: center;
  }

  .btn:hover:not(:disabled) {
    background: var(--surface-hover);
  }

  .btn:disabled {
    opacity: 0.6;
    cursor: not-allowed;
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
</style>
