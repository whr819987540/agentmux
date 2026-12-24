import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { appStore } from '../stores/app.svelte';
import { FakeResizeObserver, FakeWebSocket } from '../testing/terminalPaneHarness';
import type { TreeNode, TreeResponse } from '../types';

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

function sessions(count: number): TreeNode[] {
  return Array.from({ length: count }, (_, i) =>
    liveNode({ node_key: `av:agy:${i}`, title: `S${i}`, tmux_session_id: `$${i}`, state: 'done', unread_done: true }),
  );
}

function press(repeat: boolean): void {
  window.dispatchEvent(
    new KeyboardEvent('keydown', {
      key: 'ArrowRight',
      code: 'ArrowRight',
      altKey: true,
      shiftKey: true,
      repeat,
      bubbles: true,
      cancelable: true,
    }),
  );
  flushSync();
}

/** tmux session IDs of the terminals connected so far. */
function connected(): string[] {
  return FakeWebSocket.instances.map((ws) => decodeURIComponent(new URL(ws.url).pathname.split('/').pop() ?? ''));
}

describe('holding the "next terminal" shortcut', () => {
  let host: HTMLDivElement;
  let comp: Record<string, unknown> | null = null;
  let focused: string[];

  beforeEach(async () => {
    FakeWebSocket.instances = [];
    focused = [];
    host = document.createElement('div');
    document.body.appendChild(host);
    vi.stubGlobal('WebSocket', FakeWebSocket);
    vi.stubGlobal('ResizeObserver', FakeResizeObserver);
    vi.spyOn(document, 'hasFocus').mockReturnValue(true);
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string, init?: RequestInit) => {
        const url = String(input);
        const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200 });
        if (url.includes('/api/auth/check')) return json({ authenticated: true });
        if (url.includes('/api/tree')) return json(treeOf(sessions(25)));
        if (url.includes('/api/workspaces')) return json({ workspaces: [] });
        if (url.includes('/api/preferences')) return json({ preferences: {}, profiles: [], projects: [] });
        if (url.includes('/api/focus') && init?.body) focused.push(JSON.parse(String(init.body)).tmux_session_id);
        return json({});
      }),
    );
    comp = mount(App, { target: host });
    await vi.waitFor(() => {
      flushSync();
      expect(FakeWebSocket.instances).toHaveLength(1);
    }, 5000);
    await flushAsync();
  });

  afterEach(() => {
    if (comp) unmount(comp);
    comp = null;
    host.remove();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('opens only the session it stops at', async () => {
    const start = Number(appStore.selectedTmuxSessionID.slice(1));
    const at = (steps: number) => `$${(start + steps) % 25}`;
    focused.length = 0;

    // A single press switches at once.
    press(false);
    await flushAsync();
    expect(connected()).toEqual([at(0), at(1)]);
    const visits = appStore.navHistory.length;

    // The selection follows the held key, but no terminal is opened on the way.
    for (let i = 2; i <= 20; i += 1) {
      press(true);
      expect(appStore.selectedTmuxSessionID).toBe(at(i));
    }
    await flushAsync();
    expect(connected()).toHaveLength(2);
    expect(host.querySelector('.terminal-outer')).toBeNull();

    await vi.waitFor(() => {
      flushSync();
      expect(connected()).toEqual([at(0), at(1), at(20)]);
    });
    expect(host.querySelector('.terminal-outer')).not.toBeNull();
    // Passing over a session neither marks it as read nor records a visit.
    expect(focused.filter((id) => id !== at(1))).toEqual([at(20)]);
    expect(appStore.navHistory).toHaveLength(visits + 1);
    expect(appStore.navHistory.at(-1)?.tmuxSessionId).toBe(at(20));
  });

  it('a selection made meanwhile wins', async () => {
    press(true);
    const other = appStore.tree.roots.find((n) => n.tmux_session_id === '$12')!;
    void appStore.selectNode(other);
    await flushAsync();
    expect(connected().at(-1)).toBe('$12');
    const before = FakeWebSocket.instances.length;
    await new Promise((resolve) => setTimeout(resolve, 200));
    await flushAsync();
    expect(appStore.selectedTmuxSessionID).toBe('$12');
    expect(FakeWebSocket.instances).toHaveLength(before);
  });
});
