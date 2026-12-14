import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { AppStore, DEFAULT_PREFERENCES, appStore } from '../stores/app.svelte';
import { installMatchMedia } from '../testing/matchMedia';
import { installMemoryStorage } from '../testing/memoryStorage';
import { FakeResizeObserver, FakeWebSocket, terminalRecords } from '../testing/terminalPaneHarness';
import type { TreeNode, TreeResponse } from '../types';
import { LONG_PRESS_MS } from '../utils/longPress';
import { DEFAULT_SHORTCUTS } from '../utils/shortcuts';
import { SIDEBAR_COLLAPSED_STORAGE_KEY, SIDEBAR_WIDTH_STORAGE_KEY } from '../utils/sidebarMemory';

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
import TerminalPane from './TerminalPane.svelte';
import TopStatusBar from './TopStatusBar.svelte';
import TreeSidebar from './TreeSidebar.svelte';

function makeNode(n: number, overrides: Partial<TreeNode> = {}, children: TreeNode[] = []): TreeNode {
  return {
    node_key: `tmux:$${n}:100`,
    kind: 'live',
    agent_type: 'claude',
    profile_id: 'claude',
    profile_color: '#888',
    title: `session-${n}`,
    project: 'agentmux',
    project_color: '#888',
    cwd: '/tmp/work',
    tmux_session_id: `$${n}`,
    tmux_session_name: `s${n}`,
    tmux_created_at: 100,
    state: 'idle',
    unread_done: false,
    av_session_id: `av-${n}`,
    children,
    ...overrides,
  };
}

function sampleTree(): TreeResponse {
  return {
    roots: [makeNode(1, {}, [makeNode(2, { state: 'waiting_input' })]), makeNode(3), makeNode(4)],
    collapsed: [],
    unread_count: 1,
    projects: ['agentmux'],
    synced_at: 'now',
  };
}

async function flushAsync(rounds = 8): Promise<void> {
  for (let i = 0; i < rounds; i += 1) {
    await new Promise((resolve) => setTimeout(resolve, 0));
    flushSync();
  }
}

/** jsdom has no PointerEvent: a MouseEvent of that type with the pointer fields. */
function pointer(type: string, pointerType = 'touch', x = 20, y = 20): MouseEvent {
  const ev = new MouseEvent(type, { bubbles: true, cancelable: true, clientX: x, clientY: y });
  Object.defineProperty(ev, 'pointerType', { value: pointerType });
  Object.defineProperty(ev, 'pointerId', { value: 1 });
  Object.defineProperty(ev, 'isPrimary', { value: true });
  return ev;
}

function resetLayout(): void {
  appStore.narrowLayout = false;
  appStore.touchInput = false;
  appStore.sidebarDrawerOpen = false;
  appStore.sidebarCollapsed = false;
  appStore.sidebarWidth = 320;
}

describe('Round 3 Batch G (R3-M-12): sidebar state in the store', () => {
  beforeEach(() => {
    installMemoryStorage(vi.stubGlobal);
  });
  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('a new page starts with the remembered sidebar width and fold', () => {
    localStorage.setItem(SIDEBAR_WIDTH_STORAGE_KEY, '410');
    localStorage.setItem(SIDEBAR_COLLAPSED_STORAGE_KEY, '1');
    const store = new AppStore();
    expect(store.sidebarWidth).toBe(410);
    expect(store.sidebarCollapsed).toBe(true);
    expect(store.sidebarShown).toBe(false);

    store.setSidebarCollapsed(false);
    expect(localStorage.getItem(SIDEBAR_COLLAPSED_STORAGE_KEY)).toBeNull();
    store.toggleSidebar();
    expect(localStorage.getItem(SIDEBAR_COLLAPSED_STORAGE_KEY)).toBe('1');

    // Dragging updates the width; the drag's end stores it.
    store.setSidebarWidth(455);
    expect(localStorage.getItem(SIDEBAR_WIDTH_STORAGE_KEY)).toBe('410');
    store.setSidebarWidth(455, true);
    expect(localStorage.getItem(SIDEBAR_WIDTH_STORAGE_KEY)).toBe('455');
    expect(new AppStore().sidebarWidth).toBe(455);
  });

  it('in the narrow layout the same calls open / close the drawer and leave the desktop fold alone', async () => {
    const store = new AppStore();
    store.setLayoutMedia({ narrow: true, touch: true });
    expect(store.sidebarShown).toBe(false);
    store.toggleSidebar();
    expect(store.sidebarDrawerOpen).toBe(true);
    expect(store.sidebarShown).toBe(true);
    expect(store.sidebarCollapsed).toBe(false);
    expect(localStorage.getItem(SIDEBAR_COLLAPSED_STORAGE_KEY)).toBeNull();

    // The page's own pick (initial load) leaves the drawer open; a user's choice closes it.
    const node = makeNode(7);
    await store.selectNode(node, { passive: true });
    expect(store.sidebarDrawerOpen).toBe(true);
    await store.selectNode(node);
    expect(store.sidebarDrawerOpen).toBe(false);

    // Widening the window drops the drawer; the docked sidebar shows as remembered.
    store.setSidebarCollapsed(false);
    store.setLayoutMedia({ narrow: false, touch: false });
    expect(store.sidebarDrawerOpen).toBe(false);
    expect(store.sidebarShown).toBe(true);
    expect(store.touchInput).toBe(false);
  });
});

describe('Round 3 Batch G (R3-M-12): phone layout in the App shell', () => {
  let host: HTMLDivElement;
  let comp: Record<string, unknown> | null = null;
  let media: ReturnType<typeof installMatchMedia>;

  beforeEach(() => {
    installMemoryStorage(vi.stubGlobal);
    media = installMatchMedia(vi.stubGlobal, { narrow: true, touch: true });
    FakeWebSocket.instances = [];
    terminalRecords.length = 0;
    host = document.createElement('div');
    document.body.appendChild(host);
    vi.stubGlobal('WebSocket', FakeWebSocket);
    vi.stubGlobal('ResizeObserver', FakeResizeObserver);
    const serverTree = sampleTree();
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
    resetLayout();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  async function mountApp(): Promise<void> {
    comp = mount(App, { target: host });
    await flushAsync(12);
    await vi.waitFor(() => {
      flushSync();
      expect(host.querySelector('[data-testid="terminal-keybar"]')).not.toBeNull();
    });
  }

  const drawer = () => host.querySelector('[data-testid="sidebar-drawer"]');
  const openDrawer = () => {
    host.querySelector<HTMLButtonElement>('[data-testid="sidebar-expand"]')!.click();
    flushSync();
  };

  it('the session list is a drawer over the terminal; choosing a session, Esc or the backdrop close it', async () => {
    await mountApp();
    // Nothing docked beside the terminal; the list button sits in the top bar.
    expect(host.querySelector('.cockpit-shell > .scope-rail')).toBeNull();
    expect(host.querySelector('.sidebar')).toBeNull();
    const expand = host.querySelector<HTMLButtonElement>('[data-testid="sidebar-expand"]');
    expect(expand?.getAttribute('aria-label')).toBe('打开会话列表');
    expect(drawer()).toBeNull();

    openDrawer();
    expect(drawer()?.querySelector('.scope-rail')).not.toBeNull();
    expect(drawer()?.querySelector('.sidebar.overlay')).not.toBeNull();
    expect(drawer()?.querySelector('.resize-handle')).toBeNull();
    expect(drawer()?.querySelector('[role="dialog"]')?.contains(document.activeElement)).toBe(true);
    expect(drawer()?.querySelector('[data-testid="sidebar-toggle"]')?.getAttribute('aria-label')).toBe('关闭会话列表');

    // Choosing a session closes the drawer and opens it.
    const row = Array.from(host.querySelectorAll<HTMLElement>('[role="treeitem"]')).find((r) =>
      r.textContent?.includes('session-3'),
    )!;
    row.click();
    await flushAsync();
    expect(drawer()).toBeNull();
    expect(appStore.selectedTmuxSessionID).toBe('$3');

    openDrawer();
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
    flushSync();
    expect(drawer()).toBeNull();

    openDrawer();
    host.querySelector<HTMLElement>('[data-testid="sidebar-drawer-backdrop"]')!.click();
    flushSync();
    expect(drawer()).toBeNull();
    expect(appStore.sidebarCollapsed).toBe(false); // the desktop fold was not touched
  });

  it('turning the tablet / widening the window docks the sidebar again', async () => {
    await mountApp();
    openDrawer();
    media.set({ narrow: false, touch: false });
    flushSync();
    expect(drawer()).toBeNull();
    expect(host.querySelector('.cockpit-shell > .scope-rail')).not.toBeNull();
    expect(host.querySelector('.cockpit-shell > .sidebar')).not.toBeNull();
    expect(host.querySelector('.resize-handle')).not.toBeNull();
    expect(host.querySelector('[data-testid="terminal-keybar"]')).toBeNull();
  });
});

describe('Round 3 Batch G (R3-M-12): tree rows on a touch screen', () => {
  let host: HTMLDivElement;
  const mounted: Array<Record<string, unknown>> = [];

  function renderSidebar(): void {
    mounted.push(
      mount(TreeSidebar, {
        target: host,
        props: { width: 320, onToggleCollapse: () => {}, onResizeWidth: () => {}, onRequestKill: () => {} },
      }) as Record<string, unknown>,
    );
    flushSync();
  }

  const rows = () => Array.from(host.querySelectorAll<HTMLElement>('[role="treeitem"]'));
  const row = (title: string) => rows().find((r) => r.querySelector('.node-title')?.textContent?.trim() === title)!;
  const menu = () => host.querySelector<HTMLElement>('[data-testid="node-menu"]');

  beforeEach(() => {
    installMemoryStorage(vi.stubGlobal);
    host = document.createElement('div');
    document.body.appendChild(host);
    appStore.preferences = { ...DEFAULT_PREFERENCES, shortcuts: { ...DEFAULT_SHORTCUTS } };
    appStore.tree = sampleTree();
    appStore.treeLoaded = true;
    appStore.treeFoldedKeys = new Set();
    appStore.treeQuery = '';
    appStore.selectedTmuxSessionID = '$4';
    appStore.selectedNodeKey = 'tmux:$4:100';
  });

  afterEach(() => {
    while (mounted.length) unmount(mounted.pop()!);
    host.remove();
    resetLayout();
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('every row offers its ⋯ menu, and rows are not HTML5-draggable', () => {
    const select = vi.spyOn(appStore, 'selectNode').mockResolvedValue();
    appStore.touchInput = true;
    renderSidebar();
    expect(rows()).toHaveLength(4);
    for (const r of rows()) {
      expect(r.getAttribute('draggable')).toBe('false');
      const buttons = r.querySelectorAll('[data-testid="row-actions"] button');
      expect(buttons).toHaveLength(1);
      expect(buttons[0].getAttribute('aria-haspopup')).toBe('menu');
    }
    row('session-3').querySelector<HTMLButtonElement>('[aria-haspopup="menu"]')!.click();
    flushSync();
    expect(menu()?.getAttribute('aria-label')).toBe('session-3 的操作');
    expect(select).not.toHaveBeenCalled();
  });

  it('a long press opens the row menu without selecting the row', () => {
    vi.useFakeTimers();
    const select = vi.spyOn(appStore, 'selectNode').mockResolvedValue();
    appStore.touchInput = true;
    renderSidebar();
    const target = row('session-2').querySelector<HTMLElement>('.node-title')!;
    target.dispatchEvent(pointer('pointerdown', 'touch', 60, 70));
    vi.advanceTimersByTime(LONG_PRESS_MS);
    flushSync();
    expect(menu()?.getAttribute('aria-label')).toBe('session-2 的操作');
    target.dispatchEvent(pointer('pointerup', 'touch', 60, 70));
    target.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }));
    flushSync();
    expect(select).not.toHaveBeenCalled();
    // The window's outside-click handler did not close it again.
    expect(menu()).not.toBeNull();

    // A short tap still selects.
    const other = row('session-4').querySelector<HTMLElement>('.node-title')!;
    other.dispatchEvent(pointer('pointerdown'));
    other.dispatchEvent(pointer('pointerup'));
    other.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }));
    expect(select).toHaveBeenCalledWith(expect.objectContaining({ tmux_session_id: '$4' }));
  });

  it('with a mouse nothing changes: draggable rows, actions only on hover, a held button is no long press', () => {
    vi.useFakeTimers();
    renderSidebar();
    expect(rows().every((r) => r.getAttribute('draggable') === 'true')).toBe(true);
    expect(host.querySelectorAll('[data-testid="row-actions"]')).toHaveLength(0);
    const r = row('session-3');
    r.dispatchEvent(pointer('pointerdown', 'mouse'));
    vi.advanceTimersByTime(LONG_PRESS_MS * 2);
    flushSync();
    expect(menu()).toBeNull();
    r.dispatchEvent(new MouseEvent('pointerenter'));
    flushSync();
    expect(r.querySelectorAll('[data-testid="row-actions"] button').length).toBeGreaterThan(1);
  });

  it('the overlay sidebar has no resize handle and its button closes it', () => {
    const onToggle = vi.fn();
    mounted.push(
      mount(TreeSidebar, {
        target: host,
        props: { width: 320, overlay: true, onToggleCollapse: onToggle, onResizeWidth: () => {}, onRequestKill: () => {} },
      }) as Record<string, unknown>,
    );
    flushSync();
    expect(host.querySelector('.resize-handle')).toBeNull();
    // At most the given width, and a strip of the page left to tap.
    const style = host.querySelector<HTMLElement>('.sidebar')?.getAttribute('style') ?? '';
    expect(style).toMatch(/width: min\(320px.*calc\(100vw - 96px\)\)/);
    host.querySelector<HTMLButtonElement>('[data-testid="sidebar-toggle"]')!.click();
    expect(onToggle).toHaveBeenCalledTimes(1);
  });

  it('a resize drag reports its end (the width is stored then)', () => {
    const onEnd = vi.fn();
    const onResize = vi.fn();
    mounted.push(
      mount(TreeSidebar, {
        target: host,
        props: { width: 320, onToggleCollapse: () => {}, onResizeWidth: onResize, onResizeEnd: onEnd, onRequestKill: () => {} },
      }) as Record<string, unknown>,
    );
    flushSync();
    host.querySelector('.resize-handle')!.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, cancelable: true }));
    window.dispatchEvent(new MouseEvent('mousemove', { clientX: 452 }));
    expect(onResize).toHaveBeenLastCalledWith(400);
    expect(onEnd).not.toHaveBeenCalled();
    window.dispatchEvent(new MouseEvent('mouseup'));
    expect(onEnd).toHaveBeenCalledTimes(1);
  });
});

describe('Round 3 Batch G (R3-M-12): the top bar folds into a ⋯ menu when narrow', () => {
  let host: HTMLDivElement;
  let instance: Record<string, unknown> | null = null;
  let observers: Array<{ cb: ResizeObserverCallback }> = [];
  const onRequestKill = vi.fn();

  class WidthObserver {
    constructor(public cb: ResizeObserverCallback) {
      observers.push(this);
    }
    observe(): void {}
    disconnect(): void {}
  }

  function setWidth(width: number): void {
    for (const o of observers) {
      o.cb(
        [{ borderBoxSize: [{ inlineSize: width, blockSize: 44 }], contentRect: { width: width - 28 } } as unknown as ResizeObserverEntry],
        {} as ResizeObserver,
      );
    }
    flushSync();
  }

  function render(width: number): void {
    instance = mount(TopStatusBar, { target: host, props: { onRequestKill } });
    flushSync();
    setWidth(width);
  }

  const bar = () => host.querySelector<HTMLElement>('.topbar')!;
  const more = () => host.querySelector<HTMLButtonElement>('[data-testid="topbar-more"]');
  const menu = () => host.querySelector<HTMLElement>('[data-testid="topbar-more-menu"]');
  const menuItem = (label: string) =>
    Array.from(menu()?.querySelectorAll<HTMLButtonElement>('[role="menuitem"]') ?? []).find((b) =>
      b.textContent?.includes(label),
    );
  const inlineTool = (label: string) =>
    Array.from(host.querySelectorAll<HTMLButtonElement>('.topbar-right .tool-btn')).find(
      (b) => b.textContent?.trim() === label,
    );

  beforeEach(() => {
    installMemoryStorage(vi.stubGlobal);
    observers = [];
    vi.stubGlobal('ResizeObserver', WidthObserver);
    host = document.createElement('div');
    document.body.appendChild(host);
    appStore.preferences = { ...DEFAULT_PREFERENCES, shortcuts: { ...DEFAULT_SHORTCUTS }, font_size: 14 };
    appStore.tree = {
      ...sampleTree(),
      roots: [makeNode(1, {}, [makeNode(2)])],
    };
    appStore.selectedTmuxSessionID = '$2';
    appStore.selectedNodeKey = 'tmux:$2:100';
    appStore.sseLost = false;
    onRequestKill.mockReset();
  });

  afterEach(() => {
    if (instance) unmount(instance);
    instance = null;
    host.remove();
    resetLayout();
    appStore.sseLost = false;
    appStore.preferences = { ...DEFAULT_PREFERENCES, shortcuts: { ...DEFAULT_SHORTCUTS } };
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('at desktop width (908 px of bar) everything stays inline, as before', () => {
    render(908);
    expect(bar().dataset.compact).toBe('0');
    expect(more()).toBeNull();
    expect(inlineTool('收起')).toBeDefined();
    expect(inlineTool('销毁')).toBeDefined();
    expect(host.querySelector('.font-controls')).not.toBeNull();
    expect(host.querySelector('.nav-history-group')).not.toBeNull();
    expect(host.querySelector('.tmux-id-chip')).not.toBeNull();
  });

  it('below 900 px the tools move into the ⋯ menu, which runs them', () => {
    const collapse = vi.spyOn(appStore, 'collapseNode').mockResolvedValue(true);
    const markUnread = vi.spyOn(appStore, 'markUnreadNode').mockResolvedValue(true);
    const adjust = vi.spyOn(appStore, 'adjustFontSize');
    render(700);
    expect(bar().dataset.compact).toBe('1');
    expect(inlineTool('收起')).toBeUndefined();
    expect(host.querySelector('.font-controls')).toBeNull();
    expect(host.querySelector('.tmux-id-chip')).toBeNull();
    expect(host.querySelector('.nav-history-group')).not.toBeNull();
    expect(host.querySelector('[data-testid="attention-jump"]')).not.toBeNull();

    more()!.click();
    flushSync();
    expect(menu()).not.toBeNull();
    expect(menu()!.querySelector('.more-tmux-id')?.textContent?.trim()).toBe('$2');
    expect(menuItem('返回上一个终端')).toBeUndefined();

    // The font size steps keep the menu open.
    menuItem('A+')!.click();
    flushSync();
    expect(adjust).toHaveBeenCalledWith(1);
    expect(menu()).not.toBeNull();

    menuItem('设为未读')!.click();
    flushSync();
    expect(markUnread).toHaveBeenCalledWith(expect.objectContaining({ tmux_session_id: '$2' }));
    expect(menu()).toBeNull();

    more()!.click();
    flushSync();
    menuItem('收起')!.click();
    expect(collapse).toHaveBeenCalledTimes(1);

    more()!.click();
    flushSync();
    menuItem('销毁终端')!.click();
    flushSync();
    expect(onRequestKill).toHaveBeenCalledWith(expect.objectContaining({ tmux_session_id: '$2' }));

    // A click elsewhere closes it.
    more()!.click();
    flushSync();
    document.body.click();
    flushSync();
    expect(menu()).toBeNull();
  });

  it('a status pill raises the width the full bar needs', () => {
    render(950);
    expect(bar().dataset.compact).toBe('0');
    appStore.sseLost = true;
    flushSync();
    expect(bar().dataset.compact).toBe('1');
  });

  it('on a phone history moves into the menu and only the current crumb is shown', () => {
    const back = vi.spyOn(appStore, 'navigateBack').mockResolvedValue(true);
    vi.spyOn(appStore, 'canNavigateBack', 'get').mockReturnValue(true);
    render(390);
    expect(bar().dataset.compact).toBe('2');
    expect(host.querySelector('.nav-history-group')).toBeNull();
    const crumbs = Array.from(host.querySelectorAll('.crumb-btn')).map((b) => b.textContent?.trim());
    expect(crumbs).toEqual(['session-2']);
    more()!.click();
    flushSync();
    menuItem('返回上一个终端')!.click();
    expect(back).toHaveBeenCalledTimes(1);
  });

  it('in the narrow layout the list button opens the drawer', () => {
    appStore.narrowLayout = true;
    render(390);
    const btn = host.querySelector<HTMLButtonElement>('[data-testid="sidebar-expand"]')!;
    expect(btn.getAttribute('aria-label')).toBe('打开会话列表');
    btn.click();
    flushSync();
    expect(appStore.sidebarDrawerOpen).toBe(true);
    expect(appStore.sidebarCollapsed).toBe(false);
    expect(host.querySelector('[data-testid="sidebar-expand"]')).toBeNull();
  });
});

describe('Round 3 Batch G (R3-M-12): terminal key bar', () => {
  let host: HTMLDivElement;
  const mounted: Array<Record<string, unknown>> = [];

  beforeEach(() => {
    terminalRecords.length = 0;
    FakeWebSocket.instances = [];
    host = document.createElement('div');
    document.body.appendChild(host);
    vi.stubGlobal('WebSocket', FakeWebSocket);
    vi.stubGlobal('ResizeObserver', FakeResizeObserver);
    appStore.setAuthState({ checking: false, authenticated: true });
    appStore.selectedTmuxSessionID = '$1';
    appStore.selectedNodeKey = 'tmux:$1:100';
  });

  afterEach(() => {
    while (mounted.length) unmount(mounted.pop()!);
    host.remove();
    resetLayout();
    appStore.selectedTmuxSessionID = '';
    appStore.selectedNodeKey = '';
    appStore.wsStatus = 'disconnected';
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  function mountPane(): FakeWebSocket {
    mounted.push(mount(TerminalPane, { target: host, props: { tmuxSessionId: '$1' } }) as Record<string, unknown>);
    flushSync();
    const ws = FakeWebSocket.instances.at(-1)!;
    ws.emitOpen();
    flushSync();
    return ws;
  }

  const sentText = (ws: FakeWebSocket) =>
    ws.sent.filter((d): d is Uint8Array => typeof d !== 'string').map((d) => new TextDecoder().decode(d));

  it('is not there on a desktop, where the terminal still takes focus when opened', () => {
    mountPane();
    expect(host.querySelector('[data-testid="terminal-keybar"]')).toBeNull();
    expect(terminalRecords[0].terminal!.focusCalls).toBeGreaterThan(0);
  });

  it('on a touch screen sends Esc / Tab / ↑ / ↓ / Ctrl+C / Enter on the PTY path without moving focus', () => {
    appStore.touchInput = true;
    const ws = mountPane();
    const term = terminalRecords[0].terminal!;
    // No soft keyboard popping up on its own.
    expect(term.focusCalls).toBe(0);

    const bar = host.querySelector<HTMLElement>('[data-testid="terminal-keybar"]')!;
    expect(bar.getAttribute('role')).toBe('toolbar');
    const keys = Array.from(bar.querySelectorAll<HTMLButtonElement>('button'));
    expect(keys.map((k) => k.textContent?.trim())).toEqual(['Esc', 'Tab', '↑', '↓', '^C', '⏎']);
    for (const k of keys) {
      const down = new MouseEvent('mousedown', { bubbles: true, cancelable: true });
      k.dispatchEvent(down);
      expect(down.defaultPrevented).toBe(true);
      const pdown = pointer('pointerdown');
      k.dispatchEvent(pdown);
      expect(pdown.defaultPrevented).toBe(true);
      k.click();
    }
    expect(sentText(ws)).toEqual(['\x1b', '\t', '\x1b[A', '\x1b[B', '\x03', '\r']);
    expect(term.scrolledToBottom).toBe(6);
    expect(term.focusCalls).toBe(0);

    // Arrows follow the application cursor keys mode, like a real arrow key.
    term.modes.applicationCursorKeysMode = true;
    keys[2].click();
    keys[3].click();
    expect(sentText(ws).slice(-2)).toEqual(['\x1bOA', '\x1bOB']);
  });

  it('a narrow mouse window shows it too', () => {
    appStore.narrowLayout = true;
    mountPane();
    expect(host.querySelector('[data-testid="terminal-keybar"]')).not.toBeNull();
  });
});
