import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { appStore } from '../stores/app.svelte';
import { FakeResizeObserver, FakeWebSocket } from '../testing/terminalPaneHarness';
import { installMemoryStorage } from '../testing/memoryStorage';
import type { TreeNode, TreeResponse } from '../types';
import { MOUSE_BUTTON_BACK, MOUSE_BUTTON_FORWARD } from '../utils/mouseNavigation';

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
    node_key: 'av:agy:A',
    kind: 'live',
    agent_type: 'agy',
    profile_id: 'agy',
    profile_color: '#1565C0',
    title: 'Session A',
    project: 'agentmux',
    project_color: '#1565C0',
    cwd: '/tmp/work',
    state: 'idle',
    unread_done: false,
    tmux_session_id: '$1',
    tmux_created_at: 100,
    children: [],
    ...overrides,
  };
}

async function flushAsync(rounds = 8): Promise<void> {
  for (let i = 0; i < rounds; i += 1) {
    await new Promise((resolve) => setTimeout(resolve, 0));
    flushSync();
  }
}

function clickMouseSideButton(
  target: EventTarget,
  button: typeof MOUSE_BUTTON_BACK | typeof MOUSE_BUTTON_FORWARD,
): { down: MouseEvent; up: MouseEvent; aux: MouseEvent } {
  const down = new MouseEvent('mousedown', { button, bubbles: true, cancelable: true });
  const up = new MouseEvent('mouseup', { button, bubbles: true, cancelable: true });
  const aux = new MouseEvent('auxclick', { button, bubbles: true, cancelable: true });
  target.dispatchEvent(down);
  target.dispatchEvent(up);
  target.dispatchEvent(aux);
  return { down, up, aux };
}

describe('Mouse back/forward navigation across sessions', () => {
  let host: HTMLDivElement;
  let comp: Record<string, unknown> | null = null;
  let nodeA: TreeNode;
  let nodeB: TreeNode;
  let nodeC: TreeNode;
  let serverTree: TreeResponse;

  beforeEach(() => {
    installMemoryStorage(vi.stubGlobal);
    FakeWebSocket.instances = [];
    host = document.createElement('div');
    document.body.appendChild(host);
    vi.stubGlobal('WebSocket', FakeWebSocket);
    vi.stubGlobal('ResizeObserver', FakeResizeObserver);

    nodeA = liveNode({ node_key: 'av:agy:A', title: 'Session A', tmux_session_id: '$1' });
    nodeB = liveNode({ node_key: 'av:agy:B', title: 'Session B', tmux_session_id: '$2' });
    nodeC = liveNode({ node_key: 'av:agy:C', title: 'Session C', tmux_session_id: '$3' });
    serverTree = {
      roots: [nodeA, nodeB, nodeC],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: 'now',
    };
    appStore.navHistory = [];
    appStore.navHistoryIndex = -1;
    appStore.selectedNodeKey = '';
    appStore.selectedTmuxSessionID = '';
    appStore.selectedTmuxCreatedAt = 0;
    appStore.shortcutsHelpOpen = false;
    appStore.settingsModalOpen = false;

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
          return json({
            current_version: 'v0.9.3',
            update_available: false,
            state: 'up_to_date',
            can_self_update: false,
          });
        }
        return json({});
      }),
    );
  });

  afterEach(() => {
    if (comp) unmount(comp);
    comp = null;
    host.remove();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    appStore.shortcutsHelpOpen = false;
    appStore.settingsModalOpen = false;
  });

  it('switches previous/next sessions with mouse back/forward even over a terminal pane that swallows mouse events', async () => {
    comp = mount(App, { target: host });
    await flushAsync(12);

    await appStore.selectNode(nodeA);
    await appStore.selectNode(nodeB);
    await appStore.selectNode(nodeC);
    await flushAsync(4);
    expect(appStore.selectedTmuxSessionID).toBe('$3');

    // Simulate xterm.js with tmux mouse tracking: a bubble-phase handler on the terminal
    // container that tries to swallow mouse events before they reach window.
    const terminalContainer = host.querySelector<HTMLElement>('.terminal-container') ?? host;
    const swallowedByTerminal = vi.fn((e: Event) => {
      e.stopPropagation();
    });
    terminalContainer.addEventListener('mousedown', swallowedByTerminal);
    terminalContainer.addEventListener('mouseup', swallowedByTerminal);

    // Back: $3 -> $2
    const back1 = clickMouseSideButton(terminalContainer, MOUSE_BUTTON_BACK);
    await flushAsync(4);
    expect(back1.down.defaultPrevented).toBe(true);
    expect(back1.up.defaultPrevented).toBe(true);
    expect(back1.aux.defaultPrevented).toBe(true);
    expect(swallowedByTerminal).not.toHaveBeenCalled();
    expect(appStore.selectedTmuxSessionID).toBe('$2');

    // Back: $2 -> $1
    clickMouseSideButton(host, MOUSE_BUTTON_BACK);
    await flushAsync(4);
    expect(appStore.selectedTmuxSessionID).toBe('$1');

    // Forward: $1 -> $2
    const fwd1 = clickMouseSideButton(host, MOUSE_BUTTON_FORWARD);
    await flushAsync(4);
    expect(fwd1.down.defaultPrevented).toBe(true);
    expect(fwd1.up.defaultPrevented).toBe(true);
    expect(fwd1.aux.defaultPrevented).toBe(true);
    expect(appStore.selectedTmuxSessionID).toBe('$2');

    // BrowserBack / BrowserForward keys also work
    const keyFwd = new KeyboardEvent('keydown', {
      key: 'BrowserForward',
      code: 'BrowserForward',
      bubbles: true,
      cancelable: true,
    });
    window.dispatchEvent(keyFwd);
    await flushAsync(4);
    expect(keyFwd.defaultPrevented).toBe(true);
    expect(appStore.selectedTmuxSessionID).toBe('$3');

    const keyBack = new KeyboardEvent('keydown', {
      key: 'BrowserBack',
      code: 'BrowserBack',
      bubbles: true,
      cancelable: true,
    });
    window.dispatchEvent(keyBack);
    await flushAsync(4);
    expect(keyBack.defaultPrevented).toBe(true);
    expect(appStore.selectedTmuxSessionID).toBe('$2');

    // TopStatusBar tooltips advertise mouse side buttons
    const backBtn = host.querySelector<HTMLButtonElement>('button[aria-label="返回上一个终端"]');
    const fwdBtn = host.querySelector<HTMLButtonElement>('button[aria-label="前进到下一个终端"]');
    expect(backBtn?.title).toContain('鼠标后退键');
    expect(fwdBtn?.title).toContain('鼠标前进键');

    // Blocking modal open: still prevents browser navigation without switching behind the modal
    appStore.openShortcutsHelp();
    await vi.waitFor(async () => {
      await flushAsync(2);
      expect(host.querySelector('[data-testid="shortcuts-modal"]')).not.toBeNull();
    });
    expect(host.querySelector('[data-testid="shortcuts-modal"]')?.textContent).toContain(
      '鼠标后退 / 前进',
    );
    const blocked = clickMouseSideButton(host, MOUSE_BUTTON_BACK);
    await flushAsync(4);
    expect(blocked.up.defaultPrevented).toBe(true);
    expect(appStore.selectedTmuxSessionID).toBe('$2');

    // Unmount cleans up window listeners
    unmount(comp);
    comp = null;
    const afterUnmount = clickMouseSideButton(window, MOUSE_BUTTON_BACK);
    expect(afterUnmount.up.defaultPrevented).toBe(false);
  });
});
