<script lang="ts">
  import { onMount, onDestroy, type Snippet } from 'svelte';
  import Icon from './Icon.svelte';
  import {
    ApiError,
    checkSession,
    clearLegacyStoredToken,
    createSession,
    readLegacyStoredToken,
    setUnauthorizedHandler,
    takeDesktopToken,
  } from '../api';
  import { reconnectDelayMs } from '../utils/reconnectBackoff';
  import { allowDesktopTokenHandover, reloadForDesktopReauth } from '../utils/desktopAuth';
  import { appStore } from '../stores/app.svelte';
  import {
    extractAuthUrlParams,
    hrefWithoutFocusHash,
    parseFocusFromHash,
    resolveStartupTokenCandidates,
    type StartupTokenCandidate,
  } from '../utils/authGate';

  let { children }: { children: Snippet } = $props();

  let checking = $state(true);
  let authenticated = $state(false);
  let hasMountedApp = $state(false);
  let tokenInput = $state('');
  let showToken = $state(false);
  let errorText = $state('');
  let submitting = $state(false);
  // R3-L-05: the server could not be reached at startup (self-update restart, 502, Tailscale
  // not up yet). The gate keeps "connecting" and retries with backoff instead of offering a
  // token form that cannot work and would not come back on its own.
  let connectError = $state('');
  let connectRetrySeconds = $state(0);
  let connectAttempt = 0;
  let connectRetryTimer: ReturnType<typeof setTimeout> | null = null;
  let startupRunning = false;
  // Startup token sources survive a retry: the URL token was already stripped from the
  // address bar and the desktop hand-over is one-shot. Dropped once the outcome is definitive.
  let startupUrlToken = '';
  let desktopToken: string | null = null;

  appStore.setAuthState({ checking: true, authenticated: false });

  function extractUrlParams(): { urlToken: string; focusKey: string } {
    const { urlToken, focusKey, sanitizedHref } = extractAuthUrlParams(window.location.href);
    if (sanitizedHref) {
      window.history.replaceState({}, document.title, sanitizedHref);
    }
    return { urlToken, focusKey };
  }

  // R2-L-23: drop a handled `#focus=` hash so a reload does not jump to the old target
  // again. replaceState does not fire another hashchange.
  function clearFocusHash(): void {
    const next = hrefWithoutFocusHash(window.location.href);
    if (next) {
      window.history.replaceState(window.history.state, document.title, next);
    }
  }

  function handleHashChange(): void {
    const key = parseFocusFromHash(window.location.hash);
    clearFocusHash();
    if (!key) return;
    if (!authenticated) {
      appStore.setPendingFocusTarget(key);
      return;
    }
    void appStore.focusNodeByKey(key);
  }

  function handleCustomFocusEvent(ev: Event): void {
    const detail = (ev as CustomEvent<string | { node_key?: string }>).detail;
    const key = typeof detail === 'string' ? detail : detail?.node_key;
    if (!key) return;
    if (!authenticated) {
      appStore.setPendingFocusTarget(key);
      return;
    }
    void appStore.focusNodeByKey(key);
  }

  // The server accepted the token but the follow-up check without it failed: the browser did
  // not keep (or send) the session cookie.
  const COOKIE_NOT_KEPT_MESSAGE =
    '令牌有效，但浏览器没有保存会话 Cookie；请允许本站点使用 Cookie，并确认 HTTPS 与反向代理配置正确';

  /**
   * R2-M-02: exchanges a token for the HttpOnly session cookie. Resolves false when the server
   * rejected the token (401). Nothing is persisted on the page side.
   */
  async function signInWithToken(candidate: string): Promise<boolean> {
    const trimmed = candidate.trim();
    if (!trimmed) return false;
    if (!(await createSession(trimmed))) return false;
    if (!(await checkSession())) {
      throw new Error(COOKIE_NOT_KEPT_MESSAGE);
    }
    return true;
  }

  async function enterApp(): Promise<void> {
    authenticated = true;
    hasMountedApp = true;
    errorText = '';
    appStore.renewPendingFocusTarget();
    appStore.setAuthState({ authenticated: true, bumpGeneration: true });
    await appStore.bootstrap();
  }

  async function handleSubmit(e: Event): Promise<void> {
    e.preventDefault();
    const trimmed = tokenInput.trim();
    if (!trimmed) {
      errorText = '请输入访问令牌以继续连接';
      return;
    }
    submitting = true;
    errorText = '';
    try {
      const ok = await signInWithToken(trimmed);
      if (ok) {
        tokenInput = '';
        clearLegacyStoredToken();
        // R3-L-03 (Web): signed in by hand after signing out: later loads may hand the desktop
        // token over again.
        allowDesktopTokenHandover();
        await enterApp();
      } else {
        errorText = '访问令牌无效或已过期 (401)';
      }
    } catch (err) {
      errorText = err instanceof Error ? err.message : '无法连接到服务端';
    } finally {
      submitting = false;
    }
  }

  function handleWindowFocus(): void {
    if (document.hidden) return;
    void appStore.handleWindowFocusChange(true);
  }

  function handleWindowBlur(): void {
    void appStore.handleWindowFocusChange(false);
  }

  function handleVisibilityChange(): void {
    const visibleAndFocused =
      !document.hidden && (typeof document.hasFocus !== 'function' || document.hasFocus());
    void appStore.handleWindowFocusChange(visibleAndFocused);
    if (!document.hidden) {
      // R3-H-03: after sleep or a long background stretch the stream may be half-open.
      appStore.probeRealtimeChannel();
      retryStartupNow();
    }
  }

  function handleOnline(): void {
    // R3-H-03 / R3-L-18: reconnect at once instead of waiting out the backoff.
    appStore.probeRealtimeChannel();
    retryStartupNow();
  }

  /** R3-L-05: network errors, timeouts and 5xx are worth retrying; a 4xx answer is not. */
  function isTransientAuthError(err: unknown): boolean {
    if (!(err instanceof ApiError)) return true;
    return err.status >= 500 || err.status === 408 || err.status === 429;
  }

  /**
   * R3-L-04: the desktop client's one-shot token is taken only once the session check failed:
   * with a valid cookie it stays unused instead of being consumed and dropped at every start.
   */
  function takeStartupDesktopToken(): string {
    if (desktopToken === null) {
      desktopToken = takeDesktopToken();
    }
    return desktopToken;
  }

  function clearStartupRetry(): void {
    if (connectRetryTimer) {
      clearTimeout(connectRetryTimer);
      connectRetryTimer = null;
    }
  }

  function retryStartupNow(): void {
    if (!connectRetryTimer || startupRunning) return;
    clearStartupRetry();
    void runStartupAuth();
  }

  function scheduleStartupRetry(message: string): void {
    connectError = message;
    const delay = reconnectDelayMs(connectAttempt);
    connectAttempt += 1;
    connectRetrySeconds = Math.max(1, Math.round(delay / 1000));
    clearStartupRetry();
    connectRetryTimer = setTimeout(() => {
      connectRetryTimer = null;
      void runStartupAuth();
    }, delay);
  }

  /**
   * Startup sign-in: a valid session cookie wins; otherwise the URL token, the desktop
   * hand-over and a legacy stored token are exchanged in that order (R2-M-02, R2-L-26). An
   * unreachable server keeps the gate on "connecting" and retries (R3-L-05).
   */
  async function runStartupAuth(): Promise<void> {
    if (startupRunning) return;
    startupRunning = true;
    let retrying = false;
    try {
      const rejected: StartupTokenCandidate[] = [];
      let unreachable: { candidate: StartupTokenCandidate | null; message: string; transient: boolean } | null =
        null;
      const unreachableMessage = (err: unknown) =>
        err instanceof Error ? err.message : '无法连接到 AgentMux 服务';

      let signedIn = false;
      try {
        signedIn = await checkSession();
      } catch (err) {
        unreachable = { candidate: null, message: unreachableMessage(err), transient: isTransientAuthError(err) };
      }
      if (!signedIn && !unreachable) {
        // R2-M-02: a valid session cookie wins; tokens are only exchanged when it is missing,
        // expired or revoked. R2-L-26: an invalid URL token (old bookmark or link) falls back to
        // the desktop client's token and then to one left in localStorage by an older build.
        const candidates = resolveStartupTokenCandidates({
          url: startupUrlToken,
          desktop: takeStartupDesktopToken(),
          stored: readLegacyStoredToken(),
        });
        for (const candidate of candidates) {
          try {
            if (await signInWithToken(candidate.token)) {
              signedIn = true;
              break;
            }
            rejected.push(candidate);
          } catch (err) {
            // Server unreachable: the token was not proven wrong, and trying the next one
            // against the same server would fail the same way.
            unreachable = { candidate, message: unreachableMessage(err), transient: isTransientAuthError(err) };
            break;
          }
        }
      }

      if (!signedIn && unreachable?.transient) {
        // R3-L-05: keep every token source for the next attempt.
        retrying = true;
        scheduleStartupRetry(unreachable.message);
        return;
      }

      // The outcome is definitive from here on.
      connectError = '';
      connectAttempt = 0;
      const pendingToken = unreachable?.candidate?.token ?? '';
      startupUrlToken = '';
      desktopToken = '';
      // A legacy localStorage token is dropped once the outcome is definitive: either the
      // session cookie now holds the login, or the server rejected the token.
      if (!unreachable) {
        clearLegacyStoredToken();
      }

      if (signedIn) {
        try {
          await enterApp();
        } catch {
          // Signed in; a failed initial load surfaces through the store's own error handling.
        }
      } else {
        // Never pre-fill a token that the server just rejected.
        tokenInput = pendingToken;
        if (unreachable) {
          errorText = unreachable.message;
        } else if (rejected.length > 0) {
          const urlRejected = rejected.some((c) => c.source === 'url');
          const otherRejected = rejected.some((c) => c.source !== 'url');
          errorText =
            urlRejected && otherRejected
              ? 'URL 中的访问令牌与本地保存的令牌均验证失败，请重新输入'
              : urlRejected
                ? 'URL 中的访问令牌无效，请核对后重新输入'
                : '令牌验证失败，请核对后重新输入';
        }
      }
    } finally {
      startupRunning = false;
      if (!retrying) {
        checking = false;
        appStore.setAuthState({ checking: false });
      }
    }
  }

  function handlePageHide(): void {
    void appStore.handleWindowFocusChange(false, { keepalive: true });
  }

  let tauriUnlisten: (() => void) | null = null;
  let tauriFocusUnlisten: (() => void) | null = null;

  onMount(async () => {
    setUnauthorizedHandler(() => {
      // R3-L-03 (Web): in the desktop client, a session that expires mid-way reloads once so
      // the desktop token is handed over again and the gate signs in by itself.
      if (authenticated && reloadForDesktopReauth()) {
        authenticated = false;
        checking = true;
        appStore.setAuthState({ checking: true, authenticated: false });
        appStore.disconnectSSE();
        return;
      }
      authenticated = false;
      checking = false;
      appStore.setAuthState({ checking: false, authenticated: false });
      appStore.disconnectSSE();
      errorText = '会话鉴权已失效，请重新输入访问令牌';
    });

    (window as unknown as Record<string, unknown>).__agentmuxFocusNode = (nodeKey: string) => {
      if (!nodeKey) return;
      if (!authenticated) {
        appStore.setPendingFocusTarget(nodeKey);
        return;
      }
      void appStore.focusNodeByKey(nodeKey);
    };
    (window as unknown as Record<string, unknown>).__agentmuxWindowFocusChanged = (
      focused: boolean,
    ) => {
      void appStore.handleWindowFocusChange(Boolean(focused));
    };

    window.addEventListener('hashchange', handleHashChange);
    window.addEventListener('agentmux://focus-node', handleCustomFocusEvent);
    window.addEventListener('focus', handleWindowFocus);
    window.addEventListener('blur', handleWindowBlur);
    window.addEventListener('pagehide', handlePageHide);
    window.addEventListener('online', handleOnline);
    document.addEventListener('visibilitychange', handleVisibilityChange);

    if (document.hidden || (typeof document.hasFocus === 'function' && !document.hasFocus())) {
      void appStore.handleWindowFocusChange(false);
    }

    const w = window as unknown as {
      __TAURI__?: {
        event?: {
          listen?: (
            event: string,
            cb: (ev: { payload?: unknown }) => void,
          ) => Promise<() => void>;
        };
      };
    };
    if (w.__TAURI__?.event?.listen) {
      try {
        tauriUnlisten = await w.__TAURI__.event.listen('agentmux://focus-node', (ev) => {
          const payload = ev?.payload as string | { node_key?: string } | undefined;
          const key = typeof payload === 'string' ? payload : payload?.node_key;
          if (!key) return;
          if (!authenticated) {
            appStore.setPendingFocusTarget(key);
            return;
          }
          void appStore.focusNodeByKey(key);
        });
        tauriFocusUnlisten = await w.__TAURI__.event.listen('agentmux://window-focus', (ev) => {
          const payload = ev?.payload;
          if (typeof payload === 'boolean') {
            void appStore.handleWindowFocusChange(payload);
          }
        });
      } catch {
        // ignore if Tauri IPC not permitted
      }
    }

    let startupStarted = false;
    try {
      const { urlToken, focusKey } = extractUrlParams();
      if (focusKey) {
        appStore.setPendingFocusTarget(focusKey);
      }
      startupUrlToken = urlToken;
      startupStarted = true;
      await runStartupAuth();
    } finally {
      if (!startupStarted) {
        checking = false;
        appStore.setAuthState({ checking: false });
      }
    }
  });

  onDestroy(() => {
    setUnauthorizedHandler(null);
    window.removeEventListener('hashchange', handleHashChange);
    window.removeEventListener('agentmux://focus-node', handleCustomFocusEvent);
    window.removeEventListener('focus', handleWindowFocus);
    window.removeEventListener('blur', handleWindowBlur);
    window.removeEventListener('pagehide', handlePageHide);
    window.removeEventListener('online', handleOnline);
    document.removeEventListener('visibilitychange', handleVisibilityChange);
    clearStartupRetry();
    if (tauriUnlisten) {
      tauriUnlisten();
    }
    if (tauriFocusUnlisten) {
      tauriFocusUnlisten();
    }
  });
</script>

{#if hasMountedApp}
  {@render children()}
{/if}

{#if checking}
  <div class="auth-backdrop" role="presentation" onkeydown={(e) => e.stopPropagation()}>
    <div class="auth-shell checking-shell">
      <div class="brand-mark">
        <Icon name="logo" size={24} strokeWidth={1.7} />
      </div>
      <div class="auth-heading">AgentMux</div>
      {#if connectError}
        <p class="auth-subtitle" role="status">正在连接 AgentMux 服务…</p>
        <div class="auth-error connect-error" data-testid="auth-connect-error">
          {connectError}
        </div>
        <p class="connect-retry-hint">
          服务暂时不可达（重启、更新或网络未就绪），{connectRetrySeconds} 秒后自动重试
        </p>
        <button type="button" class="auth-retry" onclick={retryStartupNow}>立即重试</button>
      {:else}
        <p class="auth-subtitle">正在校验登录状态...</p>
      {/if}
    </div>
  </div>
{:else if !authenticated}
  <div
    class="auth-backdrop"
    class:auth-overlay={hasMountedApp}
    role="presentation"
    onkeydown={(e) => e.stopPropagation()}
  >
    <form class="auth-shell" onsubmit={handleSubmit}>
      <div class="brand-row">
        <div class="brand-mark">
          <Icon name="logo" size={22} strokeWidth={1.7} />
        </div>
        <div>
          <h1 class="auth-heading">AgentMux</h1>
          <p class="auth-subtitle">输入服务端访问令牌进入终端驾驶舱</p>
        </div>
      </div>

      <div class="field">
        <label class="auth-label" for="agentmux-token-input">访问令牌</label>
        <div class="input-wrap">
          <input
            id="agentmux-token-input"
            class="auth-input"
            type={showToken ? 'text' : 'password'}
            autocomplete="current-password"
            placeholder="来自 ~/.config/agentmux/config.toml"
            bind:value={tokenInput}
            disabled={submitting}
          />
          <button
            type="button"
            class="eye-btn"
            aria-label={showToken ? '隐藏令牌' : '显示令牌'}
            onclick={() => (showToken = !showToken)}
          >
            <Icon name={showToken ? 'eye-off' : 'eye'} size={15} />
          </button>
        </div>
      </div>

      {#if errorText}
        <div class="auth-error" role="alert">{errorText}</div>
      {/if}

      <button class="auth-submit" type="submit" disabled={submitting}>
        {submitting ? '正在验证...' : '进入工作台'}
      </button>
    </form>
  </div>
{/if}

<style>
  .auth-backdrop {
    position: fixed;
    inset: 0;
    z-index: 9999;
    display: flex;
    align-items: center;
    justify-content: center;
    background: var(--surface-canvas);
    padding: 24px;
  }

  /*
   * R3-M-26: an opaque cover instead of a blur: a locked session can sit for hours, and a
   * blur over a live page is recomputed on every frame underneath. It also hides the
   * terminals of a locked session.
   */
  .auth-overlay {
    background: var(--surface-canvas);
  }

  .auth-shell {
    width: 100%;
    max-width: 400px;
    background: var(--surface-panel);
    border-radius: var(--radius-lg);
    padding: 26px;
    box-shadow: var(--shadow-modal);
    display: flex;
    flex-direction: column;
    gap: 16px;
  }

  .checking-shell {
    align-items: center;
    text-align: center;
    padding: 32px 26px;
    gap: 10px;
  }

  .brand-row {
    display: flex;
    align-items: center;
    gap: 12px;
  }

  .brand-mark {
    width: 40px;
    height: 40px;
    border-radius: 10px;
    background: var(--accent-soft);
    border: 1px solid var(--accent-border);
    color: var(--accent);
    display: inline-flex;
    align-items: center;
    justify-content: center;
    flex-shrink: 0;
  }

  .auth-heading {
    margin: 0;
    font-size: 17px;
    font-weight: 600;
    letter-spacing: -0.02em;
    color: var(--ink-primary);
  }

  .auth-subtitle {
    margin: 2px 0 0;
    font-size: 12.5px;
    color: var(--ink-muted);
  }

  .field {
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .auth-label {
    font-size: 12px;
    font-weight: 500;
    color: var(--ink-secondary);
  }

  .input-wrap {
    position: relative;
    display: flex;
    align-items: center;
  }

  .auth-input {
    width: 100%;
    padding: 9px 36px 9px 12px;
    border-radius: var(--radius-md);
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    color: var(--ink-primary);
    font-size: 13.5px;
    font-family: var(--font-mono);
    outline: none;
    transition: border-color 0.14s ease;
  }

  .auth-input:focus {
    border-color: var(--accent);
  }

  .eye-btn {
    position: absolute;
    right: 8px;
    border: none;
    background: transparent;
    color: var(--ink-muted);
    display: inline-flex;
    align-items: center;
    justify-content: center;
    padding: 4px;
    border-radius: 4px;
    cursor: pointer;
  }

  .eye-btn:hover {
    color: var(--ink-primary);
  }

  .auth-error {
    font-size: 12px;
    color: var(--signal-danger);
    background: var(--signal-danger-bg);
    border: 1px solid var(--signal-danger-border);
    border-radius: var(--radius-sm);
    padding: 8px 10px;
  }

  .connect-error {
    width: 100%;
    text-align: left;
    word-break: break-word;
  }

  .connect-retry-hint {
    margin: 0;
    font-size: 12px;
    color: var(--ink-muted);
  }

  .auth-retry {
    border: 1px solid var(--border-strong);
    background: var(--surface-inset);
    color: var(--ink-primary);
    border-radius: var(--radius-sm);
    padding: 6px 14px;
    font-size: 12.5px;
    cursor: pointer;
  }

  .auth-retry:hover {
    background: var(--surface-elevated);
  }

  .auth-submit {
    padding: 9px 16px;
    border: none;
    border-radius: var(--radius-md);
    background: var(--accent);
    color: var(--accent-ink);
    font-size: 13.5px;
    font-weight: 600;
    cursor: pointer;
    transition: background-color 0.12s ease;
  }

  .auth-submit:hover:not(:disabled) {
    background: var(--accent-hover);
  }

  .auth-submit:disabled {
    opacity: 0.6;
    cursor: default;
  }
</style>
