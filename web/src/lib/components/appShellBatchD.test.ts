import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { SHORTCUT_DEFAULTS_NOTICE_KEY, appStore } from '../stores/app.svelte';
import { FakeResizeObserver, FakeWebSocket } from '../testing/terminalPaneHarness';
import { installMemoryStorage } from '../testing/memoryStorage';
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

async function flushAsync(rounds = 8): Promise<void> {
  for (let i = 0; i < rounds; i += 1) {
    await new Promise((resolve) => setTimeout(resolve, 0));
    flushSync();
  }
}

describe('Round 3 Batch D: App shell attention (R3-L-10)', () => {
  let host: HTMLDivElement;
  let comp: Record<string, unknown> | null = null;
  let serverTree: TreeResponse;
  const requestPermission = vi.fn(async () => 'granted' as NotificationPermission);

  beforeEach(() => {
    installMemoryStorage(vi.stubGlobal);
    FakeWebSocket.instances = [];
    host = document.createElement('div');
    document.body.appendChild(host);
    vi.stubGlobal('WebSocket', FakeWebSocket);
    vi.stubGlobal('ResizeObserver', FakeResizeObserver);
    vi.stubGlobal('Notification', { permission: 'default', requestPermission });
    serverTree = {
      roots: [
        liveNode({}),
        liveNode({ node_key: 'av:agy:Y', title: 'Y', tmux_session_id: '$2', state: 'waiting_input' }),
        liveNode({ node_key: 'av:agy:Z', title: 'Z', tmux_session_id: '$3', state: 'done' }),
      ],
      collapsed: [],
      unread_count: 2,
      projects: ['agentmux'],
      synced_at: 'now',
    };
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
    appStore.syncBrowserNotificationPermission();
  });

  afterEach(() => {
    if (comp) unmount(comp);
    comp = null;
    host.remove();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    appStore.notificationPromptDismissed = false;
  });

  it('puts the counts in the tab title and icon, and offers browser notifications once something waits', async () => {
    comp = mount(App, { target: host });
    await flushAsync(12);
    await vi.waitFor(() => {
      flushSync();
      expect(document.title).toBe('(1 等待 · 1 未读) AgentMux — 会话驾驶舱');
    });
    const icon = document.querySelector<HTMLLinkElement>('link[rel="icon"]');
    expect(decodeURIComponent(icon?.href ?? '')).toContain('#f59e0b');

    const banner = host.querySelector('[data-testid="notification-prompt"]');
    expect(banner).not.toBeNull();
    banner!.querySelector<HTMLButtonElement>('.update-strip-btn.primary')!.click();
    await flushAsync();
    expect(requestPermission).toHaveBeenCalledTimes(1);
    expect(host.querySelector('[data-testid="notification-prompt"]')).toBeNull();

    unmount(comp);
    comp = null;
    expect(document.title).toBe('AgentMux — 会话驾驶舱');
  });

  it('R3-M-06: announces the new shortcut defaults once, and the strip opens the cheat sheet', async () => {
    comp = mount(App, { target: host });
    await vi.waitFor(async () => {
      await flushAsync(2);
      expect(host.querySelector('[data-testid="shortcut-defaults-notice"]')).not.toBeNull();
    });
    const notice = host.querySelector('[data-testid="shortcut-defaults-notice"]')!;
    expect(notice.textContent).toContain('Ctrl+Shift+B');
    notice.querySelector<HTMLButtonElement>('.update-strip-btn.primary')!.click();
    await vi.waitFor(async () => {
      await flushAsync(2);
      expect(host.querySelector('[data-testid="shortcuts-modal"]')).not.toBeNull();
    });
    expect(host.querySelector('[data-testid="shortcut-defaults-notice"]')).toBeNull();
    expect(localStorage.getItem(SHORTCUT_DEFAULTS_NOTICE_KEY)).toBe('1');
    expect(appStore.hasBlockingModalOpen).toBe(true);
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
    await flushAsync(2);
    expect(host.querySelector('[data-testid="shortcuts-modal"]')).toBeNull();
    expect(appStore.shortcutsHelpOpen).toBe(false);
  });

  it('R3-M-11: a toast with an undo action renders a button that runs it once', async () => {
    comp = mount(App, { target: host });
    await flushAsync(12);
    const run = vi.fn();
    appStore.showToast('已收起 X', 6000, { label: '撤销', run });
    flushSync();
    const button = host.querySelector<HTMLButtonElement>('[data-testid="toast-action"]');
    expect(button?.textContent?.trim()).toBe('撤销');
    button!.click();
    flushSync();
    expect(run).toHaveBeenCalledTimes(1);
    expect(host.querySelector('[data-testid="toast-action"]')).toBeNull();
  });
});
