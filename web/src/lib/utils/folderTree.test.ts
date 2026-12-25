import { describe, expect, it } from 'vitest';
import type { SessionFolder, SessionFolderItem, TreeNode } from '../types';
import {
  buildNodeFolderSearchMatcher,
  canHostFolders,
  canNestFolder,
  canReorderFolders,
  collectActivePathKeysWithFolders,
  collectVisibleRowKeysWithFolders,
  evaluateSessionDropOnFolder,
  folderFoldKey,
  foldedAncestorKeysWithFolders,
  maxVisibleDepthWithFolders,
  resolveFolderTree,
} from './folderTree';
import { findAdjacentListTerminal, listVisibleTerminals } from './listNavigation';

function node(overrides: Partial<TreeNode> & { node_key: string }): TreeNode {
  return {
    kind: 'live',
    agent_type: 'claude',
    profile_id: 'claude',
    profile_color: '#d98a36',
    title: overrides.node_key,
    project: 'agentmux',
    project_color: '#1565C0',
    cwd: '/tmp/work',
    state: 'idle',
    unread_done: false,
    children: [],
    ...overrides,
  };
}

function folder(overrides: Partial<SessionFolder> & { id: string; name: string }): SessionFolder {
  return {
    scope: {},
    sort_order: 1,
    created_at: '2026-12-25T00:00:00.000Z',
    updated_at: '2026-12-25T00:00:00.000Z',
    ...overrides,
  };
}

function item(overrides: Partial<SessionFolderItem> & { folder_id: string }): SessionFolderItem {
  return {
    updated_at: '2026-12-25T00:00:00.000Z',
    ...overrides,
  };
}

describe('folderTree resolution, nesting, search, drag evaluation, and navigation', () => {
  it('groups root session trees and in-tree child subtrees across multi-level nested folders', () => {
    const childA = node({
      node_key: 'av:cA',
      av_session_id: 'cA',
      tmux_session_id: '$11',
      tmux_created_at: 110,
      parent_node_key: 'av:r1',
      title: 'Subtask A',
    });
    const childB = node({
      node_key: 'av:cB',
      av_session_id: 'cB',
      tmux_session_id: '$12',
      tmux_created_at: 120,
      parent_node_key: 'av:r1',
      title: 'Subtask B',
    });
    const root1 = node({
      node_key: 'av:r1',
      av_session_id: 'r1',
      tmux_session_id: '$1',
      tmux_created_at: 10,
      title: 'Root 1',
      children: [childA, childB],
    });
    const root2 = node({
      node_key: 'av:r2',
      av_session_id: 'r2',
      tmux_session_id: '$2',
      tmux_created_at: 20,
      title: 'Root 2',
    });

    const fRoot = folder({ id: 'fld_root', name: '核心', sort_order: 1 });
    const fRootSub = folder({
      id: 'fld_root_sub',
      name: '重构',
      parent_folder_id: 'fld_root',
      sort_order: 1,
    });
    const fInTree = folder({
      id: 'fld_in',
      name: '前端子树',
      scope: { av_session_id: 'r1' },
      sort_order: 1,
    });

    const index = resolveFolderTree({
      allRoots: [root1, root2],
      filteredRoots: [root1, root2],
      folders: [fRoot, fRootSub, fInTree],
      items: [
        item({ folder_id: 'fld_root_sub', av_session_id: 'r1' }),
        item({ folder_id: 'fld_in', av_session_id: 'cA' }),
      ],
      activeWorkspaceId: '',
      hasScopeFilter: false,
      treeQuery: '',
    });

    expect(index.rootLayout.folders).toHaveLength(1);
    expect(index.rootLayout.folders[0].folder.id).toBe('fld_root');
    expect(index.rootLayout.folders[0].subfolders[0].folder.id).toBe('fld_root_sub');
    expect(index.rootLayout.folders[0].subfolders[0].sessions.map((s) => s.node_key)).toEqual(['av:r1']);
    expect(index.rootLayout.folders[0].liveCount).toBe(3); // r1 + cA + cB
    expect(index.rootLayout.ungrouped.map((s) => s.node_key)).toEqual(['av:r2']);

    const r1Layout = index.layoutByScope.get('av:r1')!;
    expect(r1Layout.folders).toHaveLength(1);
    expect(r1Layout.folders[0].sessions.map((s) => s.node_key)).toEqual(['av:cA']);
    expect(r1Layout.ungrouped.map((s) => s.node_key)).toEqual(['av:cB']);

    // Depth: fld_root(0) -> fld_root_sub(1) -> r1(2) -> fld_in(3) -> cA(4).
    expect(maxVisibleDepthWithFolders(index)).toBe(4);

    // Active path lights up every ancestor folder and session down to cA.
    const activePath = collectActivePathKeysWithFolders(index, '$11', 'av:cA');
    expect([...activePath].sort()).toEqual([
      'av:cA',
      'av:r1',
      folderFoldKey('fld_in'),
      folderFoldKey('fld_root'),
      folderFoldKey('fld_root_sub'),
    ]);

    // Visible row order and terminal list navigation match visual order, skipping folded folders.
    expect(collectVisibleRowKeysWithFolders(index, new Set())).toEqual([
      folderFoldKey('fld_root'),
      folderFoldKey('fld_root_sub'),
      'av:r1',
      folderFoldKey('fld_in'),
      'av:cA',
      'av:cB',
      'av:r2',
    ]);
    expect(listVisibleTerminals([root1, root2], new Set(), index).map((n) => n.node_key)).toEqual([
      'av:r1',
      'av:cA',
      'av:cB',
      'av:r2',
    ]);
    const folded = new Set([folderFoldKey('fld_in')]);
    expect(listVisibleTerminals([root1, root2], folded, index).map((n) => n.node_key)).toEqual([
      'av:r1',
      'av:cB',
      'av:r2',
    ]);
    expect(findAdjacentListTerminal([root1, root2], folded, '$1', 'av:r1', 1, index)?.node_key).toBe('av:cB');

    // Revealing cA unfolds both fld_root and fld_in when folded.
    const toUnfold = foldedAncestorKeysWithFolders(
      [root1, root2],
      [fRoot, fRootSub, fInTree],
      [
        item({ folder_id: 'fld_root_sub', av_session_id: 'r1' }),
        item({ folder_id: 'fld_in', av_session_id: 'cA' }),
      ],
      new Set([folderFoldKey('fld_root'), folderFoldKey('fld_in')]),
      (n) => n.node_key === 'av:cA',
    );
    expect(toUnfold).toEqual([folderFoldKey('fld_root'), folderFoldKey('fld_in')]);
  });

  it('ignores stale memberships pointing to another parent scope after external reparent', () => {
    const child = node({ node_key: 'av:c', av_session_id: 'c', parent_node_key: 'av:p2' });
    const p1 = node({ node_key: 'av:p1', av_session_id: 'p1', children: [] });
    const p2 = node({ node_key: 'av:p2', av_session_id: 'p2', children: [child] });
    const fUnderP1 = folder({ id: 'fld_p1', name: 'P1 Folder', scope: { av_session_id: 'p1' } });

    const index = resolveFolderTree({
      allRoots: [p1, p2],
      filteredRoots: [p1, p2],
      folders: [fUnderP1],
      items: [item({ folder_id: 'fld_p1', av_session_id: 'c' })],
      activeWorkspaceId: '',
      hasScopeFilter: false,
      treeQuery: '',
    });

    // Child stays visible ungrouped under p2, never duplicated under p1.
    expect(index.layoutByScope.get('av:p1')?.folders[0].sessions).toEqual([]);
    expect(index.layoutByScope.get('av:p2')?.ungrouped.map((n) => n.node_key)).toEqual(['av:c']);
    expect(index.folderIdByNodeKey.get('av:c')).toBe('');
  });

  it('applies global-unified workspace visibility rules for root folders', () => {
    const rWs1 = node({ node_key: 'av:r1', av_session_id: 'r1' });
    const rWs2 = node({ node_key: 'av:r2', av_session_id: 'r2' });

    const fWithWs1 = folder({ id: 'fld_1', name: 'In WS1', sort_order: 1 });
    const fWithWs2 = folder({ id: 'fld_2', name: 'Only WS2', sort_order: 2 });
    const fEmptyWs1 = folder({
      id: 'fld_3',
      name: 'New In WS1',
      created_workspace_id: 'ws_1',
      sort_order: 3,
    });
    const fEmptyAll = folder({ id: 'fld_4', name: 'Empty In All', sort_order: 4 });

    const folders = [fWithWs1, fWithWs2, fEmptyWs1, fEmptyAll];
    const items = [
      item({ folder_id: 'fld_1', av_session_id: 'r1' }),
      item({ folder_id: 'fld_2', av_session_id: 'r2' }),
    ];

    // In All view (no filter): all 4 root folders are visible.
    const allIdx = resolveFolderTree({
      allRoots: [rWs1, rWs2],
      filteredRoots: [rWs1, rWs2],
      folders,
      items,
      activeWorkspaceId: '',
      hasScopeFilter: false,
      treeQuery: '',
    });
    expect(allIdx.rootLayout.folders.map((f) => f.folder.id)).toEqual([
      'fld_1',
      'fld_2',
      'fld_3',
      'fld_4',
    ]);

    // In WS1: sees fld_1 (contains WS1's r1) and fld_3 (empty & created in WS1),
    // hides fld_2 (only contains WS2's r2) and fld_4 (unrelated empty folder).
    const ws1Idx = resolveFolderTree({
      allRoots: [rWs1, rWs2],
      filteredRoots: [rWs1],
      folders,
      items,
      activeWorkspaceId: 'ws_1',
      hasScopeFilter: false,
      treeQuery: '',
    });
    expect(ws1Idx.rootLayout.folders.map((f) => f.folder.id)).toEqual(['fld_1', 'fld_3']);
  });

  it('matches sessions by enclosing folder name during sidebar search', () => {
    const r1 = node({ node_key: 'av:r1', av_session_id: 'r1', title: 'fix typo' });
    const fParent = folder({ id: 'fld_p', name: 'Frontend' });
    const fChild = folder({ id: 'fld_c', name: 'Buttons', parent_folder_id: 'fld_p' });
    const matcher = buildNodeFolderSearchMatcher(
      [r1],
      [fParent, fChild],
      [item({ folder_id: 'fld_c', av_session_id: 'r1' })],
    );
    expect(matcher(r1, ['front'])).toBe(true);
    expect(matcher(r1, ['buttons'])).toBe(true);
    expect(matcher(r1, ['backend'])).toBe(false);
  });

  it('evaluates same-scope direct drop, cross-scope reparent drop, cycle block, and shell block', () => {
    const grandChild = node({
      node_key: 'av:gc',
      av_session_id: 'gc',
      parent_node_key: 'av:c1',
    });
    const c1 = node({
      node_key: 'av:c1',
      av_session_id: 'c1',
      parent_node_key: 'av:r1',
      children: [grandChild],
    });
    const r1 = node({ node_key: 'av:r1', av_session_id: 'r1', children: [c1] });
    const r2 = node({ node_key: 'av:r2', av_session_id: 'r2' });
    const shell = node({
      node_key: 'tmux:$9:900',
      agent_type: 'shell',
      tmux_session_id: '$9',
      tmux_created_at: 900,
    });

    const fRoot = folder({ id: 'fld_root', name: 'RootBox' });
    const fInR1 = folder({ id: 'fld_r1', name: 'R1Box', scope: { av_session_id: 'r1' } });
    const fInGC = folder({ id: 'fld_gc', name: 'GCBox', scope: { av_session_id: 'gc' } });

    const allRoots = [r1, r2, shell];
    const index = resolveFolderTree({
      allRoots,
      filteredRoots: allRoots,
      folders: [fRoot, fInR1, fInGC],
      items: [item({ folder_id: 'fld_root', av_session_id: 'r2' })],
      activeWorkspaceId: '',
      hasScopeFilter: false,
      treeQuery: '',
    });

    // Same scope: r1 -> fRoot (allowed, same_scope).
    expect(evaluateSessionDropOnFolder(allRoots, index, r1, fRoot)).toMatchObject({
      allowed: true,
      kind: 'same_scope',
    });
    // Already in folder: r2 -> fRoot (noop).
    expect(evaluateSessionDropOnFolder(allRoots, index, r2, fRoot)).toMatchObject({
      allowed: false,
      kind: 'noop',
    });
    // Plain shell into root folder (same scope): allowed!
    expect(evaluateSessionDropOnFolder(allRoots, index, shell, fRoot)).toMatchObject({
      allowed: true,
      kind: 'same_scope',
    });
    // Plain shell into in-tree folder (cross scope): blocked!
    expect(evaluateSessionDropOnFolder(allRoots, index, shell, fInR1)).toMatchObject({
      allowed: false,
      kind: 'blocked',
    });
    // Cross scope: c1 -> fRoot (detach to root + assign fRoot).
    expect(evaluateSessionDropOnFolder(allRoots, index, c1, fRoot)).toMatchObject({
      allowed: true,
      kind: 'cross_scope',
      targetParentAvId: '',
    });
    // Cross scope: r2 -> fInR1 (attach under r1 + assign fInR1).
    expect(evaluateSessionDropOnFolder(allRoots, index, r2, fInR1)).toMatchObject({
      allowed: true,
      kind: 'cross_scope',
      targetParentAvId: 'r1',
    });
    // Cycle: r1 -> fInGC (gc is descendant of r1 -> blocked).
    expect(evaluateSessionDropOnFolder(allRoots, index, r1, fInGC)).toMatchObject({
      allowed: false,
      kind: 'blocked',
    });

    // Plain shell cannot host in-tree folders, agent sessions can.
    expect(canHostFolders(shell)).toBe(false);
    expect(canHostFolders(r1)).toBe(true);
  });

  it('guards folder reorder and nesting against scope mismatch and cycles', () => {
    const f1 = folder({ id: 'f1', name: 'A', sort_order: 1 });
    const f2 = folder({ id: 'f2', name: 'B', sort_order: 2 });
    const f1Sub = folder({ id: 'f1s', name: 'A-sub', parent_folder_id: 'f1', sort_order: 1 });
    const fOtherScope = folder({ id: 'fo', name: 'Other', scope: { av_session_id: 'r1' } });
    const all = [f1, f2, f1Sub, fOtherScope];

    expect(canReorderFolders(f1, f2)).toBe(true);
    expect(canReorderFolders(f1, f1Sub)).toBe(false);
    expect(canReorderFolders(f1, fOtherScope)).toBe(false);

    expect(canNestFolder(all, f2, f1)).toBe(true);
    expect(canNestFolder(all, f1, f1Sub)).toBe(false); // cycle
    expect(canNestFolder(all, f1Sub, f1)).toBe(false); // already direct child
    expect(canNestFolder(all, f1, fOtherScope)).toBe(false); // scope mismatch
  });
});
