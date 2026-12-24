import { readFileSync } from 'node:fs';
import { describe, expect, it } from 'vitest';
import type { SseSessionTitle, TreeNode, TreeResponse } from '../types';
import { naturalCompare } from './siblingOrder';
import { applyTitlesToTree } from './treeTitles';

interface Fixture {
  natural_order: string[];
  titles: SseSessionTitle[];
  before: { roots: TreeNode[]; inactive: TreeNode[] };
  after: {
    roots: string[];
    root_indexes: number[];
    inactive_indexes: number[];
    children: Record<string, string[]>;
  };
}

/** The server's own tests check that this is the order it uses. */
const fixture = JSON.parse(
  readFileSync('../internal/tree/testdata/title_order.json', 'utf8'),
) as Fixture;

function response(roots: TreeNode[], extra: Partial<TreeResponse> = {}): TreeResponse {
  return { roots, collapsed: [], unread_count: 0, projects: [], synced_at: '', ...extra };
}

function live(id: number, title: string, extra: Partial<TreeNode> = {}): TreeNode {
  return {
    node_key: `tmux:$${id}:${id}`,
    kind: 'live',
    title,
    tmux_session_id: `$${id}`,
    tmux_created_at: id,
    children: [],
    ...extra,
  } as unknown as TreeNode;
}

function named(id: number, title: string): SseSessionTitle {
  return { node_key: `tmux:$${id}:${id}`, tmux_session_id: `$${id}`, tmux_created_at: id, title };
}

const keys = (nodes: TreeNode[]) => nodes.map((n) => n.node_key);

describe('R4F-25: titles_changed', () => {
  it('orders titles as the server does', () => {
    const order = fixture.natural_order;
    for (let i = 0; i < order.length; i += 1) {
      for (let j = 0; j < order.length; j += 1) {
        const got = Math.sign(naturalCompare(order[i], order[j]));
        expect(got, `${order[i]} / ${order[j]}`).toBe(Math.sign(i - j));
      }
    }
  });

  it('gives the tree the server would send: titles, sibling order, places among exited trees', () => {
    const { before, after, titles } = structuredClone(fixture);
    const tree = response(before.roots, {
      collapsed: [
        live(9, 'hidden', { node_key: 'av:agy:hid', collapsed: true }),
        live(8, 'aaa', { collapsed: true }),
      ],
      inactive_workspace_trees: before.inactive.map((root) => ({
        workspace_id: 'ws',
        tree_key: root.node_key,
        status: 'retained',
        root,
      })),
    });
    const original = structuredClone(tree);
    const { tree: next, settled } = applyTitlesToTree(tree, titles);

    expect(settled).toBe(true);
    expect(tree).toEqual(original);
    expect(keys(next.roots)).toEqual(after.roots);
    expect(next.roots.map((n) => n.order_index)).toEqual(after.root_indexes);
    expect(next.inactive_workspace_trees?.map((t) => t.root.order_index)).toEqual(
      after.inactive_indexes,
    );
    const byKey = new Map<string, TreeNode>();
    const walk = (nodes: TreeNode[]) => {
      for (const n of nodes) {
        byKey.set(n.node_key, n);
        walk(n.children ?? []);
      }
    };
    walk(next.roots);
    for (const [key, children] of Object.entries(after.children)) {
      expect(keys(byKey.get(key)?.children ?? []), key).toEqual(children);
    }
    for (const t of titles) expect(byKey.get(t.node_key)?.title).toBe(t.title);
    // The collapsed list is ordered by tmux name: a title never moves it.
    expect(next.collapsed.map((n) => n.title)).toEqual(['hidden, renamed', 'aaa']);
  });

  it('keeps the references of what did not change', () => {
    const tree = response([
      live(1, 'a', { children: [live(2, 'b')] }),
      live(3, 'c', { children: [live(4, 'd')] }),
    ]);
    const { tree: next } = applyTitlesToTree(tree, [named(4, 'e')]);
    expect(next.roots[0]).toBe(tree.roots[0]);
    expect(next.roots[1]).not.toBe(tree.roots[1]);
    expect(next.collapsed).toBe(tree.collapsed);
    expect(applyTitlesToTree(tree, [named(4, 'd')]).tree).toBe(tree);
  });

  it('asks for the tree when a session is not in it, or only the server knows its place', () => {
    const tree = response([live(1, 'a')]);
    expect(applyTitlesToTree(tree, [named(7, 'x')])).toEqual({ tree, settled: false });
    // `$1` of an earlier tmux server.
    const reused = { ...named(1, 'x'), tmux_created_at: 99 };
    expect(applyTitlesToTree(tree, [reused])).toEqual({ tree, settled: false });

    // A manual position is found by conversation too, so two terminals can share one.
    const twice = response([
      live(1, 'a', { av_session_id: 'agy:x', manual_order: true }),
      live(2, 'b', { av_session_id: 'agy:x', manual_order: true }),
    ]);
    expect(applyTitlesToTree(twice, [named(1, 'z')]).settled).toBe(false);
    const arranged = response([
      live(1, 'a', { manual_order: true }),
      live(2, 'b', { manual_order: true }),
    ]);
    const res = applyTitlesToTree(arranged, [named(1, 'z')]);
    expect(res.settled).toBe(true);
    expect(res.tree.roots.map((n) => n.title)).toEqual(['z', 'b']);
  });
});
