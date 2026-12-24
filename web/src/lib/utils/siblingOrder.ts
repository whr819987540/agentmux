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

function lowerCodePoint(ch: string): number {
  // Go maps İ to i alone; JavaScript adds a combining dot. No other character differs.
  return ch === 'İ' ? 0x69 : (ch.toLowerCase().codePointAt(0) ?? 0);
}

/** The server's natural order of titles (internal/tree NaturalLess): "proj-2" before "proj-10". */
export function naturalCompare(a: string, b: string): number {
  const as = [...a];
  const bs = [...b];
  const isDigit = (ch: string) => ch >= '0' && ch <= '9';
  const digitsFrom = (chars: string[], from: number) => {
    let to = from;
    while (to < chars.length && isDigit(chars[to])) to += 1;
    return chars.slice(from, to).join('');
  };
  let i = 0;
  let j = 0;
  while (i < as.length && j < bs.length) {
    if (isDigit(as[i]) && isDigit(bs[j])) {
      const da = digitsFrom(as, i);
      const db = digitsFrom(bs, j);
      // Compared as text of equal length: titles hold IDs too long for a number.
      const na = da.replace(/^0+/, '');
      const nb = db.replace(/^0+/, '');
      if (na.length !== nb.length) return na.length - nb.length;
      if (na !== nb) return na < nb ? -1 : 1;
      if (da.length !== db.length) return da.length - db.length;
      i += da.length;
      j += db.length;
      continue;
    }
    const diff = lowerCodePoint(as[i]) - lowerCodePoint(bs[j]);
    if (diff !== 0) return diff;
    i += 1;
    j += 1;
  }
  if (i < as.length || j < bs.length) return i === as.length ? -1 : 1;
  // Same but for case: by code point, as the server compares bytes.
  for (let k = 0; k < as.length; k += 1) {
    const diff = (as[k].codePointAt(0) ?? 0) - (bs[k].codePointAt(0) ?? 0);
    if (diff !== 0) return diff;
  }
  return 0;
}

/**
 * The server's order of siblings (internal/tree compareTreeNodes): arranged ones first, as
 * they are, then the others by title. Sort whole groups that are in the server's order.
 */
function compareSiblings(a: TreeNode, b: TreeNode): number {
  if (Boolean(a.manual_order) !== Boolean(b.manual_order)) return a.manual_order ? -1 : 1;
  if (a.manual_order) return (a.order_index ?? 0) - (b.order_index ?? 0);
  return (
    naturalCompare(a.title || a.tmux_session_name || '', b.title || b.tmux_session_name || '') ||
    naturalCompare(a.node_key, b.node_key)
  );
}

/** Siblings of which some were retitled, in the server's order. */
export function sortSiblings(nodes: TreeNode[]): TreeNode[] {
  return [...nodes].sort(compareSiblings);
}
