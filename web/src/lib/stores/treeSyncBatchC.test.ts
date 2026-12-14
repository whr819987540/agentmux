import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { setUnauthorizedHandler } from '../api';
import type { TreeNode, TreeResponse, Workspace } from '../types';
import {
  AppStore,
  TREE_UPDATED_REFRESH_DEBOUNCE_MS,
  INITIAL_SNAPSHOT_FALLBACK_MS,
  clearDoneOnNodeInTree,
  clearPendingOnNodeInTree,
  countWorkspaceUnread,
  filterRootsByWorkspace,
  filterTreeNodes,
  indexWorkspaces,
  markUnreadOnNodeInTree,
  workspaceHasWaiting,
} from './app.svelte';

function makeNode(overrides: Partial<TreeNode>): TreeNode {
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
    state: 'idle',
    unread_done: false,
    children: [],
    ...overrides,
  };
}

function tree(roots: TreeNode[], collapsed: TreeNode[] = []): TreeResponse {
  return { roots, collapsed, unread_count: 0, projects: ['agentmux'], synced_at: '' };
}

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status });
}

function workspace(id: string, members: Workspace['members']): Workspace {
  return {
    id,
    name: id,
    color: '#6e8efb',
    description: '',
    sort_order: 0,
    members,
    created_at: '',
    updated_at: '',
  };
}

class FakeEventSource {
  static instances: FakeEventSource[] = [];
  onopen: (() => void) | null = null;
  onerror: (() => void) | null = null;
  closed = false;
  listeners = new Map<string, Array<(ev: MessageEvent) => void>>();
  constructor(public url: string) {
    FakeEventSource.instances.push(this);
  }
  addEventListener(type: string, cb: (ev: MessageEvent) => void): void {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), cb]);
  }
  emit(type: string, data: unknown): void {
    for (const cb of this.listeners.get(type) ?? []) cb({ data: JSON.stringify(data) } as MessageEvent);
  }
  close(): void {
    this.closed = true;
  }
}

/** A deterministic tree of `n` live sessions, ~60% nested under an earlier one. */
function buildTree(n: number): TreeResponse {
  let seed = 7;
  const rnd = () => {
    seed = (seed * 1103515245 + 12345) & 0x7fffffff;
    return seed / 0x7fffffff;
  };
  const states: TreeNode['state'][] = ['working', 'idle', 'done', 'waiting_input', 'idle'];
  const all: TreeNode[] = [];
  const roots: TreeNode[] = [];
  for (let i = 0; i < n; i += 1) {
    const node = makeNode({
      node_key: i % 4 === 0 ? `tmux:$${i}:${1000 + i}` : `av:agy:s${i}`,
      av_session_id: i % 4 === 0 ? undefined : `agy:s${i}`,
      tmux_session_id: `$${i}`,
      tmux_created_at: 1000 + i,
      state: states[i % states.length],
      unread_done: i % 7 === 0,
      children: [],
    });
    if (all.length > 0 && rnd() < 0.6) {
      all[Math.floor(rnd() * all.length)].children.push(node);
    } else {
      roots.push(node);
    }
    all.push(node);
  }
  return tree(roots);
}

describe('Round 3 Batch C: R3-H-06 raw tree state and single-pass workspace index', () => {
  it('R3-H-06: tree and workspaces hold the assigned objects as-is (no deep $state proxy)', () => {
    const store = new AppStore();
    const t = tree([makeNode({ tmux_session_id: '$1' })]);
    store.tree = t;
    expect(store.tree).toBe(t);
    expect(store.tree.roots[0]).toBe(t.roots[0]);

    const wsList = [workspace('ws-1', [{ member_key: 'tmux:$1:100' }])];
    store.workspaces = wsList;
    expect(store.workspaces).toBe(wsList);
    expect(store.workspaces[0]).toBe(wsList[0]);
  });

  it('R3-H-06: indexWorkspaces matches the per-workspace scans in a single pass', () => {
    const t = buildTree(80);
    const flat: TreeNode[] = [];
    const walk = (nodes: TreeNode[]) => {
      for (const n of nodes) {
        flat.push(n);
        walk(n.children ?? []);
      }
    };
    walk(t.roots);
    const pick = (i: number) => flat[i % flat.length];
    const workspaces = [
      // member_key anchors
      workspace('by-key', [{ member_key: pick(3).node_key }, { member_key: pick(40).node_key }]),
      // av anchors
      workspace('by-av', [
        { member_key: 'av:gone', av_session_id: pick(5).av_session_id ?? 'agy:none' },
      ]),
      // tmux anchors: matching created_at, stale created_at (must not match), and no created_at
      workspace('by-tmux', [
        { member_key: 'x1', tmux_session_id: pick(8).tmux_session_id, tmux_created_at: pick(8).tmux_created_at },
        { member_key: 'x2', tmux_session_id: pick(12).tmux_session_id, tmux_created_at: 1 },
        { member_key: 'x3', tmux_session_id: pick(20).tmux_session_id },
      ]),
      workspace('empty', []),
      workspace('nothing-matches', [{ member_key: 'tmux:$999:1' }]),
      // two members hitting the same root must count it once
      workspace('dup', [{ member_key: pick(3).node_key }, { member_key: 'y', tmux_session_id: pick(3).tmux_session_id }]),
    ];

    const index = indexWorkspaces(t.roots, workspaces);
    for (const ws of workspaces) {
      const summary = index.byId.get(ws.id);
      expect(summary, ws.id).toBeDefined();
      expect(summary!.roots, ws.id).toEqual(filterRootsByWorkspace(t.roots, ws));
      expect(summary!.unread, ws.id).toBe(countWorkspaceUnread(t.roots, ws));
      expect(summary!.waiting, ws.id).toBe(workspaceHasWaiting(t.roots, ws));
    }
    expect(index.byId.get('by-tmux')!.roots.length).toBeGreaterThan(0);
    expect(index.byId.get('empty')!.roots).toEqual([]);
  });

  it('R3-H-06: workspaceScopedRoots and filteredRoots follow whole-tree replacements', () => {
    const store = new AppStore();
    const a = makeNode({ node_key: 'av:agy:a', av_session_id: 'agy:a', tmux_session_id: '$1' });
    const b = makeNode({ node_key: 'av:agy:b', av_session_id: 'agy:b', tmux_session_id: '$2' });
    store.workspaces = [workspace('ws-1', [{ member_key: 'av:agy:b', av_session_id: 'agy:b' }])];
    store.activeWorkspaceId = 'ws-1';
    store.tree = tree([a, b]);
    expect(store.workspaceScopedRoots.map((n) => n.node_key)).toEqual(['av:agy:b']);

    store.tree = tree([a, { ...b, state: 'waiting_input' }]);
    expect(store.workspaceScopedRoots[0].state).toBe('waiting_input');
    expect(store.filteredRoots[0].state).toBe('waiting_input');
    expect(store.workspaceIndex.byId.get('ws-1')!.waiting).toBe(true);
  });

  it('R3-H-06: a type filter keeps the references of subtrees it does not prune', () => {
    const leaf = makeNode({ node_key: 'tmux:$3:3', tmux_session_id: '$3', agent_type: 'claude' });
    const keep = makeNode({ node_key: 'tmux:$1:1', tmux_session_id: '$1', agent_type: 'claude', children: [leaf] });
    const drop = makeNode({ node_key: 'tmux:$2:2', tmux_session_id: '$2', agent_type: 'agy' });
    const roots = [keep, drop];
    const filtered = filterTreeNodes(roots, 'claude', '', false);
    expect(filtered).toHaveLength(1);
    expect(filtered[0]).toBe(keep);
    // Nothing pruned at all: the input array itself comes back.
    expect(filterTreeNodes([keep], 'claude', '', false)).toEqual([keep]);
    expect(filterTreeNodes([keep], 'claude', '', false)[0]).toBe(keep);
  });
});

describe('Round 3 Batch C: R3-M-29 structural sharing in clear / mark helpers', () => {
  function sample(): TreeResponse {
    const doneChild = makeNode({ node_key: 'tmux:$2:2', tmux_session_id: '$2', state: 'done', unread_done: true });
    const parent = makeNode({ node_key: 'tmux:$1:1', tmux_session_id: '$1', state: 'working', children: [doneChild] });
    const other = makeNode({
      node_key: 'tmux:$3:3',
      tmux_session_id: '$3',
      state: 'idle',
      children: [makeNode({ node_key: 'tmux:$4:4', tmux_session_id: '$4', state: 'waiting_input' })],
    });
    return { ...tree([parent, other]), unread_count: 2 };
  }

  it('clearDoneOnNodeInTree only copies the path to the changed node', () => {
    const t = sample();
    const next = clearDoneOnNodeInTree(t, 'tmux:$2:2', '$2');
    expect(next.roots[0].children[0].state).toBe('idle');
    expect(next.roots[0]).not.toBe(t.roots[0]);
    expect(next.roots[1]).toBe(t.roots[1]);
    expect(next.roots[1].children).toBe(t.roots[1].children);
    expect(next.unread_count).toBe(1);
  });

  it('clearPendingOnNodeInTree and markUnreadOnNodeInTree keep untouched subtrees', () => {
    const t = sample();
    const cleared = clearPendingOnNodeInTree(t, 'tmux:$4:4', '$4');
    expect(cleared.roots[1].children[0].state).toBe('idle');
    expect(cleared.roots[0]).toBe(t.roots[0]);

    const marked = markUnreadOnNodeInTree(t, 'tmux:$3:3', '$3');
    expect(marked.roots[1].state).toBe('done');
    expect(marked.roots[0]).toBe(t.roots[0]);
    expect(marked.roots[1].children).toBe(t.roots[1].children);
  });

  it('returns the same tree when no node changes', () => {
    const t = sample();
    expect(clearDoneOnNodeInTree(t, 'tmux:$9:9', '$9')).toBe(t);
    expect(clearPendingOnNodeInTree(t, 'tmux:$9:9', '$9')).toBe(t);
    // $1 is matched but not pending: nothing to clear
    expect(clearPendingOnNodeInTree(t, 'tmux:$1:1', '$1')).toBe(t);
    expect(markUnreadOnNodeInTree(t, 'tmux:$9:9', '$9')).toBe(t);
  });
});

describe('Round 3 Batch C: R3-M-28 tree_updated coalescing, workspace dedupe, snapshot bootstrap', () => {
  beforeEach(() => {
    FakeEventSource.instances = [];
    setUnauthorizedHandler(null);
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  function stubServer(opts: { treeDelayMs?: number; onKill?: () => void } = {}) {
    const calls: string[] = [];
    let current = tree([makeNode({ node_key: 'tmux:$1:1', tmux_session_id: '$1' })]);
    const fetchMock = vi.fn(async (input: string, init?: RequestInit) => {
      const url = String(input);
      calls.push(`${init?.method ?? 'GET'} ${url}`);
      if (url.includes('/api/tree')) {
        if (opts.treeDelayMs) await new Promise((r) => setTimeout(r, opts.treeDelayMs));
        return json(current);
      }
      if (url.includes('/api/workspaces')) return json({ workspaces: [workspace('ws-1', [])] });
      if (init?.method === 'DELETE' && url.includes('/api/sessions/')) {
        opts.onKill?.();
        return json({ ok: true });
      }
      if (url.includes('/api/preferences')) return json({ preferences: {}, profiles: [], projects: [] });
      return json({});
    });
    vi.stubGlobal('fetch', fetchMock);
    return {
      calls,
      treeFetches: () => calls.filter((c) => c.includes('/api/tree')).length,
      workspaceFetches: () => calls.filter((c) => c.includes('/api/workspaces')).length,
      setTree: (t: TreeResponse) => {
        current = t;
      },
    };
  }

  function connect(store: AppStore): FakeEventSource {
    store.connectSSE();
    return FakeEventSource.instances[FakeEventSource.instances.length - 1];
  }

  it('coalesces a burst of tree_updated events into one /api/tree and one /api/workspaces fetch', async () => {
    vi.useFakeTimers();
    vi.stubGlobal('EventSource', FakeEventSource);
    vi.stubGlobal('window', { location: { href: 'http://127.0.0.1:22180/' } });
    const server = stubServer();
    const store = new AppStore();
    const es = connect(store);

    for (let i = 0; i < 5; i += 1) es.emit('tree_updated', { reason: 'sessions_changed' });
    expect(server.treeFetches()).toBe(0);
    await vi.advanceTimersByTimeAsync(TREE_UPDATED_REFRESH_DEBOUNCE_MS + 10);
    expect(server.treeFetches()).toBe(1);
    expect(server.workspaceFetches()).toBe(1);
    store.disconnectSSE();
  });

  it('single-flight: tree_updated during an in-flight refresh triggers exactly one follow-up fetch', async () => {
    vi.useFakeTimers();
    vi.stubGlobal('EventSource', FakeEventSource);
    vi.stubGlobal('window', { location: { href: 'http://127.0.0.1:22180/' } });
    const server = stubServer({ treeDelayMs: 1000 });
    const store = new AppStore();
    const es = connect(store);

    es.emit('tree_updated', { reason: 'sessions_changed' });
    await vi.advanceTimersByTimeAsync(TREE_UPDATED_REFRESH_DEBOUNCE_MS + 10);
    expect(server.treeFetches()).toBe(1);

    // Two more topology changes while the first fetch (started before them) is in flight
    es.emit('tree_updated', { reason: 'sessions_changed' });
    await vi.advanceTimersByTimeAsync(TREE_UPDATED_REFRESH_DEBOUNCE_MS + 10);
    es.emit('tree_updated', { reason: 'session_ended' });
    await vi.advanceTimersByTimeAsync(TREE_UPDATED_REFRESH_DEBOUNCE_MS + 10);
    expect(server.treeFetches()).toBe(1);

    await vi.advanceTimersByTimeAsync(1000);
    expect(server.treeFetches()).toBe(2);
    await vi.advanceTimersByTimeAsync(3000);
    expect(server.treeFetches()).toBe(2);
    store.disconnectSSE();
  });

  it('a refresh started after the tree_updated event already covers it (no redundant fetch after killNode)', async () => {
    vi.useFakeTimers();
    vi.stubGlobal('EventSource', FakeEventSource);
    vi.stubGlobal('window', { location: { href: 'http://127.0.0.1:22180/' } });
    let es: FakeEventSource | null = null;
    // The server broadcasts tree_updated before it answers the kill request.
    const server = stubServer({ onKill: () => es?.emit('tree_updated', { reason: 'session_killed' }) });
    const store = new AppStore();
    store.tree = tree([makeNode({ node_key: 'tmux:$1:1', tmux_session_id: '$1' })]);
    es = connect(store);

    await store.killNode(store.tree.roots[0]);
    expect(server.treeFetches()).toBe(1);
    await vi.advanceTimersByTimeAsync(TREE_UPDATED_REFRESH_DEBOUNCE_MS * 4);
    expect(server.treeFetches()).toBe(1);
    store.disconnectSSE();
  });

  it('workspaces_updated reloads workspaces only, and identical content keeps the array reference', async () => {
    vi.useFakeTimers();
    vi.stubGlobal('EventSource', FakeEventSource);
    vi.stubGlobal('window', { location: { href: 'http://127.0.0.1:22180/' } });
    const server = stubServer();
    const store = new AppStore();
    await store.loadWorkspaces();
    const before = store.workspaces;
    expect(before).toHaveLength(1);

    const es = connect(store);
    es.emit('tree_updated', { reason: 'workspaces_updated' });
    await vi.advanceTimersByTimeAsync(TREE_UPDATED_REFRESH_DEBOUNCE_MS + 10);
    expect(server.workspaceFetches()).toBe(2);
    expect(server.treeFetches()).toBe(0);
    expect(store.workspaces).toBe(before);
    store.disconnectSSE();
  });

  it('bootstrap takes the initial tree from the SSE snapshot instead of a second /api/tree build', async () => {
    vi.useFakeTimers();
    vi.stubGlobal('EventSource', FakeEventSource);
    vi.stubGlobal('window', { location: { href: 'http://127.0.0.1:22180/' } });
    const server = stubServer();
    const store = new AppStore();
    await store.bootstrap();
    expect(FakeEventSource.instances).toHaveLength(1);
    const snap = tree([makeNode({ node_key: 'tmux:$5:5', tmux_session_id: '$5' })]);
    FakeEventSource.instances[0].emit('snapshot', { tree: snap, states: {}, unread_count: 0 });
    expect(store.tree.roots[0].tmux_session_id).toBe('$5');

    await vi.advanceTimersByTimeAsync(INITIAL_SNAPSHOT_FALLBACK_MS * 2);
    expect(server.treeFetches()).toBe(0);
    store.disconnectSSE();
  });

  it('bootstrap falls back to /api/tree when no snapshot tree arrives in time, or without EventSource', async () => {
    vi.useFakeTimers();
    vi.stubGlobal('EventSource', FakeEventSource);
    vi.stubGlobal('window', { location: { href: 'http://127.0.0.1:22180/' } });
    const server = stubServer();
    const store = new AppStore();
    await store.bootstrap();
    expect(server.treeFetches()).toBe(0);
    await vi.advanceTimersByTimeAsync(INITIAL_SNAPSHOT_FALLBACK_MS + 10);
    expect(server.treeFetches()).toBe(1);
    expect(store.tree.roots[0].tmux_session_id).toBe('$1');
    store.disconnectSSE();

    vi.stubGlobal('EventSource', undefined);
    const server2 = stubServer();
    const store2 = new AppStore();
    await store2.bootstrap();
    expect(server2.treeFetches()).toBe(1);
    store2.disconnectSSE();
  });
});
