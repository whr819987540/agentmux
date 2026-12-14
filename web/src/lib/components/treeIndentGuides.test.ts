import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { DEFAULT_PREFERENCES, appStore } from '../stores/app.svelte';
import type { TreeNode } from '../types';
import { DEFAULT_SHORTCUTS } from '../utils/shortcuts';
import { dotLeftPx, MIN_ROW_CONTENT_WIDTH_PX } from '../utils/treeLayout';
import TreeSidebar from './TreeSidebar.svelte';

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

describe('TreeSidebar & TreeNodeItem indentation, ├─/└─ guides, active ancestry & project inheritance', () => {
  let target: HTMLDivElement;
  const mounted: Array<Record<string, unknown>> = [];

  function mountSidebar() {
    const comp = mount(TreeSidebar, {
      target,
      props: {
        width: 320,
        collapsed: false,
        onToggleCollapse: () => {},
        onResizeWidth: () => {},
        onRequestKill: () => {},
      },
    });
    mounted.push(comp);
    flushSync();
    return comp;
  }

  function findRowSlotByTitle(title: string): HTMLElement {
    const titleEl = Array.from(target.querySelectorAll<HTMLElement>('.node-title')).find(
      (el) => el.textContent?.trim() === title,
    );
    if (!titleEl) {
      throw new Error(`Row with title "${title}" not found`);
    }
    return titleEl.closest<HTMLElement>('.tree-row-slot')!;
  }

  function findBranchByTitle(title: string): HTMLElement {
    return findRowSlotByTitle(title).closest<HTMLElement>('.tree-branch')!;
  }

  beforeEach(() => {
    target = document.createElement('div');
    document.body.appendChild(target);

    appStore.tree = {
      roots: [],
      collapsed: [],
      unread_count: 0,
      projects: [],
      synced_at: '',
    };
    appStore.workspaces = [];
    appStore.activeWorkspaceId = '';
    appStore.typeFilter = 'all';
    appStore.projectFilter = '';
    appStore.selectedTmuxSessionID = '';
    appStore.selectedNodeKey = '';
    appStore.preferences = {
      ...DEFAULT_PREFERENCES,
      shortcuts: { ...DEFAULT_SHORTCUTS },
    };
    appStore.hiddenProjectTagScopes = [];
  });

  afterEach(() => {
    while (mounted.length > 0) {
      const comp = mounted.pop();
      if (comp) {
        try {
          unmount(comp);
        } catch {
          // already unmounted
        }
      }
    }
    target.remove();
  });

  it('keeps depth-0 leaf flush left, indents 16px per level, aligns sibling branches/leaves, and omits inherited project tags', () => {
    const standaloneRoot = makeNode('root-leaf', {
      title: 'Standalone Root',
      project: 'alpha',
    });

    const d4Selected = makeNode('d4-leaf', {
      title: 'Review Local',
      tmux_session_id: '$5',
      project: 'autodl-tmp',
    });
    const d3Branch = makeNode('d3-branch', {
      title: 'Dynamic Prefill',
      tmux_session_id: '$4',
      project: 'autodl-tmp',
      children: [d4Selected],
    });
    const d3LeafSibling = makeNode('d3-leaf', {
      title: 'Review DB',
      tmux_session_id: '$6',
      project: 'autodl-tmp',
    });
    const d2Branch = makeNode('d2-branch', {
      title: 'Handoff Prefill',
      tmux_session_id: '$3',
      project: 'autodl-tmp',
      children: [d3Branch, d3LeafSibling],
    });
    const d2LeafCrossProj = makeNode('d2-cross', {
      title: 'Stage 2 Infra',
      tmux_session_id: '$7',
      project: 'agentmux',
    });
    const d1Branch = makeNode('d1-branch', {
      title: 'Rec Session',
      tmux_session_id: '$2',
      project: 'autodl-tmp',
      children: [d2Branch, d2LeafCrossProj],
    });
    const d0Branch = makeNode('d0-branch', {
      title: 'Cloud Transmission',
      tmux_session_id: '$1',
      project: 'autodl_tmp',
      children: [d1Branch],
    });

    appStore.tree = {
      roots: [standaloneRoot, d0Branch],
      collapsed: [],
      unread_count: 0,
      projects: ['alpha', 'autodl_tmp', 'autodl-tmp', 'agentmux'],
      synced_at: '',
    };

    mountSidebar();

    // Depth-0 standalone leaf is flush-left (6px); depth-0 branch chevron starts at 2px
    expect(findRowSlotByTitle('Standalone Root').querySelector<HTMLElement>('.tree-row')!.style.paddingLeft).toBe('6px');
    expect(findRowSlotByTitle('Cloud Transmission').querySelector<HTMLElement>('.tree-row')!.style.paddingLeft).toBe('2px');

    // Sibling branch & leaf at depth 3 align their dots to the exact same column (dotLeftPx(3) = 65px)
    const d3BranchRow = findRowSlotByTitle('Dynamic Prefill').querySelector<HTMLElement>('.tree-row')!;
    const d3LeafRow = findRowSlotByTitle('Review DB').querySelector<HTMLElement>('.tree-row')!;
    expect(d3BranchRow.style.paddingLeft).toBe('50px'); // chevron 15px -> dot at 65px
    expect(d3LeafRow.style.paddingLeft).toBe('65px'); // dot directly at 65px

    // Depth-4 leaf shifts a full 16px from depth-3 parent (65px -> 81px)
    const d4Row = findRowSlotByTitle('Review Local').querySelector<HTMLElement>('.tree-row')!;
    expect(d4Row.style.paddingLeft).toBe('81px');

    // Project tag inheritance:
    // - Standalone Root (d0, alpha): shown
    // - Cloud Transmission (d0, autodl_tmp): shown
    // - Rec Session (d1, autodl-tmp != autodl_tmp): shown
    // - Handoff Prefill / Dynamic Prefill / Review Local / Review DB (same 'autodl-tmp' as parent): omitted!
    // - Stage 2 Infra (d2, 'agentmux' != 'autodl-tmp'): shown!
    const hasTag = (title: string) =>
      findRowSlotByTitle(title).querySelector('.project-tag') !== null;

    expect(hasTag('Standalone Root')).toBe(true);
    expect(hasTag('Cloud Transmission')).toBe(true);
    expect(hasTag('Rec Session')).toBe(true);
    expect(hasTag('Handoff Prefill')).toBe(false);
    expect(hasTag('Dynamic Prefill')).toBe(false);
    expect(hasTag('Review Local')).toBe(false);
    expect(hasTag('Review DB')).toBe(false);
    expect(hasTag('Stage 2 Infra')).toBe(true);
  });

  it('draws exact ├─/└─ guides with no dangling lower stem on last children and highlights only the active ancestry path', () => {
    const c1Child = makeNode('c1-child', { title: 'C1 Child', tmux_session_id: '$11' });
    const c1 = makeNode('c1', { title: 'Child 1', tmux_session_id: '$1', children: [c1Child] });
    const c2Child = makeNode('c2-child', { title: 'C2 Selected Leaf', tmux_session_id: '$21' });
    const c2 = makeNode('c2', { title: 'Child 2', tmux_session_id: '$2', children: [c2Child] });
    const c3Child = makeNode('c3-child', { title: 'C3 Last Sub', tmux_session_id: '$31' });
    const c3 = makeNode('c3', { title: 'Child 3 Last', tmux_session_id: '$3', children: [c3Child] });
    const root = makeNode('root', { title: 'Root', tmux_session_id: '$0', children: [c1, c2, c3] });

    appStore.tree = {
      roots: [root],
      collapsed: [],
      unread_count: 0,
      projects: ['autodl-tmp'],
      synced_at: '',
    };
    appStore.selectedTmuxSessionID = '$21';
    appStore.selectedNodeKey = 'c2-child';

    mountSidebar();

    // Child 1 (older sibling above active branch Child 2):
    // vertical stem + passthrough are active, elbow into Child 1 itself is NOT active
    const c1Slot = findRowSlotByTitle('Child 1');
    const c1Branch = findBranchByTitle('Child 1');
    expect(c1Slot.querySelector('.guide-stem-upper')!.classList.contains('active')).toBe(true);
    expect(c1Slot.querySelector('.guide-stem-lower')!.classList.contains('active')).toBe(true);
    expect(c1Slot.querySelector('.guide-elbow')!.classList.contains('active')).toBe(false);
    const c1Passthrough = c1Branch.querySelector(':scope > .tree-subtree > .guide-stem-passthrough');
    expect(c1Passthrough).not.toBeNull();
    expect(c1Passthrough!.classList.contains('active')).toBe(true);

    // Child 2 (active ancestor branch):
    // upper stem + elbow are active, lower stem + passthrough (toward unselected Child 3) are muted
    const c2Slot = findRowSlotByTitle('Child 2');
    const c2Branch = findBranchByTitle('Child 2');
    expect(c2Slot.querySelector('.guide-stem-upper')!.classList.contains('active')).toBe(true);
    expect(c2Slot.querySelector('.guide-elbow')!.classList.contains('active')).toBe(true);
    expect(c2Slot.querySelector('.guide-stem-lower')!.classList.contains('active')).toBe(false);
    const c2Passthrough = c2Branch.querySelector(':scope > .tree-subtree > .guide-stem-passthrough');
    expect(c2Passthrough).not.toBeNull();
    expect(c2Passthrough!.classList.contains('active')).toBe(false);
    // Ancestor chevron buttons on Root and Child 2 get active-ancestor highlight
    expect(findRowSlotByTitle('Root').querySelector('.chevron-btn')!.classList.contains('active-ancestor')).toBe(true);
    expect(c2Slot.querySelector('.chevron-btn')!.classList.contains('active-ancestor')).toBe(true);
    expect(c1Slot.querySelector('.chevron-btn')!.classList.contains('active-ancestor')).toBe(false);

    // Selected leaf under Child 2 (last child): active upper stem + active elbow, NO lower stem
    const selSlot = findRowSlotByTitle('C2 Selected Leaf');
    expect(selSlot.querySelector('.guide-stem-upper')!.classList.contains('active')).toBe(true);
    expect(selSlot.querySelector('.guide-elbow')!.classList.contains('active')).toBe(true);
    expect(selSlot.querySelector('.guide-stem-lower')).toBeNull();

    // Child 3 (last child of Root, EVEN THOUGH it has expanded child C3 Last Sub!):
    // MUST NOT render lower stem or passthrough stem — clean └─ corner!
    const c3Slot = findRowSlotByTitle('Child 3 Last');
    const c3Branch = findBranchByTitle('Child 3 Last');
    expect(c3Slot.querySelector('.guide-stem-upper')!.classList.contains('active')).toBe(false);
    expect(c3Slot.querySelector('.guide-elbow')!.classList.contains('active')).toBe(false);
    expect(c3Slot.querySelector('.guide-stem-lower')).toBeNull();
    expect(c3Branch.querySelector(':scope > .tree-subtree > .guide-stem-passthrough')).toBeNull();

    // Switching selection to C1 Child moves the active path immediately
    appStore.selectedTmuxSessionID = '$11';
    appStore.selectedNodeKey = 'c1-child';
    flushSync();

    expect(c1Slot.querySelector('.guide-elbow')!.classList.contains('active')).toBe(true);
    expect(c1Slot.querySelector('.guide-stem-lower')!.classList.contains('active')).toBe(false);
    expect(c1Passthrough!.classList.contains('active')).toBe(false);
    expect(c2Slot.querySelector('.guide-stem-upper')!.classList.contains('active')).toBe(false);
    expect(c2Slot.querySelector('.guide-elbow')!.classList.contains('active')).toBe(false);
  });

  it('tapers indentation at depth >= 5 and expands/shrinks tree-canvas min-width on expand/collapse', () => {
    // Build a 7-level chain: d0 -> d1 -> d2 -> d3 -> d4 -> d5 -> d6
    let current = makeNode('d6', { title: 'Level 6' });
    for (let d = 5; d >= 0; d -= 1) {
      current = makeNode(`d${d}`, { title: `Level ${d}`, children: [current] });
    }

    appStore.tree = {
      roots: [current],
      collapsed: [],
      unread_count: 0,
      projects: ['autodl-tmp'],
      synced_at: '',
    };

    mountSidebar();

    // Level 5 (depth 5, branch): offset = 4*16 + 1*10 = 74 -> padding-left = 2 + 74 = 76px
    // Level 6 (depth 6, leaf): offset = 4*16 + 2*10 = 84 -> padding-left = 17 + 84 = 101px
    expect(findRowSlotByTitle('Level 5').querySelector<HTMLElement>('.tree-row')!.style.paddingLeft).toBe('76px');
    expect(findRowSlotByTitle('Level 6').querySelector<HTMLElement>('.tree-row')!.style.paddingLeft).toBe('101px');

    const canvas = target.querySelector<HTMLElement>('.tree-canvas')!;
    const expectedExpandedWidth = dotLeftPx(6, false) + MIN_ROW_CONTENT_WIDTH_PX;
    expect(canvas.style.minWidth).toBe(`max(100%, ${expectedExpandedWidth}px)`);

    // Collapsing Level 2 trims visible depth to 2 and shrinks canvas min-width
    const level2Chevron = findRowSlotByTitle('Level 2').querySelector<HTMLButtonElement>('.chevron-btn')!;
    level2Chevron.click();
    flushSync();

    const expectedCollapsedWidth = dotLeftPx(2, false) + MIN_ROW_CONTENT_WIDTH_PX;
    expect(canvas.style.minWidth).toBe(`max(100%, ${expectedCollapsedWidth}px)`);

    // Collapsing Level 0 makes visible depth 0 -> removes min-width override completely
    const level0Chevron = findRowSlotByTitle('Level 0').querySelector<HTMLButtonElement>('.chevron-btn')!;
    level0Chevron.click();
    flushSync();

    expect(canvas.style.minWidth).toBe('');
  });
});
