import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  DEFAULT_PREFERENCES,
  appStore,
  applySnapshotStatesToTree,
  applyStateChangedToTree,
} from '../stores/app.svelte';
import { installMemoryStorage } from '../testing/memoryStorage';
import type { TreeNode, TreeResponse } from '../types';
import { DEFAULT_SHORTCUTS } from '../utils/shortcuts';
import QuickSwitchModal from './QuickSwitchModal.svelte';
import TopStatusBar from './TopStatusBar.svelte';
import TreeNodeItem from './TreeNodeItem.svelte';
import TreeSidebar from './TreeSidebar.svelte';

function makeNode(overrides: Partial<TreeNode> = {}): TreeNode {
  return {
    node_key: 'tmux:$1:100',
    kind: 'live',
    agent_type: 'agy',
    profile_id: 'agy',
    profile_color: '#1565C0',
    title: 'session',
    project: 'agentmux',
    project_color: '#1565C0',
    cwd: '/tmp/work',
    tmux_session_id: '$1',
    tmux_session_name: 'agentmux-1',
    state: 'idle',
    unread_done: false,
    highlighted: false,
    children: [],
    ...overrides,
  };
}

function makeTree(roots: TreeNode[]): TreeResponse {
  return {
    roots,
    collapsed: [],
    unread_count: 0,
    projects: ['agentmux'],
    synced_at: '',
  };
}

async function flushPromises(): Promise<void> {
  await new Promise((resolve) => setTimeout(resolve, 0));
  flushSync();
}

describe('Manual session highlight UI integration', () => {
  let target: HTMLDivElement;
  const mountedComponents: Array<Record<string, unknown>> = [];

  function mountComponent<P extends Record<string, unknown>>(
    // eslint-disable-next-line @typescript-eslint/no-explicit-any
    Component: any,
    props?: P,
    container: HTMLElement = target,
  ): Record<string, unknown> {
    const instance = mount(Component, { target: container, props });
    mountedComponents.push(instance);
    flushSync();
    return instance;
  }

  beforeEach(() => {
    installMemoryStorage(vi.stubGlobal);
    target = document.createElement('div');
    document.body.appendChild(target);
    appStore.setAuthState({ checking: false, authenticated: true });
    appStore.workspaces = [];
    appStore.activeWorkspaceId = '';
    appStore.typeFilter = 'all';
    appStore.projectFilter = '';
    appStore.treeQuery = '';
    appStore.treeFoldedKeys = new Set();
    appStore.treeLoaded = true;
    appStore.treeLoadError = '';
    appStore.selectedNodeKey = '';
    appStore.selectedTmuxSessionID = '';
    appStore.preferences = {
      ...DEFAULT_PREFERENCES,
      shortcuts: { ...DEFAULT_SHORTCUTS },
    };
  });

  afterEach(() => {
    while (mountedComponents.length > 0) {
      const comp = mountedComponents.pop();
      if (comp) {
        unmount(comp);
      }
    }
    appStore.disconnectSSE();
    appStore.treeFoldedKeys = new Set();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    target.remove();
  });

  it('toggles manual highlight from TreeNodeItem hover button, lights up dot/row/tag without touching unread counts', async () => {
    const nodeA = makeNode({
      node_key: 'tmux:$1:100',
      tmux_session_id: '$1',
      title: 'Agent A',
      state: 'idle',
    });
    const nodeB = makeNode({
      node_key: 'tmux:$2:100',
      tmux_session_id: '$2',
      title: 'BG Monitor Shell',
      agent_type: 'shell',
      profile_id: '',
      state: 'shell',
    });

    appStore.tree = makeTree([nodeA, nodeB]);
    appStore.selectedNodeKey = nodeA.node_key;
    appStore.selectedTmuxSessionID = '$1';

    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            ok: true,
            changed: true,
            highlighted: true,
            state: 'shell',
            unread_count: 0,
          }),
          { status: 200 },
        ),
      )
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            ok: true,
            changed: true,
            highlighted: false,
            state: 'shell',
            unread_count: 0,
          }),
          { status: 200 },
        ),
      );
    vi.stubGlobal('fetch', fetchMock);

    const topWrap = document.createElement('div');
    const rowBWrap = document.createElement('div');
    target.append(topWrap, rowBWrap);

    mountComponent(TopStatusBar, { onRequestKill: () => {} }, topWrap);
    mountComponent(
      TreeNodeItem,
      {
        get node() {
          return appStore.tree.roots[1];
        },
        openMenuKey: '',
        onToggleMenu: () => {},
        onRequestKill: () => {},
      },
      rowBWrap,
    );

    const rowEl = () => rowBWrap.querySelector<HTMLElement>('.tree-row')!;
    const dotEl = () => rowBWrap.querySelector<HTMLElement>('.state-dot')!;
    expect(rowEl().classList.contains('highlighted')).toBe(false);
    expect(dotEl().classList.contains('highlighted')).toBe(false);
    expect(rowBWrap.querySelector('[data-testid="highlight-tag"]')).toBeNull();

    // Hover to reveal inline actions, then click manual highlight toggle.
    rowEl().dispatchEvent(new Event('pointerenter'));
    flushSync();
    const hlBtn = rowBWrap.querySelector<HTMLButtonElement>('.highlight-quick');
    expect(hlBtn).not.toBeNull();
    hlBtn!.click();
    await flushPromises();

    expect(fetchMock).toHaveBeenCalledWith(
      './api/sessions/%242/highlight',
      expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({ highlighted: true, node_key: 'tmux:$2:100' }),
      }),
    );
    expect(rowEl().classList.contains('highlighted')).toBe(true);
    expect(dotEl().classList.contains('highlighted')).toBe(true);
    expect(rowBWrap.querySelector('[data-testid="highlight-tag"]')?.textContent?.trim()).toBe('高亮');
    expect(rowEl().getAttribute('aria-label')).toContain('运行中（手动高亮）');
    expect(
      topWrap.querySelector('[data-testid="attention-unread"] .unread-count')?.textContent?.trim(),
    ).toBe('0');
    expect(
      topWrap.querySelector('[data-testid="attention-waiting"] .unread-count')?.textContent?.trim(),
    ).toBe('0');

    // Click again to turn off highlight.
    rowBWrap.querySelector<HTMLButtonElement>('.highlight-quick')!.click();
    await flushPromises();

    expect(rowEl().classList.contains('highlighted')).toBe(false);
    expect(dotEl().classList.contains('highlighted')).toBe(false);
    expect(rowBWrap.querySelector('[data-testid="highlight-tag"]')).toBeNull();
  });

  it('toggles manual highlight on the active terminal from TopStatusBar and context menu', async () => {
    const nodeA = makeNode({
      node_key: 'tmux:$10:100',
      tmux_session_id: '$10',
      title: 'Long Build Shell',
      agent_type: 'shell',
      state: 'shell',
    });
    appStore.tree = makeTree([nodeA]);
    appStore.selectedNodeKey = nodeA.node_key;
    appStore.selectedTmuxSessionID = '$10';

    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({ ok: true, changed: true, highlighted: true, state: 'shell', unread_count: 0 }),
          { status: 200 },
        ),
      )
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({ ok: true, changed: true, highlighted: false, state: 'shell', unread_count: 0 }),
          { status: 200 },
        ),
      );
    vi.stubGlobal('fetch', fetchMock);

    const topWrap = document.createElement('div');
    const rowWrap = document.createElement('div');
    target.append(topWrap, rowWrap);

    mountComponent(TopStatusBar, { onRequestKill: () => {} }, topWrap);
    mountComponent(
      TreeNodeItem,
      {
        get node() {
          return appStore.tree.roots[0];
        },
        openMenuKey: nodeA.node_key,
        onToggleMenu: () => {},
        onRequestKill: () => {},
      },
      rowWrap,
    );

    const topBtn = () => topWrap.querySelector<HTMLButtonElement>('[data-testid="topbar-highlight"]')!;
    const menuBtn = () =>
      rowWrap.querySelector<HTMLButtonElement>('[data-testid="toggle-highlight-item"]')!;

    expect(topBtn().textContent).toContain('高亮');
    expect(topBtn().classList.contains('active')).toBe(false);
    expect(menuBtn().textContent).toContain('手动高亮（运行中）');

    // Toggle ON from TopStatusBar.
    topBtn().click();
    await flushPromises();

    expect(topBtn().textContent).toContain('已高亮');
    expect(topBtn().classList.contains('active')).toBe(true);
    expect(menuBtn().textContent).toContain('取消高亮');

    // Toggle OFF from context menu.
    menuBtn().click();
    await flushPromises();

    expect(topBtn().textContent).toContain('高亮');
    expect(topBtn().classList.contains('active')).toBe(false);
    expect(menuBtn().textContent).toContain('手动高亮（运行中）');
  });

  it('shows folded subtree highlight count, sidebar jump button, and QuickSwitch highlight tag', async () => {
    const child = makeNode({
      node_key: 'tmux:$2:100',
      tmux_session_id: '$2',
      title: 'Background Job',
      agent_type: 'shell',
      state: 'shell',
      highlighted: true,
    });
    const parent = makeNode({
      node_key: 'tmux:$1:100',
      tmux_session_id: '$1',
      title: 'Parent Session',
      state: 'idle',
      children: [child],
    });
    appStore.tree = makeTree([parent]);
    appStore.selectedNodeKey = parent.node_key;
    appStore.selectedTmuxSessionID = '$1';
    appStore.treeFoldedKeys = new Set([parent.node_key]);

    const sidebarWrap = document.createElement('div');
    const qsWrap = document.createElement('div');
    target.append(sidebarWrap, qsWrap);

    vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({ unread_count: 0 }), { status: 200 })));

    mountComponent(
      TreeSidebar,
      {
        width: 304,
        onToggleCollapse: () => {},
        onResizeWidth: () => {},
        onRequestKill: () => {},
      },
      sidebarWrap,
    );

    // Folded parent displays cyan highlight count badge.
    const foldBadge = sidebarWrap.querySelector<HTMLElement>('[data-testid="fold-attention"]');
    expect(foldBadge).not.toBeNull();
    expect(foldBadge!.querySelector('[data-testid="fold-highlighted"]')?.textContent?.trim()).toBe('1');
    expect(foldBadge!.title).toBe('折叠的子会话中：1 个手动高亮');

    // Sidebar header displays clickable "1 高亮" jump button that unfolds and selects the child.
    const jumpBtn = sidebarWrap.querySelector<HTMLButtonElement>('[data-testid="sidebar-highlight-jump"]');
    expect(jumpBtn).not.toBeNull();
    expect(jumpBtn!.textContent?.trim()).toBe('1 高亮');
    jumpBtn!.click();
    await flushPromises();
    expect(appStore.selectedTmuxSessionID).toBe('$2');
    expect(appStore.treeFoldedKeys.has(parent.node_key)).toBe(false);

    // QuickSwitch ranks the highlighted session first and renders lit dot + 高亮 tag.
    mountComponent(QuickSwitchModal, {}, qsWrap);
    const items = Array.from(qsWrap.querySelectorAll<HTMLElement>('[role="option"]'));
    expect(items[0].querySelector('.qs-title')?.textContent?.trim()).toBe('Background Job');
    expect(items[0].querySelector('.qs-dot')?.classList.contains('highlighted')).toBe(true);
    expect(items[0].querySelector('.qs-tag.highlighted')?.textContent?.trim()).toBe('高亮');
  });

  it('applies SSE state_changed and states-only snapshot updates for highlighted', () => {
    const initial = makeTree([
      makeNode({ node_key: 'tmux:$5:100', tmux_session_id: '$5', state: 'shell', highlighted: false }),
    ]);

    const afterEvt = applyStateChangedToTree(initial, {
      node_key: 'tmux:$5:100',
      tmux_session_id: '$5',
      state: 'shell',
      unread_done: false,
      highlighted: true,
      unread_count: 0,
      should_notify: false,
      timestamp: '2026-12-15T10:00:00Z',
    });
    expect(afterEvt.matched).toBe(true);
    expect(afterEvt.tree.roots[0].highlighted).toBe(true);

    const afterSnap = applySnapshotStatesToTree(
      afterEvt.tree,
      {
        'tmux:$5:100': {
          node_key: 'tmux:$5:100',
          tmux_session_id: '$5',
          state: 'shell',
          unread_done: false,
          highlighted: false,
        },
      },
      0,
    );
    expect(afterSnap.roots[0].highlighted).toBe(false);
  });
});
