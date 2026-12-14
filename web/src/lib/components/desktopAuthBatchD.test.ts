import { createRawSnippet, flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { setUnauthorizedHandler, triggerUnauthorized } from '../api';
import { DEFAULT_PREFERENCES, appStore } from '../stores/app.svelte';
import { installMemoryStorage } from '../testing/memoryStorage';
import {
  DESKTOP_REAUTH_RELOAD_KEY,
  DESKTOP_REAUTH_RELOAD_WINDOW_MS,
  DESKTOP_TOKEN_HANDOVER_KEY,
  allowDesktopTokenHandover,
  pageActions,
  reloadForDesktopReauth,
  suppressDesktopTokenHandover,
} from '../utils/desktopAuth';
import { DEFAULT_SHORTCUTS } from '../utils/shortcuts';
import AuthGate from './AuthGate.svelte';
import SettingsModal from './SettingsModal.svelte';

async function flushAsync(rounds = 8): Promise<void> {
  for (let i = 0; i < rounds; i += 1) {
    await new Promise((resolve) => setTimeout(resolve, 0));
    flushSync();
  }
}

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status });
}

/** Signed in through the cookie; every other request answers an empty object. */
function serverWithSession(state: { authenticated: boolean; tokenOk?: boolean }) {
  return vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    if (url.includes('/api/auth/check')) {
      return state.authenticated ? json({ authenticated: true }) : json({ error: 'unauthorized' }, 401);
    }
    if (url.includes('/api/auth/session')) {
      if (init?.method === 'DELETE') return new Response(null, { status: 204 });
      if (state.tokenOk) {
        state.authenticated = true;
        return json({ ok: true });
      }
      return json({ error: 'unauthorized' }, 401);
    }
    if (url.includes('/api/tree')) {
      return json({ roots: [], collapsed: [], unread_count: 0, projects: [], synced_at: '' });
    }
    if (url.includes('/api/workspaces')) return json({ workspaces: [] });
    return json({});
  });
}

describe('R3-L-03 (Web): desktop token hand-over helpers', () => {
  beforeEach(() => {
    installMemoryStorage(vi.stubGlobal);
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('sign-out suppresses the hand-over; signing in by hand allows it again', () => {
    suppressDesktopTokenHandover();
    expect(sessionStorage.getItem(DESKTOP_TOKEN_HANDOVER_KEY)).toBe('suppressed');
    allowDesktopTokenHandover();
    expect(sessionStorage.getItem(DESKTOP_TOKEN_HANDOVER_KEY)).toBeNull();
  });

  it('reloads once per 401 in the desktop client, never in a plain browser or after sign-out', () => {
    const reload = vi.spyOn(pageActions, 'reload').mockImplementation(() => {});
    expect(reloadForDesktopReauth(1_000)).toBe(false);
    expect(reload).not.toHaveBeenCalled();

    vi.stubGlobal('__TAURI__', {});
    expect(reloadForDesktopReauth(1_000)).toBe(true);
    expect(reload).toHaveBeenCalledTimes(1);
    expect(sessionStorage.getItem(DESKTOP_REAUTH_RELOAD_KEY)).toBe('1000');
    // The same 401 again after the reload: stay on the token form.
    expect(reloadForDesktopReauth(1_000 + 5_000)).toBe(false);
    expect(reload).toHaveBeenCalledTimes(1);
    // Much later the session can expire again: recover again.
    expect(reloadForDesktopReauth(1_000 + DESKTOP_REAUTH_RELOAD_WINDOW_MS + 1)).toBe(true);
    expect(reload).toHaveBeenCalledTimes(2);

    suppressDesktopTokenHandover();
    expect(reloadForDesktopReauth(10 * DESKTOP_REAUTH_RELOAD_WINDOW_MS)).toBe(false);
    expect(reload).toHaveBeenCalledTimes(2);
  });
});

describe('R3-L-03 (Web): AuthGate and sign-out', () => {
  let host: HTMLDivElement;
  const mounted: Array<Record<string, unknown>> = [];
  let reload: ReturnType<typeof vi.spyOn>;

  function mountGate(): void {
    mounted.push(
      mount(AuthGate, {
        target: host,
        props: {
          children: createRawSnippet(() => ({ render: () => '<div data-testid="protected-child">APP</div>' })),
        },
      }),
    );
  }

  beforeEach(() => {
    installMemoryStorage(vi.stubGlobal);
    host = document.createElement('div');
    document.body.appendChild(host);
    setUnauthorizedHandler(null);
    window.history.replaceState({}, '', 'http://localhost:3000/');
    reload = vi.spyOn(pageActions, 'reload').mockImplementation(() => {});
    vi.stubGlobal('WebSocket', class {});
  });

  afterEach(() => {
    while (mounted.length) unmount(mounted.pop()!);
    host.remove();
    appStore.disconnectSSE();
    appStore.setAuthState({ checking: false, authenticated: true });
    appStore.settingsModalOpen = false;
    setUnauthorizedHandler(null);
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('desktop client: a mid-session 401 reloads once to sign in again; the same 401 again shows the form', async () => {
    vi.stubGlobal('__TAURI__', {});
    vi.stubGlobal('fetch', serverWithSession({ authenticated: true }));
    mountGate();
    await flushAsync();
    expect(host.querySelector('[data-testid="protected-child"]')).not.toBeNull();

    triggerUnauthorized();
    flushSync();
    expect(reload).toHaveBeenCalledTimes(1);
    expect(host.querySelector('#agentmux-token-input')).toBeNull();
    expect(host.textContent).toContain('正在校验登录状态');

    // The reloaded page signs in again; the next 401 comes right away: no second reload.
    while (mounted.length) unmount(mounted.pop()!);
    mountGate();
    await flushAsync();
    triggerUnauthorized();
    flushSync();
    expect(reload).toHaveBeenCalledTimes(1);
    expect(host.querySelector('#agentmux-token-input')).not.toBeNull();
  });

  it('plain browser: a mid-session 401 shows the token form as before', async () => {
    vi.stubGlobal('fetch', serverWithSession({ authenticated: true }));
    mountGate();
    await flushAsync();
    triggerUnauthorized();
    flushSync();
    expect(reload).not.toHaveBeenCalled();
    expect(host.querySelector('#agentmux-token-input')).not.toBeNull();
  });

  it('desktop client after sign-out: no reload, and signing in by hand re-enables the hand-over', async () => {
    vi.stubGlobal('__TAURI__', {});
    suppressDesktopTokenHandover();
    const state = { authenticated: false, tokenOk: true };
    vi.stubGlobal('fetch', serverWithSession(state));
    mountGate();
    await flushAsync();
    const input = host.querySelector<HTMLInputElement>('#agentmux-token-input')!;
    input.value = 'secret-token';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    host.querySelector<HTMLFormElement>('form.auth-shell')!.dispatchEvent(
      new Event('submit', { bubbles: true, cancelable: true }),
    );
    await flushAsync();
    expect(host.querySelector('[data-testid="protected-child"]')).not.toBeNull();
    expect(sessionStorage.getItem(DESKTOP_TOKEN_HANDOVER_KEY)).toBeNull();
    expect(reload).not.toHaveBeenCalled();
  });

  it('signing out marks the hand-over suppressed before the reload', async () => {
    const fetchMock = serverWithSession({ authenticated: true });
    vi.stubGlobal('fetch', fetchMock);
    appStore.setAuthState({ checking: false, authenticated: true });
    appStore.preferences = { ...DEFAULT_PREFERENCES, shortcuts: { ...DEFAULT_SHORTCUTS } };
    appStore.settingsModalOpen = true;
    let flagAtReload: string | null = 'unset';
    reload.mockImplementation(() => {
      flagAtReload = sessionStorage.getItem(DESKTOP_TOKEN_HANDOVER_KEY);
    });
    mounted.push(mount(SettingsModal, { target: host }));
    flushSync();
    const logout = Array.from(host.querySelectorAll<HTMLButtonElement>('button')).find((b) =>
      b.textContent?.includes('退出登录'),
    );
    expect(logout).toBeDefined();
    logout!.click();
    await flushAsync();
    expect(fetchMock.mock.calls.some(([u, i]) => String(u).includes('/api/auth/session') && i?.method === 'DELETE')).toBe(true);
    expect(reload).toHaveBeenCalledTimes(1);
    expect(flagAtReload).toBe('suppressed');
  });
});
