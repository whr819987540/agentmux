import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { DEFAULT_PREFERENCES, appStore } from '../stores/app.svelte';
import type { TreeNode } from '../types';
import { DEFAULT_SHORTCUTS } from '../utils/shortcuts';
import TopStatusBar from './TopStatusBar.svelte';
import TreeNodeItem from './TreeNodeItem.svelte';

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
    children: [],
    ...overrides,
  };
}

async function flushPromises(): Promise<void> {
  await new Promise((resolve) => setTimeout(resolve, 0));
  flushSync();
}

describe('Mark terminal unread UI integration (TopStatusBar + TreeNodeItem)', () => {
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
    target = document.createElement('div');
    document.body.appendChild(target);
    appStore.setAuthState({ checking: false, authenticated: true });
    appStore.workspaces = [];
    appStore.activeWorkspaceId = '';
    appStore.typeFilter = 'all';
    appStore.projectFilter = '';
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
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    target.remove();
  });

  it('marks an idle terminal unread from TreeNodeItem, increments the 未读 count (R3-M-09), and jumps to it on click', async () => {
    const nodeA = makeNode({
      node_key: 'tmux:$1:100',
      tmux_session_id: '$1',
      title: 'Term A',
      state: 'idle',
    });
    const nodeB = makeNode({
      node_key: 'tmux:$2:100',
      tmux_session_id: '$2',
      title: 'Term B',
      agent_type: 'shell',
      profile_id: '',
      state: 'shell',
    });

    appStore.tree = {
      roots: [nodeA, nodeB],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };
    appStore.selectedNodeKey = nodeA.node_key;
    appStore.selectedTmuxSessionID = '$1';

    const fetchMock = vi
      .fn()
      // POST /api/sessions/$2/mark-unread
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            ok: true,
            marked: true,
            state: 'done',
            unread_done: true,
            unread_count: 1,
          }),
          { status: 200 },
        ),
      )
      // POST /api/focus on jump to $2
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ unread_count: 0, state: 'shell' }), { status: 200 }),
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

    // R3-M-09: the top bar counts waiting and unread apart.
    const unreadCountEl = () =>
      topWrap.querySelector('[data-testid="attention-unread"] .unread-count')?.textContent?.trim();
    const waitingCountEl = () =>
      topWrap.querySelector('[data-testid="attention-waiting"] .unread-count')?.textContent?.trim();
    const jumpBtn = () => topWrap.querySelector<HTMLButtonElement>('.jump-btn');

    expect(unreadCountEl()).toBe('0');
    expect(jumpBtn()?.classList.contains('has-unread')).toBe(false);

    // Click quick "设为未读" button on Term B row (R3-L-22: rendered once the row is hovered)
    rowBWrap.querySelector('.tree-row')!.dispatchEvent(new Event('pointerenter'));
    flushSync();
    const markBtn = rowBWrap.querySelector<HTMLButtonElement>('.mark-unread-quick');
    expect(markBtn).not.toBeNull();
    markBtn!.click();
    await flushPromises();

    // Unread count is now 1 (waiting stays 0), the button turns green (not the approval
    // orange), Term B shows "未读" tag & clear button
    expect(unreadCountEl()).toBe('1');
    expect(waitingCountEl()).toBe('0');
    expect(jumpBtn()?.classList.contains('has-unread')).toBe(true);
    expect(jumpBtn()?.classList.contains('has-waiting')).toBe(false);
    expect(rowBWrap.querySelector('.unread-tag')?.textContent?.trim()).toBe('未读');
    expect(rowBWrap.querySelector('.clear-pending-quick')).not.toBeNull();
    expect(appStore.selectedTmuxSessionID).toBe('$1');

    // Click the attention button in TopStatusBar -> jumps to Term B and clears unread
    jumpBtn()!.click();
    await flushPromises();

    expect(appStore.selectedTmuxSessionID).toBe('$2');
    expect(appStore.selectedNodeKey).toBe('tmux:$2:100');
    expect(unreadCountEl()).toBe('0');
    expect(appStore.tree.roots[1].state).toBe('shell');
    expect(appStore.tree.roots[1].unread_done).toBe(false);
    expect(rowBWrap.querySelector('.unread-tag')).toBeNull();
  });

  it('toggles 设为未读 / 清除提醒 on the active terminal from TopStatusBar', async () => {
    const nodeA = makeNode({
      node_key: 'tmux:$10:100',
      tmux_session_id: '$10',
      title: 'Current Terminal',
      state: 'idle',
    });
    appStore.tree = {
      roots: [nodeA],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };
    appStore.selectedNodeKey = nodeA.node_key;
    appStore.selectedTmuxSessionID = '$10';

    const fetchMock = vi
      .fn()
      // POST /api/sessions/$10/mark-unread
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            ok: true,
            marked: true,
            state: 'done',
            unread_done: true,
            unread_count: 1,
          }),
          { status: 200 },
        ),
      )
      // POST /api/sessions/$10/clear-pending
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            ok: true,
            cleared: true,
            state: 'idle',
            unread_count: 0,
          }),
          { status: 200 },
        ),
      )
      // POST /api/focus (resumed after clearing manual unread on active terminal)
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ unread_count: 0, state: 'idle' }), { status: 200 }),
      );
    vi.stubGlobal('fetch', fetchMock);

    mountComponent(TopStatusBar, { onRequestKill: () => {} });

    const markBtn = target.querySelector<HTMLButtonElement>('.mark-unread-btn');
    expect(markBtn).not.toBeNull();
    expect(markBtn?.textContent).toContain('设为未读');

    markBtn!.click();
    await flushPromises();

    expect(
      target.querySelector('[data-testid="attention-unread"] .unread-count')?.textContent?.trim(),
    ).toBe('1');
    expect(target.querySelector('.mark-unread-btn')).toBeNull();
    const clearBtn = target.querySelector<HTMLButtonElement>('.clear-pending-btn');
    expect(clearBtn).not.toBeNull();
    expect(clearBtn?.textContent).toContain('清除提醒');

    clearBtn!.click();
    await flushPromises();

    expect(
      target.querySelector('[data-testid="attention-unread"] .unread-count')?.textContent?.trim(),
    ).toBe('0');
    expect(target.querySelector('.mark-unread-btn')).not.toBeNull();
  });
});
