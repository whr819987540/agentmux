import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { setUnauthorizedHandler } from '../api';
import type { TreeNode, TreeResponse, Workspace } from '../types';
import {
  AppStore,
  SSE_STALL_TIMEOUT_MS,
  TREE_UPDATED_REFRESH_DEBOUNCE_MS,
  INITIAL_SNAPSHOT_FALLBACK_MS,
  applySnapshotStatesToTree,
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

describe('Round 3 Batch C: R3-H-03 / R3-L-18 SSE watchdog and backoff, R3-M-05 resync, R3-L-01 replay', () => {
  beforeEach(() => {
    FakeEventSource.instances = [];
    setUnauthorizedHandler(null);
    vi.stubGlobal('EventSource', FakeEventSource);
    vi.stubGlobal('window', { location: { href: 'http://127.0.0.1:22180/' } });
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  function fetchLog(handler?: (url: string) => Response | null | Promise<Response | null>) {
    const urls: string[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => {
        const url = String(input);
        urls.push(url);
        const custom = await handler?.(url);
        if (custom) return custom;
        if (url.includes('/api/auth/check')) return json({ authenticated: true });
        if (url.includes('/api/workspaces')) return json({ workspaces: [] });
        if (url.includes('/api/update/status')) {
          return json({ current_version: 'v1', update_available: false, state: 'up_to_date', can_self_update: false });
        }
        if (url.includes('/api/tree')) return json(tree([]));
        return json({});
      }),
    );
    return urls;
  }

  const last = () => FakeEventSource.instances[FakeEventSource.instances.length - 1];

  it('R3-H-03: a stream silent past the stall timeout is closed, flagged lost and reconnected', async () => {
    vi.useFakeTimers();
    vi.spyOn(Math, 'random').mockReturnValue(0);
    fetchLog();
    const store = new AppStore();
    store.connectSSE();
    const es1 = last();
    es1.onopen?.();
    es1.emit('snapshot', { tree: tree([]), states: {}, unread_count: 0 });
    expect(store.sseConnected).toBe(true);

    // Heartbeats keep it alive well past the timeout.
    for (let i = 0; i < 4; i += 1) {
      await vi.advanceTimersByTimeAsync(15_000);
      es1.emit('heartbeat', { ts: '' });
    }
    expect(es1.closed).toBe(false);

    // Half-open: nothing arrives any more.
    await vi.advanceTimersByTimeAsync(SSE_STALL_TIMEOUT_MS);
    expect(es1.closed).toBe(true);
    expect(store.sseConnected).toBe(false);
    expect(store.sseLost).toBe(true);
    await vi.advanceTimersByTimeAsync(1000);
    expect(FakeEventSource.instances).toHaveLength(2);
    last().emit('snapshot', { tree: tree([]), states: {}, unread_count: 0 });
    expect(store.sseLost).toBe(false);
    store.disconnectSSE();
  });

  it('R3-L-18: SSE reconnects back off 1 s, 2 s, 4 s ... and reset after a snapshot', async () => {
    vi.useFakeTimers();
    vi.spyOn(Math, 'random').mockReturnValue(0);
    const urls = fetchLog();
    const store = new AppStore();
    store.connectSSE();
    for (const delay of [1000, 2000, 4000, 8000]) {
      const count = FakeEventSource.instances.length;
      last().onerror?.();
      await vi.advanceTimersByTimeAsync(delay - 1);
      expect(FakeEventSource.instances).toHaveLength(count);
      await vi.advanceTimersByTimeAsync(1);
      expect(FakeEventSource.instances).toHaveLength(count + 1);
    }
    expect(urls.filter((u) => u.includes('/api/auth/check'))).toHaveLength(4);

    last().emit('snapshot', { tree: tree([]), states: {}, unread_count: 0 });
    const count = FakeEventSource.instances.length;
    last().onerror?.();
    await vi.advanceTimersByTimeAsync(1000);
    expect(FakeEventSource.instances).toHaveLength(count + 1);
    store.disconnectSSE();
  });

  it('R3-L-18: offline pauses SSE retries (no probes); probeRealtimeChannel reconnects at once', async () => {
    vi.useFakeTimers();
    let online = false;
    // R4-webstore-10: only for a server on another machine.
    vi.stubGlobal('location', new URL('http://mux.example.com/'));
    vi.stubGlobal('navigator', {
      get onLine() {
        return online;
      },
    });
    const urls = fetchLog();
    const store = new AppStore();
    await store.bootstrap();
    last().emit('snapshot', { tree: tree([]), states: {}, unread_count: 0 });
    const before = urls.length;
    last().onerror?.();
    await vi.advanceTimersByTimeAsync(10 * 60_000);
    expect(FakeEventSource.instances).toHaveLength(1);
    expect(urls.length).toBe(before);

    online = true;
    store.probeRealtimeChannel();
    expect(FakeEventSource.instances).toHaveLength(2);

    // A healthy stream is left alone; a silent one is replaced on probe.
    last().emit('heartbeat', {});
    store.probeRealtimeChannel();
    expect(FakeEventSource.instances).toHaveLength(2);
    await vi.advanceTimersByTimeAsync(25_000);
    store.probeRealtimeChannel();
    expect(FakeEventSource.instances).toHaveLength(3);
    store.disconnectSSE();
  });

  it('R3-M-05: a states-only snapshot updates node states at once and refetches the tree', async () => {
    vi.useFakeTimers();
    const refreshed = tree([
      makeNode({ node_key: 'av:agy:X', tmux_session_id: '$3', state: 'done', unread_done: true }),
      makeNode({ node_key: 'tmux:$4:4', tmux_session_id: '$4' }),
    ]);
    const urls = fetchLog((url) => (url.includes('/api/tree') ? json(refreshed) : null));
    const store = new AppStore();
    store.tree = tree([
      makeNode({ node_key: 'av:agy:X', tmux_session_id: '$3', state: 'working' }),
      makeNode({ node_key: 'av:agy:Y', tmux_session_id: '$5', state: 'idle' }),
    ]);
    const untouched = store.tree.roots[1];
    store.connectSSE();
    last().emit('snapshot', {
      states: {
        'av:agy:X': { node_key: 'av:agy:X', tmux_session_id: '$3', state: 'done', unread_done: true },
        // Same node key but another tmux session: must not touch $5.
        'av:agy:Y': { node_key: 'av:agy:Y', tmux_session_id: '$9', state: 'waiting_input', unread_done: false },
      },
      unread_count: 1,
    });
    expect(store.tree.roots[0].state).toBe('done');
    expect(store.tree.roots[0].unread_done).toBe(true);
    expect(store.tree.roots[1]).toBe(untouched);
    expect(store.tree.unread_count).toBe(1);

    await vi.advanceTimersByTimeAsync(TREE_UPDATED_REFRESH_DEBOUNCE_MS + 10);
    expect(urls.filter((u) => u.includes('/api/tree'))).toHaveLength(1);
    expect(store.tree.roots.map((n) => n.tmux_session_id)).toEqual(['$3', '$4']);
    store.disconnectSSE();
  });

  it('R3-M-05: a reconnect snapshot also reloads workspaces and the update status', async () => {
    vi.useFakeTimers();
    vi.spyOn(Math, 'random').mockReturnValue(0);
    const urls = fetchLog();
    const store = new AppStore();
    store.connectSSE();
    last().emit('snapshot', { tree: tree([]), states: {}, unread_count: 0 });
    await vi.advanceTimersByTimeAsync(TREE_UPDATED_REFRESH_DEBOUNCE_MS + 10);
    expect(urls.filter((u) => u.includes('/api/workspaces'))).toHaveLength(0);

    last().onerror?.();
    await vi.advanceTimersByTimeAsync(1000);
    last().emit('snapshot', { tree: tree([]), states: {}, unread_count: 0 });
    await vi.advanceTimersByTimeAsync(TREE_UPDATED_REFRESH_DEBOUNCE_MS + 10);
    expect(urls.filter((u) => u.includes('/api/workspaces'))).toHaveLength(1);
    expect(urls.filter((u) => u.includes('/api/update/status'))).toHaveLength(1);
    expect(urls.filter((u) => u.includes('/api/tree'))).toHaveLength(0);
    store.disconnectSSE();
  });

  it('R3-L-01: an in-flight /api/tree response does not roll back a newer state_changed', async () => {
    vi.useFakeTimers();
    let release!: () => void;
    // The user looks at $1; $3 finishes in the background.
    const stale = tree([
      makeNode({ node_key: 'tmux:$1:1', tmux_session_id: '$1' }),
      makeNode({ node_key: 'av:agy:X', tmux_session_id: '$3', state: 'working' }),
    ]);
    fetchLog(async (url) => {
      if (!url.includes('/api/tree')) return null;
      await new Promise<void>((r) => (release = r));
      return json(stale);
    });
    const store = new AppStore();
    store.tree = structuredClone(stale);
    await store.selectNode(store.tree.roots[0], { recordHistory: false });
    store.connectSSE();
    last().emit('tree_updated', { reason: 'sessions_changed' });
    await vi.advanceTimersByTimeAsync(TREE_UPDATED_REFRESH_DEBOUNCE_MS + 10);

    last().emit('state_changed', {
      node_key: 'av:agy:X',
      tmux_session_id: '$3',
      state: 'done',
      unread_done: true,
      unread_count: 1,
      should_notify: false,
      timestamp: '',
    });
    expect(store.tree.roots[1].state).toBe('done');
    release();
    await vi.advanceTimersByTimeAsync(10);
    expect(store.tree.roots[1].state).toBe('done');
    expect(store.tree.roots[1].unread_done).toBe(true);
    expect(store.tree.unread_count).toBe(1);
    store.disconnectSSE();
  });

  it('R3-L-01: a snapshot that lands while /api/tree is in flight wins over the older response', async () => {
    vi.useFakeTimers();
    let release!: () => void;
    fetchLog(async (url) => {
      if (!url.includes('/api/tree')) return null;
      await new Promise<void>((r) => (release = r));
      return json(tree([makeNode({ node_key: 'tmux:$1:1', tmux_session_id: '$1', title: 'old' })]));
    });
    const store = new AppStore();
    store.connectSSE();
    const pending = store.refreshTree(false);
    last().emit('snapshot', {
      tree: tree([makeNode({ node_key: 'tmux:$1:1', tmux_session_id: '$1', title: 'new' })]),
      states: {},
      unread_count: 0,
    });
    release();
    await pending;
    expect(store.tree.roots[0].title).toBe('new');
    store.disconnectSSE();
  });

  it('applySnapshotStatesToTree returns the same tree when nothing differs', () => {
    const t = tree([makeNode({ node_key: 'tmux:$1:1', tmux_session_id: '$1', state: 'idle' })]);
    const same = applySnapshotStatesToTree(
      t,
      { 'tmux:$1:1': { node_key: 'tmux:$1:1', tmux_session_id: '$1', state: 'idle', unread_done: false } },
      0,
    );
    expect(same).toBe(t);
  });
});
