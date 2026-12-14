import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { appStore } from '../stores/app.svelte';
import { FakeResizeObserver, FakeWebSocket } from '../testing/terminalPaneHarness';
import type { TreeNode, TreeResponse } from '../types';
import { lazyModule } from '../lazyComponents';

vi.mock('@xterm/xterm', async () => (await import('../testing/terminalPaneHarness')).xtermModule);
vi.mock('@xterm/addon-fit', async () => (await import('../testing/terminalPaneHarness')).fitAddonModule);
vi.mock(
  '@xterm/addon-unicode11',
  async () => (await import('../testing/terminalPaneHarness')).unicode11AddonModule,
);
vi.mock(
  '@xterm/addon-clipboard',
  async () => (await import('../testing/terminalPaneHarness')).clipboardAddonModule,
);
vi.mock('@xterm/addon-webgl', () => ({
  WebglAddon: class {
    onContextLoss(): void {}
    dispose(): void {}
  },
}));
vi.mock(
  '../utils/terminalImeGuard',
  async () => (await import('../testing/terminalPaneHarness')).imeGuardModule,
);

import App from '../../App.svelte';

function liveNode(overrides: Partial<TreeNode>): TreeNode {
  return {
    node_key: 'av:agy:X',
    kind: 'live',
    agent_type: 'agy',
    profile_id: 'agy',
    profile_color: '#1565C0',
    title: 'X',
    project: 'agentmux',
    project_color: '#1565C0',
    cwd: '/tmp/work',
    state: 'working',
    unread_done: false,
    tmux_session_id: '$1',
    tmux_created_at: 100,
    children: [],
    ...overrides,
  };
}

function treeOf(roots: TreeNode[]): TreeResponse {
  return { roots, collapsed: [], unread_count: 0, projects: ['agentmux'], synced_at: '' };
}

async function flushAsync(rounds = 6): Promise<void> {
  for (let i = 0; i < rounds; i += 1) {
    await new Promise((resolve) => setTimeout(resolve, 0));
    flushSync();
  }
}

describe('R3-L-21: lazyModule', () => {
  it('loads once, and retries after a failed load', async () => {
    const loader = vi
      .fn<() => Promise<string>>()
      .mockRejectedValueOnce(new Error('chunk gone'))
      .mockResolvedValue('ok');
    const load = lazyModule(loader);
    await expect(load()).rejects.toThrow('chunk gone');
    await expect(load()).resolves.toBe('ok');
    await expect(load()).resolves.toBe('ok');
    expect(loader).toHaveBeenCalledTimes(2);
  });
});

describe('Round 3 Batch C: App shell — lazy terminal / dialogs (R3-L-21), session key (R3-M-04), motion (R3-M-26)', () => {
  let host: HTMLDivElement;
  let comp: Record<string, unknown> | null = null;
  let serverTree: TreeResponse;

  beforeEach(() => {
    FakeWebSocket.instances = [];
    host = document.createElement('div');
    document.body.appendChild(host);
    vi.stubGlobal('WebSocket', FakeWebSocket);
    vi.stubGlobal('ResizeObserver', FakeResizeObserver);
    serverTree = treeOf([liveNode({})]);
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => {
        const url = String(input);
        const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200 });
        if (url.includes('/api/auth/check')) return json({ authenticated: true });
        if (url.includes('/api/tree')) return json(serverTree);
        if (url.includes('/api/workspaces')) return json({ workspaces: [] });
        if (url.includes('/api/preferences')) return json({ preferences: {}, profiles: [], projects: [] });
        if (url.includes('/api/update/status')) {
          return json({ current_version: 'v1', update_available: false, state: 'up_to_date', can_self_update: false });
        }
        return json({});
      }),
    );
  });

  afterEach(() => {
    if (comp) unmount(comp);
    comp = null;
    host.remove();
    appStore.settingsModalOpen = false;
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  async function mountApp(): Promise<void> {
    comp = mount(App, { target: host });
    await flushAsync(10);
  }

  it('renders the selected terminal through the split chunk, with its creation time, and rebuilds it when `$N` is reused', async () => {
    await mountApp();
    expect(appStore.authAuthenticated).toBe(true);
    expect(appStore.selectedTmuxSessionID).toBe('$1');
    await vi.waitFor(
      () => {
        flushSync();
        expect(FakeWebSocket.instances).toHaveLength(1);
      },
      { timeout: 15_000 },
    );
    expect(FakeWebSocket.instances[0].url).toContain('created_at=100');
    FakeWebSocket.instances[0].emitOpen();

    // The tmux server restarted and the agent was restored as `$1` again: new session.
    serverTree = treeOf([liveNode({ tmux_created_at: 500 })]);
    await appStore.refreshTree(false);
    await vi.waitFor(
      () => {
        flushSync();
        expect(FakeWebSocket.instances).toHaveLength(2);
      },
      { timeout: 5000 },
    );
    expect(FakeWebSocket.instances[0].closeCalls).toBe(1);
    expect(FakeWebSocket.instances).toHaveLength(2);
    expect(FakeWebSocket.instances[1].url).toContain('created_at=500');
  });

  it('dialogs render once their chunk is loaded', async () => {
    await mountApp();
    appStore.settingsModalOpen = true;
    flushSync();
    await vi.waitFor(
      () => {
        flushSync();
        expect(host.querySelector('[role="dialog"]')).not.toBeNull();
      },
      { timeout: 15_000 },
    );
  });

  it('R3-M-26: pauses the tree animations while states are frozen or hidden, and the working pulse in the background', async () => {
    await mountApp();
    const root = document.documentElement;
    // No EventSource in jsdom: the stream is not connected, so states may be stale.
    expect(root.classList.contains('motion-paused')).toBe(true);

    appStore.sseConnected = true;
    flushSync();
    expect(root.classList.contains('motion-paused')).toBe(false);

    appStore.settingsModalOpen = true;
    flushSync();
    expect(root.classList.contains('motion-paused')).toBe(true);
    appStore.settingsModalOpen = false;
    flushSync();

    await appStore.handleWindowFocusChange(false);
    flushSync();
    expect(root.classList.contains('window-inactive')).toBe(true);
    expect(root.classList.contains('motion-paused')).toBe(false);
    await appStore.handleWindowFocusChange(true);
    flushSync();
    expect(root.classList.contains('window-inactive')).toBe(false);

    unmount(comp!);
    comp = null;
    expect(root.classList.contains('motion-paused')).toBe(false);
    expect(root.classList.contains('window-inactive')).toBe(false);
    appStore.sseConnected = false;
  });
});
