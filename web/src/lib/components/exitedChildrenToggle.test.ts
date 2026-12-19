import { flushSync, mount, unmount, type Component } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  AppStore,
  DEFAULT_PREFERENCES,
  appStore,
  filterTreeNodes,
  pruneDeadGhostNodes,
} from '../stores/app.svelte';
import type { TreeNode, TreeResponse, Workspace } from '../types';
import { SHOW_EXITED_CHILDREN_STORAGE_KEY } from '../utils/exitedChildrenScope';
import { DEFAULT_SHORTCUTS } from '../utils/shortcuts';
import TreeSidebar from './TreeSidebar.svelte';

function makeNode(overrides: Partial<TreeNode> = {}): TreeNode {
  return {
    node_key: 'tmux:$1:100',
    kind: 'live',
    agent_type: 'agy',
    profile_id: 'agy',
    profile_color: '#1565C0',
    title: 'session',
    project: 'proj-a',
    project_color: '#1565C0',
    cwd: '/tmp/work',
    state: 'idle',
    unread_done: false,
    children: [],
    ...overrides,
  };
}

function makeWorkspace(overrides: Partial<Workspace> = {}): Workspace {
  return {
    id: 'ws-1',
    name: 'Alpha',
    color: '#6e8efb',
    description: '',
    sort_order: 0,
    members: [],
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...overrides,
  };
}

function makeTree(roots: TreeNode[], includeExitedChildren = false): TreeResponse {
  return {
    roots,
    collapsed: [],
    unread_count: 0,
    projects: [],
    synced_at: '',
    ...(includeExitedChildren ? { include_exited_children: true } : {}),
  };
}

function stubStorage(): Map<string, string> {
  const map = new Map<string, string>();
  vi.stubGlobal('localStorage', {
    getItem: (k: string) => map.get(k) ?? null,
    setItem: (k: string, v: string) => {
      map.set(k, String(v));
    },
    removeItem: (k: string) => {
      map.delete(k);
    },
  });
  return map;
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(body === undefined ? null : JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

describe('exited children toggle and per-workspace scoping', () => {
  let target: HTMLDivElement;
  let mounted: Array<ReturnType<typeof mount>> = [];

  function mountComponent<P extends Record<string, unknown>>(
    component: Component<P>,
    props: P,
  ) {
    const inst = mount(component, { target, props });
    mounted.push(inst);
    flushSync();
    return inst;
  }

  beforeEach(() => {
    vi.restoreAllMocks();
    stubStorage();
    target = document.createElement('div');
    document.body.appendChild(target);
    mounted = [];
    appStore.authAuthenticated = true;
    appStore.treeLoaded = true;
    appStore.treeLoadError = '';
    appStore.tree = makeTree([]);
    appStore.workspaces = [];
    appStore.activeWorkspaceId = '';
    appStore.typeFilterByScope = {};
    appStore.hiddenProjectTagScopes = [];
    appStore.exitedChildrenScopes = [];
    appStore.projectFilter = '';
    appStore.treeQuery = '';
    appStore.selectedNodeKey = '';
    appStore.selectedTmuxSessionID = '';
    appStore.preferences = { ...DEFAULT_PREFERENCES, shortcuts: { ...DEFAULT_SHORTCUTS } };
  });

  afterEach(() => {
    for (const inst of mounted) {
      unmount(inst);
    }
    target.remove();
    vi.unstubAllGlobals();
  });

  it('places the exited-children toggle directly after the project-tag toggle and scopes it to the active workspace', async () => {
    const exitedChild = makeNode({
      node_key: 'av:antigravity-cli:exited-child',
      kind: 'ghost',
      state: 'ghost',
      av_session_id: 'antigravity-cli:exited-child',
      raw_cid: 'exited-child',
      parent_node_key: 'av:antigravity-cli:parent',
      title: 'Exited Child',
    });
    const liveParentPlain = makeNode({
      node_key: 'av:antigravity-cli:parent',
      av_session_id: 'antigravity-cli:parent',
      tmux_session_id: '$1',
      title: 'Live Parent',
      children: [],
    });
    const liveParentExpanded = makeNode({
      ...liveParentPlain,
      children: [exitedChild],
    });
    const members = [{ member_key: liveParentPlain.node_key, av_session_id: liveParentPlain.av_session_id }];

    appStore.workspaces = [
      makeWorkspace({ id: 'ws-1', name: 'Alpha', members }),
      makeWorkspace({ id: 'ws-2', name: 'Beta', members }),
    ];
    appStore.tree = makeTree([liveParentPlain], false);
    appStore.selectWorkspace('ws-1');

    const requestedUrls: string[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => {
        requestedUrls.push(String(input));
        if (String(input).includes('include_exited_children=1')) {
          return jsonResponse(makeTree([liveParentExpanded], true));
        }
        return jsonResponse(makeTree([liveParentPlain], false));
      }),
    );

    mountComponent(TreeSidebar, {
      onToggleCollapse: () => {},
      onResizeWidth: () => {},
      onRequestKill: () => {},
    });

    const projectToggle = target.querySelector<HTMLButtonElement>('.project-tag-toggle')!;
    const exitedToggle = target.querySelector<HTMLButtonElement>('[data-testid="exited-children-toggle"]')!;
    expect(projectToggle).not.toBeNull();
    expect(exitedToggle).not.toBeNull();
    // Directly follows the project-tag toggle inside the filter toolbar row.
    expect(projectToggle.nextElementSibling).toBe(exitedToggle);
    expect(exitedToggle.getAttribute('aria-pressed')).toBe('false');
    expect(exitedToggle.title).toContain('Alpha');
    expect(target.querySelectorAll('[role="treeitem"]')).toHaveLength(1);

    // Enable for ws-1: fetches include_exited_children=1 and displays exited ghost child.
    exitedToggle.click();
    flushSync();
    expect(exitedToggle.getAttribute('aria-pressed')).toBe('true');
    await vi.waitFor(() => {
      expect(target.querySelectorAll('[role="treeitem"]')).toHaveLength(2);
    });
    expect(requestedUrls.filter((u) => u.includes('/api/tree'))).toEqual([
      './api/tree?include_exited_children=1',
    ]);
    expect(target.textContent).toContain('Exited Child');
    expect(JSON.parse(localStorage.getItem(SHOW_EXITED_CHILDREN_STORAGE_KEY) || '[]')).toEqual(['ws-1']);

    // Switch to ws-2 (OFF): exited ghost child disappears immediately without extra network call.
    appStore.selectWorkspace('ws-2');
    flushSync();
    expect(exitedToggle.getAttribute('aria-pressed')).toBe('false');
    expect(exitedToggle.title).toContain('Beta');
    expect(target.querySelectorAll('[role="treeitem"]')).toHaveLength(1);
    expect(target.textContent).not.toContain('Exited Child');
    expect(requestedUrls.filter((u) => u.includes('/api/tree'))).toHaveLength(1);

    // Switch to "全部" (OFF): also hidden.
    appStore.selectAllScope('');
    flushSync();
    expect(exitedToggle.getAttribute('aria-pressed')).toBe('false');
    expect(target.querySelectorAll('[role="treeitem"]')).toHaveLength(1);

    // Switch back to ws-1 (ON): immediately visible again from cached expanded snapshot.
    appStore.selectWorkspace('ws-1');
    flushSync();
    expect(exitedToggle.getAttribute('aria-pressed')).toBe('true');
    expect(target.querySelectorAll('[role="treeitem"]')).toHaveLength(2);

    // Turn OFF in ws-1: hides immediately and clears localStorage key.
    exitedToggle.click();
    flushSync();
    expect(exitedToggle.getAttribute('aria-pressed')).toBe('false');
    expect(target.querySelectorAll('[role="treeitem"]')).toHaveLength(1);
    expect(localStorage.getItem(SHOW_EXITED_CHILDREN_STORAGE_KEY)).toBeNull();
  });

  it('fetches include_exited_children=1 when switching into a workspace that already has the toggle enabled', async () => {
    localStorage.setItem(SHOW_EXITED_CHILDREN_STORAGE_KEY, JSON.stringify(['ws-2']));
    const store = new AppStore();
    store.authAuthenticated = true;
    store.treeLoaded = true;

    const exitedChild = makeNode({
      node_key: 'av:antigravity-cli:c1',
      kind: 'ghost',
      state: 'ghost',
      av_session_id: 'antigravity-cli:c1',
      parent_node_key: 'av:antigravity-cli:p1',
      title: 'Exited C1',
    });
    const parentPlain = makeNode({
      node_key: 'av:antigravity-cli:p1',
      av_session_id: 'antigravity-cli:p1',
      tmux_session_id: '$1',
      title: 'Parent',
    });
    const parentExpanded = makeNode({ ...parentPlain, children: [exitedChild] });
    const members = [{ member_key: parentPlain.node_key, av_session_id: parentPlain.av_session_id }];

    store.workspaces = [
      makeWorkspace({ id: 'ws-1', name: 'Alpha', members }),
      makeWorkspace({ id: 'ws-2', name: 'Beta', members }),
    ];
    store.tree = makeTree([parentPlain], false);
    store.selectWorkspace('ws-1');

    const calls: string[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => {
        calls.push(String(input));
        return jsonResponse(makeTree([parentExpanded], true));
      }),
    );

    expect(store.showExitedChildren).toBe(false);
    store.selectWorkspace('ws-2');
    expect(store.showExitedChildren).toBe(true);
    await vi.waitFor(() => {
      expect(store.tree.include_exited_children).toBe(true);
    });
    expect(calls.filter((u) => u.includes('/api/tree'))).toEqual([
      './api/tree?include_exited_children=1',
    ]);
    expect(store.filteredRoots[0]?.children).toHaveLength(1);
  });

  it('pruneDeadGhostNodes preserves ghost ancestors of live nodes while stripping dead leaf ghosts', () => {
    const liveChild = makeNode({ node_key: 'av:live', kind: 'live' });
    const deadLeaf = makeNode({ node_key: 'av:dead-leaf', kind: 'ghost', state: 'ghost' });
    const deadBranch = makeNode({
      node_key: 'av:dead-mid',
      kind: 'ghost',
      state: 'ghost',
      children: [deadLeaf],
    });
    const ghostRoot = makeNode({
      node_key: 'av:ghost-root',
      kind: 'ghost',
      state: 'ghost',
      children: [liveChild, deadBranch],
    });

    const pruned = pruneDeadGhostNodes([ghostRoot]);
    expect(pruned).toHaveLength(1);
    expect(pruned[0].node_key).toBe('av:ghost-root');
    expect(pruned[0].children.map((c) => c.node_key)).toEqual(['av:live']);

    // Reference identity is preserved when there are no dead ghost leaves.
    expect(pruneDeadGhostNodes(pruned)).toBe(pruned);
  });

  it('filterTreeNodes respects showExitedChildren under project and type filters without leaving ghost-only roots', () => {
    const exitedAgy = makeNode({
      node_key: 'av:exited-agy',
      kind: 'ghost',
      state: 'ghost',
      agent_type: 'agy',
      project: 'proj-a',
    });
    const exitedClaude = makeNode({
      node_key: 'av:exited-claude',
      kind: 'ghost',
      state: 'ghost',
      agent_type: 'claude',
      project: 'proj-a',
    });
    const liveParent = makeNode({
      node_key: 'av:live-parent',
      kind: 'live',
      agent_type: 'agy',
      project: 'proj-a',
      children: [exitedAgy, exitedClaude],
    });
    const ghostRootProjA = makeNode({
      node_key: 'av:ghost-root-a',
      kind: 'ghost',
      state: 'ghost',
      agent_type: 'agy',
      project: 'proj-a',
      children: [
        makeNode({
          node_key: 'av:live-proj-b',
          kind: 'live',
          agent_type: 'agy',
          project: 'proj-b',
        }),
      ],
    });

    // showExitedChildren=false: exited leaves are pruned under any filter.
    const offAll = filterTreeNodes([liveParent], 'all', '', true, false);
    expect(offAll[0].children).toHaveLength(0);

    // showExitedChildren=true + projectFilter='proj-a':
    // - liveParent keeps both proj-a ghost children.
    // - ghostRootProjA (whose only live child is proj-b) must NOT appear as a ghost-only tree.
    const onProjA = filterTreeNodes([liveParent, ghostRootProjA], 'all', 'proj-a', true, true);
    expect(onProjA.map((r) => r.node_key)).toEqual(['av:live-parent']);
    expect(onProjA[0].children.map((c) => c.node_key)).toEqual(['av:exited-agy', 'av:exited-claude']);

    // showExitedChildren=true + typeFilter='agy' with wholeTreeTypeFilter=false:
    // keeps agy ghost child, drops claude ghost child.
    const onStrictAgy = filterTreeNodes([liveParent], 'agy', '', false, true);
    expect(onStrictAgy[0].children.map((c) => c.node_key)).toEqual(['av:exited-agy']);

    // showExitedChildren=true + typeFilter='agy' with wholeTreeTypeFilter=true:
    // keeps the whole tree intact including the claude ghost child.
    const onWholeAgy = filterTreeNodes([liveParent], 'agy', '', true, true);
    expect(onWholeAgy[0].children.map((c) => c.node_key)).toEqual(['av:exited-agy', 'av:exited-claude']);
  });

  it('refetches exited children after SSE initial snapshot and avoids flicker on SSE reconnect', async () => {
    class FakeEventSource {
      static latest: FakeEventSource | null = null;
      onopen: (() => void) | null = null;
      onerror: (() => void) | null = null;
      listeners = new Map<string, Array<(ev: MessageEvent) => void>>();
      constructor(_url: string) {
        FakeEventSource.latest = this;
      }
      addEventListener(type: string, cb: (ev: MessageEvent) => void): void {
        this.listeners.set(type, [...(this.listeners.get(type) ?? []), cb]);
      }
      emit(type: string, data: unknown): void {
        for (const cb of this.listeners.get(type) ?? []) {
          cb({ data: JSON.stringify(data) } as MessageEvent);
        }
      }
      close(): void {}
    }

    localStorage.setItem(SHOW_EXITED_CHILDREN_STORAGE_KEY, JSON.stringify(['__all__']));
    vi.stubGlobal('EventSource', FakeEventSource);

    const exitedChild = makeNode({
      node_key: 'av:antigravity-cli:c1',
      kind: 'ghost',
      state: 'ghost',
      av_session_id: 'antigravity-cli:c1',
      parent_node_key: 'av:antigravity-cli:p1',
      title: 'Exited C1',
    });
    const parentPlain = makeNode({
      node_key: 'av:antigravity-cli:p1',
      av_session_id: 'antigravity-cli:p1',
      tmux_session_id: '$1',
      state: 'idle',
      title: 'Parent',
    });
    const parentExpanded = makeNode({ ...parentPlain, children: [exitedChild] });

    const calls: string[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => {
        const url = String(input);
        calls.push(url);
        if (url.includes('/api/tree')) {
          return jsonResponse(makeTree([parentExpanded], true));
        }
        if (url.includes('/api/workspaces')) {
          return jsonResponse({ workspaces: [] });
        }
        return jsonResponse({});
      }),
    );

    const store = new AppStore();
    store.authAuthenticated = true;
    store.connectSSE();

    // 1. Initial SSE snapshot (built without exited children) triggers immediate expanded fetch.
    FakeEventSource.latest!.emit('snapshot', {
      tree: makeTree([parentPlain], false),
      states: [],
      unread_count: 0,
    });
    await vi.waitFor(() => {
      expect(store.tree.include_exited_children).toBe(true);
    });
    expect(calls.filter((u) => u.includes('/api/tree'))).toEqual(['./api/tree?include_exited_children=1']);
    expect(store.filteredRoots[0]?.children).toHaveLength(1);

    // 2. Reconnect SSE snapshot (without exited children) merges live states immediately without
    // dropping the exited ghost child, and schedules a resync.
    FakeEventSource.latest!.emit('snapshot', {
      tree: makeTree([{ ...parentPlain, state: 'working' }], false),
      states: [
        {
          session_key: parentPlain.node_key,
          tmux_session_id: '$1',
          av_session_id: parentPlain.av_session_id,
          state: 'working',
          unread_done: false,
        },
      ],
      unread_count: 0,
    });
    // Exited child stayed rendered (no flicker) while live state updated immediately.
    expect(store.filteredRoots[0]?.state).toBe('working');
    expect(store.filteredRoots[0]?.children).toHaveLength(1);
    store.disconnectSSE();
  });
});
