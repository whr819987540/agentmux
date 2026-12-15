import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { appStore } from '../stores/app.svelte';
import type { TreeNode } from '../types';
import TreeNodeItem from './TreeNodeItem.svelte';

function makeNode(overrides: Partial<TreeNode> = {}): TreeNode {
  return {
    node_key: 'tmux:$41:4100',
    kind: 'live',
    agent_type: 'claude',
    profile_id: 'claude',
    profile_color: '#c96442',
    title: 'late child',
    project: 'agentmux',
    project_color: '#1565C0',
    cwd: '/tmp/work',
    tmux_session_id: '$41',
    tmux_session_name: 'autodl-tmp-41',
    tmux_created_at: 4100,
    state: 'idle',
    unread_done: false,
    children: [],
    ...overrides,
  };
}

async function flushPromises(): Promise<void> {
  for (let i = 0; i < 3; i++) {
    await new Promise((resolve) => setTimeout(resolve, 0));
  }
  flushSync();
}

describe('立即同步父子关系 (tree row menu)', () => {
  let target: HTMLDivElement;
  let instance: Record<string, unknown> | null = null;

  function mountRow(node: TreeNode): void {
    appStore.tree = { roots: [node], collapsed: [], unread_count: 0, projects: ['agentmux'], synced_at: '' };
    instance = mount(TreeNodeItem, {
      target,
      props: {
        node,
        openMenuKey: node.node_key,
        onToggleMenu: () => {},
        onRequestKill: () => {},
      },
    });
    flushSync();
  }

  function stubFetch(syncBody: Record<string, unknown>) {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, _init?: RequestInit) => {
      const url = String(input);
      if (url.includes('/sync-continuation')) {
        return new Response(JSON.stringify(syncBody), { status: 200 });
      }
      return new Response(JSON.stringify(appStore.tree), { status: 200 });
    });
    vi.stubGlobal('fetch', fetchMock);
    return fetchMock;
  }

  beforeEach(() => {
    target = document.createElement('div');
    document.body.appendChild(target);
    appStore.setAuthState({ checking: false, authenticated: true });
    appStore.workspaces = [];
    appStore.activeWorkspaceId = '';
    appStore.toastMessage = '';
    appStore.actionError = '';
  });

  afterEach(() => {
    if (instance) unmount(instance);
    instance = null;
    appStore.disconnectSSE();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    target.remove();
  });

  it('is offered only for a row whose relation is unsynced', () => {
    mountRow(makeNode());
    expect(target.querySelector('[data-testid="sync-continuation-item"]')).toBeNull();
  });

  it('pushes a failed relation now and reports it synced', async () => {
    const fetchMock = stubFetch({ status: 'synced' });
    mountRow(makeNode({ pending_sync: true, pending_status: 'failed' }));
    expect(target.querySelector('.pending-badge.failed')?.getAttribute('title')).toContain('立即同步父子关系');

    const item = target.querySelector<HTMLButtonElement>('[data-testid="sync-continuation-item"]');
    expect(item?.textContent).toContain('立即同步父子关系');
    item!.click();
    await flushPromises();

    const syncCall = fetchMock.mock.calls.find(([u]) => String(u).includes('/sync-continuation'));
    expect(syncCall).toBeDefined();
    expect(String(syncCall![0])).toContain(`/api/sessions/${encodeURIComponent('$41')}/sync-continuation`);
    const init = syncCall![1] as RequestInit;
    expect(init.method).toBe('POST');
    expect(JSON.parse(String(init.body))).toEqual({ tmux_created_at: 4100 });
    expect(appStore.toastMessage).toBe('父子关系已同步到 AgentsView');
  });

  it('says when AgentsView has not ingested the session yet', async () => {
    stubFetch({ status: 'pending' });
    mountRow(makeNode({ pending_sync: true, pending_status: 'failed' }));
    target.querySelector<HTMLButtonElement>('[data-testid="sync-continuation-item"]')!.click();
    await flushPromises();
    expect(appStore.toastMessage).toContain('尚未收录');
  });

  it('shows the error when AgentsView rejects the relation', async () => {
    stubFetch({ status: 'failed', error: 'agentsview HTTP 400: cycle' });
    mountRow(makeNode({ pending_sync: true, pending_status: 'failed' }));
    target.querySelector<HTMLButtonElement>('[data-testid="sync-continuation-item"]')!.click();
    await flushPromises();
    expect(appStore.toastMessage).toBe('同步父子关系失败: agentsview HTTP 400: cycle');
  });
});
