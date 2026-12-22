import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { DEFAULT_PREFERENCES, appStore } from '../stores/app.svelte';
import type { TreeNode, TreeResponse } from '../types';
import { NODE_DRAG_MIME } from '../utils/relationDrop';
import { DEFAULT_SHORTCUTS } from '../utils/shortcuts';
import TreeSidebar from './TreeSidebar.svelte';

function node(name: string, extra: Partial<TreeNode> = {}): TreeNode {
  return {
    node_key: `av:${name}`,
    av_session_id: name,
    kind: 'live',
    agent_type: 'agy',
    profile_id: 'agy',
    profile_color: '#1565C0',
    title: name,
    project: 'p',
    project_color: '#1565C0',
    cwd: '/w',
    state: 'idle',
    unread_done: false,
    children: [],
    ...extra,
  };
}

const makeTree = (roots: TreeNode[], extra: Partial<TreeResponse> = {}): TreeResponse => ({
  roots,
  collapsed: [],
  unread_count: 0,
  projects: [],
  synced_at: '',
  ...extra,
});

describe('reordering sibling sessions', () => {
  let target: HTMLDivElement;
  let app: Record<string, unknown> | null = null;
  let posts: Array<{ url: string; body: unknown }>;
  let nextTree: TreeResponse;
  let status: number;

  beforeEach(() => {
    const map = new Map<string, string>();
    vi.stubGlobal('localStorage', {
      getItem: (k: string) => map.get(k) ?? null,
      setItem: (k: string, v: string) => void map.set(k, v),
      removeItem: (k: string) => void map.delete(k),
    });
    posts = [];
    status = 204;
    nextTree = makeTree([]);
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string, init?: RequestInit) => {
        if (init?.method === 'POST' && String(url).includes('/api/tree/reorder')) {
          posts.push({ url: String(url), body: JSON.parse(String(init.body)) });
          return status === 204
            ? new Response(null, { status })
            : new Response(JSON.stringify({ error: 'sessions are not siblings' }), { status });
        }
        const body = String(url).includes('/api/tree') ? nextTree : {};
        return new Response(JSON.stringify(body), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        });
      }),
    );
    target = document.createElement('div');
    document.body.appendChild(target);
    appStore.workspaces = [];
    appStore.activeWorkspaceId = '';
    appStore.typeFilterByScope = {};
    appStore.exitedChildrenScopes = [];
    appStore.projectFilter = '';
    appStore.preferences = { ...DEFAULT_PREFERENCES, shortcuts: { ...DEFAULT_SHORTCUTS } };
    appStore.relationDrop = null;
    appStore.endNodeDrag();
    appStore.authChecking = false;
    appStore.authAuthenticated = true;
    appStore.toastMessage = '';
    appStore.actionError = '';
  });

  afterEach(() => {
    if (app) unmount(app);
    app = null;
    target.remove();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  function show(tree: TreeResponse): void {
    appStore.tree = tree;
    app = mount(TreeSidebar, {
      target,
      props: { onToggleCollapse: () => {}, onResizeWidth: () => {}, onRequestKill: () => {} },
    });
    flushSync();
    for (const row of target.querySelectorAll<HTMLElement>('.tree-row')) {
      row.getBoundingClientRect = () => ({ left: 0, right: 200, top: 100, bottom: 130, width: 200, height: 30 }) as DOMRect;
    }
  }

  const row = (name: string) => target.querySelector<HTMLElement>(`[data-node-key="av:${name}"]`)!;
  const lineOf = (name: string) => row(name).closest('.tree-branch')!.querySelector(':scope > .insert-line');

  function fire(el: Element, type: string, clientY = 115): Event {
    const ev = new Event(type, { bubbles: true, cancelable: true });
    Object.defineProperty(ev, 'clientY', { value: clientY });
    Object.defineProperty(ev, 'dataTransfer', {
      value: { types: [NODE_DRAG_MIME], effectAllowed: 'all', dropEffect: 'none', setData: () => {} },
    });
    el.dispatchEvent(ev);
    flushSync();
    return ev;
  }

  function threeChildren(): TreeNode {
    const child = (name: string, extra: Partial<TreeNode> = {}) => node(name, { parent_node_key: 'av:p', ...extra });
    return node('p', { children: [child('a'), child('b'), child('c')] });
  }

  it('dropping on the edge of a sibling inserts there; the middle still opens the relation dialog', async () => {
    show(makeTree([threeChildren()]));
    nextTree = makeTree([threeChildren()]);
    fire(row('c'), 'dragstart');

    fire(row('a'), 'dragover', 103);
    expect(lineOf('a')?.classList.contains('before')).toBe(true);
    expect(row('a').classList.contains('drop-target')).toBe(false);
    fire(row('a'), 'dragover', 128);
    expect(lineOf('a')?.classList.contains('after')).toBe(true);
    fire(row('a'), 'dragover', 115);
    expect(lineOf('a')).toBeNull();
    expect(row('a').classList.contains('drop-target')).toBe(true);

    // Between b and c is where c already is; the parent only takes relations.
    expect(fire(row('b'), 'dragover', 128).defaultPrevented).toBe(false);
    expect(lineOf('b')).toBeNull();
    fire(row('p'), 'dragover', 101);
    expect(lineOf('p')).toBeNull();

    // The gap between two rows belongs to the row's slot.
    fire(row('a').closest('.tree-row-slot')!, 'drop', 100);
    await vi.waitFor(() => expect(appStore.toastMessage).toBe('已调整顺序'));
    expect(posts).toEqual([
      { url: './api/tree/reorder', body: { node_key: 'av:c', target_key: 'av:a', placement: 'before' } },
    ]);
    expect(appStore.dragSourceNode).toBeNull();
    expect(appStore.relationDrop).toBeNull();

    fire(row('c'), 'dragstart');
    fire(row('a'), 'drop', 115);
    expect(posts).toHaveLength(1);
    expect(appStore.relationDrop?.target.node_key).toBe('av:a');
  });

  it('plain shells can be reordered too', async () => {
    const shell = (name: string) => node(name, { agent_type: 'shell', av_session_id: '', state: 'shell' });
    show(makeTree([shell('x'), shell('y')]));
    expect(row('y').getAttribute('draggable')).toBe('true');
    fire(row('y'), 'dragstart');
    fire(row('x'), 'drop', 112);
    await vi.waitFor(() => expect(posts).toHaveLength(1));
    expect(posts[0].body).toEqual({ node_key: 'av:y', target_key: 'av:x', placement: 'before' });
  });

  it('the menu moves a session past its visible neighbours and resets an arranged group', async () => {
    const root = threeChildren();
    root.children[1].manual_order = true;
    show(makeTree([root]));
    nextTree = makeTree([root]);
    const item = (id: string) => document.querySelector<HTMLButtonElement>(`[data-testid="${id}"]`);
    const open = (name: string) => {
      row(name).dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true }));
      flushSync();
    };

    open('a');
    expect(item('move-up-item')).toBeNull();
    expect(item('reset-order-item')).toBeNull();
    item('move-down-item')!.click();
    await vi.waitFor(() => expect(posts).toHaveLength(1));
    expect(posts[0].body).toEqual({ node_key: 'av:a', target_key: 'av:b', placement: 'after' });

    open('b');
    item('move-up-item')!.click();
    await vi.waitFor(() => expect(posts).toHaveLength(2));
    expect(posts[1].body).toEqual({ node_key: 'av:b', target_key: 'av:a', placement: 'before' });

    open('b');
    item('reset-order-item')!.click();
    await vi.waitFor(() => expect(posts).toHaveLength(3));
    expect(posts[2]).toEqual({ url: './api/tree/reorder/reset', body: { node_key: 'av:b' } });

    open('p');
    expect(item('move-up-item') ?? item('move-down-item') ?? item('reset-order-item')).toBeNull();
  });

  it('reports a refused move and shows the current tree', async () => {
    show(makeTree([threeChildren()]));
    nextTree = makeTree([node('p')]);
    status = 409;
    expect(await appStore.moveSibling('av:c', 'av:a', 'before')).toBe(false);
    flushSync();
    expect(appStore.actionError).toContain('调整顺序失败');
    expect(row('a')).toBeNull();
  });

  it('a destroyed tree of the workspace stays between its live ones', () => {
    const members = ['a', 'b', 'c'].map((k) => ({ member_key: `av:${k}`, av_session_id: k }));
    appStore.workspaces = [
      { id: 'ws', name: 'W', color: '', description: '', sort_order: 0, members, created_at: '', updated_at: '' },
    ];
    appStore.activeWorkspaceId = 'ws';
    show(
      makeTree([node('a', { order_index: 1 }), node('c', { order_index: 3 })], {
        inactive_workspace_trees: [
          { workspace_id: 'ws', tree_key: 'av:b', status: 'retained', root: node('b', { kind: 'ghost', state: 'ghost', order_index: 2 }) },
        ],
      }),
    );
    expect(Array.from(target.querySelectorAll('.node-title'), (e) => e.textContent?.trim())).toEqual(['a', 'b', 'c']);
  });
});
