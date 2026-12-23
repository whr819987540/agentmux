import { flushSync, mount, unmount, type Component } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  DEFAULT_PREFERENCES,
  appStore,
  collectInactiveRootsForWorkspace,
  collectPendingInactiveWorkspaceTrees,
  filterInactiveTreeNodes,
  resolveSelectedNode,
} from '../stores/app.svelte';
import type { InactiveWorkspaceTree, NoteMeta, TreeNode, TreeResponse, Workspace } from '../types';
import { DEFAULT_SHORTCUTS } from '../utils/shortcuts';
import InactiveTreePromptModal from './InactiveTreePromptModal.svelte';
import WorkspaceModal from './WorkspaceModal.svelte';

function makeNode(overrides: Partial<TreeNode> = {}): TreeNode {
  return {
    node_key: 'av:antigravity-cli:root',
    kind: 'ghost',
    agent_type: 'agy',
    profile_id: 'agy',
    profile_color: '#1565C0',
    title: 'Root Task',
    project: 'proj-a',
    project_color: '#1565C0',
    cwd: '/tmp/work',
    av_session_id: 'antigravity-cli:root',
    raw_cid: 'root',
    state: 'ghost',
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

function makeTree(
  roots: TreeNode[] = [],
  inactiveWorkspaceTrees: InactiveWorkspaceTree[] = [],
): TreeResponse {
  return {
    roots,
    collapsed: [],
    unread_count: 0,
    projects: [],
    synced_at: '',
    inactive_workspace_trees: inactiveWorkspaceTrees,
  };
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(body === undefined ? null : JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

describe('inactive workspace session trees and centered prompt modal', () => {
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
    target = document.createElement('div');
    document.body.appendChild(target);
    mounted = [];
    appStore.authChecking = false;
    appStore.authAuthenticated = true;
    appStore.treeLoaded = true;
    appStore.treeLoadError = '';
    appStore.actionError = '';
    appStore.tree = makeTree([]);
    appStore.workspaces = [];
    appStore.notes = [];
    appStore.activeWorkspaceId = '';
    appStore.typeFilterByScope = {};
    appStore.exitedChildrenScopes = [];
    appStore.projectFilter = '';
    appStore.treeQuery = '';
    appStore.selectedNodeKey = '';
    appStore.selectedTmuxSessionID = '';
    appStore.selectedTmuxCreatedAt = 0;
    appStore.settingsModalOpen = false;
    appStore.deferredInactiveTreePromptKeys = [];
    appStore.preferences = { ...DEFAULT_PREFERENCES, shortcuts: { ...DEFAULT_SHORTCUTS } };
  });

  afterEach(() => {
    for (const inst of mounted) {
      unmount(inst);
    }
    target.remove();
    vi.unstubAllGlobals();
  });

  it('shows inactive pure-ghost trees in their workspace without polluting All view, and anchors notes', () => {
    const child = makeNode({
      node_key: 'av:antigravity-cli:child',
      av_session_id: 'antigravity-cli:child',
      raw_cid: 'child',
      parent_node_key: 'av:antigravity-cli:root',
      title: 'Child Task',
    });
    const root = makeNode({ children: [child] });
    const members = [
      { member_key: root.node_key, av_session_id: root.av_session_id, lifecycle_state: 'retained' as const },
      { member_key: child.node_key, av_session_id: child.av_session_id, lifecycle_state: 'retained' as const },
    ];
    const ws = makeWorkspace({ id: 'ws-1', name: 'Alpha', members });
    const entry: InactiveWorkspaceTree = {
      workspace_id: 'ws-1',
      tree_key: root.node_key,
      status: 'retained',
      root,
    };

    appStore.workspaces = [ws];
    appStore.tree = makeTree([], [entry]);
    const note: NoteMeta = {
      id: 'n-1',
      title: 'Summary note',
      anchor: { av_session_id: 'antigravity-cli:child' },
      revision: 1,
      size: 24,
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
    };
    appStore.notes = [note];

    // All view does not show inactive workspace trees.
    appStore.activeWorkspaceId = '';
    expect(appStore.workspaceScopedRoots).toHaveLength(0);
    expect(appStore.filteredRoots).toHaveLength(0);
    expect(resolveSelectedNode(appStore.tree, '', child.node_key, 0, '')).toBeNull();

    // Workspace view shows the retained ghost tree even when showExitedChildren is false.
    appStore.activeWorkspaceId = 'ws-1';
    expect(appStore.showExitedChildren).toBe(false);
    expect(appStore.workspaceScopedRoots).toHaveLength(1);
    expect(appStore.filteredRoots).toHaveLength(1);
    expect(appStore.filteredRoots[0].children).toHaveLength(1);

    // Selecting a ghost node inside the active workspace resolves cleanly.
    expect(resolveSelectedNode(appStore.tree, '', child.node_key, 0, 'ws-1')?.node_key).toBe(child.node_key);

    // Notes anchored to the retained tree stay attached rather than becoming orphans.
    expect(appStore.noteAnchors.orphans).toHaveLength(0);
    expect(appStore.noteAnchors.byParentKey.get(child.node_key)).toHaveLength(1);

    // Type filter filters pure-ghost inactive trees cleanly.
    expect(filterInactiveTreeNodes([root], 'agy', true)).toHaveLength(1);
    expect(filterInactiveTreeNodes([root], 'claude', true)).toHaveLength(0);
    expect(collectInactiveRootsForWorkspace(appStore.tree, ws, [])).toHaveLength(1);
  });

  it('prioritizes active workspace pending prompts and waits for other blocking modals', () => {
    const rootA = makeNode({ node_key: 'av:antigravity-cli:a', av_session_id: 'antigravity-cli:a', title: 'Tree A' });
    const rootB = makeNode({ node_key: 'av:antigravity-cli:b', av_session_id: 'antigravity-cli:b', title: 'Tree B' });
    const wsA = makeWorkspace({
      id: 'ws-a',
      name: 'WS A',
      members: [{ member_key: rootA.node_key, av_session_id: rootA.av_session_id, lifecycle_state: 'pending' }],
    });
    const wsB = makeWorkspace({
      id: 'ws-b',
      name: 'WS B',
      members: [{ member_key: rootB.node_key, av_session_id: rootB.av_session_id, lifecycle_state: 'pending' }],
    });
    const tree = makeTree([], [
      { workspace_id: 'ws-a', tree_key: rootA.node_key, status: 'pending', root: rootA },
      { workspace_id: 'ws-b', tree_key: rootB.node_key, status: 'pending', root: rootB },
    ]);

    const ordered = collectPendingInactiveWorkspaceTrees(tree, [wsA, wsB], 'ws-b');
    expect(ordered.map((e) => e.workspace_id)).toEqual(['ws-b', 'ws-a']);

    appStore.workspaces = [wsA, wsB];
    appStore.tree = tree;
    appStore.activeWorkspaceId = 'ws-b';
    expect(appStore.activeInactiveTreePrompt?.workspace_id).toBe('ws-b');
    expect(appStore.hasBlockingModalOpen).toBe(true);

    // Hidden while another blocking modal is open.
    appStore.settingsModalOpen = true;
    expect(appStore.activeInactiveTreePrompt).toBeNull();
    appStore.settingsModalOpen = false;
    expect(appStore.activeInactiveTreePrompt?.workspace_id).toBe('ws-b');
  });

  it('renders centered modal and keeps the inactive tree in the workspace when clicking Keep', async () => {
    const child = makeNode({
      node_key: 'av:antigravity-cli:child',
      av_session_id: 'antigravity-cli:child',
      parent_node_key: 'av:antigravity-cli:root',
      title: 'Child Task',
    });
    const root = makeNode({ children: [child] });
    const members = [
      { member_key: root.node_key, av_session_id: root.av_session_id, lifecycle_state: 'pending' as const },
      { member_key: child.node_key, av_session_id: child.av_session_id, lifecycle_state: 'pending' as const },
    ];
    const ws = makeWorkspace({ id: 'ws-1', name: 'Sprint', members });
    const entry: InactiveWorkspaceTree = {
      workspace_id: 'ws-1',
      tree_key: root.node_key,
      status: 'pending',
      root,
    };

    appStore.workspaces = [ws];
    appStore.activeWorkspaceId = 'ws-1';
    appStore.tree = makeTree([], [entry]);

    const calls: Array<{ url: string; body: unknown }> = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string, init?: RequestInit) => {
        calls.push({
          url: String(input),
          body: init?.body ? JSON.parse(String(init.body)) : null,
        });
        return jsonResponse({
          ...ws,
          members: members.map((m) => ({ ...m, lifecycle_state: 'retained' })),
        });
      }),
    );

    mountComponent(InactiveTreePromptModal, { entry, totalPending: 2 });

    expect(target.querySelector('[data-testid="inactive-tree-ws-name"]')?.textContent).toContain('Sprint');
    expect(target.querySelector('[data-testid="inactive-tree-pending-count"]')?.textContent).toBe('1 / 2');
    expect(target.querySelector('[data-testid="inactive-tree-summary"]')?.textContent).toContain('共 2 个会话');

    const keepBtn = target.querySelector<HTMLButtonElement>('[data-testid="inactive-tree-keep-btn"]')!;
    keepBtn.click();
    await vi.waitFor(() => expect(appStore.pendingInactiveWorkspaceTrees).toHaveLength(0));
    flushSync();

    expect(calls).toHaveLength(1);
    expect(calls[0].url).toBe('./api/workspaces/ws-1/inactive-trees/keep');
    expect((calls[0].body as { av_session_ids: string[] }).av_session_ids).toEqual(
      expect.arrayContaining(['antigravity-cli:root', 'antigravity-cli:child']),
    );
    // Retained tree stays visible in workspace.
    expect(appStore.filteredRoots).toHaveLength(1);
    expect(appStore.tree.inactive_workspace_trees?.[0].status).toBe('retained');
  });

  it('R4-webui-06: the prompt opens on its card, not on a button, and never under the hands of someone typing', async () => {
    const root = makeNode();
    const entry: InactiveWorkspaceTree = { workspace_id: 'ws-1', tree_key: root.node_key, status: 'pending', root };
    appStore.workspaces = [makeWorkspace({ members: [{ member_key: root.node_key, av_session_id: root.av_session_id }] })];
    appStore.tree = makeTree([], [entry]);
    const terminal = document.createElement('textarea');
    terminal.className = 'xterm-helper-textarea';
    document.body.appendChild(terminal);
    try {
      const idle = mountComponent(InactiveTreePromptModal, { entry });
      await Promise.resolve();
      expect(document.activeElement).toBe(target.querySelector('[data-testid="inactive-tree-prompt-modal"]'));
      unmount(idle);
      mounted.pop();
      flushSync();

      terminal.focus();
      mountComponent(InactiveTreePromptModal, { entry });
      await Promise.resolve();
      expect(document.activeElement).toBe(terminal);
      terminal.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
      expect(appStore.pendingInactiveWorkspaceTrees).toHaveLength(0); // 稍后决定
    } finally {
      terminal.remove();
    }
  });

  it('removes the entire inactive tree from the workspace when clicking Remove', async () => {
    const child = makeNode({
      node_key: 'av:antigravity-cli:child',
      av_session_id: 'antigravity-cli:child',
      parent_node_key: 'av:antigravity-cli:root',
      title: 'Child Task',
    });
    const root = makeNode({ children: [child] });
    const members = [
      { member_key: root.node_key, av_session_id: root.av_session_id, lifecycle_state: 'pending' as const },
      { member_key: child.node_key, av_session_id: child.av_session_id, lifecycle_state: 'pending' as const },
    ];
    const ws = makeWorkspace({ id: 'ws-1', name: 'Sprint', members });
    const entry: InactiveWorkspaceTree = {
      workspace_id: 'ws-1',
      tree_key: root.node_key,
      status: 'pending',
      root,
    };

    appStore.workspaces = [ws];
    appStore.activeWorkspaceId = 'ws-1';
    appStore.tree = makeTree([], [entry]);

    const calls: Array<{ url: string; body: unknown }> = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string, init?: RequestInit) => {
        calls.push({
          url: String(input),
          body: init?.body ? JSON.parse(String(init.body)) : null,
        });
        return jsonResponse({ ...ws, members: [] });
      }),
    );

    mountComponent(InactiveTreePromptModal, { entry, totalPending: 1 });

    const removeBtn = target.querySelector<HTMLButtonElement>('[data-testid="inactive-tree-remove-btn"]')!;
    removeBtn.click();
    await vi.waitFor(() => expect(appStore.pendingInactiveWorkspaceTrees).toHaveLength(0));
    flushSync();

    expect(calls).toHaveLength(1);
    expect(calls[0].url).toBe('./api/workspaces/ws-1/members/remove');
    expect((calls[0].body as { av_session_ids: string[] }).av_session_ids).toEqual(
      expect.arrayContaining(['antigravity-cli:root', 'antigravity-cli:child']),
    );
    expect(appStore.filteredRoots).toHaveLength(0);
  });

  it('names a single-session tree once, and defers it without carrying its error to the next one', async () => {
    const root = makeNode();
    const next = makeNode({ node_key: 'av:next', av_session_id: 'next', title: 'Next Task' });
    const members = [root, next].map((n) => ({
      member_key: n.node_key,
      av_session_id: n.av_session_id,
      lifecycle_state: 'pending' as const,
    }));
    const entries: InactiveWorkspaceTree[] = [root, next].map((n) => ({
      workspace_id: 'ws-1',
      tree_key: n.node_key,
      status: 'pending',
      root: n,
    }));
    appStore.workspaces = [makeWorkspace({ members })];
    appStore.activeWorkspaceId = 'ws-1';
    appStore.tree = makeTree([], entries);
    vi.stubGlobal('fetch', vi.fn(async () => jsonResponse({ error: 'boom' }, 500)));

    mountComponent(InactiveTreePromptModal, { entry: entries[0], totalPending: 2 });
    const summary = target.querySelector('[data-testid="inactive-tree-summary"]')!;
    expect(summary.textContent?.match(/Root Task/g)).toHaveLength(1);

    target.querySelector<HTMLButtonElement>('[data-testid="inactive-tree-keep-btn"]')!.click();
    await vi.waitFor(() => {
      flushSync();
      expect(target.querySelector('[role="alert"]')).not.toBeNull();
    });

    target.querySelector<HTMLButtonElement>('[data-testid="inactive-tree-defer-btn"]')!.click();
    flushSync();
    expect(target.querySelector('[role="alert"]')).toBeNull();
    expect(appStore.activeInactiveTreePrompt?.tree_key).toBe('av:next');
  });

  it('removes a previously retained inactive tree cleanly when invoked from any child node', async () => {
    const child = makeNode({
      node_key: 'av:antigravity-cli:child',
      av_session_id: 'antigravity-cli:child',
      parent_node_key: 'av:antigravity-cli:root',
      title: 'Child Task',
    });
    const root = makeNode({ children: [child] });
    const members = [
      { member_key: root.node_key, av_session_id: root.av_session_id, lifecycle_state: 'retained' as const },
      { member_key: child.node_key, av_session_id: child.av_session_id, lifecycle_state: 'retained' as const },
    ];
    const ws = makeWorkspace({ id: 'ws-1', name: 'Sprint', members });
    appStore.workspaces = [ws];
    appStore.activeWorkspaceId = 'ws-1';
    appStore.tree = makeTree([], [
      { workspace_id: 'ws-1', tree_key: root.node_key, status: 'retained', root },
    ]);

    const bodies: Array<{ av_session_ids?: string[] }> = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (_input: string, init?: RequestInit) => {
        if (init?.body) {
          bodies.push(JSON.parse(String(init.body)) as { av_session_ids?: string[] });
        }
        return jsonResponse({ ...ws, members: [] });
      }),
    );

    const ok = await appStore.removeTreeFromWorkspace('ws-1', child);
    expect(ok).toBe(true);
    expect(bodies[0]?.av_session_ids).toEqual(
      expect.arrayContaining(['antigravity-cli:root', 'antigravity-cli:child']),
    );
    expect(appStore.filteredRoots).toHaveLength(0);
  });

  it('prompts immediately for a root-only inactive tree even when frontend workspace cache still has a stale tmux-only member', async () => {
    const root = makeNode({
      node_key: 'av:antigravity-cli:solo-root',
      av_session_id: 'antigravity-cli:solo-root',
      raw_cid: 'solo-root',
      title: 'Solo Root',
      children: [],
    });
    // Frontend workspace cache has not yet received the server-side AV ID backfill.
    const staleWs = makeWorkspace({
      id: 'ws-solo',
      name: 'Solo WS',
      members: [
        {
          member_key: 'tmux:$1:101',
          tmux_session_id: '$1',
          tmux_created_at: 101,
          lifecycle_state: 'active',
        },
      ],
    });
    const freshWs = makeWorkspace({
      id: 'ws-solo',
      name: 'Solo WS',
      members: [
        {
          member_key: 'tmux:$1:101',
          av_session_id: 'antigravity-cli:solo-root',
          tmux_session_id: '$1',
          tmux_created_at: 101,
          lifecycle_state: 'pending',
        },
      ],
    });
    const entry: InactiveWorkspaceTree = {
      workspace_id: 'ws-solo',
      tree_key: root.node_key,
      status: 'pending',
      root,
    };

    appStore.workspaces = [staleWs];
    appStore.activeWorkspaceId = 'ws-solo';

    const fetchedUrls: string[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => {
        const url = String(input);
        fetchedUrls.push(url);
        if (url.includes('/api/tree')) {
          return jsonResponse(makeTree([], [entry]));
        }
        if (url.includes('/api/workspaces')) {
          return jsonResponse({ workspaces: [freshWs] });
        }
        return jsonResponse({});
      }),
    );

    await appStore.refreshTree(true);

    // Root-only ghost tree and prompt appear immediately without waiting on workspaces refresh.
    expect(collectInactiveRootsForWorkspace(appStore.tree, staleWs, [])).toHaveLength(1);
    expect(collectPendingInactiveWorkspaceTrees(appStore.tree, [staleWs], 'ws-solo')).toHaveLength(1);
    expect(appStore.activeInactiveTreePrompt?.tree_key).toBe(root.node_key);
    expect(appStore.filteredRoots).toHaveLength(1);

    // Stale workspace cache self-heals via background /api/workspaces fetch.
    await vi.waitFor(() =>
      expect(appStore.workspaces[0]?.members[0]?.av_session_id).toBe('antigravity-cli:solo-root'),
    );
    expect(fetchedUrls.some((u) => u.includes('/api/workspaces'))).toBe(true);
  });

  it('prunes inactive workspace trees removed via saveUpdatedWorkspace', async () => {
    const root = makeNode({
      node_key: 'av:antigravity-cli:solo-root',
      av_session_id: 'antigravity-cli:solo-root',
      title: 'Solo Root',
    });
    const ws = makeWorkspace({
      id: 'ws-1',
      name: 'Alpha',
      members: [{ member_key: root.node_key, av_session_id: root.av_session_id, lifecycle_state: 'retained' }],
    });
    appStore.workspaces = [ws];
    appStore.activeWorkspaceId = 'ws-1';
    appStore.tree = makeTree([], [
      { workspace_id: 'ws-1', tree_key: root.node_key, status: 'retained', root },
    ]);

    vi.stubGlobal(
      'fetch',
      vi.fn(async () => jsonResponse({ ...ws, members: [] })),
    );

    await appStore.saveUpdatedWorkspace('ws-1', { name: 'Alpha', members: [] });
    expect(appStore.tree.inactive_workspace_trees).toHaveLength(0);
    expect(appStore.filteredRoots).toHaveLength(0);
  });

  async function submitWorkspaceModal(name?: string): Promise<void> {
    if (name) {
      const input = target.querySelector<HTMLInputElement>('#ws-name')!;
      input.value = name;
      input.dispatchEvent(new Event('input', { bubbles: true }));
      flushSync();
    }
    target.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    await vi.waitFor(() => expect(appStore.workspaceModalOpen).toBe(false));
  }

  it('creates a workspace from a kept inactive tree with all its members', async () => {
    const child = makeNode({ node_key: 'av:child', av_session_id: 'child', title: 'Child Task' });
    const root = makeNode({ children: [child] });
    const other = makeNode({ node_key: 'av:other', av_session_id: 'other', kind: 'live', state: 'idle' });
    appStore.workspaces = [
      makeWorkspace({ members: [{ member_key: root.node_key, av_session_id: root.av_session_id, lifecycle_state: 'retained' }] }),
    ];
    appStore.activeWorkspaceId = 'ws-1';
    appStore.tree = makeTree([other], [{ workspace_id: 'ws-1', tree_key: root.node_key, status: 'retained', root }]);

    const posted: Array<{ members: Array<Record<string, unknown>> }> = [];
    let treeRequests = 0;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string, init?: RequestInit) => {
        const url = String(input);
        if (url.includes('/api/tree')) treeRequests += 1;
        if (url.endsWith('/api/workspaces') && init?.method === 'POST') {
          const body = JSON.parse(String(init.body));
          posted.push(body);
          return jsonResponse(makeWorkspace({ id: 'ws-2', name: body.name, members: body.members }), 201);
        }
        return jsonResponse(url.includes('/api/tree') ? appStore.tree : {});
      }),
    );

    appStore.openCreateWorkspaceModal(child);
    mountComponent(WorkspaceModal, {});
    expect(target.querySelector('.picker-tree-card.checked')?.textContent).toContain('Root Task');
    await submitWorkspaceModal('Copy');

    expect(posted[0].members.map((m) => [m.member_key, m.lifecycle_state])).toEqual([
      ['av:antigravity-cli:root', 'retained'],
      ['av:child', 'retained'],
    ]);
    // The new workspace's inactive trees come with the tree, not with the workspace.
    expect(treeRequests).toBe(1);
  });

  it('removes a tree deselected in the workspace dialog as a whole tree', async () => {
    const root = makeNode({ kind: 'live', state: 'idle', tmux_session_id: '$1', tmux_created_at: 101 });
    const kept = makeNode({ node_key: 'av:kept', av_session_id: 'kept', kind: 'live', state: 'idle', title: 'Kept' });
    const ws = makeWorkspace({
      members: [
        { member_key: root.node_key, av_session_id: root.av_session_id },
        { member_key: 'av:exited-child', av_session_id: 'exited-child' },
        { member_key: 'av:kept', av_session_id: 'kept' },
      ],
    });
    appStore.workspaces = [ws];
    appStore.tree = makeTree([root, kept]);
    const calls: Array<{ url: string; body: Record<string, unknown> }> = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string, init?: RequestInit) => {
        const url = String(input);
        if (init?.body) calls.push({ url, body: JSON.parse(String(init.body)) });
        return jsonResponse(url.includes('/api/workspaces/ws-1') ? { ...ws, members: [ws.members[2]] } : {});
      }),
    );

    appStore.openEditWorkspaceModal('ws-1');
    mountComponent(WorkspaceModal, {});
    const card = Array.from(target.querySelectorAll<HTMLElement>('.picker-tree-card')).find((c) =>
      c.textContent?.includes('Root Task'),
    )!;
    expect(card.classList.contains('checked')).toBe(true);
    card.click();
    flushSync();
    await submitWorkspaceModal();

    const removals = calls.filter((c) => c.url.endsWith('/members/remove'));
    expect(removals).toHaveLength(1);
    expect(removals[0].body.av_session_ids).toEqual([root.av_session_id]);
    expect(calls.findIndex((c) => c === removals[0])).toBeGreaterThan(0); // after the save itself
  });
});
