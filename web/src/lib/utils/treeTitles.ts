import type { SseSessionTitle, TreeNode, TreeResponse } from '../types';
import { sortSiblings } from './siblingOrder';

/**
 * R4F-25: applies a `titles_changed` event to the tree: retitles the sessions and puts their
 * siblings into the order the server's next tree has, so no /api/tree request is needed.
 * Unchanged subtrees keep their references.
 *
 * `settled` is false when the result may differ from the server's tree, which then has to be
 * fetched: a session is not in this tree, or only the server knows its place.
 */
export function applyTitlesToTree(
  tree: TreeResponse,
  titles: SseSessionTitle[],
): { tree: TreeResponse; settled: boolean } {
  const byTmux = new Map(titles.map((t) => [t.tmux_session_id, t]));
  const byKey = new Map(titles.map((t) => [t.node_key, t]));
  const found = new Set<SseSessionTitle>();
  let rootsRetitled = false;
  let placesKnown = true;

  const titleOf = (node: TreeNode): string => {
    if (node.kind !== 'live') {
      // A collapsed session with live descendants is shown among them as well.
      return (node.collapsed && byKey.get(node.node_key)?.title) || node.title;
    }
    const t = byTmux.get(node.tmux_session_id ?? '');
    if (!t || t.tmux_created_at !== node.tmux_created_at) return node.title;
    found.add(t);
    return t.title;
  };

  const patch = (nodes: TreeNode[], sorted: boolean): TreeNode[] => {
    let changed = false;
    let retitled = false;
    const next = nodes.map((node) => {
      const title = titleOf(node);
      const children = node.children?.length ? patch(node.children, true) : node.children;
      if (title === node.title && children === node.children) return node;
      changed = true;
      if (title !== node.title) {
        retitled = true;
        if (sharesManualPlace(node, nodes)) placesKnown = false;
      }
      return { ...node, title, children };
    });
    if (!changed) return nodes;
    if (retitled && nodes === tree.roots) rootsRetitled = true;
    return retitled && sorted ? sortSiblings(next) : next;
  };

  const roots = patch(tree.roots, true);
  const collapsed = patch(tree.collapsed, false); // ordered by tmux name
  const settled = placesKnown && found.size === byTmux.size;
  if (roots === tree.roots && collapsed === tree.collapsed) return { tree, settled };
  const next = { ...tree, roots, collapsed };
  return { tree: rootsRetitled ? renumberRoots(next) : next, settled };
}

/** Two terminals in one conversation can share a manual position: their titles then decide. */
function sharesManualPlace(node: TreeNode, siblings: TreeNode[]): boolean {
  return Boolean(
    node.manual_order &&
      node.av_session_id &&
      siblings.some((s) => s !== node && s.manual_order && s.av_session_id === node.av_session_id),
  );
}

/** Numbers all top-level trees anew: the exited ones of workspaces are placed among them. */
function renumberRoots(tree: TreeResponse): TreeResponse {
  const inactive = tree.inactive_workspace_trees ?? [];
  const all = [...tree.roots, ...inactive.map((t) => t.root)];
  if (all.some((n) => !n.order_index)) return tree;
  const index = new Map(sortSiblings(all).map((n, i) => [n, i + 1]));
  const renumbered = (n: TreeNode): TreeNode =>
    n.order_index === index.get(n) ? n : { ...n, order_index: index.get(n) };
  return {
    ...tree,
    roots: tree.roots.map(renumbered),
    ...(inactive.length > 0 && {
      inactive_workspace_trees: inactive.map((t) => ({ ...t, root: renumbered(t.root) })),
    }),
  };
}
