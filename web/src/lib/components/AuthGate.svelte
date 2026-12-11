<script lang="ts">
  import { onMount, onDestroy, type Snippet } from 'svelte';
  import {
    checkAuth,
    getStoredToken,
    setStoredToken,
    setUnauthorizedHandler,
  } from '../api';
  import { appStore } from '../stores/app.svelte';

  let { children }: { children: Snippet } = $props();

  let checking = $state(true);
  let authenticated = $state(false);
  let hasMountedApp = $state(false);
  let tokenInput = $state('');
  let errorText = $state('');
  let submitting = $state(false);

  function extractUrlParams(): { urlToken: string; focusKey: string } {
    const url = new URL(window.location.href);
    const urlToken = url.searchParams.get('token') ?? '';
    let focusKey = url.searchParams.get('focus') ?? '';

    let changed = false;
    if (urlToken) {
      url.searchParams.delete('token');
      changed = true;
    }
    if (focusKey) {
      url.searchParams.delete('focus');
      changed = true;
    }

    if (!focusKey && url.hash) {
      const hash = url.hash.replace(/^#/, '');
      if (hash.startsWith('focus=')) {
        focusKey = decodeURIComponent(hash.slice('focus='.length));
      }
    }

    if (changed) {
      window.history.replaceState({}, document.title, url.toString());
    }
    return { urlToken, focusKey };
  }

  function handleHashChange(): void {
    const hash = window.location.hash.replace(/^#/, '');
    if (hash.startsWith('focus=')) {
      const key = decodeURIComponent(hash.slice('focus='.length));
      if (key) {
        void appStore.focusNodeByKey(key);
      }
    }
  }

  function handleCustomFocusEvent(ev: Event): void {
    const detail = (ev as CustomEvent<string | { node_key?: string }>).detail;
    const key = typeof detail === 'string' ? detail : detail?.node_key;
    if (key) {
      void appStore.focusNodeByKey(key);
    }
  }

  async function verifyToken(candidate: string): Promise<boolean> {
    if (!candidate.trim()) return false;
    const ok = await checkAuth(candidate.trim());
    if (ok) {
      setStoredToken(candidate.trim());
      authenticated = true;
      hasMountedApp = true;
      errorText = '';
      await appStore.bootstrap();
      return true;
    }
    return false;
  }

  async function handleSubmit(e: Event): Promise<void> {
    e.preventDefault();
    const trimmed = tokenInput.trim();
    if (!trimmed) {
      errorText = '请输入访问 Token';
      return;
    }
    submitting = true;
    errorText = '';
    try {
      const ok = await verifyToken(trimmed);
      if (!ok) {
        errorText = 'Token 无效或已过期 (401)';
      }
    } catch (err) {
      errorText = err instanceof Error ? err.message : '连接服务端失败';
    } finally {
      submitting = false;
    }
  }

  let tauriUnlisten: (() => void) | null = null;

  onMount(async () => {
    setUnauthorizedHandler(() => {
      appStore.disconnectSSE();
      authenticated = false;
      errorText = '会话鉴权已失效 (401)，请重新输入 Token';
    });

    (window as unknown as Record<string, unknown>).__agentmuxFocusNode = (nodeKey: string) => {
      if (nodeKey) {
        void appStore.focusNodeByKey(nodeKey);
      }
    };

    window.addEventListener('hashchange', handleHashChange);
    window.addEventListener('agentmux://focus-node', handleCustomFocusEvent);

    const w = window as unknown as {
      __TAURI__?: {
        event?: {
          listen?: (
            event: string,
            cb: (ev: { payload?: string | { node_key?: string } }) => void,
          ) => Promise<() => void>;
        };
      };
    };
    if (w.__TAURI__?.event?.listen) {
      try {
        tauriUnlisten = await w.__TAURI__.event.listen('agentmux://focus-node', (ev) => {
          const payload = ev?.payload;
          const key = typeof payload === 'string' ? payload : payload?.node_key;
          if (key) {
            void appStore.focusNodeByKey(key);
          }
        });
      } catch {
        // ignore if Tauri IPC not permitted
      }
    }

    const { urlToken, focusKey } = extractUrlParams();
    if (focusKey) {
      appStore.pendingFocusTarget = focusKey;
    }

    const candidate = urlToken || getStoredToken();
    if (urlToken) {
      setStoredToken(urlToken);
    }

    if (candidate) {
      tokenInput = candidate;
      try {
        const ok = await verifyToken(candidate);
        if (!ok) {
          errorText = 'Token 验证失败，请重新输入';
        }
      } catch (err) {
        errorText = err instanceof Error ? err.message : '无法连接到 AgentMux 服务';
      }
    }
    checking = false;
  });

  onDestroy(() => {
    setUnauthorizedHandler(null);
    window.removeEventListener('hashchange', handleHashChange);
    window.removeEventListener('agentmux://focus-node', handleCustomFocusEvent);
    if (tauriUnlisten) {
      tauriUnlisten();
    }
  });
</script>

{#if hasMountedApp}
  {@render children()}
{/if}

{#if checking}
  <div class="auth-backdrop">
    <div class="auth-card">
      <div class="auth-logo">AgentMux</div>
      <p class="auth-subtitle">正在验证访问凭据...</p>
    </div>
  </div>
{:else if !authenticated}
  <div class="auth-backdrop" class:auth-overlay={hasMountedApp}>
    <form class="auth-card" onsubmit={handleSubmit}>
      <div class="auth-header">
        <span class="auth-badge">AgentMux</span>
        <h2>活跃会话终端驾驶舱</h2>
        <p class="auth-subtitle">请输入服务端 Auth Token 以继续连接</p>
      </div>

      <label class="auth-label" for="agentmux-token-input">Access Token</label>
      <input
        id="agentmux-token-input"
        class="auth-input"
        type="password"
        autocomplete="current-password"
        placeholder="粘贴 ~/.config/agentmux/config.toml 中的 auth_token"
        bind:value={tokenInput}
        disabled={submitting}
      />

      {#if errorText}
        <div class="auth-error" role="alert">{errorText}</div>
      {/if}

      <button class="auth-submit" type="submit" disabled={submitting}>
        {submitting ? '验证中...' : '连接驾驶舱'}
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
    background: var(--bg-app, #0d1117);
    padding: 20px;
  }

  .auth-overlay {
    background: rgba(9, 13, 20, 0.78);
    backdrop-filter: blur(6px);
  }

  .auth-card {
    width: 100%;
    max-width: 420px;
    background: var(--bg-panel, #161b22);
    border: 1px solid var(--border-color, #30363d);
    border-radius: 12px;
    padding: 28px;
    box-shadow: 0 20px 50px rgba(0, 0, 0, 0.45);
    display: flex;
    flex-direction: column;
    gap: 12px;
  }

  .auth-logo {
    font-size: 20px;
    font-weight: 700;
    color: var(--text-primary, #f0f6fc);
  }

  .auth-header h2 {
    margin: 8px 0 4px;
    font-size: 18px;
    font-weight: 600;
    color: var(--text-primary, #f0f6fc);
  }

  .auth-badge {
    display: inline-block;
    font-size: 11px;
    font-weight: 700;
    letter-spacing: 0.06em;
    text-transform: uppercase;
    color: #58a6ff;
    background: rgba(88, 166, 255, 0.14);
    border: 1px solid rgba(88, 166, 255, 0.3);
    padding: 2px 8px;
    border-radius: 999px;
  }

  .auth-subtitle {
    margin: 0;
    font-size: 13px;
    color: var(--text-muted, #8b949e);
  }

  .auth-label {
    font-size: 12px;
    font-weight: 600;
    color: var(--text-secondary, #c9d1d9);
    margin-top: 4px;
  }

  .auth-input {
    width: 100%;
    box-sizing: border-box;
    padding: 10px 12px;
    border-radius: 8px;
    border: 1px solid var(--border-color, #30363d);
    background: var(--bg-input, #0d1117);
    color: var(--text-primary, #f0f6fc);
    font-size: 14px;
    outline: none;
  }

  .auth-input:focus {
    border-color: #58a6ff;
  }

  .auth-error {
    font-size: 12px;
    color: #ff7b72;
    background: rgba(248, 81, 73, 0.12);
    border: 1px solid rgba(248, 81, 73, 0.3);
    border-radius: 6px;
    padding: 8px 10px;
  }

  .auth-submit {
    margin-top: 6px;
    padding: 10px 16px;
    border: none;
    border-radius: 8px;
    background: #1f6feb;
    color: #fff;
    font-size: 14px;
    font-weight: 600;
    cursor: pointer;
  }

  .auth-submit:hover:not(:disabled) {
    background: #388bfd;
  }

  .auth-submit:disabled {
    opacity: 0.6;
    cursor: default;
  }
</style>
