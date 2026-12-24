import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { setUnauthorizedHandler } from '../api';
import type { TreeNode, TreeResponse } from '../types';
import { AppStore, TREE_UPDATED_REFRESH_DEBOUNCE_MS } from './app.svelte';

class FakeEventSource {
  static last: FakeEventSource;
  onopen: (() => void) | null = null;
  onerror: (() => void) | null = null;
  listeners = new Map<string, Array<(ev: MessageEvent) => void>>();
  constructor(public url: string) {
    FakeEventSource.last = this;
  }
  addEventListener(type: string, cb: (ev: MessageEvent) => void): void {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), cb]);
  }
  emit(type: string, data: unknown): void {
    for (const cb of this.listeners.get(type) ?? []) cb({ data: JSON.stringify(data) } as MessageEvent);
  }
  close(): void {}
}

function live(id: number, title: string, extra: Partial<TreeNode> = {}): TreeNode {
  return {
    node_key: `av:agy:${id}`,
    kind: 'live',
    agent_type: 'agy',
    profile_id: 'agy',
    profile_color: '',
    title,
    project: 'p',
    project_color: '',
    cwd: '/tmp',
    av_session_id: `agy:${id}`,
    tmux_session_id: `$${id}`,
    tmux_session_name: `p-${id}`,
    tmux_created_at: id,
    state: 'idle',
    unread_done: false,
    children: [],
    ...extra,
  };
}

function tree(roots: TreeNode[], collapsed: TreeNode[] = []): TreeResponse {
  return { roots, collapsed, unread_count: 0, projects: ['p'], synced_at: '' };
}

const renamed = (id: number, title: string, createdAt = id) => ({
  titles: [
    { node_key: `av:agy:${id}`, tmux_session_id: `$${id}`, tmux_created_at: createdAt, title },
  ],
  timestamp: '',
});

describe('R4F-25: titles_changed updates the shown tree without fetching it', () => {
  let served: TreeResponse;
  let gate: Promise<void> | null;
  let treeFetches: number;

  beforeEach(() => {
    vi.useFakeTimers();
    setUnauthorizedHandler(null);
    served = tree([]);
    gate = null;
    treeFetches = 0;
    vi.stubGlobal('EventSource', FakeEventSource);
    vi.stubGlobal('window', { location: { href: 'http://127.0.0.1:22180/' } });
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => {
        const url = String(input);
        let body: unknown = {};
        if (url.includes('/api/tree')) {
          treeFetches += 1;
          const answer = structuredClone(served);
          if (gate) await gate;
          body = answer;
        } else if (url.includes('/api/workspaces')) {
          body = { workspaces: [] };
        }
        return new Response(JSON.stringify(body), { status: 200 });
      }),
    );
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  function connected(t: TreeResponse): AppStore {
    const store = new AppStore();
    store.connectSSE();
    FakeEventSource.last.emit('snapshot', { tree: t, states: {}, unread_count: 0 });
    return store;
  }

  const settle = () => vi.advanceTimersByTimeAsync(TREE_UPDATED_REFRESH_DEBOUNCE_MS * 4);

  it('retitles every place that shows the session, and orders the sidebar anew', async () => {
    const store = connected(
      tree([live(1, 'alpha', { children: [live(4, 'child')] }), live(2, 'beta')], [live(3, 'hidden', { collapsed: true })]),
    );
    await store.selectNode(store.tree.roots[1]);
    await store.selectNode(store.tree.roots[0].children[0]);
    treeFetches = 0;

    FakeEventSource.last.emit('titles_changed', renamed(1, 'zeta'));
    FakeEventSource.last.emit('titles_changed', renamed(2, 'Beta 2'));
    FakeEventSource.last.emit('titles_changed', renamed(3, 'still hidden'));
    FakeEventSource.last.emit('titles_changed', renamed(4, 'child 2'));

    expect(store.tree.roots.map((n) => n.title)).toEqual(['Beta 2', 'zeta']);
    expect(store.tree.collapsed.map((n) => n.title)).toEqual(['still hidden']);
    expect(store.selectedNode?.title).toBe('child 2');
    expect(store.breadcrumbs.map((n) => n.title)).toEqual(['zeta', 'child 2']);
    expect(store.backHistoryTarget?.node.title).toBe('Beta 2');
    expect(store.navHistory.map((e) => e.title)).toEqual(expect.arrayContaining(['Beta 2', 'child 2']));
    await settle();
    expect(treeFetches).toBe(0);
    store.disconnectSSE();
  });

  it('an /api/tree response older than the event does not bring the old title back', async () => {
    const store = connected(tree([live(1, 'old'), live(2, 'b')]));
    let release!: () => void;
    gate = new Promise((r) => (release = r));
    served = tree([live(1, 'old'), live(2, 'b')]);
    const pending = store.refreshTree(false);

    FakeEventSource.last.emit('titles_changed', renamed(1, 'renamed'));
    FakeEventSource.last.emit('state_changed', {
      node_key: 'av:agy:1',
      tmux_session_id: '$1',
      state: 'working',
      unread_done: false,
      unread_count: 0,
      should_notify: false,
      timestamp: '',
    });
    release();
    await pending;
    expect(store.tree.roots.map((n) => n.title)).toEqual(['b', 'renamed']);
    expect(store.tree.roots[1].state).toBe('working');
    await settle();
    expect(treeFetches).toBe(1);

    // Only what arrived while a request was in flight is applied to its answer.
    gate = null;
    served = tree([live(2, 'b'), live(1, 'newer')]);
    await store.refreshTree(false);
    expect(store.tree.roots.map((n) => n.title)).toEqual(['b', 'newer']);
    store.disconnectSSE();
  });

  it('fetches the tree once when it does not have the session yet', async () => {
    const store = connected(tree([live(1, 'a')]));
    served = tree([live(1, 'a'), live(2, 'new one')]);
    FakeEventSource.last.emit('titles_changed', renamed(2, 'new one'));
    FakeEventSource.last.emit('titles_changed', renamed(2, 'new one'));
    await settle();
    expect(treeFetches).toBe(1);
    expect(store.tree.roots.map((n) => n.title)).toEqual(['a', 'new one']);
    store.disconnectSSE();
  });

  it('ignores a malformed event', async () => {
    const store = connected(tree([live(1, 'a')]));
    const before = store.tree;
    FakeEventSource.last.emit('titles_changed', {});
    FakeEventSource.last.emit('titles_changed', { titles: null });
    await settle();
    expect(store.tree).toBe(before);
    expect(treeFetches).toBe(0);
    store.disconnectSSE();
  });
});
