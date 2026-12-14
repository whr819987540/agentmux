import { describe, expect, it } from 'vitest';
import type { TreeNode } from '../types';
import {
  BRANCH_BASE_PADDING_PX,
  BRANCH_DOT_OFFSET_PX,
  CHEVRON_CENTER_OFFSET_PX,
  DEEP_INDENT_STEP_PX,
  FULL_INDENT_MAX_DEPTH,
  FULL_INDENT_STEP_PX,
  MIN_ROW_CONTENT_WIDTH_PX,
  ROOT_LEAF_PADDING_PX,
  collectActivePathKeys,
  depthOffsetPx,
  dotLeftPx,
  elbowLeftPx,
  elbowWidthPx,
  findLastActiveChildIndex,
  getChildGuideHighlight,
  guideXPx,
  isTreeNodeSelected,
  maxVisibleDepth,
  rowPaddingLeftPx,
  shouldShowProjectTag,
  treeCanvasMinWidthPx,
} from './treeLayout';

function makeNode(nodeKey: string, overrides: Partial<TreeNode> = {}): TreeNode {
  return {
    node_key: nodeKey,
    kind: 'live',
    agent_type: 'agy',
    profile_id: 'agy4',
    profile_color: '#15803d',
    title: nodeKey,
    project: 'autodl-tmp',
    project_color: '#7c2d12',
    cwd: '/tmp/work',
    state: 'idle',
    unread_done: false,
    children: [],
    ...overrides,
  };
}

describe('treeLayout geometry', () => {
  it('keeps depth-0 leaf flush left while aligning all nested branches and leaves to one column', () => {
    // Depth 0 leaf sits flush left without a chevron spacer
    expect(rowPaddingLeftPx(0, false)).toBe(ROOT_LEAF_PADDING_PX);
    expect(dotLeftPx(0, false)).toBe(ROOT_LEAF_PADDING_PX);

    // Depth 0 branch places chevron at base and dot at BRANCH_DOT_OFFSET_PX
    expect(rowPaddingLeftPx(0, true)).toBe(BRANCH_BASE_PADDING_PX);
    expect(dotLeftPx(0, true)).toBe(BRANCH_DOT_OFFSET_PX);

    // For every nested depth >= 1, sibling branch and leaf dots align identically
    for (let depth = 1; depth <= 8; depth += 1) {
      expect(dotLeftPx(depth, true)).toBe(dotLeftPx(depth, false));
      expect(rowPaddingLeftPx(depth, false)).toBe(dotLeftPx(depth, true));
    }
  });

  it('uses 16px per level through depth 4 and tapers cleanly to 10px from depth 5 onward', () => {
    expect(depthOffsetPx(0)).toBe(0);
    for (let d = 1; d <= FULL_INDENT_MAX_DEPTH; d += 1) {
      expect(dotLeftPx(d, false) - dotLeftPx(d - 1, true)).toBe(FULL_INDENT_STEP_PX);
      expect(dotLeftPx(d, true) - dotLeftPx(d - 1, true)).toBe(FULL_INDENT_STEP_PX);
    }

    for (let d = FULL_INDENT_MAX_DEPTH + 1; d <= 8; d += 1) {
      expect(dotLeftPx(d, false) - dotLeftPx(d - 1, true)).toBe(DEEP_INDENT_STEP_PX);
      expect(dotLeftPx(d, true) - dotLeftPx(d - 1, true)).toBe(DEEP_INDENT_STEP_PX);
    }
  });

  it('positions vertical guide columns and horizontal elbows without overlap or chevron collision', () => {
    expect(guideXPx(0)).toBe(CHEVRON_CENTER_OFFSET_PX);
    expect(elbowLeftPx(0)).toBe(0);
    expect(elbowWidthPx(0, false)).toBe(0);

    for (let depth = 1; depth <= 8; depth += 1) {
      const parentGuide = guideXPx(depth - 1);
      // Elbow begins 1px right of the vertical guide stem (prevents corner alpha double-darkening)
      expect(elbowLeftPx(depth)).toBe(parentGuide + 1);

      // Branch elbow reaches cleanly up to chevron box without colliding
      const branchChevronLeft = rowPaddingLeftPx(depth, true);
      expect(branchChevronLeft).toBeGreaterThan(parentGuide);
      const branchElbowW = elbowWidthPx(depth, true);
      expect(branchElbowW).toBeGreaterThanOrEqual(4);
      expect(elbowLeftPx(depth) + branchElbowW).toBeLessThanOrEqual(branchChevronLeft + 1);

      // Leaf elbow reaches toward the aligned status dot with a crisp breathing gap
      const leafDotLeft = dotLeftPx(depth, false);
      const leafElbowW = elbowWidthPx(depth, false);
      expect(leafElbowW).toBeGreaterThan(branchElbowW);
      expect(elbowLeftPx(depth) + leafElbowW).toBe(leafDotLeft - 4);
    }
  });
});

describe('treeLayout active ancestor path', () => {
  it('collects only the selected node and its ancestors across multiple roots', () => {
    const selectedLeaf = makeNode('leaf-sel', { tmux_session_id: '$42' });
    const siblingLeaf = makeNode('leaf-sib', { tmux_session_id: '$43' });
    const branchB = makeNode('branch-b', { children: [selectedLeaf] });
    const branchA = makeNode('branch-a', { children: [siblingLeaf] });
    const root1 = makeNode('root-1', { children: [branchA, branchB] });
    const root2 = makeNode('root-2', { children: [makeNode('other-child')] });

    expect(isTreeNodeSelected(selectedLeaf, '$42', '')).toBe(true);
    expect(isTreeNodeSelected(siblingLeaf, '$42', '')).toBe(false);

    const active = collectActivePathKeys([root1, root2], '$42', '');
    expect([...active].sort()).toEqual(['branch-b', 'leaf-sel', 'root-1']);
  });

  it('highlights vertical stems down to the active child without lighting unselected sibling elbows or lower stems', () => {
    const c0 = makeNode('c0');
    const c1 = makeNode('c1');
    const c2 = makeNode('c2');
    const children = [c0, c1, c2];
    const activePath = new Set(['root', 'c1', 'c1-grandchild']);

    const lastIdx = findLastActiveChildIndex(children, activePath);
    expect(lastIdx).toBe(1);

    // Older sibling above active child: vertical stem passes through active, elbow stays muted
    expect(getChildGuideHighlight(0, lastIdx, 'c0', activePath)).toEqual({
      upperStemActive: true,
      elbowActive: false,
      lowerStemActive: true,
    });

    // Active child itself: upper stem + elbow active, lower stem stops being active
    expect(getChildGuideHighlight(1, lastIdx, 'c1', activePath)).toEqual({
      upperStemActive: true,
      elbowActive: true,
      lowerStemActive: false,
    });

    // Younger sibling below active child: completely muted
    expect(getChildGuideHighlight(2, lastIdx, 'c2', activePath)).toEqual({
      upperStemActive: false,
      elbowActive: false,
      lowerStemActive: false,
    });
  });

  it('returns muted guides when no child is on the active path', () => {
    const children = [makeNode('c0'), makeNode('c1')];
    const activePath = new Set(['parent']);
    const lastIdx = findLastActiveChildIndex(children, activePath);
    expect(lastIdx).toBe(-1);
    expect(getChildGuideHighlight(0, lastIdx, 'c0', activePath)).toEqual({
      upperStemActive: false,
      elbowActive: false,
      lowerStemActive: false,
    });
  });
});

describe('treeLayout project tag inheritance', () => {
  it('shows tag on roots and cross-project children, omits repeated tag on same-project children', () => {
    // Root always shows its project tag
    expect(
      shouldShowProjectTag({
        showProjectTags: true,
        project: 'autodl_tmp',
        parentProject: '',
        depth: 0,
        projectFilter: '',
        hasActiveWorkspace: false,
      }),
    ).toBe(true);

    // Child with different project shows its tag
    expect(
      shouldShowProjectTag({
        showProjectTags: true,
        project: 'autodl-tmp',
        parentProject: 'autodl_tmp',
        depth: 1,
        projectFilter: '',
        hasActiveWorkspace: false,
      }),
    ).toBe(true);

    // Child with same project as parent omits repeated tag
    expect(
      shouldShowProjectTag({
        showProjectTags: true,
        project: 'autodl-tmp',
        parentProject: 'autodl-tmp',
        depth: 2,
        projectFilter: '',
        hasActiveWorkspace: false,
      }),
    ).toBe(false);

    // Child whose parent had no project still shows its own tag
    expect(
      shouldShowProjectTag({
        showProjectTags: true,
        project: 'autodl-tmp',
        parentProject: '',
        depth: 2,
        projectFilter: '',
        hasActiveWorkspace: false,
      }),
    ).toBe(true);

    // Global/scope toggle off or non-workspace project filter hides tag
    expect(
      shouldShowProjectTag({
        showProjectTags: false,
        project: 'autodl-tmp',
        parentProject: 'other',
        depth: 1,
        projectFilter: '',
        hasActiveWorkspace: false,
      }),
    ).toBe(false);
    expect(
      shouldShowProjectTag({
        showProjectTags: true,
        project: 'autodl-tmp',
        parentProject: '',
        depth: 0,
        projectFilter: 'autodl-tmp',
        hasActiveWorkspace: false,
      }),
    ).toBe(false);
    expect(
      shouldShowProjectTag({
        showProjectTags: true,
        project: 'autodl-tmp',
        parentProject: 'other',
        depth: 1,
        projectFilter: 'autodl-tmp',
        hasActiveWorkspace: true,
      }),
    ).toBe(true);
  });
});

describe('treeLayout deep canvas horizontal scroll sizing', () => {
  it('returns 0 for flat roots and expands cleanly with deepest visible level', () => {
    const flatRoots = [makeNode('r1'), makeNode('r2')];
    expect(maxVisibleDepth(flatRoots)).toBe(0);
    expect(treeCanvasMinWidthPx(flatRoots)).toBe(0);

    // Build a 7-level chain (depth 0..6)
    let deep = makeNode('d6');
    for (let d = 5; d >= 0; d -= 1) {
      deep = makeNode(`d${d}`, { children: [deep] });
    }
    expect(maxVisibleDepth([deep])).toBe(6);
    expect(treeCanvasMinWidthPx([deep])).toBe(dotLeftPx(6, false) + MIN_ROW_CONTENT_WIDTH_PX);

    // Collapsing depth 2 trims visible depth and canvas width immediately
    const collapsed = new Set(['d2']);
    expect(maxVisibleDepth([deep], collapsed)).toBe(2);
    expect(treeCanvasMinWidthPx([deep], collapsed)).toBe(
      dotLeftPx(2, false) + MIN_ROW_CONTENT_WIDTH_PX,
    );
  });
});
