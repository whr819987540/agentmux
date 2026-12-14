import type { TreeNode } from '../types';

/** Flush-left padding for top-level (depth 0) leaf sessions without children. */
export const ROOT_LEAF_PADDING_PX = 6;

/** Base left padding before the disclosure chevron on branch rows at depth 0. */
export const BRANCH_BASE_PADDING_PX = 2;

/** Horizontal center of the 12px chevron button at depth 0 (2 + 12 / 2). */
export const CHEVRON_CENTER_OFFSET_PX = 8;

/**
 * Horizontal position of the status dot on a depth-0 branch row:
 * BRANCH_BASE_PADDING_PX (2) + chevron width (12) + margin-right (-2) + flex gap (5) = 17px.
 * Every nested row (depth >= 1), whether branch or leaf, aligns its status dot to
 * BRANCH_DOT_OFFSET_PX + depthOffsetPx(depth) so siblings share one vertical column.
 */
export const BRANCH_DOT_OFFSET_PX = 17;

/** Full indent increment per level for depths 1..FULL_INDENT_MAX_DEPTH. */
export const FULL_INDENT_STEP_PX = 16;

/** Last depth that uses FULL_INDENT_STEP_PX before tapering for deep nesting. */
export const FULL_INDENT_MAX_DEPTH = 4;

/** Tapered indent increment per level for depths > FULL_INDENT_MAX_DEPTH. */
export const DEEP_INDENT_STEP_PX = 10;

/** Minimum content budget preserved to the right of the status dot before horizontal scroll engages. */
export const MIN_ROW_CONTENT_WIDTH_PX = 180;

/** Cumulative horizontal indent offset (in px) relative to depth 0. */
export function depthOffsetPx(depth: number): number {
  if (depth <= 0) return 0;
  if (depth <= FULL_INDENT_MAX_DEPTH) {
    return depth * FULL_INDENT_STEP_PX;
  }
  return (
    FULL_INDENT_MAX_DEPTH * FULL_INDENT_STEP_PX +
    (depth - FULL_INDENT_MAX_DEPTH) * DEEP_INDENT_STEP_PX
  );
}

/** X coordinate (in px) of the vertical guide line dropped beneath a branch node at `depth`. */
export function guideXPx(depth: number): number {
  return CHEVRON_CENTER_OFFSET_PX + depthOffsetPx(Math.max(0, depth));
}

/** Left padding (in px) for a `.tree-row` at `depth`. */
export function rowPaddingLeftPx(depth: number, hasChildren: boolean): number {
  if (depth <= 0) {
    return hasChildren ? BRANCH_BASE_PADDING_PX : ROOT_LEAF_PADDING_PX;
  }
  const offset = depthOffsetPx(depth);
  return (hasChildren ? BRANCH_BASE_PADDING_PX : BRANCH_DOT_OFFSET_PX) + offset;
}

/** X coordinate (in px) where the row's status dot begins. */
export function dotLeftPx(depth: number, hasChildren: boolean): number {
  if (depth <= 0 && !hasChildren) {
    return ROOT_LEAF_PADDING_PX;
  }
  return BRANCH_DOT_OFFSET_PX + depthOffsetPx(Math.max(0, depth));
}

/** Starting X coordinate (in px) of the horizontal elbow arm (1px right of the vertical stem to avoid corner overlap). */
export function elbowLeftPx(depth: number): number {
  if (depth <= 0) return 0;
  return guideXPx(depth - 1) + 1;
}

/** Width (in px) of the horizontal elbow arm connecting a child row to its parent's vertical guide. */
export function elbowWidthPx(depth: number, hasChildren: boolean): number {
  if (depth <= 0) return 0;
  const startX = elbowLeftPx(depth);
  const padLeft = rowPaddingLeftPx(depth, hasChildren);
  const targetX = hasChildren ? padLeft + 1 : padLeft - 4;
  return Math.max(3, targetX - startX);
}

/** Whether a tree node is currently selected. */
export function isTreeNodeSelected(
  node: Pick<TreeNode, 'kind' | 'tmux_session_id' | 'node_key'>,
  selectedTmuxSessionID: string,
  selectedNodeKey: string,
): boolean {
  return (
    (node.kind === 'live' &&
      Boolean(node.tmux_session_id) &&
      node.tmux_session_id === selectedTmuxSessionID) ||
    (Boolean(selectedNodeKey) && node.node_key === selectedNodeKey)
  );
}

/**
 * Collects every `node_key` on the ancestry path from any root down to the selected node(s),
 * inclusive of both the selected node and all of its ancestors.
 */
export function collectActivePathKeys(
  roots: readonly TreeNode[],
  selectedTmuxSessionID: string,
  selectedNodeKey: string,
): Set<string> {
  const active = new Set<string>();
  if (!selectedTmuxSessionID && !selectedNodeKey) {
    return active;
  }
  const walk = (node: TreeNode): boolean => {
    let onPath = isTreeNodeSelected(node, selectedTmuxSessionID, selectedNodeKey);
    for (const child of node.children ?? []) {
      if (walk(child)) {
        onPath = true;
      }
    }
    if (onPath) {
      active.add(node.node_key);
    }
    return onPath;
  };
  for (const root of roots) {
    walk(root);
  }
  return active;
}

/** R3-H-06: returns `prev` when `next` holds the same keys, so unchanged sets keep one identity. */
export function reuseKeySet(prev: ReadonlySet<string>, next: ReadonlySet<string>): ReadonlySet<string> {
  if (prev.size !== next.size) return next;
  for (const key of next) {
    if (!prev.has(key)) return next;
  }
  return prev;
}

/** Index of the last direct child in `children` that lies on the active selection path, or -1. */
export function findLastActiveChildIndex(
  children: readonly TreeNode[],
  activePathKeys: ReadonlySet<string>,
): number {
  for (let i = children.length - 1; i >= 0; i -= 1) {
    if (activePathKeys.has(children[i].node_key)) {
      return i;
    }
  }
  return -1;
}

export interface ChildGuideHighlight {
  /** Vertical segment from top of row slot down to (and including) the elbow junction. */
  upperStemActive: boolean;
  /** Horizontal elbow arm pointing into this child row. */
  elbowActive: boolean;
  /** Vertical continuation below the elbow junction toward younger siblings. */
  lowerStemActive: boolean;
}

/**
 * Computes which connector segments of child `childIndex` should render in the active accent color
 * so the highlighted path flows continuously from root to selected node without lighting up
 * unselected sibling branches or segments below the active child.
 */
export function getChildGuideHighlight(
  childIndex: number,
  lastActiveChildIndex: number,
  childNodeKey: string,
  activePathKeys: ReadonlySet<string>,
): ChildGuideHighlight {
  const hasActiveSibling = lastActiveChildIndex >= 0;
  return {
    upperStemActive: hasActiveSibling && childIndex <= lastActiveChildIndex,
    elbowActive: activePathKeys.has(childNodeKey),
    lowerStemActive: hasActiveSibling && childIndex < lastActiveChildIndex,
  };
}

export interface ProjectTagVisibilityOptions {
  showProjectTags: boolean;
  project?: string;
  parentProject?: string;
  depth: number;
  projectFilter: string;
  hasActiveWorkspace: boolean;
}

/**
 * Determines whether a tree row should show its trailing project badge.
 * Children whose project matches their direct parent omit the repeated badge to preserve title space,
 * while roots and cross-project branches display it.
 */
export function shouldShowProjectTag(opts: ProjectTagVisibilityOptions): boolean {
  if (!opts.showProjectTags) return false;
  const project = opts.project?.trim() ?? '';
  if (!project) return false;
  if (opts.projectFilter && !opts.hasActiveWorkspace) return false;
  if (opts.depth > 0) {
    const parent = opts.parentProject?.trim() ?? '';
    if (parent && parent === project) return false;
  }
  return true;
}

/** Deepest currently visible nesting depth across `roots`, respecting `collapsedKeys`. */
export function maxVisibleDepth(
  roots: readonly TreeNode[],
  collapsedKeys?: ReadonlySet<string>,
): number {
  let maxDepth = 0;
  const walk = (node: TreeNode, depth: number): void => {
    if (depth > maxDepth) {
      maxDepth = depth;
    }
    if (collapsedKeys?.has(node.node_key)) {
      return;
    }
    for (const child of node.children ?? []) {
      walk(child, depth + 1);
    }
  };
  for (const root of roots) {
    walk(root, 0);
  }
  return maxDepth;
}

/**
 * Minimum inner canvas width (in px) for the tree scroll area so deep nesting triggers clean
 * horizontal scrolling instead of crushing titles. Returns 0 for flat (depth 0) lists so
 * normal views never force horizontal overflow.
 */
export function treeCanvasMinWidthPx(
  roots: readonly TreeNode[],
  collapsedKeys?: ReadonlySet<string>,
): number {
  const deepest = maxVisibleDepth(roots, collapsedKeys);
  if (deepest <= 0) return 0;
  return dotLeftPx(deepest, false) + MIN_ROW_CONTENT_WIDTH_PX;
}
