import { createRawSnippet, flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  clearStoredToken,
  getStoredToken,
  setStoredToken,
  setUnauthorizedHandler,
  triggerUnauthorized,
} from '../api';
import { appStore } from '../stores/app.svelte';
import { MAX_WS_INPUT_CHUNK_BYTES } from '../utils/terminalTransport';

interface FakeTerminalRecord {
  onDataCb: ((data: string) => void) | null;
  onBinaryCb: ((data: string) => void) | null;
  writes: Array<string | Uint8Array>;
  options: Record<string, unknown>;
  cols: number;
  rows: number;
  disposed: boolean;
}

const terminalRecords: FakeTerminalRecord[] = [];

vi.mock('@xterm/xterm', () => {
  class FakeTerminal {
    cols = 120;
    rows = 40;
    options: Record<string, unknown>;
    unicode = { activeVersion: '6' };
    record: FakeTerminalRecord;

    constructor(opts: Record<string, unknown> = {}) {
      this.options = { ...opts };
      this.record = {
        onDataCb: null,
        onBinaryCb: null,
        writes: [],
        options: this.options,
        cols: this.cols,
        rows: this.rows,
        disposed: false,
      };
      terminalRecords.push(this.record);
    }

    loadAddon(): void {}
    open(): void {}
    focus(): void {}
    paste(text: string): void {
      this.record.onDataCb?.(text);
    }
    write(data: string | Uint8Array): void {
      this.record.writes.push(data);
    }
    hasSelection(): boolean {
      return false;
    }
    getSelection(): string {
      return '';
    }
    clearSelection(): void {}
    attachCustomKeyEventHandler(): void {}
    onData(cb: (data: string) => void): void {
      this.record.onDataCb = cb;
    }
    onBinary(cb: (data: string) => void): void {
      this.record.onBinaryCb = cb;
    }
    dispose(): void {
      this.record.disposed = true;
    }
  }
  return { Terminal: FakeTerminal };
});

vi.mock('@xterm/addon-fit', () => ({
  FitAddon: class {
    fit(): void {}
  },
}));

vi.mock('@xterm/addon-unicode11', () => ({
  Unicode11Addon: class {},
}));

vi.mock('@xterm/addon-clipboard', () => ({
  ClipboardAddon: class {},
}));

vi.mock('@xterm/addon-webgl', () => ({
  WebglAddon: class {
    onContextLoss(): void {}
    dispose(): void {}
  },
}));

vi.mock('../utils/terminalImeGuard', () => ({
  attachTerminalImeGuard: () => ({
    isComposing: () => false,
    invalidatePosition: () => {},
    dispose: () => {},
  }),
}));

import App from '../../App.svelte';
import AuthGate from './AuthGate.svelte';
import TerminalPane from './TerminalPane.svelte';

class FakeWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSING = 2;
  static CLOSED = 3;
  static instances: FakeWebSocket[] = [];

  readyState = FakeWebSocket.CONNECTING;
  binaryType = 'blob';
  onopen: (() => void) | null = null;
  onmessage: ((ev: MessageEvent) => void) | null = null;
  onerror: (() => void) | null = null;
  onclose: (() => void) | null = null;
  sent: Array<string | Uint8Array> = [];
  closeCalls = 0;

  constructor(public url: string) {
    FakeWebSocket.instances.push(this);
  }

  send(data: string | Uint8Array): void {
    this.sent.push(data);
  }

  close(): void {
    this.closeCalls += 1;
    this.readyState = FakeWebSocket.CLOSED;
  }

  emitOpen(): void {
    this.readyState = FakeWebSocket.OPEN;
    this.onopen?.();
  }

  emitMessage(data: unknown): void {
    this.onmessage?.({ data } as MessageEvent);
  }

  emitClose(): void {
    this.readyState = FakeWebSocket.CLOSED;
    this.onclose?.();
  }
}

class FakeResizeObserver {
  observe(): void {}
  disconnect(): void {}
}

function createStorageMock(): Storage {
  const map = new Map<string, string>();
  return {
    get length() {
      return map.size;
    },
    clear: () => map.clear(),
    getItem: (key: string) => map.get(key) ?? null,
    key: (index: number) => Array.from(map.keys())[index] ?? null,
    removeItem: (key: string) => {
      map.delete(key);
    },
    setItem: (key: string, value: string) => {
      map.set(key, String(value));
    },
  };
}

async function flushAsync(rounds = 3): Promise<void> {
  for (let i = 0; i < rounds; i += 1) {
    await new Promise((resolve) => setTimeout(resolve, 0));
    flushSync();
  }
}

function makeChildrenSnippet(text = 'APP_MOUNTED') {
  return createRawSnippet(() => ({
    render: () => `<div data-testid="protected-child">${text}</div>`,
  }));
}

describe('AuthGate.svelte & App.svelte (M-10)', () => {
  let host: HTMLDivElement;
  let mounted: Array<Record<string, unknown>> = [];

  beforeEach(() => {
    mounted = [];
    host = document.createElement('div');
    document.body.appendChild(host);
    vi.stubGlobal('localStorage', createStorageMock());
    clearStoredToken();
    setUnauthorizedHandler(null);
    window.history.replaceState({}, '', 'http://localhost:3000/');
    appStore.disconnectSSE();
    appStore.setAuthState({ checking: false, authenticated: true });
    appStore.sidebarCollapsed = false;
    appStore.pendingFocusTarget = '';
  });

  afterEach(() => {
    for (const inst of mounted.reverse()) {
      unmount(inst);
    }
    host.remove();
    appStore.disconnectSSE();
    appStore.setAuthState({ checking: false, authenticated: true });
    setUnauthorizedHandler(null);
    clearStoredToken();
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('survives malformed #focus=%zz in initial URL and hashchange without hanging checking=true', async () => {
    window.history.replaceState({}, '', 'http://localhost:3000/#focus=%zz');
    vi.stubGlobal('fetch', vi.fn());

    const comp = mount(AuthGate, {
      target: host,
      props: { children: makeChildrenSnippet() },
    });
    mounted.push(comp);
    await flushAsync();

    // Must NOT stay stuck on checking screen; must finish checking and show login form
    expect(appStore.authChecking).toBe(false);
    expect(appStore.authAuthenticated).toBe(false);
    expect(appStore.hasBlockingModalOpen).toBe(true);
    expect(host.querySelector('#agentmux-token-input')).not.toBeNull();

    // Dispatching hashchange with another malformed focus hash must not throw
    window.location.hash = '#focus=%E4%B8';
    expect(() => window.dispatchEvent(new HashChangeEvent('hashchange'))).not.toThrow();
  });

  it('verifies URL ?token= BEFORE calling setStoredToken and preserves existing stored token when URL token is invalid', async () => {
    setStoredToken('existing-good-token');
    window.history.replaceState({}, '', 'http://localhost:3000/?token=bad-url-token');

    const observedStoredDuringCheck: string[] = [];
    const fetchMock = vi.fn().mockImplementation(async (input: string, init?: RequestInit) => {
      if (String(input).includes('/api/auth/check')) {
        observedStoredDuringCheck.push(getStoredToken());
        const auth = (init?.headers as Headers | undefined)?.get('Authorization');
        if (auth === 'Bearer bad-url-token') {
          return new Response('unauthorized', { status: 401 });
        }
        return new Response(JSON.stringify({ authenticated: true }), { status: 200 });
      }
      return new Response(JSON.stringify({}), { status: 200 });
    });
    vi.stubGlobal('fetch', fetchMock);

    const comp = mount(AuthGate, {
      target: host,
      props: { children: makeChildrenSnippet() },
    });
    mounted.push(comp);
    await flushAsync();

    // Existing good token must NOT have been overwritten before or after failed verification
    expect(observedStoredDuringCheck).toEqual(['existing-good-token']);
    expect(getStoredToken()).toBe('existing-good-token');
    expect(appStore.authAuthenticated).toBe(false);
    expect(appStore.hasBlockingModalOpen).toBe(true);
    expect(host.querySelector('.auth-error')?.textContent).toContain('令牌');
    expect(host.querySelector('[data-testid="protected-child"]')).toBeNull();
  });

  it('persists URL ?token= only AFTER verifyToken succeeds, then locks on 401 and unlocks on re-login', async () => {
    setStoredToken('old-token');
    window.history.replaceState({}, '', 'http://localhost:3000/?token=fresh-valid-token');

    let storedAtCheckTime = '';
    const fetchMock = vi.fn().mockImplementation(async (input: string, init?: RequestInit) => {
      const url = String(input);
      if (url.includes('/api/auth/check')) {
        storedAtCheckTime = getStoredToken();
        const auth = (init?.headers as Headers | undefined)?.get('Authorization');
        if (auth === 'Bearer fresh-valid-token' || auth === 'Bearer relogin-token') {
          return new Response(JSON.stringify({ authenticated: true }), { status: 200 });
        }
        return new Response('unauthorized', { status: 401 });
      }
      if (url.includes('/api/tree')) {
        return new Response(
          JSON.stringify({ roots: [], collapsed: [], unread_count: 0, projects: [], synced_at: '' }),
          { status: 200 },
        );
      }
      if (url.includes('/api/workspaces')) {
        return new Response(JSON.stringify({ workspaces: [] }), { status: 200 });
      }
      if (url.includes('/api/preferences')) {
        return new Response(JSON.stringify({ preferences: {}, profiles: [], projects: [] }), {
          status: 200,
        });
      }
      if (url.includes('/api/update/status')) {
        return new Response(
          JSON.stringify({ current_version: 'v0.2.8', update_available: false, state: 'up_to_date', can_self_update: false }),
          { status: 200 },
        );
      }
      return new Response(JSON.stringify({}), { status: 200 });
    });
    vi.stubGlobal('fetch', fetchMock);

    const comp = mount(AuthGate, {
      target: host,
      props: { children: makeChildrenSnippet() },
    });
    mounted.push(comp);
    await flushAsync(10);

    // At the moment checkAuth ran, localStorage STILL held old-token (not prematurely overwritten)
    expect(storedAtCheckTime).toBe('old-token');
    // After checkAuth passed, fresh-valid-token was saved and app mounted
    expect(getStoredToken()).toBe('fresh-valid-token');
    expect(appStore.authAuthenticated).toBe(true);
    expect(appStore.authChecking).toBe(false);
    expect(appStore.hasBlockingModalOpen).toBe(false);
    expect(host.querySelector('[data-testid="protected-child"]')).not.toBeNull();

    // Trigger 401 lock -> syncs authAuthenticated=false & hasBlockingModalOpen=true
    const genBeforeLock = appStore.authGeneration;
    triggerUnauthorized();
    flushSync();

    expect(appStore.authAuthenticated).toBe(false);
    expect(appStore.hasBlockingModalOpen).toBe(true);
    const input = host.querySelector('#agentmux-token-input') as HTMLInputElement;
    expect(input).not.toBeNull();

    // Bug 1 (M-10): keydowns inside AuthGate's login overlay must NOT bubble up to window handlers
    const windowKeydownSpy = vi.fn();
    window.addEventListener('keydown', windowKeydownSpy);
    try {
      input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
      input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }));
      input.dispatchEvent(new KeyboardEvent('keydown', { key: 'a', bubbles: true }));
      expect(windowKeydownSpy).not.toHaveBeenCalled();
    } finally {
      window.removeEventListener('keydown', windowKeydownSpy);
    }

    // Submit fresh valid token -> unlocks UI and increments authGeneration
    input.value = 'relogin-token';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
    const form = host.querySelector('form') as HTMLFormElement;
    form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    await flushAsync(10);

    expect(getStoredToken()).toBe('relogin-token');
    expect(appStore.authAuthenticated).toBe(true);
    expect(appStore.hasBlockingModalOpen).toBe(false);
    expect(appStore.authGeneration).toBeGreaterThan(genBeforeLock);
  });

  it('blocks global shortcuts in App.svelte while auth is locked and allows them once unlocked', async () => {
    const fetchMock = vi.fn().mockImplementation(async (input: string) => {
      const url = String(input);
      if (url.includes('/api/auth/check')) {
        return new Response(JSON.stringify({ authenticated: true }), { status: 200 });
      }
      if (url.includes('/api/tree')) {
        return new Response(
          JSON.stringify({ roots: [], collapsed: [], unread_count: 0, projects: [], synced_at: '' }),
          { status: 200 },
        );
      }
      if (url.includes('/api/workspaces')) {
        return new Response(JSON.stringify({ workspaces: [] }), { status: 200 });
      }
      if (url.includes('/api/preferences')) {
        return new Response(JSON.stringify({ preferences: {}, profiles: [], projects: [] }), {
          status: 200,
        });
      }
      if (url.includes('/api/update/status')) {
        return new Response(
          JSON.stringify({ current_version: 'v0.2.8', update_available: false, state: 'up_to_date', can_self_update: false }),
          { status: 200 },
        );
      }
      return new Response(JSON.stringify({}), { status: 200 });
    });
    vi.stubGlobal('fetch', fetchMock);

    // Mount App with no stored token -> AuthGate stays locked (authAuthenticated = false)
    const comp = mount(App, { target: host });
    mounted.push(comp);
    await flushAsync(8);

    expect(appStore.authLocked).toBe(true);
    expect(appStore.hasBlockingModalOpen).toBe(true);
    expect(appStore.sidebarCollapsed).toBe(false);

    // Ctrl+B must NOT toggle sidebar while auth is locked
    window.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'b', code: 'KeyB', ctrlKey: true, bubbles: true }),
    );
    flushSync();
    expect(appStore.sidebarCollapsed).toBe(false);

    // Once unlocked, Ctrl+B toggles sidebar normally
    appStore.setAuthState({ checking: false, authenticated: true });
    flushSync();
    expect(appStore.authLocked).toBe(false);

    window.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'b', code: 'KeyB', ctrlKey: true, bubbles: true }),
    );
    flushSync();
    expect(appStore.sidebarCollapsed).toBe(true);
  });
});

describe('TerminalPane.svelte (M-10 auth pause/resume, M-11 onclose race, Batch 3 H-03 & H-05 preservation)', () => {
  let host: HTMLDivElement;
  let mounted: Array<Record<string, unknown>> = [];

  beforeEach(() => {
    mounted = [];
    terminalRecords.length = 0;
    FakeWebSocket.instances = [];
    host = document.createElement('div');
    document.body.appendChild(host);

    vi.stubGlobal('localStorage', createStorageMock());
    vi.stubGlobal('WebSocket', FakeWebSocket);
    vi.stubGlobal('ResizeObserver', FakeResizeObserver);

    setStoredToken('tok-1');
    appStore.setAuthState({ checking: false, authenticated: true });
    appStore.wsStatus = 'disconnected';
    appStore.selectedTmuxSessionID = '$1';
    appStore.selectedNodeKey = 'tmux:$1:100';
  });

  afterEach(() => {
    for (const inst of mounted.reverse()) {
      unmount(inst);
    }
    host.remove();
    clearStoredToken();
    appStore.setAuthState({ checking: false, authenticated: true });
    appStore.wsStatus = 'disconnected';
    appStore.selectedTmuxSessionID = '';
    appStore.selectedNodeKey = '';
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('M-11: async ws.onclose from destroyed previous TerminalPane never overwrites active appStore.wsStatus', () => {
    const pane1 = mount(TerminalPane, {
      target: host,
      props: { tmuxSessionId: '$1' },
    });
    flushSync();

    expect(FakeWebSocket.instances).toHaveLength(1);
    const ws1 = FakeWebSocket.instances[0];
    ws1.emitOpen();
    expect(appStore.wsStatus).toBe('connected');

    // Switch to session $2: unmount pane1, mount pane2, connect ws2
    appStore.selectedTmuxSessionID = '$2';
    unmount(pane1);

    const pane2 = mount(TerminalPane, {
      target: host,
      props: { tmuxSessionId: '$2' },
    });
    mounted.push(pane2);
    flushSync();

    expect(FakeWebSocket.instances).toHaveLength(2);
    const ws2 = FakeWebSocket.instances[1];
    ws2.emitOpen();
    expect(appStore.wsStatus).toBe('connected');

    // Old socket's onclose fires asynchronously AFTER pane2 already connected
    ws1.emitClose();
    expect(appStore.wsStatus).toBe('connected');
  });

  it('M-11: immutable paneTmuxSessionId prevents reactive prop getter from clobbering wsStatus during {#key} swap', () => {
    // Simulates Svelte 5 compiled `{#key appStore.selectedTmuxSessionID}<TerminalPane tmuxSessionId={appStore.selectedTmuxSessionID} />{/key}`
    // where `tmuxSessionId` is a live getter reading `appStore.selectedTmuxSessionID`.
    const reactiveProps = {
      get tmuxSessionId(): string {
        return appStore.selectedTmuxSessionID;
      },
    };

    appStore.selectedTmuxSessionID = '$1';
    const pane1 = mount(TerminalPane, {
      target: host,
      props: reactiveProps,
    });
    flushSync();

    expect(FakeWebSocket.instances).toHaveLength(1);
    const ws1 = FakeWebSocket.instances[0];
    expect(ws1.url).toContain('%241');
    ws1.emitOpen();
    expect(appStore.wsStatus).toBe('connected');

    // Swap active selection to $2: mount pane2 and connect ws2 BEFORE/AROUND pane1's onDestroy
    appStore.selectedTmuxSessionID = '$2';
    const pane2 = mount(TerminalPane, {
      target: host,
      props: reactiveProps,
    });
    mounted.push(pane2);
    flushSync();

    expect(FakeWebSocket.instances).toHaveLength(2);
    const ws2 = FakeWebSocket.instances[1];
    expect(ws2.url).toContain('%242');
    ws2.emitOpen();
    expect(appStore.wsStatus).toBe('connected');

    // Even though reactiveProps.tmuxSessionId now returns '$2', pane1 captured immutable '$1',
    // so pane1's onDestroy + async ws1.onclose MUST NOT reset appStore.wsStatus!
    unmount(pane1);
    ws1.emitClose();
    expect(appStore.wsStatus).toBe('connected');

    // Unmounting the currently active pane2 ($2 === $2) DOES reset wsStatus to disconnected.
    mounted.pop();
    unmount(pane2);
    expect(appStore.wsStatus).toBe('disconnected');
  });

  it('M-10: closes PTY WS & suppresses reconnects on 401 auth lock, then auto-reconnects with fresh token on re-auth', async () => {
    vi.useFakeTimers();

    const pane = mount(TerminalPane, {
      target: host,
      props: { tmuxSessionId: '$1' },
    });
    mounted.push(pane);
    flushSync();

    expect(FakeWebSocket.instances).toHaveLength(1);
    const ws1 = FakeWebSocket.instances[0];
    expect(ws1.url).toContain('token=tok-1');
    ws1.emitOpen();
    expect(appStore.wsStatus).toBe('connected');

    // 401 lock -> immediately closes ws1 and stops all reconnects
    appStore.setAuthState({ checking: false, authenticated: false });
    flushSync();

    expect(ws1.closeCalls).toBe(1);
    expect(appStore.wsStatus).toBe('disconnected');

    // Even if ws1's onclose fires and 30s pass, ZERO reconnects happen while locked
    ws1.emitClose();
    await vi.advanceTimersByTimeAsync(30_000);
    expect(FakeWebSocket.instances).toHaveLength(1);

    // Re-authenticate with fresh token -> automatically reconnects using tok-2
    setStoredToken('tok-2');
    appStore.setAuthState({ checking: false, authenticated: true, bumpGeneration: true });
    flushSync();

    expect(FakeWebSocket.instances).toHaveLength(2);
    const ws2 = FakeWebSocket.instances[1];
    expect(ws2.url).toContain('token=tok-2');
    ws2.emitOpen();
    expect(appStore.wsStatus).toBe('connected');

    // Also verify cancelling a pending backoff reconnect timer when 401 arrives mid-backoff
    ws2.emitClose();
    expect(appStore.wsStatus).toBe('reconnecting');
    appStore.setAuthState({ checking: false, authenticated: false });
    flushSync();
    expect(appStore.wsStatus).toBe('disconnected');

    await vi.advanceTimersByTimeAsync(30_000);
    expect(FakeWebSocket.instances).toHaveLength(2);
  });

  it('preserves Batch 3 H-05 detached/ended banners & blocks auto-reconnect even across re-auth, while allowing manual reconnect', async () => {
    vi.useFakeTimers();

    const pane = mount(TerminalPane, {
      target: host,
      props: { tmuxSessionId: '$1' },
    });
    mounted.push(pane);
    flushSync();

    const ws1 = FakeWebSocket.instances[0];
    ws1.emitOpen();

    // Server sends Batch 3 detached control frame
    ws1.emitMessage(JSON.stringify({ type: 'closed', reason: 'detached' }));
    ws1.emitClose();
    flushSync();

    expect(appStore.wsStatus).toBe('disconnected');
    const banner = host.querySelector('.terminal-status-banner.detached');
    expect(banner).not.toBeNull();
    const reconnectBtn = host.querySelector('.reconnect-btn') as HTMLButtonElement;
    expect(reconnectBtn).not.toBeNull();

    // Must not auto-reconnect over time OR after an auth lock/unlock cycle
    await vi.advanceTimersByTimeAsync(15_000);
    expect(FakeWebSocket.instances).toHaveLength(1);

    appStore.setAuthState({ checking: false, authenticated: false });
    flushSync();
    setStoredToken('tok-reauth');
    appStore.setAuthState({ checking: false, authenticated: true, bumpGeneration: true });
    flushSync();
    expect(FakeWebSocket.instances).toHaveLength(1);

    // One-click manual reconnect button restores connection with fresh token
    reconnectBtn.click();
    flushSync();
    expect(FakeWebSocket.instances).toHaveLength(2);
    const ws2 = FakeWebSocket.instances[1];
    expect(ws2.url).toContain('token=tok-reauth');
    ws2.emitOpen();
    flushSync();
    expect(appStore.wsStatus).toBe('connected');
    expect(host.querySelector('.terminal-status-banner.detached')).toBeNull();

    // Server sends session_ended -> shows ended banner and must NOT auto-reconnect even across re-auth
    ws2.emitMessage(JSON.stringify({ type: 'closed', reason: 'session_ended' }));
    ws2.emitClose();
    flushSync();
    expect(appStore.wsStatus).toBe('disconnected');
    expect(host.querySelector('.terminal-status-banner.ended')).not.toBeNull();

    appStore.setAuthState({ checking: false, authenticated: false });
    flushSync();
    appStore.setAuthState({ checking: false, authenticated: true, bumpGeneration: true });
    flushSync();
    await vi.advanceTimersByTimeAsync(15_000);
    expect(FakeWebSocket.instances).toHaveLength(2);
  });

  it('preserves Batch 3 H-03 >32 KiB paste chunking into <=16 KiB valid UTF-8 binary frames', () => {
    const pane = mount(TerminalPane, {
      target: host,
      props: { tmuxSessionId: '$1' },
    });
    mounted.push(pane);
    flushSync();

    const ws1 = FakeWebSocket.instances[0];
    ws1.emitOpen();
    ws1.sent.length = 0; // clear initial resize frame

    const largePayload = `\x1b[200~${'中文日志-🚀-line\n'.repeat(2000)}\x1b[201~`;
    expect(new TextEncoder().encode(largePayload).byteLength).toBeGreaterThan(32 * 1024);

    terminalRecords[0].onDataCb?.(largePayload);

    expect(ws1.sent.length).toBeGreaterThanOrEqual(3);
    const decoder = new TextDecoder('utf-8', { fatal: true });
    let rebuilt = '';
    for (const frame of ws1.sent) {
      expect(ArrayBuffer.isView(frame)).toBe(true);
      const bytes = frame as Uint8Array;
      expect(bytes.byteLength).toBeGreaterThan(0);
      expect(bytes.byteLength).toBeLessThanOrEqual(MAX_WS_INPUT_CHUNK_BYTES);
      rebuilt += decoder.decode(bytes);
    }
    expect(rebuilt).toBe(largePayload);
  });
});
