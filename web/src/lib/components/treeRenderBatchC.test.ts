import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import {
  DEFAULT_PREFERENCES,
  appStore,
  applyStateChangedToTree,
  clearDoneOnNodeInTree,
} from '../stores/app.svelte';
import type { SseStateChangedEvent, TreeNode, TreeResponse, Workspace } from '../types';
import { DEFAULT_SHORTCUTS } from '../utils/shortcuts';
import { reuseKeySet } from '../utils/treeLayout';
import TreeSidebar from './TreeSidebar.svelte';
import WorkspaceRail from './WorkspaceRail.svelte';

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

function tree(roots: TreeNode[]): TreeResponse {
  return { roots, collapsed: [], unread_count: 0, projects: ['agentmux'], synced_at: '' };
}

const workspace: Workspace = {
  id: 'ws-1',
  name: 'Research',
  color: '#e67',
  description: '',
  sort_order: 0,
  members: [{ member_key: 'tmux:$2:200', tmux_session_id: '$2', tmux_created_at: 200 }],
  created_at: '',
  updated_at: '',
};

function stateEvent(node: TreeNode, state: TreeNode['state'], unreadDone = false): SseStateChangedEvent {
  return {
    node_key: node.node_key,
    tmux_session_id: node.tmux_session_id,
    state,
    unread_done: unreadDone,
    unread_count: state === 'idle' ? 0 : 1,
    should_notify: false,
    timestamp: '2026-12-14T00:00:00Z',
  };
}

describe('Round 3 Batch C: R3-H-06 rows and rail follow raw tree replacements', () => {
  let target: HTMLDivElement;
  const mounted: Array<Record<string, unknown>> = [];

  beforeEach(() => {
    target = document.createElement('div');
    document.body.appendChild(target);
    appStore.setAuthState({ checking: false, authenticated: true });
    appStore.preferences = { ...DEFAULT_PREFERENCES, shortcuts: { ...DEFAULT_SHORTCUTS } };
    appStore.workspaces = [];
    appStore.activeWorkspaceId = '';
    appStore.typeFilter = 'all';
    appStore.projectFilter = '';
    appStore.selectedNodeKey = '';
    appStore.selectedTmuxSessionID = '';
  });

  afterEach(() => {
    while (mounted.length > 0) unmount(mounted.pop()!);
    appStore.disconnectSSE();
    appStore.workspaces = [];
    appStore.activeWorkspaceId = '';
    appStore.tree = tree([]);
    target.remove();
  });

  function render(): void {
    mounted.push(
      mount(WorkspaceRail, { target, props: { sidebarCollapsed: false, onExpandSidebar: () => {} } }),
    );
    mounted.push(
      mount(TreeSidebar, {
        target,
        props: {
          width: 320,
          collapsed: false,
          onToggleCollapse: () => {},
          onResizeWidth: () => {},
          onRequestKill: () => {},
        },
      }),
    );
    flushSync();
  }

  function row(title: string): HTMLElement {
    const el = Array.from(target.querySelectorAll<HTMLElement>('.tree-row')).find((r) =>
      r.textContent?.includes(title),
    );
    if (!el) throw new Error(`row ${title} not rendered`);
    return el;
  }

  it('updates a nested row and the workspace dot when an SSE state_changed replaces the tree', () => {
    const child = makeNode({ node_key: 'tmux:$2:200', tmux_session_id: '$2', tmux_created_at: 200, title: 'child-b' });
    const parent = makeNode({ node_key: 'tmux:$1:100', tmux_session_id: '$1', title: 'parent-a', children: [child] });
    const other = makeNode({ node_key: 'tmux:$3:300', tmux_session_id: '$3', title: 'other-c' });
    appStore.tree = tree([parent, other]);
    appStore.workspaces = [workspace];
    render();

    expect(row('child-b').classList.contains('waiting')).toBe(false);
    expect(target.querySelector('.ws-item .rail-dot')).toBeNull();
    const otherRow = row('other-c');

    appStore.tree = applyStateChangedToTree(appStore.tree, stateEvent(child, 'waiting_input')).tree;
    flushSync();
    expect(row('child-b').classList.contains('waiting')).toBe(true);
    const dot = target.querySelector('.ws-item .rail-dot');
    expect(dot?.classList.contains('dot-waiting')).toBe(true);
    // The untouched root kept its node object, and with it its row element.
    expect(row('other-c')).toBe(otherRow);

    appStore.tree = applyStateChangedToTree(appStore.tree, stateEvent(child, 'done', true)).tree;
    flushSync();
    expect(row('child-b').classList.contains('waiting')).toBe(false);
    expect(row('child-b').classList.contains('done')).toBe(true);
    expect(target.querySelector('.ws-item .rail-dot')?.classList.contains('dot-done')).toBe(true);

    appStore.tree = clearDoneOnNodeInTree(appStore.tree, child.node_key, '$2');
    flushSync();
    expect(row('child-b').classList.contains('done')).toBe(false);
    expect(target.querySelector('.ws-item .rail-dot')).toBeNull();
  });

  it('re-renders the rail and the sidebar header when workspaces are replaced', () => {
    const b = makeNode({ node_key: 'tmux:$2:200', tmux_session_id: '$2', tmux_created_at: 200, title: 'child-b' });
    appStore.tree = tree([makeNode({ title: 'parent-a' }), b]);
    render();
    expect(target.querySelectorAll('.ws-item')).toHaveLength(0);

    appStore.workspaces = [workspace];
    appStore.activeWorkspaceId = 'ws-1';
    flushSync();
    expect(target.querySelectorAll('.ws-item')).toHaveLength(1);
    expect(target.querySelector('.ws-item')?.getAttribute('title')).toContain('1 棵活跃树');
    expect(target.querySelector('.scope-title')?.textContent).toContain('Research');
    expect(target.querySelectorAll('.tree-row')).toHaveLength(1);

    appStore.workspaces = [{ ...workspace, name: 'Renamed', members: [] }];
    flushSync();
    expect(target.querySelector('.scope-title')?.textContent).toContain('Renamed');
    expect(target.querySelectorAll('.tree-row')).toHaveLength(0);
  });

  it('reuseKeySet keeps the previous set identity when the keys are unchanged', () => {
    const prev = new Set(['a', 'b']);
    expect(reuseKeySet(prev, new Set(['b', 'a']))).toBe(prev);
    const changed = new Set(['a', 'c']);
    expect(reuseKeySet(prev, changed)).toBe(changed);
    const grown = new Set(['a', 'b', 'c']);
    expect(reuseKeySet(prev, grown)).toBe(grown);
  });
});
