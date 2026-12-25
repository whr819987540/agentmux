import type {
  FolderScope,
  FolderSessionRef,
  SessionFolder,
  SessionFolderItem,
  TreeNode,
} from '../types';
import { canReparentNode, collectExcludedReparentSets } from './modalsTreeHelpers';
import { relationNodeName } from './relationDrop';
import { naturalCompare } from './siblingOrder';
import { dotLeftPx, isTreeNodeSelected, MIN_ROW_CONTENT_WIDTH_PX } from './treeLayout';
import { queryTokens } from './treeSearch';

/** Drag MIME type for dragging a folder row onto another folder or scope. */
export const FOLDER_DRAG_MIME = 'application/x-agentmux-folder';

export const EMPTY_SCOPE_LAYOUT: ScopeChildrenLayout = {
  folders: [],
  ungrouped: [],
};

export interface FolderViewNode {
  folder: SessionFolder;
  /** Key used in folded sets, active path sets, open menus, and ARIA data-node-key. */
  foldKey: string;
  /** Direct child folders in display order. */
  subfolders: FolderViewNode[];
  /** Direct member session nodes in display order. */
  sessions: TreeNode[];
  /** Every member session inside this folder and its subfolders. */
  allSessions: TreeNode[];
  /** Total live terminals inside this folder (including descendants of member sessions). */
  liveCount: number;
  /** Number of session trees / subtrees categorized under this folder. */
  treeCount: number;
}

export interface ScopeChildrenLayout {
  folders: FolderViewNode[];
  ungrouped: TreeNode[];
}

export interface FolderChoiceOption {
  folder: SessionFolder;
  depth: number;
}

export interface FolderTreeIndex {
  /** Resolved layout for the root scope (''). */
  rootLayout: ScopeChildrenLayout;
  /** Resolved layout per scope key ('' for root, node.node_key for session nodes). */
  layoutByScope: Map<string, ScopeChildrenLayout>;
  /** Folder by ID. */
  folderById: Map<string, SessionFolder>;
  /** Folder ID -> resolved scope key ('' for root, host node_key for in-tree, undefined if unattached). */
  scopeKeyByFolderId: Map<string, string>;
  /** Resolved node_key -> folder ID it currently sits in (within its own parent scope), or '' if ungrouped. */
  folderIdByNodeKey: Map<string, string>;
  /** Scope key -> all folders in that scope as an indented flat list (for context menus & pickers). */
  choicesByScope: Map<string, FolderChoiceOption[]>;
  /** Resolved scope host node for in-tree scopes (node_key -> TreeNode). */
  scopeNodeByKey: Map<string, TreeNode>;
}

export interface ResolveFolderTreeOptions {
  /** Full unfiltered roots (including inactive workspace roots) for global emptiness & scope lookup. */
  allRoots: TreeNode[];
  /** Currently visible filtered roots rendered in the sidebar. */
  filteredRoots: TreeNode[];
  folders: SessionFolder[];
  items: SessionFolderItem[];
  activeWorkspaceId: string;
  /** True when typeFilter !== 'all' or projectFilter is active in All view. */
  hasScopeFilter: boolean;
  treeQuery: string;
  /** Folders just created in the current browser session so empty ones stay visible in a workspace. */
  recentlyCreatedFolderIds?: ReadonlySet<string>;
}

export type SessionDropOnFolderEvaluation =
  | { allowed: false; kind: 'noop' | 'blocked'; reason: string }
  | { allowed: true; kind: 'same_scope'; targetScopeKey: string }
  | {
      allowed: true;
      kind: 'cross_scope';
      targetScopeKey: string;
      /** New parent AV session ID, or '' to detach to root. */
      targetParentAvId: string;
      targetParentNode: TreeNode | null;
      description: string;
    };

export function folderFoldKey(folderId: string): string {
  return `folder:${folderId}`;
}

export function isFolderFoldKey(key: string): boolean {
  return key.startsWith('folder:');
}

export function isRootFolderScope(scope: FolderScope | null | undefined): boolean {
  return !scope?.av_session_id?.trim() && !scope?.tmux_session_id?.trim();
}

export function folderScopeFromNode(node: TreeNode | null | undefined): FolderScope {
  if (!node) return {};
  const scope: FolderScope = {};
  if (node.av_session_id) scope.av_session_id = node.av_session_id;
  if (node.kind === 'live' && node.tmux_session_id) {
    scope.tmux_session_id = node.tmux_session_id;
    if (node.tmux_created_at) scope.tmux_created_at = node.tmux_created_at;
  }
  return scope;
}

export function folderSessionRefFromNode(node: TreeNode): FolderSessionRef {
  const ref: FolderSessionRef = {};
  if (node.av_session_id) ref.av_session_id = node.av_session_id;
  if (node.kind === 'live' && node.tmux_session_id) {
    ref.tmux_session_id = node.tmux_session_id;
    if (node.tmux_created_at) ref.tmux_created_at = node.tmux_created_at;
  }
  return ref;
}

/** Whether `node` can be placed into a folder (it names a trackable session). */
export function canAssignToFolder(node: TreeNode | null | undefined): node is TreeNode {
  if (!node) return false;
  return Boolean(node.av_session_id || (node.kind === 'live' && node.tmux_session_id));
}

/**
 * Whether `node` can host in-tree folders for its child subtrees. Plain shells cannot have
 * child sessions in AgentsView, so only agent sessions / nodes with an AV ID or children qualify.
 */
export function canHostFolders(node: TreeNode | null | undefined): node is TreeNode {
  if (!node) return false;
  if (node.av_session_id) return true;
  if ((node.children?.length ?? 0) > 0) return true;
  return (
    node.kind === 'live' &&
    Boolean(node.tmux_session_id) &&
    (node.agent_type === 'agy' || node.agent_type === 'claude' || node.agent_type === 'codex')
  );
}

/** Parses `tmux_created_at` from a `tmux:<sid>:<created>` node key (0 when absent). */
export function parseTmuxCreatedAtFromNodeKey(nodeKey: string): number {
  if (!nodeKey.startsWith('tmux:')) return 0;
  const parts = nodeKey.split(':');
  if (parts.length < 3) return 0;
  const parsed = Number(parts[2]);
  return Number.isFinite(parsed) && parsed > 0 ? parsed : 0;
}

export function compareFolders(a: SessionFolder, b: SessionFolder): number {
  if (a.sort_order !== b.sort_order) return a.sort_order - b.sort_order;
  const byName = naturalCompare(a.name, b.name);
  if (byName !== 0) return byName;
  if (a.created_at !== b.created_at) return a.created_at < b.created_at ? -1 : 1;
  return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
}

export function folderScopesMatch(a: FolderScope | undefined, b: FolderScope | undefined): boolean {
  const aRoot = isRootFolderScope(a);
  const bRoot = isRootFolderScope(b);
  if (aRoot && bRoot) return true;
  if (aRoot || bRoot) return false;
  const aAv = a?.av_session_id?.trim() ?? '';
  const bAv = b?.av_session_id?.trim() ?? '';
  if (aAv && bAv) return aAv === bAv;
  const aTmux = a?.tmux_session_id?.trim() ?? '';
  const bTmux = b?.tmux_session_id?.trim() ?? '';
  if (aTmux && bTmux) {
    const aCr = a?.tmux_created_at ?? 0;
    const bCr = b?.tmux_created_at ?? 0;
    return aTmux === bTmux && (aCr === 0 || bCr === 0 || aCr === bCr);
  }
  return false;
}

function tmuxKey(sid: string, created: number): string {
  return `${sid}\u0000${created}`;
}

interface NodeLookup {
  primaryByAV: Map<string, TreeNode>;
  anyByAV: Map<string, TreeNode>;
  byTmux: Map<string, TreeNode>;
  byTmuxID: Map<string, TreeNode>;
  byKey: Map<string, TreeNode>;
}

function buildNodeLookup(roots: TreeNode[]): NodeLookup {
  const primaryByAV = new Map<string, TreeNode>();
  const anyByAV = new Map<string, TreeNode>();
  const byTmux = new Map<string, TreeNode>();
  const byTmuxID = new Map<string, TreeNode>();
  const byKey = new Map<string, TreeNode>();
  const walk = (nodes: TreeNode[] | undefined) => {
    if (!nodes) return;
    for (const n of nodes) {
      if (!byKey.has(n.node_key)) byKey.set(n.node_key, n);
      const av = n.av_session_id ?? '';
      if (av) {
        if (n.node_key === `av:${av}`) primaryByAV.set(av, n);
        if (!anyByAV.has(av)) anyByAV.set(av, n);
      }
      if (n.kind === 'live' && n.tmux_session_id) {
        byTmux.set(tmuxKey(n.tmux_session_id, n.tmux_created_at ?? 0), n);
        if (!byTmuxID.has(n.tmux_session_id)) byTmuxID.set(n.tmux_session_id, n);
      }
      walk(n.children);
    }
  };
  walk(roots);
  return { primaryByAV, anyByAV, byTmux, byTmuxID, byKey };
}

function resolveScopeNode(scope: FolderScope | undefined, lookup: NodeLookup): TreeNode | undefined {
  if (isRootFolderScope(scope)) return undefined;
  const av = (scope?.av_session_id ?? '').trim();
  const sid = (scope?.tmux_session_id ?? '').trim();
  const created = scope?.tmux_created_at ?? 0;
  let host: TreeNode | undefined;
  if (av) host = lookup.primaryByAV.get(av) ?? lookup.anyByAV.get(av);
  if (!host && sid) {
    host = created ? lookup.byTmux.get(tmuxKey(sid, created)) : lookup.byTmuxID.get(sid);
  }
  return host;
}

interface ItemLookup {
  exact: Map<string, string>;
  byAV: Map<string, string>;
  byTmux: Map<string, string>;
  byTmuxID: Map<string, string>;
}

function buildItemLookup(items: SessionFolderItem[]): ItemLookup {
  const exact = new Map<string, string>();
  const byAV = new Map<string, string>();
  const byTmux = new Map<string, string>();
  const byTmuxID = new Map<string, string>();
  for (const it of items) {
    const av = (it.av_session_id ?? '').trim();
    const sid = (it.tmux_session_id ?? '').trim();
    const created = it.tmux_created_at ?? 0;
    if (av && sid) {
      exact.set(`${av}\u0000${sid}\u0000${created}`, it.folder_id);
    }
    if (av && !byAV.has(av)) {
      byAV.set(av, it.folder_id);
    }
    if (sid) {
      byTmux.set(tmuxKey(sid, created), it.folder_id);
      if (!byTmuxID.has(sid)) byTmuxID.set(sid, it.folder_id);
    }
  }
  return { exact, byAV, byTmux, byTmuxID };
}

function lookupRawFolderId(node: TreeNode, items: ItemLookup): string {
  const av = (node.av_session_id ?? '').trim();
  const sid = node.kind === 'live' ? (node.tmux_session_id ?? '').trim() : '';
  const created = node.kind === 'live' ? (node.tmux_created_at ?? 0) : 0;
  if (av && sid) {
    const ex = items.exact.get(`${av}\u0000${sid}\u0000${created}`);
    if (ex) return ex;
  }
  if (av) {
    const byAv = items.byAV.get(av);
    if (byAv) return byAv;
  }
  if (sid) {
    const byT = items.byTmux.get(tmuxKey(sid, created)) ?? items.byTmux.get(tmuxKey(sid, 0));
    if (byT) return byT;
    if (!created) {
      const byId = items.byTmuxID.get(sid);
      if (byId) return byId;
    }
  }
  return '';
}

function countLiveNodesRecursive(node: TreeNode): number {
  let count = node.kind === 'live' ? 1 : 0;
  for (const child of node.children ?? []) {
    count += countLiveNodesRecursive(child);
  }
  return count;
}

function buildScopeChoices(scopeFolders: SessionFolder[]): FolderChoiceOption[] {
  const byParent = new Map<string, SessionFolder[]>();
  const validIds = new Set(scopeFolders.map((f) => f.id));
  for (const f of scopeFolders) {
    const pid = f.parent_folder_id && validIds.has(f.parent_folder_id) ? f.parent_folder_id : '';
    const list = byParent.get(pid);
    if (list) list.push(f);
    else byParent.set(pid, [f]);
  }
  for (const list of byParent.values()) list.sort(compareFolders);

  const out: FolderChoiceOption[] = [];
  const visited = new Set<string>();
  const walk = (parentId: string, depth: number) => {
    for (const f of byParent.get(parentId) ?? []) {
      if (visited.has(f.id)) continue;
      visited.add(f.id);
      out.push({ folder: f, depth });
      walk(f.id, depth + 1);
    }
  };
  walk('', 0);
  return out;
}

/**
 * Checks whether any folder (or ancestor folder within its scope) holding `node` has a name
 * matching all search `tokens`. Used by `filteredRoots` so searching a folder name keeps
 * the sessions categorized inside that folder.
 */
export function buildNodeFolderSearchMatcher(
  allRoots: TreeNode[],
  folders: SessionFolder[],
  items: SessionFolderItem[],
): (node: TreeNode, tokens: string[]) => boolean {
  if (folders.length === 0 || items.length === 0) return () => false;
  const allLookup = buildNodeLookup(allRoots);
  const itemLookup = buildItemLookup(items);
  const folderById = new Map<string, SessionFolder>();
  const scopeKeyByFolderId = new Map<string, string>();
  for (const f of folders) {
    folderById.set(f.id, f);
    if (isRootFolderScope(f.scope)) {
      scopeKeyByFolderId.set(f.id, '');
    } else {
      const host = resolveScopeNode(f.scope, allLookup);
      if (host) scopeKeyByFolderId.set(f.id, host.node_key);
    }
  }
  const folderChainNames = (folderId: string): string[] => {
    const names: string[] = [];
    const seen = new Set<string>();
    let cur = folderId;
    while (cur && !seen.has(cur)) {
      seen.add(cur);
      const f = folderById.get(cur);
      if (!f) break;
      names.push(f.name.toLowerCase());
      cur = f.parent_folder_id ?? '';
    }
    return names;
  };

  return (node: TreeNode, tokens: string[]) => {
    if (tokens.length === 0) return false;
    const fid = lookupRawFolderId(node, itemLookup);
    if (!fid) return false;
    const scopeKey = scopeKeyByFolderId.get(fid);
    if (scopeKey === undefined) return false;
    const parentKey = node.parent_node_key ?? '';
    if (scopeKey !== parentKey) return false;
    const names = folderChainNames(fid);
    return names.some((name) => tokens.every((tok) => name.includes(tok)));
  };
}

/** Resolves all folders and memberships onto `filteredRoots` (root scope + every session scope). */
export function resolveFolderTree(opts: ResolveFolderTreeOptions): FolderTreeIndex {
  const allLookup = buildNodeLookup(opts.allRoots);
  const filteredLookup = buildNodeLookup(opts.filteredRoots);
  const itemLookup = buildItemLookup(opts.items);

  const folderById = new Map<string, SessionFolder>();
  const scopeKeyByFolderId = new Map<string, string>();
  const foldersByScope = new Map<string, SessionFolder[]>();
  const scopeNodeByKey = new Map<string, TreeNode>();

  for (const f of opts.folders) {
    folderById.set(f.id, f);
    let scopeKey: string | undefined;
    if (isRootFolderScope(f.scope)) {
      scopeKey = '';
    } else {
      const host = resolveScopeNode(f.scope, filteredLookup) ?? resolveScopeNode(f.scope, allLookup);
      if (host) {
        scopeKey = host.node_key;
        scopeNodeByKey.set(host.node_key, host);
      }
    }
    if (scopeKey !== undefined) {
      scopeKeyByFolderId.set(f.id, scopeKey);
      const list = foldersByScope.get(scopeKey);
      if (list) list.push(f);
      else foldersByScope.set(scopeKey, [f]);
    }
  }

  // Compute globally non-empty folder IDs (including ancestors) across allRoots so workspace view
  // hides folders that hold sessions belonging only to other workspaces.
  const globalNonEmptyFolderIds = new Set<string>();
  const markGlobalNonEmpty = (folderId: string) => {
    let cur = folderId;
    const seen = new Set<string>();
    while (cur && !seen.has(cur)) {
      seen.add(cur);
      globalNonEmptyFolderIds.add(cur);
      cur = folderById.get(cur)?.parent_folder_id ?? '';
    }
  };
  const scanGlobal = (nodes: TreeNode[], parentKey: string) => {
    for (const n of nodes) {
      const fid = lookupRawFolderId(n, itemLookup);
      if (fid && scopeKeyByFolderId.get(fid) === parentKey) {
        markGlobalNonEmpty(fid);
      }
      if (n.children?.length) scanGlobal(n.children, n.node_key);
    }
  };
  scanGlobal(opts.allRoots, '');

  const choicesByScope = new Map<string, FolderChoiceOption[]>();
  for (const [scopeKey, list] of foldersByScope) {
    choicesByScope.set(scopeKey, buildScopeChoices(list));
  }

  const tokens = queryTokens(opts.treeQuery);
  const queryActive = tokens.length > 0;
  const folderMatchesQuery = (f: SessionFolder) =>
    queryActive && tokens.every((tok) => f.name.toLowerCase().includes(tok));

  const layoutByScope = new Map<string, ScopeChildrenLayout>();
  const folderIdByNodeKey = new Map<string, string>();

  const buildScope = (scopeKey: string, directSessions: TreeNode[]): ScopeChildrenLayout => {
    const scopeFolders = foldersByScope.get(scopeKey) ?? [];
    if (scopeFolders.length === 0) {
      const layout: ScopeChildrenLayout = { folders: [], ungrouped: directSessions };
      layoutByScope.set(scopeKey, layout);
      for (const s of directSessions) folderIdByNodeKey.set(s.node_key, '');
      return layout;
    }

    const validIds = new Set(scopeFolders.map((f) => f.id));
    const childrenByParent = new Map<string, SessionFolder[]>();
    for (const f of scopeFolders) {
      const pid = f.parent_folder_id && validIds.has(f.parent_folder_id) ? f.parent_folder_id : '';
      const list = childrenByParent.get(pid);
      if (list) list.push(f);
      else childrenByParent.set(pid, [f]);
    }
    for (const list of childrenByParent.values()) list.sort(compareFolders);

    const sessionsByFolder = new Map<string, TreeNode[]>();
    const ungrouped: TreeNode[] = [];
    for (const s of directSessions) {
      const fid = lookupRawFolderId(s, itemLookup);
      if (fid && validIds.has(fid)) {
        folderIdByNodeKey.set(s.node_key, fid);
        const list = sessionsByFolder.get(fid);
        if (list) list.push(s);
        else sessionsByFolder.set(fid, [s]);
      } else {
        folderIdByNodeKey.set(s.node_key, '');
        ungrouped.push(s);
      }
    }

    const visited = new Set<string>();
    const buildNode = (f: SessionFolder, ancestorQueryMatch: boolean): FolderViewNode | null => {
      if (visited.has(f.id)) return null;
      visited.add(f.id);
      const selfMatchesQuery = ancestorQueryMatch || folderMatchesQuery(f);
      const subfolders: FolderViewNode[] = [];
      for (const childFolder of childrenByParent.get(f.id) ?? []) {
        const built = buildNode(childFolder, selfMatchesQuery);
        if (built) subfolders.push(built);
      }
      const sessions = sessionsByFolder.get(f.id) ?? [];
      const hasVisibleContent = subfolders.length > 0 || sessions.length > 0;

      let keep = true;
      if (queryActive) {
        keep = hasVisibleContent || selfMatchesQuery;
      } else if (opts.hasScopeFilter) {
        keep = hasVisibleContent;
      } else if (scopeKey === '' && opts.activeWorkspaceId) {
        const createdHereAndEmpty =
          !globalNonEmptyFolderIds.has(f.id) &&
          (f.created_workspace_id === opts.activeWorkspaceId ||
            Boolean(opts.recentlyCreatedFolderIds?.has(f.id)));
        keep = hasVisibleContent || createdHereAndEmpty;
      }
      if (!keep) return null;

      const allSessions: TreeNode[] = [...sessions];
      for (const sf of subfolders) allSessions.push(...sf.allSessions);
      let liveCount = 0;
      for (const s of sessions) liveCount += countLiveNodesRecursive(s);
      for (const sf of subfolders) liveCount += sf.liveCount;

      return {
        folder: f,
        foldKey: folderFoldKey(f.id),
        subfolders,
        sessions,
        allSessions,
        liveCount,
        treeCount: allSessions.length,
      };
    };

    const topFolders: FolderViewNode[] = [];
    for (const f of childrenByParent.get('') ?? []) {
      const built = buildNode(f, false);
      if (built) topFolders.push(built);
    }

    const layout: ScopeChildrenLayout = { folders: topFolders, ungrouped };
    layoutByScope.set(scopeKey, layout);
    return layout;
  };

  const rootLayout = buildScope('', opts.filteredRoots);
  const walkSessions = (nodes: TreeNode[]) => {
    for (const n of nodes) {
      buildScope(n.node_key, n.children ?? []);
      if (n.children?.length) walkSessions(n.children);
    }
  };
  walkSessions(opts.filteredRoots);

  return {
    rootLayout,
    layoutByScope,
    folderById,
    scopeKeyByFolderId,
    folderIdByNodeKey,
    choicesByScope,
    scopeNodeByKey,
  };
}

/** True when `candidateId` is `folderId` itself or one of its descendant folders. */
export function isFolderSelfOrDescendant(
  folders: readonly SessionFolder[],
  folderId: string,
  candidateId: string,
): boolean {
  if (!folderId || !candidateId) return false;
  if (folderId === candidateId) return true;
  const byId = new Map(folders.map((f) => [f.id, f]));
  const seen = new Set<string>();
  let cur = candidateId;
  while (cur && !seen.has(cur)) {
    seen.add(cur);
    if (cur === folderId) return true;
    cur = byId.get(cur)?.parent_folder_id ?? '';
  }
  return false;
}

export function canReorderFolders(source: SessionFolder, target: SessionFolder): boolean {
  if (source.id === target.id) return false;
  if ((source.parent_folder_id ?? '') !== (target.parent_folder_id ?? '')) return false;
  return folderScopesMatch(source.scope, target.scope);
}

export function canNestFolder(
  folders: readonly SessionFolder[],
  source: SessionFolder,
  target: SessionFolder,
): boolean {
  if (source.id === target.id) return false;
  if ((source.parent_folder_id ?? '') === target.id) return false;
  if (!folderScopesMatch(source.scope, target.scope)) return false;
  return !isFolderSelfOrDescendant(folders, source.id, target.id);
}

/** Evaluates dropping a dragged session node onto `targetFolder`. */
export function evaluateSessionDropOnFolder(
  allRoots: TreeNode[],
  index: FolderTreeIndex,
  sourceNode: TreeNode,
  targetFolder: SessionFolder,
): SessionDropOnFolderEvaluation {
  if (!canAssignToFolder(sourceNode)) {
    return { allowed: false, kind: 'blocked', reason: '该节点暂时无法归入文件夹' };
  }
  const allLookup = buildNodeLookup(allRoots);
  const fullSource = allLookup.byKey.get(sourceNode.node_key) ?? sourceNode;
  const sourceParentKey = fullSource.parent_node_key ?? '';

  let targetScopeKey = index.scopeKeyByFolderId.get(targetFolder.id);
  if (targetScopeKey === undefined) {
    if (isRootFolderScope(targetFolder.scope)) {
      targetScopeKey = '';
    } else {
      const host = resolveScopeNode(targetFolder.scope, allLookup);
      if (!host) {
        return { allowed: false, kind: 'blocked', reason: '目标文件夹所属的父会话不在当前会话树中' };
      }
      targetScopeKey = host.node_key;
    }
  }

  if (sourceParentKey === targetScopeKey) {
    const currentFolderId = index.folderIdByNodeKey.get(fullSource.node_key) ?? '';
    if (currentFolderId === targetFolder.id) {
      return { allowed: false, kind: 'noop', reason: '该会话已经在此文件夹中' };
    }
    return { allowed: true, kind: 'same_scope', targetScopeKey };
  }

  // Cross-scope drop: requires changing parent-child relation first.
  if (!canReparentNode(fullSource)) {
    return {
      allowed: false,
      kind: 'blocked',
      reason: `「${relationNodeName(fullSource)}」是普通终端（非 AGY / Claude / Codex 会话），不能跨层级修改父子关系`,
    };
  }

  const srcName = relationNodeName(fullSource);
  if (targetScopeKey === '') {
    return {
      allowed: true,
      kind: 'cross_scope',
      targetScopeKey: '',
      targetParentAvId: '',
      targetParentNode: null,
      description: `解除「${srcName}」与原父会话的父子关系，转为根会话树并移入根级文件夹「${targetFolder.name}」`,
    };
  }

  const targetHost = allLookup.byKey.get(targetScopeKey);
  if (!targetHost || !targetHost.av_session_id) {
    return {
      allowed: false,
      kind: 'blocked',
      reason: '目标文件夹所属的会话还没有 AgentsView 会话 ID，暂时不能作为父节点',
    };
  }
  const excluded = collectExcludedReparentSets(allRoots, fullSource);
  if (excluded.nodeKeys.has(targetHost.node_key) || excluded.avIds.has(targetHost.av_session_id)) {
    return {
      allowed: false,
      kind: 'blocked',
      reason: `「${relationNodeName(targetHost)}」是「${srcName}」自身或其子孙会话，会形成环`,
    };
  }
  return {
    allowed: true,
    kind: 'cross_scope',
    targetScopeKey,
    targetParentAvId: targetHost.av_session_id,
    targetParentNode: targetHost,
    description: `将「${srcName}」设为「${relationNodeName(targetHost)}」的子会话，并移入其文件夹「${targetFolder.name}」`,
  };
}

/** Collects every node_key and folder foldKey on the active selection ancestry path. */
export function collectActivePathKeysWithFolders(
  index: FolderTreeIndex,
  selectedTmuxSessionID: string,
  selectedNodeKey: string,
): Set<string> {
  const active = new Set<string>();
  if (!selectedTmuxSessionID && !selectedNodeKey) return active;

  const walkNode = (node: TreeNode): boolean => {
    let onPath = isTreeNodeSelected(node, selectedTmuxSessionID, selectedNodeKey);
    const layout = index.layoutByScope.get(node.node_key);
    if (layout) {
      if (walkScopeLayout(layout)) onPath = true;
    } else {
      for (const child of node.children ?? []) {
        if (walkNode(child)) onPath = true;
      }
    }
    if (onPath) active.add(node.node_key);
    return onPath;
  };

  const walkFolder = (fv: FolderViewNode): boolean => {
    let onPath = false;
    for (const sf of fv.subfolders) {
      if (walkFolder(sf)) onPath = true;
    }
    for (const s of fv.sessions) {
      if (walkNode(s)) onPath = true;
    }
    if (onPath) active.add(fv.foldKey);
    return onPath;
  };

  const walkScopeLayout = (layout: ScopeChildrenLayout): boolean => {
    let onPath = false;
    for (const f of layout.folders) {
      if (walkFolder(f)) onPath = true;
    }
    for (const u of layout.ungrouped) {
      if (walkNode(u)) onPath = true;
    }
    return onPath;
  };

  walkScopeLayout(index.rootLayout);
  return active;
}

/** Deepest currently visible row depth across sessions AND expanded folders. */
export function maxVisibleDepthWithFolders(
  index: FolderTreeIndex,
  collapsedKeys?: ReadonlySet<string>,
): number {
  let maxDepth = 0;

  const walkNode = (node: TreeNode, depth: number) => {
    if (depth > maxDepth) maxDepth = depth;
    if (collapsedKeys?.has(node.node_key)) return;
    const layout = index.layoutByScope.get(node.node_key);
    if (layout) {
      walkScopeLayout(layout, depth + 1);
    } else {
      for (const child of node.children ?? []) walkNode(child, depth + 1);
    }
  };

  const walkFolder = (fv: FolderViewNode, depth: number) => {
    if (depth > maxDepth) maxDepth = depth;
    if (collapsedKeys?.has(fv.foldKey)) return;
    for (const sf of fv.subfolders) walkFolder(sf, depth + 1);
    for (const s of fv.sessions) walkNode(s, depth + 1);
  };

  const walkScopeLayout = (layout: ScopeChildrenLayout, depth: number) => {
    for (const f of layout.folders) walkFolder(f, depth);
    for (const u of layout.ungrouped) walkNode(u, depth);
  };

  walkScopeLayout(index.rootLayout, 0);
  return maxDepth;
}

/** Canvas min-width accounting for folder nesting depths. */
export function treeCanvasMinWidthWithFoldersPx(
  index: FolderTreeIndex,
  collapsedKeys?: ReadonlySet<string>,
): number {
  const deepest = maxVisibleDepthWithFolders(index, collapsedKeys);
  if (deepest <= 0) return 0;
  return dotLeftPx(deepest, false) + MIN_ROW_CONTENT_WIDTH_PX;
}

/** Collects visible row keys (folders + sessions) in exact visual pre-order for roving tabindex. */
export function collectVisibleRowKeysWithFolders(
  index: FolderTreeIndex,
  collapsedKeys: ReadonlySet<string>,
): string[] {
  const keys: string[] = [];

  const walkNode = (node: TreeNode) => {
    keys.push(node.node_key);
    if (collapsedKeys.has(node.node_key)) return;
    const layout = index.layoutByScope.get(node.node_key);
    if (layout) walkScopeLayout(layout);
    else for (const child of node.children ?? []) walkNode(child);
  };

  const walkFolder = (fv: FolderViewNode) => {
    keys.push(fv.foldKey);
    if (collapsedKeys.has(fv.foldKey)) return;
    for (const sf of fv.subfolders) walkFolder(sf);
    for (const s of fv.sessions) walkNode(s);
  };

  const walkScopeLayout = (layout: ScopeChildrenLayout) => {
    for (const f of layout.folders) walkFolder(f);
    for (const u of layout.ungrouped) walkNode(u);
  };

  walkScopeLayout(index.rootLayout);
  return keys;
}

/**
 * Keys of every folded ancestor session AND folded ancestor folder hiding the target node.
 * Used by `revealNodeInTree` so selecting/jumping to a session unfolds folders along its path.
 */
export function foldedAncestorKeysWithFolders(
  allRoots: TreeNode[],
  folders: SessionFolder[],
  items: SessionFolderItem[],
  folded: ReadonlySet<string>,
  isTarget: (node: TreeNode) => boolean,
): string[] {
  if (folded.size === 0) return [];
  const index = resolveFolderTree({
    allRoots,
    filteredRoots: allRoots,
    folders,
    items,
    activeWorkspaceId: '',
    hasScopeFilter: false,
    treeQuery: '',
  });

  const path: string[] = [];
  const walkNode = (node: TreeNode): boolean => {
    if (isTarget(node)) return true;
    const layout = index.layoutByScope.get(node.node_key);
    path.push(node.node_key);
    if (layout) {
      if (walkScopeLayout(layout)) return true;
    } else {
      for (const child of node.children ?? []) {
        if (walkNode(child)) return true;
      }
    }
    path.pop();
    return false;
  };

  const walkFolder = (fv: FolderViewNode): boolean => {
    path.push(fv.foldKey);
    for (const sf of fv.subfolders) {
      if (walkFolder(sf)) return true;
    }
    for (const s of fv.sessions) {
      if (walkNode(s)) return true;
    }
    path.pop();
    return false;
  };

  const walkScopeLayout = (layout: ScopeChildrenLayout): boolean => {
    for (const f of layout.folders) {
      if (walkFolder(f)) return true;
    }
    for (const u of layout.ungrouped) {
      if (walkNode(u)) return true;
    }
    return false;
  };

  if (!walkScopeLayout(index.rootLayout)) return [];
  return path.filter((k) => folded.has(k));
}
