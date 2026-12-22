import type { SiblingPlacement } from '../api';
import type { TreeNode } from '../types';

/** Where a dragged row would land on the row under the pointer; 'on' opens the relation dialog. */
export type RowDropZone = SiblingPlacement | 'on' | '';

/** Share of the row height at its top / bottom edge that means "insert here", not "onto". */
const EDGE_RATIO = 0.3;

export function areSiblings(a: TreeNode, b: TreeNode): boolean {
  return a.node_key !== b.node_key && (a.parent_node_key ?? '') === (b.parent_node_key ?? '');
}

/**
 * Picks the drop zone from the pointer's place on the row (0 = top edge, 1 = bottom edge).
 * Rows that only accept one kind of drop give it the whole row.
 */
export function rowDropZone(ratio: number, canReorder: boolean, canRelate: boolean): RowDropZone {
  if (!canReorder) return canRelate ? 'on' : '';
  const edge = canRelate ? EDGE_RATIO : 0.5;
  if (ratio < edge) return 'before';
  if (ratio >= 1 - edge) return 'after';
  return 'on';
}

/**
 * One list of a workspace's live and exited trees in the server's order, so destroying a
 * whole tree leaves it in place. Servers without order_index: exited trees come last.
 */
export function mergeRootsByOrder(active: TreeNode[], inactive: TreeNode[]): TreeNode[] {
  if (inactive.length === 0) return active;
  const all = [...active, ...inactive];
  if (all.some((n) => !n.order_index)) return all;
  return all.sort((a, b) => (a.order_index ?? 0) - (b.order_index ?? 0));
}
