import type { TreeNode } from '../types';
import { isTreeNodeSelected } from './treeLayout';

/**
 * Moving up / down the sidebar's terminal list (nav_list_prev / nav_list_next), as opposed
 * to nav_back / nav_forward, which walk the visit history.
 *
 * The list is the rows the sidebar shows for the current scope (workspace, or project /
 * type filter): pre-order, parents before their children, so it matches the on-screen
 * top-to-bottom order. Only live terminals are stops; ghost (history-only) rows and rows
 * hidden inside a folded subtree are skipped. Moving past either end wraps around.
 */

interface ListRow {
  node: TreeNode;
  /** False when an ancestor is folded, so the row is not rendered. */
  visible: boolean;
}

function isTerminalRow(node: TreeNode): boolean {
  return node.kind === 'live' && Boolean(node.tmux_session_id);
}

function flattenRows(roots: TreeNode[], foldedKeys: ReadonlySet<string>): ListRow[] {
  const rows: ListRow[] = [];
  const walk = (list: TreeNode[], visible: boolean) => {
    for (const node of list) {
      rows.push({ node, visible });
      if (node.children?.length) {
        walk(node.children, visible && !foldedKeys.has(node.node_key));
      }
    }
  };
  walk(roots, true);
  return rows;
}

/** Live terminals the sidebar currently shows, top to bottom. */
export function listVisibleTerminals(
  roots: TreeNode[],
  foldedKeys: ReadonlySet<string> = new Set(),
): TreeNode[] {
  return flattenRows(roots, foldedKeys)
    .filter((row) => row.visible && isTerminalRow(row.node))
    .map((row) => row.node);
}

/**
 * The terminal `delta` steps (±1) away from the selection in the sidebar list, or null when
 * the list has no other terminal to move to.
 *
 * Without a selection in the list (nothing selected, the selection is outside this scope),
 * moving down starts at the top and moving up at the bottom. A selection that is a ghost row
 * or sits inside a folded subtree still anchors the move: the nearest visible terminal in
 * that direction is chosen.
 */
export function findAdjacentListTerminal(
  roots: TreeNode[],
  foldedKeys: ReadonlySet<string>,
  selectedTmuxSessionID: string,
  selectedNodeKey: string,
  delta: 1 | -1,
): TreeNode | null {
  const rows = flattenRows(roots, foldedKeys);
  const isStop = (row: ListRow) => row.visible && isTerminalRow(row.node);
  const stopCount = rows.reduce((n, row) => n + (isStop(row) ? 1 : 0), 0);
  if (stopCount === 0) return null;

  // Prefer the live terminal match, as resolveSelectedNode does, over a node-key match.
  let current = -1;
  if (selectedTmuxSessionID) {
    current = rows.findIndex(
      (row) => isTerminalRow(row.node) && row.node.tmux_session_id === selectedTmuxSessionID,
    );
  }
  if (current < 0 && selectedNodeKey) {
    current = rows.findIndex((row) =>
      isTreeNodeSelected(row.node, selectedTmuxSessionID, selectedNodeKey),
    );
  }

  if (current < 0) {
    const stops = rows.filter(isStop);
    return (delta > 0 ? stops[0] : stops[stops.length - 1]).node;
  }

  const n = rows.length;
  for (let step = 1; step < n; step++) {
    const row = rows[(((current + delta * step) % n) + n) % n];
    if (isStop(row)) return row.node;
  }
  return null;
}

/**
 * Scrolls the sidebar's tree viewport vertically, only as far as needed, so `row` is fully
 * visible. Used when the selection moves without a click (list / history navigation,
 * jumping to an urgent session). Unlike scrollIntoView it never scrolls horizontally, which
 * would jump around in a deep tree wider than the sidebar.
 */
export function revealTreeRow(row: HTMLElement): void {
  const viewport = row.closest<HTMLElement>('.tree-scroll');
  if (!viewport) return;
  const rowRect = row.getBoundingClientRect();
  const viewRect = viewport.getBoundingClientRect();
  if (rowRect.top < viewRect.top) {
    viewport.scrollTop -= viewRect.top - rowRect.top;
  } else if (rowRect.bottom > viewRect.bottom) {
    viewport.scrollTop += rowRect.bottom - viewRect.bottom;
  }
}
