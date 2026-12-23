import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { TREE_REQUEST_TIMEOUT_MS, setUnauthorizedHandler } from '../api';
import { MemoryStorage, installMemoryStorage } from '../testing/memoryStorage';
import type { InactiveWorkspaceTree, NoteMeta, TreeNode, TreeResponse, Workspace } from '../types';
import { AppStore, SSE_STALL_TIMEOUT_MS, TREE_UPDATED_REFRESH_DEBOUNCE_MS } from './app.svelte';

/** Round 4, lane webstore: the store's connection, storage and selection fixes. */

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

const live = (n: number, extra: Partial<TreeNode> = {}) =>
  makeNode({ node_key: `tmux:$${n}:${n}`, tmux_session_id: `$${n}`, tmux_created_at: n, title: `s${n}`, ...extra });
const ghost = (id: string) =>
  makeNode({ node_key: `av:${id}`, av_session_id: id, kind: 'ghost', state: 'ghost', title: id });

function tree(roots: TreeNode[], extra: Partial<TreeResponse> = {}): TreeResponse {
  return { roots, collapsed: [], unread_count: 0, projects: ['agentmux'], synced_at: '', ...extra };
}

function workspace(id: string, members: Workspace['members'] = []): Workspace {
  return { id, name: id, color: '#6e8efb', description: '', sort_order: 0, members, created_at: '', updated_at: '' };
}

function note(id: string, revision: number, title = id): NoteMeta {
  return { id, title, anchor: {}, revision, size: 1, created_at: '', updated_at: '' };
}

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status });
}

class FakeEventSource {
  static instances: FakeEventSource[] = [];
  onopen: (() => void) | null = null;
  onerror: (() => void) | null = null;
  closed = false;
  private listeners = new Map<string, Array<(ev: MessageEvent) => void>>();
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

const stream = () => FakeEventSource.instances[FakeEventSource.instances.length - 1];
const snapshot = (t: TreeResponse) => stream().emit('snapshot', { tree: t, states: {}, unread_count: 0 });

type Answer = Response | Promise<Response>;

describe('Round 4: store', () => {
  let store: AppStore;
  let requests: string[];
  /** Answers by path; the default is an empty but valid one. */
  let answer: (path: string, init?: RequestInit) => Answer | null;

  const treeRequests = () => requests.filter((r) => r.includes('/api/tree')).length;
  const hang = (init?: RequestInit) =>
    new Promise<Response>((_resolve, reject) => {
      init?.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')));
    });

  beforeEach(() => {
    vi.useFakeTimers();
    vi.spyOn(Math, 'random').mockReturnValue(0);
    FakeEventSource.instances = [];
    vi.stubGlobal('EventSource', FakeEventSource);
    installMemoryStorage((name, value) => vi.stubGlobal(name, value));
    setUnauthorizedHandler(null);
    requests = [];
    answer = () => null;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string, init?: RequestInit) => {
        const url = String(input);
        requests.push(`${init?.method ?? 'GET'} ${url}`);
        const custom = answer(url, init);
        if (custom) return custom;
        if (url.includes('/api/auth/check')) return json({ authenticated: true });
        if (url.includes('/api/workspaces')) return json({ workspaces: store.workspaces });
        if (url.includes('/api/notes')) return json({ notes: [] });
        if (url.includes('/api/tree')) return json(store.tree);
        return json({});
      }),
    );
    store = new AppStore();
  });

  afterEach(() => {
    store.disconnectSSE();
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  describe('R4-webstore-02: a tree request on a dead connection', () => {
    it('no longer blocks the refreshes of the stream that replaced the dead one', async () => {
      store.connectSSE();
      snapshot(tree([live(1)]));
      answer = (url, init) => (url.includes('/api/tree') ? hang(init) : null);
      stream().emit('tree_updated', { reason: 'sessions_changed' });
      await vi.advanceTimersByTimeAsync(TREE_UPDATED_REFRESH_DEBOUNCE_MS);
      expect(treeRequests()).toBe(1);
      expect(store.loadingTree).toBe(true);

      await vi.advanceTimersByTimeAsync(SSE_STALL_TIMEOUT_MS + 1000);
      expect(FakeEventSource.instances).toHaveLength(2);
      snapshot(tree([live(1)]));
      expect(store.loadingTree).toBe(false);
      answer = (url) => (url.includes('/api/tree') ? json(tree([live(1), live(2)])) : null);
      stream().emit('tree_updated', { reason: 'sessions_changed' });
      await vi.advanceTimersByTimeAsync(TREE_UPDATED_REFRESH_DEBOUNCE_MS + 10);
      expect(treeRequests()).toBe(2);
      expect(store.tree.roots).toHaveLength(2);
    });

    it('times out, says so, and lets the waiting refresh through', async () => {
      store.connectSSE();
      snapshot(tree([live(1)]));
      answer = (url, init) => (url.includes('/api/tree') ? hang(init) : null);
      const pending = store.refreshTree(false);
      await vi.advanceTimersByTimeAsync(TREE_REQUEST_TIMEOUT_MS - 1000);
      stream().emit('heartbeat', {});
      stream().emit('tree_updated', { reason: 'sessions_changed' });
      await vi.advanceTimersByTimeAsync(999);
      expect(treeRequests()).toBe(1);
      answer = (url) => (url.includes('/api/tree') ? json(tree([live(1), live(2)])) : null);
      await vi.advanceTimersByTimeAsync(1);
      await pending;
      await vi.advanceTimersByTimeAsync(10);
      expect(treeRequests()).toBe(2);
      expect(store.tree.roots).toHaveLength(2);
      expect(store.loadingTree).toBe(false);
      expect(store.actionError).toBe('');
    });

    it('the answer of a superseded request neither applies nor ends the wait for the newer one', async () => {
      const releases: Array<(t: TreeResponse) => void> = [];
      answer = (url) =>
        url.includes('/api/tree') ? new Promise((r) => releases.push((t) => r(json(t)))) : null;
      const first = store.refreshTree(false);
      const second = store.refreshTree(false);
      releases[0](tree([live(1)]));
      await first;
      expect(store.loadingTree).toBe(true);
      expect(store.tree.roots).toHaveLength(0);
      releases[1](tree([live(1), live(2)]));
      await second;
      expect(store.loadingTree).toBe(false);
      expect(store.tree.roots).toHaveLength(2);
    });
  });

  it('R4-webstore-03: each window reopens its own session and workspace after a reload', async () => {
    const shared = localStorage as MemoryStorage;
    const roots = tree([live(1), live(2)]);
    const spaces = [workspace('ws-1', [{ member_key: 'tmux:$1:1' }])];
    const open = (session: MemoryStorage) => {
      vi.stubGlobal('sessionStorage', session);
      vi.stubGlobal('localStorage', shared);
      const s = new AppStore();
      s.workspaces = spaces;
      return s;
    };
    const load = async (s: AppStore) => {
      answer = (url) => (url.includes('/api/tree') ? json(roots) : null);
      await s.refreshTree(false);
    };
    const session1 = new MemoryStorage();
    const session2 = new MemoryStorage();

    const window1 = open(session1);
    await load(window1);
    window1.selectWorkspace('ws-1');
    await window1.selectNode(roots.roots[0]);

    const window2 = open(session2);
    // A new window starts where the last one was.
    expect(window2.activeWorkspaceId).toBe('ws-1');
    await load(window2);
    window2.selectAllScope('');
    await window2.selectNode(roots.roots[1]);
    // Every tree refresh stores the selection again.
    vi.stubGlobal('sessionStorage', session1);
    await load(window1);
    vi.stubGlobal('sessionStorage', session2);
    await load(window2);

    const reloaded1 = open(session1);
    await load(reloaded1);
    expect([reloaded1.activeWorkspaceId, reloaded1.selectedTmuxSessionID]).toEqual(['ws-1', '$1']);
    vi.stubGlobal('sessionStorage', session1);
    await load(window1);
    const reloaded2 = open(session2);
    await load(reloaded2);
    expect([reloaded2.activeWorkspaceId, reloaded2.selectedTmuxSessionID]).toEqual(['', '$2']);
  });

  describe('R4-webstore-04: one tree built without AgentsView', () => {
    const entry: InactiveWorkspaceTree = {
      workspace_id: 'ws-1',
      tree_key: 'av:agy:x',
      status: 'pending',
      root: ghost('agy:x'),
    } as InactiveWorkspaceTree;
    const healthy = () => tree([live(1), ghost('agy:h')], { agentsview_ok: true, inactive_workspace_trees: [entry] });
    const outage = () => tree([live(1)], { agentsview_ok: false });

    beforeEach(() => {
      store.workspaces = [workspace('ws-1', [{ member_key: 'av:agy:x', av_session_id: 'agy:x' }])];
      store.connectSSE();
    });

    it('does not bring back a prompt put off for later', () => {
      snapshot(healthy());
      expect(store.activeInactiveTreePrompt?.tree_key).toBe('av:agy:x');
      store.deferInactiveTreePrompt(entry);
      snapshot(outage());
      snapshot(healthy());
      expect(store.activeInactiveTreePrompt).toBeNull();
      // Really gone and back: it is a new question.
      snapshot(tree([live(1)], { agentsview_ok: true }));
      snapshot(healthy());
      expect(store.activeInactiveTreePrompt?.tree_key).toBe('av:agy:x');
    });

    it('keeps the selected history node, but not a live session that ended', async () => {
      snapshot(healthy());
      await store.selectNode(store.tree.roots[1]);
      snapshot(outage());
      expect(store.selectedNodeKey).toBe('av:agy:h');
      snapshot(healthy());
      expect(store.selectedNode?.node_key).toBe('av:agy:h');
      snapshot(tree([live(1)], { agentsview_ok: true }));
      expect(store.selectedNodeKey).toBe('');

      snapshot(healthy());
      await store.selectNode(store.tree.roots[0]);
      snapshot(tree([], { agentsview_ok: false }));
      expect(store.selectedTmuxSessionID).toBe('');
      expect(store.selectedNodeKey).toBe('');
    });
  });

  describe('R4-webstore-05: the error strip', () => {
    const failing = (path: string, method: string) => (url: string, init?: RequestInit) =>
      url.includes(path) && (init?.method ?? 'GET') === method ? json({ error: 'disk full' }, 500) : null;

    it('keeps a failed note action through background refreshes, until the next one works', async () => {
      answer = failing('/api/notes', 'POST');
      const node = live(1);
      store.tree = tree([node]);
      await store.createNoteFor(node);
      expect(store.actionError).toBe('添加笔记失败：disk full');
      await store.refreshTree(false);
      expect(store.actionError).toBe('添加笔记失败：disk full');

      answer = (url, init) => (url.endsWith('/api/notes') && init?.method === 'POST' ? json(note('nt_1', 1)) : null);
      await store.createNoteFor(node);
      expect(store.actionError).toBe('');
    });

    it('keeps the reasons of sessions that could not be restored', async () => {
      store.tree = tree([], {
        recoverable_sessions: [{ id: 7, title: 'lost' } as unknown as NonNullable<TreeResponse['recoverable_sessions']>[number]],
      });
      answer = (url) =>
        url.includes('/restore')
          ? json({ results: [{ id: 7, status: 'failed', error: 'cwd is gone' }] })
          : null;
      await store.restoreRecoverableSessions({ ids: [7] });
      expect(treeRequests()).toBe(1);
      expect(store.actionError).not.toBe('');
    });

    it('takes back a load error once a tree arrives, from either source', async () => {
      store.connectSSE();
      snapshot(tree([live(1)]));
      answer = failing('/api/tree', 'GET');
      await store.refreshTree(false);
      expect(store.actionError).toContain('加载会话树失败');
      snapshot(tree([live(1)]));
      expect(store.actionError).toBe('');
      await store.refreshTree(false);
      answer = () => null;
      await store.refreshTree(false);
      expect(store.actionError).toBe('');
    });

    it('takes back a settings load error once they load', async () => {
      answer = failing('/api/preferences', 'GET');
      await store.loadPreferences();
      expect(store.actionError).toContain('加载设置失败');
      await store.refreshTree(false);
      expect(store.actionError).toContain('加载设置失败');
      answer = () => null;
      await store.loadPreferences();
      expect(store.actionError).toBe('');
    });
  });

  it('R4-webstore-06: a resync tells the open editor about a newer revision, once', async () => {
    store.connectSSE();
    snapshot(tree([live(1)]));
    store.notes = [note('nt_1', 4), note('nt_2', 1)];
    await store.selectNote('nt_1');
    answer = (url) => (url.includes('/api/notes') ? json({ notes: [note('nt_1', 5), note('nt_2', 3)] }) : null);
    stream().onerror?.();
    await vi.advanceTimersByTimeAsync(1000);
    snapshot(tree([live(1)]));
    await vi.advanceTimersByTimeAsync(300);
    expect(store.remoteNoteChange).toMatchObject({ id: 'nt_1', revision: 5 });
    const seq = store.remoteNoteChange?.seq;
    await store.loadNotes();
    expect(store.remoteNoteChange?.seq).toBe(seq);
  });

  it('R4-webstore-07: a duplicated tab is a client of its own', async () => {
    // "Duplicate tab" copies sessionStorage: both stores read the same one here.
    const twin = new AppStore();
    expect(twin.clientId).not.toBe('');
    expect(twin.clientId).not.toBe(store.clientId);

    twin.connectSSE();
    snapshot(tree([live(1)]));
    twin.notes = [note('nt_1', 1, 'old')];
    answer = (url) => (url.includes('/api/notes') ? json({ notes: [note('nt_1', 2, 'new')] }) : null);
    stream().emit('notes_updated', { reason: 'updated', note_id: 'nt_1', revision: 2, client_id: store.clientId });
    await vi.advanceTimersByTimeAsync(300);
    expect(twin.notes[0].title).toBe('new');
    twin.disconnectSSE();
  });

  describe('R4-webstore-08: a snapshot older than a session just created', () => {
    const values = {
      parent: null, project: 'agentmux', cwd: '/tmp', agentType: 'shell', profileId: '', launchMode: 'direct' as const,
      name: '', injectContext: false, contextPrompt: '', initialTask: '',
    };

    it.each(['before', 'after'])('keeps it selected when it arrives %s the refreshed tree', async (when) => {
      store.connectSSE();
      let release!: () => void;
      const built = new Promise<void>((r) => (release = r));
      answer = (url) => {
        if (url.includes('/derive')) return json({ node_key: 'tmux:$2:2', tmux_session_id: '$2', tmux_session_name: 's2' });
        if (url.includes('/api/tree')) return built.then(() => json(tree([live(1), live(2)])));
        return null;
      };
      const created = store.submitDerive(values);
      await vi.advanceTimersByTimeAsync(0);
      if (when === 'before') snapshot(tree([live(1)]));
      release();
      await created;
      if (when === 'after') snapshot(tree([live(1)]));
      await vi.advanceTimersByTimeAsync(TREE_UPDATED_REFRESH_DEBOUNCE_MS + 10);
      expect(store.selectedTmuxSessionID).toBe('$2');
      expect(store.selectedNode?.tmux_session_id).toBe('$2');
    });

    it('still drops a session that is really gone', async () => {
      store.connectSSE();
      snapshot(tree([live(1), live(2)]));
      await store.selectNode(store.tree.roots[1]);
      answer = (url) => (url.includes('/api/tree') ? json(tree([live(1)])) : null);
      const pending = store.refreshTree(false);
      snapshot(tree([live(1)]));
      await pending;
      expect(store.selectedTmuxSessionID).toBe('');

      // Nothing was requested on this stream: its snapshot is the newest there is.
      await store.selectNode(store.tree.roots[0]);
      stream().onerror?.();
      await vi.advanceTimersByTimeAsync(1000);
      snapshot(tree([live(3)]));
      expect(store.selectedTmuxSessionID).toBe('');
    });
  });

  it('R4-webstore-10: a lost network does not stop reconnecting to a server on this machine', async () => {
    vi.stubGlobal('navigator', { onLine: false });
    vi.stubGlobal('window', { location: { href: 'http://127.0.0.1:22180/' } });
    vi.stubGlobal('location', { hostname: '127.0.0.1' });
    store.connectSSE();
    stream().onerror?.();
    await vi.advanceTimersByTimeAsync(1000);
    expect(FakeEventSource.instances).toHaveLength(2);

    vi.stubGlobal('location', { hostname: 'mux.example.com' });
    stream().onerror?.();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(FakeEventSource.instances).toHaveLength(2);
  });
});
