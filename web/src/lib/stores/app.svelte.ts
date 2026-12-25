import {
  addWorkspaceMembers,
  applyServerUpdate,
  buildEventsUrl,
  checkForUpdates,
  checkSession,
  clearPendingSession,
  collapseSession,
  createFolder,
  createNote,
  createWorkspace,
  deleteContinuation,
  deleteFolder,
  deleteNote,
  deleteWorkspace,
  deriveSession,
  dismissArchivedSessions,
  fetchHealth,
  fetchPreferences,
  fetchTree,
  fetchUpdateStatus,
  fetchWorkspaces,
  getJumpNext,
  getNote,
  keepInactiveWorkspaceTree,
  listFolders,
  listNotes,
  NoteConflictError,
  killSession,
  reorderFolder,
  reorderSession,
  resetSessionOrder,
  markUnreadSession,
  postFocus,
  removeWorkspaceMembers,
  renameSession,
  renameAgentSession,
  restoreArchivedSessions,
  restoreSession,
  reviveSession,
  setContinuation,
  setFolderMembership,
  setSessionHighlight,
  setSessionProject,
  skipUpdateVersion,
  syncSessionContinuation,
  triggerUnauthorized,
  updateFolder,
  updateNote,
  updatePreferences,
  updateWorkspace,
  type SiblingPlacement,
} from '../api';
import type {
  AgentTypeFilter,
  CreateWorkspaceRequest,
  DeriveRequest,
  DeriveResponse,
  InactiveWorkspaceTree,
  Note,
  NoteMeta,
  Preferences,
  Profile,
  ProjectInfo,
  RecoverableSession,
  RemoveWorkspaceMembersRequest,
  RenamePlan,
  RestoreArchiveRequest,
  RestoreArchiveResponse,
  ReviveRequest,
  ReviveResponse,
  SessionFolder,
  SessionFolderItem,
  ShortcutActionId,
  ShortcutMap,
  SseFoldersUpdatedEvent,
  SseNotesUpdatedEvent,
  SseSessionTitle,
  SseSnapshotEvent,
  SseSnapshotSessionState,
  SseStateChangedEvent,
  SseTitlesChangedEvent,
  TreeNode,
  TreeResponse,
  UpdateStatus,
  UpdateWorkspaceRequest,
  Workspace,
  WorkspaceMember,
  WsConnectionStatus,
} from '../types';
import {
  DEFAULT_SHORTCUTS,
  MIGRATED_SHORTCUT_ACTIONS,
  formatShortcutLabel,
  mergeShortcuts,
  type ShortcutDispatchHandlers,
} from '../utils/shortcuts';
import {
  buildRevivePayload,
  resolveInitialReviveSelection,
  type ReviveFormValues,
} from '../utils/reviveHelpers';
import {
  recoverableSetKey,
  shouldShowRecoveryBanner,
  summarizeRestoreResult,
  type RestoreWarning,
} from '../utils/recoveryHelpers';
import {
  getScopedTypeFilter,
  pruneTypeFilterMap,
  readStoredTypeFilters,
  sameTypeFilterMap,
  withScopedTypeFilter,
  writeStoredTypeFilters,
  type TypeFilterMap,
} from '../utils/typeFilterScope';
import {
  areProjectTagsShown,
  hideProjectTagsIn,
  pruneHiddenProjectTagScopes,
  readLegacyProjectTagsHidden,
  readStoredHiddenProjectTagScopes,
  sameScopeList,
  withScopedProjectTags,
  writeStoredHiddenProjectTagScopes,
} from '../utils/projectTagScope';
import {
  areExitedChildrenShown,
  pruneExitedChildrenScopes,
  readStoredExitedChildrenScopes,
  withScopedExitedChildren,
  writeStoredExitedChildrenScopes,
} from '../utils/exitedChildrenScope';
import { canDropRelation, type RelationDropOption } from '../utils/relationDrop';
import { areSiblings, mergeRootsByOrder, type RowDropZone } from '../utils/siblingOrder';
import { findAdjacentListTerminal } from '../utils/listNavigation';
import { filterTreeByQuery, queryTokens } from '../utils/treeSearch';
import { applyTitlesToTree } from '../utils/treeTitles';
import { copyTextToClipboard } from '../utils/clipboard';
import {
  anchorFromNode,
  canAnchorToNode,
  noteExportFileName,
  notesMatchQuery,
  resolveNoteAnchors,
} from '../utils/notesTree';
import {
  EMPTY_SCOPE_LAYOUT,
  buildNodeFolderSearchMatcher,
  canAssignToFolder,
  canNestFolder,
  canReorderFolders,
  evaluateSessionDropOnFolder,
  folderFoldKey,
  folderScopeFromNode,
  folderSessionRefFromNode,
  foldedAncestorKeysWithFolders,
  isRootFolderScope,
  parseTmuxCreatedAtFromNodeKey,
  resolveFolderTree,
  type FolderChoiceOption,
  type FolderTreeIndex,
  type ScopeChildrenLayout,
  type SessionDropOnFolderEvaluation,
} from '../utils/folderTree';
import { isBrowserOffline, reconnectDelayMs } from '../utils/reconnectBackoff';
import {
  findConfiguredProject,
  resolveWorkspaceDefaults,
} from '../utils/workspaceDefaults';
import {
  createPendingFocusTarget,
  findFocusTargetNode,
  isPendingFocusTargetExpired,
  type PendingFocusTarget,
} from '../utils/focusTarget';
import {
  foldedAncestorKeys,
  pickInitialSelection,
  clampSidebarWidth,
  readStoredFoldedKeys,
  readStoredSelection,
  readWindowValue,
  readStoredSidebarCollapsed,
  readStoredSidebarWidth,
  writeStoredFoldedKeys,
  writeStoredSelection,
  writeWindowValue,
  writeStoredSidebarCollapsed,
  writeStoredSidebarWidth,
} from '../utils/sidebarMemory';
import { readLayoutMedia } from '../utils/responsiveLayout';
import { describeLoadError } from '../utils/loadError';
import { ListLoads } from '../utils/listLoads';
import {
  dropNoteDraft,
  dropPageNoteDrafts,
  expireNoteDrafts,
  normalizeNoteTitle,
  readAllNoteDrafts,
  sameNoteText,
  watchNoteDrafts,
  type StoredNoteDraft,
} from '../utils/noteDrafts';
import { collectSyncFailures, syncFailureToast, takeNewSyncFailures } from '../utils/syncFailures';
import { parseDesktopUpdateSnapshot, type DesktopChannelStatus } from '../utils/desktopBridge';
import type { DesktopUpdateSnapshot } from '../utils/modalsTreeHelpers';
import {
  clearOneClickIntent,
  decideOneClickResume,
  describeOneClickManualPart,
  describeOneClickNothingToDo,
  loadOneClickIntent,
  normalizeVersionTag,
  oneClickHasWork,
  planOneClickUpdate,
  saveOneClickIntent,
} from '../utils/oneClickUpdate';

const ACTIVE_WORKSPACE_STORAGE_KEY = 'agentmux_active_workspace';

export const WORKSPACE_COLORS = [
  '#6e8efb',
  '#34d399',
  '#f59e0b',
  '#f472b6',
  '#a78bfa',
  '#38bdf8',
];

export const MIN_FONT_SIZE = 10;
export const MAX_FONT_SIZE = 24;
export const DEFAULT_FONT_SIZE = 14;
const FONT_SIZE_SAVE_DEBOUNCE_MS = 250;
const FOCUS_HEARTBEAT_INTERVAL_MS = 30_000;
/** Longer than the usual key repeat interval (30-50 ms), short enough to feel immediate. */
const HELD_SWITCH_SETTLE_MS = 120;
export const UNMATCHED_STATE_REFRESH_DEBOUNCE_MS = 150;
/**
 * R3-M-28: `tree_updated` events within this window share one /api/tree (and /api/workspaces)
 * request; each one used to trigger its own full server-side Build.
 */
export const TREE_UPDATED_REFRESH_DEBOUNCE_MS = 300;
/** R3-M-28: how long bootstrap waits for the SSE snapshot's tree before fetching /api/tree. */
export const INITIAL_SNAPSHOT_FALLBACK_MS = 4000;
/**
 * R3-H-03: the server sends a heartbeat every 15 s, so a stream silent for this long is dead
 * (typically a half-open TCP connection after sleep, roaming or a proxy dropping it quietly).
 */
export const SSE_STALL_TIMEOUT_MS = 45_000;
/** R3-H-03: on `online` / page shown again, a stream silent this long is replaced at once. */
export const SSE_PROBE_STALE_MS = 20_000;
/** R3-L-18: cap of the SSE reconnect backoff (1 s, 2 s, 4 s ... 30 s, with jitter). */
export const SSE_RECONNECT_MAX_MS = 30_000;
const RESTART_HEALTH_POLL_INTERVAL_MS = 1200;
const RESTART_HEALTH_INITIAL_DELAY_MS = 800;
const RESTART_HEALTH_FORCE_RELOAD_MS = 12_000;
const RESTART_HEALTH_TIMEOUT_MS = 60_000;
/**
 * R2-L-21: consecutive failed update-status polls (1 s apart) before assuming the server
 * went down to restart. A single blip during a download must not trigger restart-wait
 * (which force-reloads the page once health answers).
 */
const UPDATE_POLL_FAILURES_BEFORE_RESTART_WAIT = 3;
/** One-click update: how long to wait for an update check already in flight (server or desktop). */
const ONE_CLICK_CHECK_WAIT_MS = 30_000;
const ONE_CLICK_CHECK_POLL_MS = 400;
/** One-click toasts say what happens next across several steps: keep them up longer. */
const ONE_CLICK_TOAST_MS = 8000;

function isDesktopPreparingPhase(phase: string | undefined): boolean {
  return phase === 'downloading' || phase === 'verifying';
}

function describeInvokeError(err: unknown): string {
  if (err instanceof Error) return err.message;
  return String(err ?? '') || '未知错误';
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

type TauriInvokeFn = (cmd: string, args?: Record<string, unknown>) => Promise<unknown>;

function getTauriInvoke(): TauriInvokeFn | null {
  if (typeof window === 'undefined') return null;
  const win = window as unknown as {
    __TAURI__?: { core?: { invoke?: TauriInvokeFn } };
    __TAURI_INTERNALS__?: { invoke?: TauriInvokeFn };
  };
  return win.__TAURI__?.core?.invoke ?? win.__TAURI_INTERNALS__?.invoke ?? null;
}

export function clampFontSize(size: number): number {
  if (!Number.isFinite(size)) return DEFAULT_FONT_SIZE;
  return Math.min(MAX_FONT_SIZE, Math.max(MIN_FONT_SIZE, Math.round(size)));
}

/**
 * Builds the canonical AgentsView session URL.
 *
 * Matches AgentsView's RouterStore format: provider-prefixed IDs (`provider:rawId`)
 * split into `/sessions/<provider>/<rawId>`, while bare IDs stay `/sessions/<id>`.
 */
export function buildAgentsViewSessionUrl(publicUrl: string, avSessionId?: string): string {
  const trimmedId = (avSessionId ?? '').trim();
  if (!trimmedId) return '';
  const base = (publicUrl || 'https://av.whrpc').trim().replace(/\/+$/, '');
  if (!base) return '';
  const sep = trimmedId.indexOf(':');
  if (sep > 0 && sep < trimmedId.length - 1) {
    const provider = trimmedId.slice(0, sep);
    const rawId = trimmedId.slice(sep + 1);
    return `${base}/sessions/${encodeURIComponent(provider)}/${encodeURIComponent(rawId)}`;
  }
  return `${base}/sessions/${encodeURIComponent(trimmedId)}`;
}

export const DEFAULT_PREFERENCES: Preferences = {
  launch_mode: 'direct',
  profile_strategy: 'inherit',
  default_profile: 'agy',
  inject_parent_context: true,
  context_prompt_template: '前序会话 ID: {{parent_cid}}，请结合该会话上下文继续后续任务：',
  theme: 'dark',
  terminal_theme: 'almond',
  selected_row_style: 'solid',
  font_size: DEFAULT_FONT_SIZE,
  notify_on_waiting: true,
  notify_on_done: true,
  detach_other_clients: false,
  auto_check_updates: true,
  auto_restore_sessions: false,
  type_filter_whole_tree: true,
  upload_max_mb: 100,
  skipped_update_version: '',
  shortcuts: { ...DEFAULT_SHORTCUTS },
};

export interface TerminalHistoryEntry {
  tmuxSessionId: string;
  /** R3-M-04: tmux creation time of that `$N`, when known (0 / absent = unknown). */
  tmuxCreatedAt?: number;
  nodeKey: string;
  title: string;
  project: string;
}

export const MAX_NAV_HISTORY = 50;

/**
 * R3-M-04: a new tmux server numbers sessions from `$0` again, so `$N` alone is not an
 * identity: two known creation times that differ mean two different sessions. An unknown
 * time (older server, a session created a moment ago) does not rule a match out.
 */
export function tmuxCreatedAtCompatible(a?: number, b?: number): boolean {
  return !a || !b || a === b;
}

function sameTmuxSession(
  node: Pick<TreeNode, 'tmux_session_id' | 'tmux_created_at'>,
  tmuxSessionId: string,
  createdAt?: number,
): boolean {
  return (
    Boolean(tmuxSessionId) &&
    node.tmux_session_id === tmuxSessionId &&
    tmuxCreatedAtCompatible(node.tmux_created_at, createdAt)
  );
}

export function historyEntryMatchesNode(entry: TerminalHistoryEntry, node: TreeNode): boolean {
  if (entry.tmuxSessionId && node.tmux_session_id) {
    if (sameTmuxSession(node, entry.tmuxSessionId, entry.tmuxCreatedAt)) return true;
    // R3-M-04: the session may have moved to another `$N` (restored after a tmux restart).
    return Boolean(entry.nodeKey && entry.nodeKey === node.node_key);
  }
  return Boolean(entry.nodeKey && entry.nodeKey === node.node_key);
}

export function resolveLiveHistoryEntry(
  tree: TreeResponse,
  entry: TerminalHistoryEntry,
): TreeNode | null {
  if (entry.tmuxSessionId) {
    const byTmux = findNodeInTree(
      tree.roots,
      (n) => n.kind === 'live' && sameTmuxSession(n, entry.tmuxSessionId, entry.tmuxCreatedAt),
    );
    if (byTmux) return byTmux;
  }
  if (entry.nodeKey) {
    const byKey = findNodeInTree(
      tree.roots,
      (n) => n.kind === 'live' && n.node_key === entry.nodeKey,
    );
    if (byKey) return byKey;
  }
  return null;
}

export function pushTerminalHistory(
  history: TerminalHistoryEntry[],
  index: number,
  entry: TerminalHistoryEntry,
): { history: TerminalHistoryEntry[]; index: number } {
  if (!entry.tmuxSessionId && !entry.nodeKey) {
    return { history, index };
  }

  const current = index >= 0 && index < history.length ? history[index] : null;
  if (
    current &&
    ((entry.tmuxSessionId &&
      current.tmuxSessionId === entry.tmuxSessionId &&
      tmuxCreatedAtCompatible(current.tmuxCreatedAt, entry.tmuxCreatedAt)) ||
      (!entry.tmuxSessionId && entry.nodeKey === current.nodeKey))
  ) {
    const updated = [...history];
    updated[index] = {
      tmuxSessionId: entry.tmuxSessionId || current.tmuxSessionId,
      tmuxCreatedAt: entry.tmuxCreatedAt || current.tmuxCreatedAt,
      nodeKey: entry.nodeKey || current.nodeKey,
      title: entry.title || current.title,
      project: entry.project || current.project,
    };
    return { history: updated, index };
  }

  const truncated = index >= 0 ? history.slice(0, index + 1) : [];
  truncated.push(entry);
  if (truncated.length > MAX_NAV_HISTORY) {
    const trimmed = truncated.slice(truncated.length - MAX_NAV_HISTORY);
    return { history: trimmed, index: trimmed.length - 1 };
  }
  return { history: truncated, index: truncated.length - 1 };
}

export function findNavHistoryTarget(
  tree: TreeResponse,
  history: TerminalHistoryEntry[],
  index: number,
  direction: -1 | 1,
  currentTmuxSessionId: string,
  currentNodeKey: string,
): { index: number; node: TreeNode } | null {
  if (history.length === 0) return null;

  const isCurrentNode = (node: TreeNode): boolean =>
    (Boolean(currentTmuxSessionId) && node.tmux_session_id === currentTmuxSessionId) ||
    (Boolean(currentNodeKey) && node.node_key === currentNodeKey);

  const clampedIdx = Math.min(history.length - 1, Math.max(-1, index));

  if (direction === -1) {
    if (clampedIdx < 0) return null;
    const atIndex = history[clampedIdx];
    const atIndexLive = atIndex ? resolveLiveHistoryEntry(tree, atIndex) : null;
    const onIndexNode = Boolean(atIndexLive && isCurrentNode(atIndexLive));
    const startIdx = onIndexNode ? clampedIdx - 1 : clampedIdx;
    for (let i = startIdx; i >= 0; i--) {
      const live = resolveLiveHistoryEntry(tree, history[i]);
      if (live && !isCurrentNode(live)) {
        return { index: i, node: live };
      }
    }
    return null;
  }

  for (let i = clampedIdx + 1; i < history.length; i++) {
    const live = resolveLiveHistoryEntry(tree, history[i]);
    if (live && !isCurrentNode(live)) {
      return { index: i, node: live };
    }
  }
  return null;
}

export function buildQuickProjectDeriveValues(
  selectedNode: TreeNode | null,
  activeWorkspace: Workspace | null,
  projectFilter: string,
  configuredProjects: ProjectInfo[],
  prefs: Preferences,
  availableProfiles: Profile[],
): DeriveFormValues | null {
  if (selectedNode) {
    const project = (selectedNode.project || '').trim();
    let cwd = (selectedNode.cwd || '').trim();
    if (!cwd && project) {
      const info = findConfiguredProject(project, configuredProjects);
      if (info) {
        cwd = info.path || info.expanded_path || '';
      }
    }

    let agentType = 'agy';
    let profileId = '';
    if (selectedNode.agent_type === 'claude') {
      agentType = 'claude';
      profileId = 'claude';
    } else if (selectedNode.agent_type === 'codex') {
      agentType = 'codex';
      profileId = 'codex';
    } else if (selectedNode.agent_type === 'shell' || selectedNode.agent_type === 'other') {
      agentType = 'shell';
      profileId = '';
    } else {
      agentType = 'agy';
      profileId =
        selectedNode.profile_id &&
        selectedNode.profile_id !== 'claude' &&
        selectedNode.profile_id !== 'codex'
          ? selectedNode.profile_id
          : chooseDefaultProfile(selectedNode, prefs, availableProfiles);
    }

    return {
      parent: null,
      project,
      cwd,
      agentType,
      profileId,
      launchMode: prefs.launch_mode || 'direct',
      name: '',
      injectContext: false,
      contextPrompt: '',
      initialTask: '',
      workspaceId: activeWorkspace ? activeWorkspace.id : undefined,
    };
  }

  const filterProj = projectFilter.trim();
  if (filterProj) {
    const info = findConfiguredProject(filterProj, configuredProjects);
    return {
      parent: null,
      project: filterProj,
      cwd: info?.path || info?.expanded_path || '',
      agentType: 'agy',
      profileId: chooseDefaultProfile(null, prefs, availableProfiles),
      launchMode: prefs.launch_mode || 'direct',
      name: '',
      injectContext: false,
      contextPrompt: '',
      initialTask: '',
      workspaceId: activeWorkspace ? activeWorkspace.id : undefined,
    };
  }

  if (activeWorkspace) {
    const wsDefaults = resolveWorkspaceDefaults(activeWorkspace, configuredProjects);
    if (wsDefaults.project || wsDefaults.cwd) {
      return {
        parent: null,
        project: wsDefaults.project,
        cwd: wsDefaults.cwd,
        agentType: 'agy',
        profileId: chooseDefaultProfile(null, prefs, availableProfiles),
        launchMode: prefs.launch_mode || 'direct',
        name: '',
        injectContext: false,
        contextPrompt: '',
        initialTask: '',
        workspaceId: activeWorkspace.id,
      };
    }
  }

  return null;
}

export function shouldShowUpdateBanner(
  status: UpdateStatus | null,
  skippedVersion: string,
  dismissed: boolean,
): boolean {
  if (!status || !status.update_available || !status.latest_version) {
    return false;
  }
  if (dismissed) {
    return false;
  }
  const effectiveSkip = (status.skipped_version || skippedVersion || '').trim();
  if (effectiveSkip && effectiveSkip === status.latest_version.trim()) {
    return false;
  }
  if (status.state === 'downloading' || status.state === 'installing' || status.state === 'restarting') {
    return false;
  }
  return true;
}

export function formatByteSize(bytes?: number): string {
  if (!bytes || bytes <= 0) return '0 B';
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
}

export const DEFAULT_PROFILES: Profile[] = [
  { id: 'agy', label: 'agy', color: '#4f86f7' },
  { id: 'agy2', label: 'agy2', color: '#e67e22' },
  { id: 'agy3', label: 'agy3', color: '#a774e8' },
  { id: 'agy4', label: 'agy4', color: '#26a69a' },
];

export function isAgyProfile(profile: Profile): boolean {
  return profile.agent_type
    ? profile.agent_type === 'agy'
    : profile.id !== 'claude' && profile.id !== 'codex';
}

export function filterAgyProfiles(profiles: Profile[]): Profile[] {
  return profiles.filter(isAgyProfile);
}

export function matchesNodeTypeFilter(node: TreeNode, typeFilter: AgentTypeFilter): boolean {
  if (typeFilter === 'agy') return node.agent_type === 'agy';
  if (typeFilter === 'claude') return node.agent_type === 'claude';
  if (typeFilter === 'codex') return node.agent_type === 'codex';
  if (typeFilter === 'other') {
    return node.agent_type !== 'agy' && node.agent_type !== 'claude' && node.agent_type !== 'codex';
  }
  return true;
}

export function matchesNodeFilter(
  node: TreeNode,
  typeFilter: AgentTypeFilter,
  projectFilter: string,
): boolean {
  if (!matchesNodeTypeFilter(node, typeFilter)) return false;
  if (projectFilter && node.project !== projectFilter) return false;
  return true;
}

const NO_CHILDREN: TreeNode[] = [];

/**
 * Recursively strips ghost nodes that have no remaining descendants, preserving references
 * when nothing is pruned (R3-H-06). Used when switching to a scope where exited historical
 * children are hidden while the cached tree snapshot still carries them.
 */
export function pruneDeadGhostNodes(nodes: TreeNode[]): TreeNode[] {
  let changed = false;
  const out: TreeNode[] = [];
  for (const node of nodes) {
    const children = node.children ?? NO_CHILDREN;
    const keptChildren = children.length > 0 ? pruneDeadGhostNodes(children) : children;
    if (node.kind === 'ghost' && keptChildren.length === 0) {
      changed = true;
      continue;
    }
    if (keptChildren === children) {
      out.push(node);
    } else {
      changed = true;
      out.push({
        ...node,
        children: keptChildren,
      });
    }
  }
  return changed ? out : nodes;
}

function filterTreeNodesStrict(
  nodes: TreeNode[],
  typeFilter: AgentTypeFilter,
  projectFilter: string,
  showExitedChildren = false,
): TreeNode[] {
  if (typeFilter === 'all' && !projectFilter) {
    return nodes;
  }
  // R3-H-06: subtrees the filter does not prune keep their references (and the input array
  // comes back as-is when nothing is pruned), so a filtered sidebar re-renders only the rows
  // an update actually touched.
  let changed = false;
  const out: TreeNode[] = [];
  for (const node of nodes) {
    const children = node.children ?? NO_CHILDREN;
    const filteredChildren = filterTreeNodesStrict(
      children,
      typeFilter,
      projectFilter,
      showExitedChildren,
    );
    const selfMatch =
      (showExitedChildren || node.kind === 'live') &&
      matchesNodeFilter(node, typeFilter, projectFilter);
    if (selfMatch || filteredChildren.length > 0) {
      if (filteredChildren === children) {
        out.push(node);
      } else {
        changed = true;
        out.push({
          ...node,
          children: filteredChildren,
        });
      }
    } else {
      changed = true;
    }
  }
  return changed ? out : nodes;
}

export function treeHasLiveNode(root: TreeNode): boolean {
  if (root.kind === 'live') return true;
  for (const child of root.children ?? []) {
    if (treeHasLiveNode(child)) return true;
  }
  return false;
}

function treeHasTypeMatch(root: TreeNode, typeFilter: AgentTypeFilter): boolean {
  if (matchesNodeTypeFilter(root, typeFilter)) return true;
  for (const child of root.children ?? []) {
    if (treeHasTypeMatch(child, typeFilter)) return true;
  }
  return false;
}

/**
 * Filters the active projection tree while preserving full skeleton ancestor chains
 * above every matching live node.
 *
 * When `wholeTreeTypeFilter` is true and a specific agent type filter is active,
 * any tree (after project filtering, if any) that contains at least one node
 * matching `typeFilter` is kept intact — exempting other nodes in the same tree
 * from the agent type filter so mixed-type trees stay complete.
 *
 * When `showExitedChildren` is false, dead ghost leaves (with no live descendants)
 * are pruned. When `showExitedChildren` is true, exited ghost children that match the
 * active filters stay attached to trees that still contain at least one live node.
 */
export function filterTreeNodes(
  nodes: TreeNode[],
  typeFilter: AgentTypeFilter,
  projectFilter: string,
  wholeTreeTypeFilter = true,
  showExitedChildren = false,
): TreeNode[] {
  const base = showExitedChildren ? nodes : pruneDeadGhostNodes(nodes);
  if (typeFilter === 'all' && !projectFilter) {
    return base;
  }
  if (!wholeTreeTypeFilter || typeFilter === 'all') {
    const strict = filterTreeNodesStrict(base, typeFilter, projectFilter, showExitedChildren);
    return showExitedChildren ? strict.filter((root) => treeHasLiveNode(root)) : strict;
  }
  const projectScoped = projectFilter
    ? filterTreeNodesStrict(base, 'all', projectFilter, showExitedChildren)
    : base;
  return projectScoped.filter((root) => treeHasLiveNode(root) && treeHasTypeMatch(root, typeFilter));
}

/**
 * Filters pure-ghost inactive workspace trees by agent type without pruning dead ghosts or
 * requiring a live node (the entire tree is intentionally retained as a historical skeleton).
 */
export function filterInactiveTreeNodes(
  nodes: TreeNode[],
  typeFilter: AgentTypeFilter,
  wholeTreeTypeFilter = true,
): TreeNode[] {
  if (nodes.length === 0 || typeFilter === 'all') {
    return nodes;
  }
  if (!wholeTreeTypeFilter) {
    return filterTreeNodesStrict(nodes, typeFilter, '', true);
  }
  return nodes.filter((root) => treeHasTypeMatch(root, typeFilter));
}

export function inactiveTreePromptKey(workspaceId: string, treeKey: string): string {
  return `${workspaceId}:${treeKey}`;
}

/**
 * Collects pure-ghost inactive roots belonging to `workspace` that are still backed by
 * `workspace.members` and not already present among `activeRoots`.
 */
export function collectInactiveRootsForWorkspace(
  tree: TreeResponse,
  workspace: Workspace | null,
  activeRoots: TreeNode[] = [],
): TreeNode[] {
  if (!workspace || !workspace.members?.length || !tree.inactive_workspace_trees?.length) return [];
  const activeKeys = new Set(activeRoots.map((r) => r.node_key));
  const out: TreeNode[] = [];
  const seen = new Set<string>();
  for (const entry of tree.inactive_workspace_trees) {
    if (entry.workspace_id !== workspace.id || !entry.root) continue;
    if (activeKeys.has(entry.root.node_key) || seen.has(entry.root.node_key)) continue;
    seen.add(entry.root.node_key);
    out.push(entry.root);
  }
  return out;
}

/**
 * Lists inactive workspace trees awaiting user confirmation (keep vs remove), ordered with
 * the active workspace first, then workspace list order.
 */
export function collectPendingInactiveWorkspaceTrees(
  tree: TreeResponse,
  workspaces: Workspace[],
  activeWorkspaceId: string,
  deferredKeys: ReadonlySet<string> = new Set(),
): InactiveWorkspaceTree[] {
  const entries = tree.inactive_workspace_trees ?? [];
  if (entries.length === 0 || workspaces.length === 0) return [];
  const wsById = new Map<string, Workspace>();
  const wsOrder = new Map<string, number>();
  workspaces.forEach((ws, idx) => {
    wsById.set(ws.id, ws);
    wsOrder.set(ws.id, idx);
  });

  const pending: InactiveWorkspaceTree[] = [];
  const seen = new Set<string>();
  for (const entry of entries) {
    if (entry.status !== 'pending' || !entry.root) continue;
    const ws = wsById.get(entry.workspace_id);
    if (!ws || !ws.members?.length) continue;
    const promptKey = inactiveTreePromptKey(entry.workspace_id, entry.tree_key);
    if (seen.has(promptKey) || deferredKeys.has(promptKey)) continue;
    seen.add(promptKey);
    pending.push(entry);
  }

  pending.sort((a, b) => {
    const aActive = a.workspace_id === activeWorkspaceId ? 0 : 1;
    const bActive = b.workspace_id === activeWorkspaceId ? 0 : 1;
    if (aActive !== bActive) return aActive - bActive;
    const aIdx = wsOrder.get(a.workspace_id) ?? Number.MAX_SAFE_INTEGER;
    const bIdx = wsOrder.get(b.workspace_id) ?? Number.MAX_SAFE_INTEGER;
    if (aIdx !== bIdx) return aIdx - bIdx;
    return a.tree_key.localeCompare(b.tree_key);
  });
  return pending;
}

export function flattenTree(nodes: TreeNode[]): TreeNode[] {
  const result: TreeNode[] = [];
  const walk = (list: TreeNode[]) => {
    for (const node of list) {
      result.push(node);
      if (node.children?.length) {
        walk(node.children);
      }
    }
  };
  walk(nodes);
  return result;
}

export function findNodeInTree(
  nodes: TreeNode[],
  predicate: (node: TreeNode) => boolean,
): TreeNode | null {
  for (const node of nodes) {
    if (predicate(node)) return node;
    if (node.children?.length) {
      const found = findNodeInTree(node.children, predicate);
      if (found) return found;
    }
  }
  return null;
}

export function findNodePath(
  nodes: TreeNode[],
  predicate: (node: TreeNode) => boolean,
): TreeNode[] {
  for (const node of nodes) {
    if (predicate(node)) {
      return [node];
    }
    if (node.children?.length) {
      const sub = findNodePath(node.children, predicate);
      if (sub.length > 0) {
        return [node, ...sub];
      }
    }
  }
  return [];
}

/**
 * Checks whether a single TreeNode matches a persisted WorkspaceMember anchor.
 */
export function memberMatchesNode(member: WorkspaceMember, node: TreeNode): boolean {
  if (member.member_key && member.member_key === node.node_key) {
    return true;
  }
  if (member.av_session_id && node.av_session_id && member.av_session_id === node.av_session_id) {
    return true;
  }
  if (member.tmux_session_id && node.tmux_session_id && member.tmux_session_id === node.tmux_session_id) {
    if (!member.tmux_created_at || !node.tmux_created_at || member.tmux_created_at === node.tmux_created_at) {
      return true;
    }
  }
  return false;
}

/**
 * Returns true if ANY node inside `root`'s entire session tree matches ANY workspace member.
 * Because workspaces include whole session trees, matching any node pulls in the full tree.
 */
export function treeContainsMember(root: TreeNode, members: WorkspaceMember[]): boolean {
  if (!members || members.length === 0) return false;
  const nodes = flattenTree([root]);
  for (const node of nodes) {
    for (const member of members) {
      if (memberMatchesNode(member, node)) {
        return true;
      }
    }
  }
  return false;
}

/**
 * Filters top-level session trees by workspace membership.
 * Pulling in any node of a session tree preserves the entire tree and its parent-child hierarchy intact.
 */
export function filterRootsByWorkspace(
  roots: TreeNode[],
  workspace: Workspace | null,
): TreeNode[] {
  if (!workspace) return roots;
  if (!workspace.members || workspace.members.length === 0) return [];
  return roots.filter((root) => treeContainsMember(root, workspace.members));
}

/**
 * Finds the top-level root tree in `roots` that contains `target`.
 */
export function findContainingRoot(roots: TreeNode[], target: TreeNode): TreeNode | null {
  for (const root of roots) {
    const matched = findNodeInTree(
      [root],
      (n) =>
        n.node_key === target.node_key ||
        (Boolean(target.av_session_id) && n.av_session_id === target.av_session_id) ||
        (Boolean(target.tmux_session_id) && n.tmux_session_id === target.tmux_session_id),
    );
    if (matched) return root;
  }
  return null;
}

/**
 * Builds the canonical WorkspaceMember anchor for the entire session tree containing `node`.
 * Anchoring on the top-level root ensures future derived children stay in the workspace automatically.
 */
export function buildWorkspaceMemberForTree(roots: TreeNode[], node: TreeNode): WorkspaceMember {
  const anchor = findContainingRoot(roots, node) ?? node;
  if (anchor.av_session_id) {
    return {
      member_key: `av:${anchor.av_session_id}`,
      av_session_id: anchor.av_session_id,
      tmux_session_id: anchor.tmux_session_id || undefined,
      tmux_created_at: anchor.tmux_created_at || undefined,
    };
  }
  return {
    member_key: anchor.node_key,
    tmux_session_id: anchor.tmux_session_id || undefined,
    tmux_created_at: anchor.tmux_created_at || undefined,
  };
}

/**
 * Builds WorkspaceMember entries for every node of the session tree containing `node`: the
 * root anchor (see buildWorkspaceMemberForTree) first, then each other node by its node key.
 * Recording the whole tree keeps the rest of it in the workspace when one node — the root,
 * typically — is killed and the remaining nodes split into separate top-level trees.
 */
export function buildWorkspaceMembersForTree(roots: TreeNode[], node: TreeNode): WorkspaceMember[] {
  const anchor = findContainingRoot(roots, node) ?? node;
  const members: WorkspaceMember[] = [buildWorkspaceMemberForTree(roots, node)];
  const seen = new Set<string>([members[0].member_key]);
  for (const n of flattenTree([anchor])) {
    if (!n.node_key || seen.has(n.node_key)) continue;
    if (n.av_session_id && seen.has(`av:${n.av_session_id}`)) continue;
    seen.add(n.node_key);
    members.push({
      member_key: n.node_key,
      av_session_id: n.av_session_id || undefined,
      tmux_session_id: n.tmux_session_id || undefined,
      tmux_created_at: n.tmux_created_at || undefined,
    });
  }
  return members;
}

/**
 * Collects all keys/IDs across the entire session tree containing `node` so removing any node
 * cleanly detaches the entire tree from the workspace even if an interior node was originally added.
 */
export function collectTreeRemovalPayload(
  roots: TreeNode[],
  node: TreeNode,
): RemoveWorkspaceMembersRequest {
  const root = findContainingRoot(roots, node) ?? node;
  const allNodes = flattenTree([root]);
  const memberKeys = new Set<string>();
  const avSessionIds = new Set<string>();
  const tmuxSessionIds = new Set<string>();

  for (const n of allNodes) {
    if (n.node_key) memberKeys.add(n.node_key);
    if (n.av_session_id) {
      avSessionIds.add(n.av_session_id);
      memberKeys.add(`av:${n.av_session_id}`);
    }
    if (n.tmux_session_id) tmuxSessionIds.add(n.tmux_session_id);
  }
  return {
    member_keys: Array.from(memberKeys),
    av_session_ids: Array.from(avSessionIds),
    tmux_session_ids: Array.from(tmuxSessionIds),
  };
}

/**
 * Collects unique project names represented across a list of trees.
 */
export function collectTreeProjects(roots: TreeNode[]): string[] {
  const set = new Set<string>();
  for (const n of flattenTree(roots)) {
    if (n.project) set.add(n.project);
  }
  return Array.from(set).sort((a, b) => a.localeCompare(b));
}

export function isNodePending(node: TreeNode | null | undefined): boolean {
  return Boolean(
    node &&
      node.kind === 'live' &&
      (node.state === 'waiting_input' || node.state === 'done' || node.unread_done),
  );
}

export function countUnreadNodes(nodes: TreeNode[]): number {
  let count = 0;
  for (const node of flattenTree(nodes)) {
    if (isNodePending(node)) {
      count += 1;
    }
  }
  return count;
}

export function countWorkspaceUnread(roots: TreeNode[], workspace: Workspace): number {
  return countUnreadNodes(filterRootsByWorkspace(roots, workspace));
}

export function workspaceHasWaiting(roots: TreeNode[], workspace: Workspace): boolean {
  const trees = filterRootsByWorkspace(roots, workspace);
  return flattenTree(trees).some((n) => n.kind === 'live' && n.state === 'waiting_input');
}

/** R3-M-28: whether two workspace lists hold the same content (server JSON, same key order). */
export function sameWorkspaceList(a: Workspace[], b: Workspace[]): boolean {
  if (a === b) return true;
  if (a.length !== b.length) return false;
  return JSON.stringify(a) === JSON.stringify(b);
}

export interface WorkspaceSummary {
  /** Top-level session trees pulled into the workspace, in tree order (filterRootsByWorkspace). */
  roots: TreeNode[];
  /** Pending live nodes across those trees (countWorkspaceUnread). */
  unread: number;
  /** Whether a live node in those trees waits for input (workspaceHasWaiting). */
  waiting: boolean;
  /** R3-M-09: how many of `unread` wait for input (the rest are finished, unread turns). */
  waitingCount: number;
}

export interface WorkspaceIndex {
  byId: Map<string, WorkspaceSummary>;
  /** Pending live nodes across every root (countUnreadNodes(roots)). */
  totalUnread: number;
  /** R3-M-09: live nodes waiting for input across every root (a subset of totalUnread). */
  totalWaiting: number;
}

/**
 * R3-H-06: summarizes every workspace in one walk over the tree. Calling
 * filterRootsByWorkspace / countWorkspaceUnread / workspaceHasWaiting per workspace re-walks
 * the whole tree once per workspace and per member (O(N × M) on every SSE event); here the
 * members are indexed by key, AgentsView id and tmux id first, so each node is looked up
 * once: O(N + M). Matching follows memberMatchesNode exactly.
 */
export function indexWorkspaces(roots: TreeNode[], workspaces: Workspace[]): WorkspaceIndex {
  const byKey = new Map<string, number[]>();
  const byAv = new Map<string, number[]>();
  const byTmux = new Map<string, Array<{ ws: number; createdAt?: number }>>();
  const add = <T>(map: Map<string, T[]>, key: string, value: T): void => {
    const list = map.get(key);
    if (list) list.push(value);
    else map.set(key, [value]);
  };
  workspaces.forEach((ws, i) => {
    for (const m of ws.members ?? []) {
      if (m.member_key) add(byKey, m.member_key, i);
      if (m.av_session_id) add(byAv, m.av_session_id, i);
      if (m.tmux_session_id) add(byTmux, m.tmux_session_id, { ws: i, createdAt: m.tmux_created_at });
    }
  });

  const summaries: WorkspaceSummary[] = workspaces.map(() => ({
    roots: [],
    unread: 0,
    waiting: false,
    waitingCount: 0,
  }));
  const matched = new Set<number>();
  let totalUnread = 0;
  let totalWaiting = 0;
  let rootUnread = 0;
  let rootWaiting = 0;
  const visit = (node: TreeNode): void => {
    if (isNodePending(node)) rootUnread += 1;
    if (node.kind === 'live' && node.state === 'waiting_input') rootWaiting += 1;
    if (node.node_key) {
      for (const i of byKey.get(node.node_key) ?? []) matched.add(i);
    }
    if (node.av_session_id) {
      for (const i of byAv.get(node.av_session_id) ?? []) matched.add(i);
    }
    if (node.tmux_session_id) {
      for (const m of byTmux.get(node.tmux_session_id) ?? []) {
        if (!m.createdAt || !node.tmux_created_at || m.createdAt === node.tmux_created_at) {
          matched.add(m.ws);
        }
      }
    }
    for (const child of node.children ?? []) visit(child);
  };
  for (const root of roots) {
    matched.clear();
    rootUnread = 0;
    rootWaiting = 0;
    visit(root);
    totalUnread += rootUnread;
    totalWaiting += rootWaiting;
    for (const i of matched) {
      const summary = summaries[i];
      summary.roots.push(root);
      summary.unread += rootUnread;
      summary.waitingCount += rootWaiting;
      summary.waiting ||= rootWaiting > 0;
    }
  }

  const byId = new Map<string, WorkspaceSummary>();
  workspaces.forEach((ws, i) => {
    if (!byId.has(ws.id)) byId.set(ws.id, summaries[i]);
  });
  return { byId, totalUnread, totalWaiting };
}

/**
 * Selects the next pending live node prioritized by `waiting_input` before `done`,
 * cycling across all pending nodes so repeated jumps can reach `done` items even when
 * a `waiting_input` node remains active.
 */
export function pickNextUrgentNode(
  roots: TreeNode[],
  currentNodeKey: string,
  currentTmuxSessionID = '',
): TreeNode | null {
  const flat = flattenTree(roots).filter((n) => n.kind === 'live');
  const waiting = flat.filter((n) => n.state === 'waiting_input');
  const done = flat.filter(
    (n) => n.state !== 'waiting_input' && (n.state === 'done' || n.unread_done),
  );
  const candidates = [...waiting, ...done];
  if (candidates.length === 0) return null;

  const currentIdx = candidates.findIndex(
    (n) =>
      (currentTmuxSessionID && n.tmux_session_id === currentTmuxSessionID) ||
      (currentNodeKey && n.node_key === currentNodeKey),
  );
  if (currentIdx === -1 || candidates.length === 1) {
    return candidates[0];
  }
  return candidates[(currentIdx + 1) % candidates.length];
}

/**
 * Selects the next manually highlighted live node, cycling across all highlighted nodes.
 */
export function pickNextHighlightedNode(
  roots: TreeNode[],
  currentNodeKey: string,
  currentTmuxSessionID = '',
): TreeNode | null {
  const candidates = flattenTree(roots).filter((n) => n.kind === 'live' && Boolean(n.highlighted));
  if (candidates.length === 0) return null;

  const currentIdx = candidates.findIndex(
    (n) =>
      (currentTmuxSessionID && n.tmux_session_id === currentTmuxSessionID) ||
      (currentNodeKey && n.node_key === currentNodeKey),
  );
  if (currentIdx === -1 || candidates.length === 1) {
    return candidates[0];
  }
  return candidates[(currentIdx + 1) % candidates.length];
}

/**
 * Resolves the active node across tree updates while keeping PTY identity stable
 * when a node's `node_key` upgrades from `tmux:...` to `av:...`.
 */
export function resolveSelectedNode(
  tree: TreeResponse,
  selectedTmuxSessionID: string,
  selectedNodeKey: string,
  selectedTmuxCreatedAt = 0,
  activeWorkspaceId = '',
): TreeNode | null {
  if (selectedTmuxSessionID) {
    // R3-M-04: a reused `$N` with another creation time is another session: fall back to the
    // node key (stable for agent sessions), and clear the selection if that finds nothing.
    const byTmux = findNodeInTree(
      tree.roots,
      (n) => n.kind === 'live' && sameTmuxSession(n, selectedTmuxSessionID, selectedTmuxCreatedAt),
    );
    if (byTmux) return byTmux;
  }
  if (selectedNodeKey) {
    const byKey = findNodeInTree(tree.roots, (n) => n.node_key === selectedNodeKey);
    if (byKey) return byKey;
    if (activeWorkspaceId && tree.inactive_workspace_trees?.length) {
      for (const entry of tree.inactive_workspace_trees) {
        if (entry.workspace_id !== activeWorkspaceId || !entry.root) continue;
        const inactiveMatch = findNodeInTree([entry.root], (n) => n.node_key === selectedNodeKey);
        if (inactiveMatch) return inactiveMatch;
      }
    }
  }
  return null;
}

export function resolveParentCID(parent: TreeNode | null): string {
  if (!parent) return '';
  if (parent.raw_cid) return parent.raw_cid;
  if (parent.av_session_id) {
    const idx = parent.av_session_id.indexOf(':');
    return idx >= 0 ? parent.av_session_id.slice(idx + 1) : parent.av_session_id;
  }
  return '';
}

export function interpolateContextPrompt(template: string, parent: TreeNode | null): string {
  const cid = resolveParentCID(parent);
  return template.replace(/\{\{\s*parent_cid\s*\}\}/g, cid);
}

export function chooseDefaultProfile(
  parent: TreeNode | null,
  prefs: Preferences,
  availableProfiles: Profile[],
): string {
  const agyProfiles = filterAgyProfiles(availableProfiles);
  const validIds = new Set(agyProfiles.map((p) => p.id));
  const isAllowedAgyId = (id: string | undefined): id is string => {
    const trimmed = (id ?? '').trim();
    if (!trimmed || trimmed === 'claude' || trimmed === 'codex') return false;
    return validIds.size === 0 || validIds.has(trimmed);
  };

  if (prefs.profile_strategy === 'inherit' && isAllowedAgyId(parent?.profile_id)) {
    return parent!.profile_id.trim();
  }
  if (isAllowedAgyId(prefs.default_profile)) {
    return prefs.default_profile.trim();
  }
  return agyProfiles[0]?.id ?? 'agy';
}

export interface DeriveFormValues {
  parent: TreeNode | null;
  project: string;
  cwd: string;
  agentType: string;
  profileId: string;
  launchMode: 'direct' | 'shell';
  name: string;
  injectContext: boolean;
  contextPrompt: string;
  initialTask: string;
  workspaceId?: string;
}

export function buildDerivePayload(values: DeriveFormValues): DeriveRequest {
  const parentAvId = values.parent?.av_session_id || undefined;
  const parentNodeKey = values.parent?.node_key || undefined;
  const trimmedName = values.name.trim();
  const trimmedTask = values.initialTask.trim();
  const trimmedContext = values.contextPrompt.trim();
  const trimmedWs = values.workspaceId?.trim();

  const agentType = values.agentType || 'agy';
  let profileId = '';
  if (agentType === 'claude') {
    profileId = 'claude';
  } else if (agentType === 'codex') {
    profileId = 'codex';
  } else if (agentType === 'agy') {
    const trimmedProfile = (values.profileId ?? '').trim();
    profileId =
      trimmedProfile && trimmedProfile !== 'claude' && trimmedProfile !== 'codex'
        ? trimmedProfile
        : 'agy';
  } else {
    profileId = '';
  }

  const req: DeriveRequest = {
    parent_node_key: parentNodeKey,
    parent_av_session_id: parentAvId,
    project: values.project.trim(),
    cwd: values.cwd.trim(),
    agent_type: agentType,
    profile_id: profileId,
    launch_mode: values.launchMode,
    name: trimmedName || undefined,
    inject_context: values.injectContext && Boolean(parentAvId),
    context_prompt: values.injectContext && trimmedContext ? trimmedContext : undefined,
    initial_task: trimmedTask || undefined,
  };
  if (trimmedWs) {
    req.workspace_id = trimmedWs;
  }
  return req;
}

/**
 * Matches an SSE `state_changed` event against a live TreeNode.
 * Whenever both sides carry non-empty `tmux_session_id` values, tmux identity is
 * authoritative and mismatches return `false` immediately without falling through
 * to `av_session_id` or `node_key` (H-06).
 */
export function stateEventMatchesNode(
  node: Pick<TreeNode, 'kind' | 'node_key' | 'tmux_session_id' | 'av_session_id'>,
  evt: Pick<SseStateChangedEvent, 'node_key' | 'tmux_session_id' | 'av_session_id'>,
): boolean {
  if (node.kind !== 'live') return false;
  const nodeTmux = (node.tmux_session_id ?? '').trim();
  const evtTmux = (evt.tmux_session_id ?? '').trim();
  if (nodeTmux && evtTmux) {
    return nodeTmux === evtTmux;
  }
  return Boolean(
    (evt.node_key && node.node_key === evt.node_key) ||
      (evt.av_session_id && node.av_session_id === evt.av_session_id),
  );
}

/**
 * Matches an SSE `state_changed` event against the active selection (`selectedNode`
 * + `selectedTmuxSessionID` + `selectedNodeKey`), enforcing the H-06 tmux mismatch guard.
 */
export function stateEventMatchesSelection(
  selected: TreeNode | null,
  selectedTmuxSessionID: string,
  selectedNodeKey: string,
  evt: Pick<SseStateChangedEvent, 'node_key' | 'tmux_session_id' | 'av_session_id'>,
): boolean {
  if (selected && selected.kind !== 'live') {
    return false;
  }
  const evtTmux = (evt.tmux_session_id ?? '').trim();
  const selectedTmux = (selected?.tmux_session_id ?? '').trim();
  const fallbackTmux = (selectedTmuxSessionID ?? '').trim();
  const targetTmux = selectedTmux || fallbackTmux;

  if (targetTmux && evtTmux) {
    return targetTmux === evtTmux;
  }

  if (selected) {
    if (selected.av_session_id && evt.av_session_id && selected.av_session_id === evt.av_session_id) {
      return true;
    }
    if (selected.node_key && evt.node_key && selected.node_key === evt.node_key) {
      return true;
    }
  }

  if (selectedNodeKey && evt.node_key && selectedNodeKey === evt.node_key) {
    return true;
  }

  return false;
}

export function applyStateChangedToTree(
  tree: TreeResponse,
  evt: SseStateChangedEvent,
): { tree: TreeResponse; matched: boolean } {
  let matched = false;
  const patchList = (nodes: TreeNode[]): TreeNode[] => {
    let listChanged = false;
    const nextNodes = nodes.map((node) => {
      const isMatch = stateEventMatchesNode(node, evt);
      const children = node.children?.length ? patchList(node.children) : node.children;
      if (isMatch) {
        matched = true;
        listChanged = true;
        return {
          ...node,
          state: evt.state,
          state_detail: evt.detail ?? node.state_detail,
          unread_done: evt.unread_done,
          highlighted: typeof evt.highlighted === 'boolean' ? evt.highlighted : node.highlighted,
          children: children ?? [],
        };
      }
      if (children !== node.children) {
        listChanged = true;
        return { ...node, children };
      }
      return node;
    });
    return listChanged ? nextNodes : nodes;
  };

  const roots = patchList(tree.roots);
  const collapsed = patchList(tree.collapsed);
  if (!matched) {
    return {
      matched: false,
      tree,
    };
  }
  return {
    matched: true,
    tree: {
      ...tree,
      roots,
      collapsed,
      unread_count: typeof evt.unread_count === 'number' ? evt.unread_count : countUnreadNodes(roots),
    },
  };
}

function defaultClearedStateForNode(node: TreeNode): TreeNode['state'] {
  if (node.agent_type === 'shell') return 'shell';
  if (node.agent_type === 'agy' || node.agent_type === 'claude' || node.agent_type === 'codex') {
    return 'idle';
  }
  return 'other';
}

/**
 * R3-M-29: maps every node of `nodes` (depth first) through `patch`, copying only the nodes on
 * the path to a changed one. Unchanged nodes, child arrays and the list itself keep their
 * references (as in applyStateChangedToTree), so clearing one session's badge no longer copies
 * the whole tree and re-renders every row. `patch` returns `node` itself for "no change".
 */
function patchTreeNodes(nodes: TreeNode[], patch: (node: TreeNode) => TreeNode): TreeNode[] {
  let changed = false;
  const next = nodes.map((node) => {
    const children = node.children?.length ? patchTreeNodes(node.children, patch) : node.children;
    const patched = patch(node);
    if (patched === node && children === node.children) {
      return node;
    }
    changed = true;
    return { ...patched, children };
  });
  return changed ? next : nodes;
}

/** Replaces `roots` (and the derived unread count) unless the patch changed nothing. */
function withPatchedRoots(tree: TreeResponse, roots: TreeNode[]): TreeResponse {
  if (roots === tree.roots) {
    return tree;
  }
  return {
    ...tree,
    roots,
    unread_count: countUnreadNodes(roots),
  };
}

export function clearPendingOnNodeInTree(
  tree: TreeResponse,
  nodeKey: string,
  tmuxSessionID: string,
  resolvedState?: TreeNode['state'],
): TreeResponse {
  const targetTmux = (tmuxSessionID ?? '').trim();
  const roots = patchTreeNodes(tree.roots, (node) => {
    const nodeTmux = (node.tmux_session_id ?? '').trim();
    const isMatch =
      node.kind === 'live' &&
      (nodeTmux && targetTmux
        ? nodeTmux === targetTmux
        : Boolean(nodeKey && node.node_key === nodeKey));
    if (!isMatch || !isNodePending(node)) {
      return node;
    }
    const nextState =
      resolvedState || (node.state === 'working' ? 'working' : defaultClearedStateForNode(node));
    return {
      ...node,
      state: nextState,
      state_detail: nextState === 'working' ? node.state_detail : '',
      unread_done: false,
    };
  });
  return withPatchedRoots(tree, roots);
}

export function markUnreadOnNodeInTree(
  tree: TreeResponse,
  nodeKey: string,
  tmuxSessionID: string,
  resolvedState?: TreeNode['state'],
  unreadDone = true,
): TreeResponse {
  const targetTmux = (tmuxSessionID ?? '').trim();
  const roots = patchTreeNodes(tree.roots, (node) => {
    const nodeTmux = (node.tmux_session_id ?? '').trim();
    const isMatch =
      node.kind === 'live' &&
      (nodeTmux && targetTmux
        ? nodeTmux === targetTmux
        : Boolean(nodeKey && node.node_key === nodeKey));
    if (!isMatch) {
      return node;
    }
    const nextState =
      resolvedState ||
      (node.state === 'waiting_input' || node.state === 'working' ? node.state : 'done');
    const nextUnreadDone = nextState === 'waiting_input' ? false : unreadDone;
    return {
      ...node,
      state: nextState,
      unread_done: nextUnreadDone,
    };
  });
  return withPatchedRoots(tree, roots);
}

export function setHighlightOnNodeInTree(
  tree: TreeResponse,
  nodeKey: string,
  tmuxSessionID: string,
  highlighted: boolean,
): TreeResponse {
  const targetTmux = (tmuxSessionID ?? '').trim();
  const patch = (node: TreeNode): TreeNode => {
    const nodeTmux = (node.tmux_session_id ?? '').trim();
    const isMatch =
      node.kind === 'live' &&
      (nodeTmux && targetTmux
        ? nodeTmux === targetTmux
        : Boolean(nodeKey && node.node_key === nodeKey));
    if (!isMatch || Boolean(node.highlighted) === highlighted) {
      return node;
    }
    return {
      ...node,
      highlighted,
    };
  };
  const roots = patchTreeNodes(tree.roots, patch);
  const collapsed = patchTreeNodes(tree.collapsed, patch);
  if (roots === tree.roots && collapsed === tree.collapsed) {
    return tree;
  }
  return {
    ...tree,
    roots,
    collapsed,
  };
}

export function clearDoneOnNodeInTree(
  tree: TreeResponse,
  nodeKey: string,
  tmuxSessionID: string,
): TreeResponse {
  const targetTmux = (tmuxSessionID ?? '').trim();
  const roots = patchTreeNodes(tree.roots, (node) => {
    const nodeTmux = (node.tmux_session_id ?? '').trim();
    const isMatch =
      nodeTmux && targetTmux
        ? nodeTmux === targetTmux
        : Boolean(nodeKey && node.node_key === nodeKey);
    if (!isMatch || node.state === 'waiting_input' || !(node.state === 'done' || node.unread_done)) {
      return node;
    }
    return {
      ...node,
      state: node.state === 'done' ? defaultClearedStateForNode(node) : node.state,
      unread_done: false,
    };
  });
  return withPatchedRoots(tree, roots);
}

const NODE_STATES = new Set<string>(['working', 'waiting_input', 'done', 'idle', 'shell', 'other', 'ghost']);

/**
 * R3-M-05: applies the `states` of a states-only SSE snapshot (sent when the server could not
 * build the tree in time) to the current tree, so sessions that changed while the stream was
 * down do not stay stuck until the next topology change. Records are matched like
 * state_changed events (tmux id first, never across different tmux ids); nodes without a
 * record keep their state. Unchanged subtrees keep their references.
 */
export function applySnapshotStatesToTree(
  tree: TreeResponse,
  states: Record<string, SseSnapshotSessionState> | undefined,
  unreadCount?: number,
): TreeResponse {
  const byTmux = new Map<string, SseSnapshotSessionState>();
  const byKey = new Map<string, SseSnapshotSessionState>();
  const byAv = new Map<string, SseSnapshotSessionState>();
  for (const [key, rec] of Object.entries(states ?? {})) {
    if (!rec || typeof rec !== 'object' || !NODE_STATES.has(rec.state ?? '')) continue;
    const tmux = (rec.tmux_session_id ?? '').trim();
    if (tmux) byTmux.set(tmux, rec);
    const nodeKey = rec.node_key || key;
    if (nodeKey) byKey.set(nodeKey, rec);
    if (rec.av_session_id) byAv.set(rec.av_session_id, rec);
  }

  const patch = (node: TreeNode): TreeNode => {
    if (node.kind !== 'live') return node;
    const tmux = (node.tmux_session_id ?? '').trim();
    let rec = tmux ? byTmux.get(tmux) : undefined;
    if (!rec) {
      const candidate =
        byKey.get(node.node_key) ?? (node.av_session_id ? byAv.get(node.av_session_id) : undefined);
      const candidateTmux = (candidate?.tmux_session_id ?? '').trim();
      if (candidate && !(tmux && candidateTmux && candidateTmux !== tmux)) rec = candidate;
    }
    if (!rec) return node;
    const state = rec.state as TreeNode['state'];
    const detail = rec.detail ?? '';
    const unreadDone = Boolean(rec.unread_done);
    const highlighted =
      typeof rec.highlighted === 'boolean' ? rec.highlighted : Boolean(node.highlighted);
    if (
      node.state === state &&
      node.unread_done === unreadDone &&
      (node.state_detail ?? '') === detail &&
      Boolean(node.highlighted) === highlighted
    ) {
      return node;
    }
    return { ...node, state, state_detail: detail, unread_done: unreadDone, highlighted };
  };

  const roots = patchTreeNodes(tree.roots, patch);
  const collapsed = patchTreeNodes(tree.collapsed, patch);
  const unread =
    typeof unreadCount === 'number'
      ? unreadCount
      : roots !== tree.roots
        ? countUnreadNodes(roots)
        : tree.unread_count;
  if (roots === tree.roots && collapsed === tree.collapsed && unread === tree.unread_count) {
    return tree;
  }
  return { ...tree, roots, collapsed, unread_count: unread };
}

/**
 * R4-webstore-07: names this page load (focus lease, own note events, note drafts). Never
 * stored: duplicating a tab copies sessionStorage, and two pages with one ID ignore each
 * other's note edits and drop each other's focus. A reload clears its lease on pagehide.
 */
function createClientId(): string {
  // randomUUID only exists in secure contexts (https, localhost).
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    return crypto.randomUUID();
  }
  const part = () => Math.random().toString(36).slice(2, 12);
  return `web-${part()}${part()}`;
}

function readStoredActiveWorkspace(): string {
  return readWindowValue(ACTIVE_WORKSPACE_STORAGE_KEY);
}

function writeStoredActiveWorkspace(id: string): void {
  writeWindowValue(ACTIVE_WORKSPACE_STORAGE_KEY, id);
}

const NOTIFICATION_PROMPT_DISMISSED_KEY = 'agentmux_notify_prompt_dismissed';
/** R3-M-13: the folds in effect while the name filter shows every match. */
const EMPTY_KEY_SET: ReadonlySet<string> = new Set();
const EMPTY_NOTES: NoteMeta[] = [];
const EMPTY_FOLDER_CHOICES: FolderChoiceOption[] = [];

export interface FolderModalState {
  mode: 'create' | 'edit';
  folder?: SessionFolder;
  /** Host session node when creating an in-tree folder; null/undefined = root level. */
  scopeNode?: TreeNode | null;
  /** Parent folder ID when creating a nested subfolder. */
  parentFolderId?: string;
  /** Session node to immediately assign into the newly created folder. */
  assignNode?: TreeNode | null;
}

export interface FolderDropConfirmState {
  source: TreeNode;
  targetFolder: SessionFolder;
  targetParentAvId: string;
  targetParentNode: TreeNode | null;
  description: string;
}

export function sameFolderList(a: SessionFolder[], b: SessionFolder[]): boolean {
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    const x = a[i];
    const y = b[i];
    if (
      x.id !== y.id ||
      x.name !== y.name ||
      (x.color ?? '') !== (y.color ?? '') ||
      (x.parent_folder_id ?? '') !== (y.parent_folder_id ?? '') ||
      x.sort_order !== y.sort_order ||
      (x.created_workspace_id ?? '') !== (y.created_workspace_id ?? '') ||
      (x.scope?.av_session_id ?? '') !== (y.scope?.av_session_id ?? '') ||
      (x.scope?.tmux_session_id ?? '') !== (y.scope?.tmux_session_id ?? '') ||
      (x.scope?.tmux_created_at ?? 0) !== (y.scope?.tmux_created_at ?? 0) ||
      x.updated_at !== y.updated_at
    ) {
      return false;
    }
  }
  return true;
}

export function sameFolderItemList(a: SessionFolderItem[], b: SessionFolderItem[]): boolean {
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    const x = a[i];
    const y = b[i];
    if (
      x.folder_id !== y.folder_id ||
      (x.av_session_id ?? '') !== (y.av_session_id ?? '') ||
      (x.tmux_session_id ?? '') !== (y.tmux_session_id ?? '') ||
      (x.tmux_created_at ?? 0) !== (y.tmux_created_at ?? 0) ||
      x.updated_at !== y.updated_at
    ) {
      return false;
    }
  }
  return true;
}
/**
 * R4F-18: a draft untouched for this long is marked in the sidebar. Every editor stores one for
 * a moment while it saves (its tab was hidden, the note was left), also in other tabs.
 */
export const NOTE_DRAFT_SETTLE_MS = 5000;

function sameAnchor(a: NoteMeta['anchor'], b: NoteMeta['anchor']): boolean {
  return (
    (a?.av_session_id ?? '') === (b?.av_session_id ?? '') &&
    (a?.tmux_session_id ?? '') === (b?.tmux_session_id ?? '') &&
    (a?.tmux_created_at ?? 0) === (b?.tmux_created_at ?? 0) &&
    (a?.title ?? '') === (b?.title ?? '')
  );
}

/** Whether two note lists carry the same metadata (keeps the array when nothing changed). */
export function sameNoteList(a: NoteMeta[], b: NoteMeta[]): boolean {
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    const x = a[i];
    const y = b[i];
    if (
      x.id !== y.id ||
      x.revision !== y.revision ||
      x.title !== y.title ||
      x.size !== y.size ||
      x.updated_at !== y.updated_at ||
      !sameAnchor(x.anchor, y.anchor)
    ) {
      return false;
    }
  }
  return true;
}

function errorText(err: unknown): string {
  if (err instanceof Error && err.message) return err.message;
  return String(err ?? '未知错误');
}

/** Saves `content` as a Markdown file through a temporary object URL. */
export function downloadMarkdown(fileName: string, content: string): void {
  if (typeof document === 'undefined' || typeof URL === 'undefined' || !URL.createObjectURL) return;
  const blob = new Blob([content], { type: 'text/markdown;charset=utf-8' });
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = fileName;
  a.rel = 'noopener';
  a.style.display = 'none';
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}
/** R3-M-06: the "shortcuts changed" notice was read in this browser. */
export const SHORTCUT_DEFAULTS_NOTICE_KEY = 'agentmux_shortcut_defaults_notice_seen';

function readLocalFlag(key: string): boolean {
  try {
    return typeof localStorage !== 'undefined' && localStorage.getItem(key) === '1';
  } catch {
    return false;
  }
}

function writeLocalFlag(key: string): void {
  try {
    localStorage.setItem(key, '1');
  } catch {
    // ignore
  }
}

function isDesktopWebview(): boolean {
  if (typeof window === 'undefined') return false;
  const win = window as unknown as Record<string, unknown>;
  return Boolean(win.__TAURI_INTERNALS__ || win.__TAURI__);
}

/** R3-L-10: the desktop client raises its own toasts, so browser permission does not apply. */
function readBrowserNotificationPermission(): NotificationPermission | 'unsupported' {
  if (isDesktopWebview() || typeof Notification === 'undefined') return 'unsupported';
  return Notification.permission;
}

function readNotificationPromptDismissed(): boolean {
  return readLocalFlag(NOTIFICATION_PROMPT_DISMISSED_KEY);
}

export class AppStore {
  /**
   * R3-H-06: `tree` and `workspaces` are raw state. Every update replaces them (or the changed
   * path of nodes) with new objects and never mutates them in place, so a deep proxy only
   * added per-property tracking to every node: each SSE event then re-ran O(N) proxied reads
   * in every derived and every row. With raw state a replacement re-runs the readers, and
   * rows whose node object kept its reference skip their updates.
   */
  tree = $state.raw<TreeResponse>({
    roots: [],
    collapsed: [],
    unread_count: 0,
    projects: [],
    synced_at: '',
  });
  preferences = $state<Preferences>({ ...DEFAULT_PREFERENCES });
  profiles = $state<Profile[]>([...DEFAULT_PROFILES]);
  configuredProjects = $state<ProjectInfo[]>([]);
  agentsviewPublicUrl = $state<string>('https://av.whrpc');

  // Workspaces state
  workspaces = $state.raw<Workspace[]>([]);
  activeWorkspaceId = $state<string>(readStoredActiveWorkspace());
  workspaceModalOpen = $state<boolean>(false);
  editingWorkspaceId = $state<string>('');
  workspacePreselectNode = $state<TreeNode | null>(null);
  /** In-memory deferred prompt keys (`${workspaceId}:${treeKey}`) for this page session. */
  deferredInactiveTreePromptKeys = $state<string[]>([]);

  /** Agent type filter per sidebar scope (workspace id, or the "全部" scope). */
  typeFilterByScope = $state<TypeFilterMap>(readStoredTypeFilters());
  /**
   * Sidebar scopes (workspace id, or the "全部" scope) whose terminal rows hide the trailing
   * project name. Until the first per-scope choice is stored, the former global switch decides.
   */
  hiddenProjectTagScopes = $state<string[]>(
    readStoredHiddenProjectTagScopes() ??
      (readLegacyProjectTagsHidden() ? hideProjectTagsIn([], [null]) : []),
  );
  /**
   * Sidebar scopes (workspace id, or the "全部" scope) that keep exited historical child
   * sessions in the tree as ghost nodes (expanded downward from AgentsView). Off by default.
   */
  exitedChildrenScopes = $state<string[]>(readStoredExitedChildrenScopes());
  projectFilter = $state<string>('');
  /** Markdown notes (metadata only). The tree never holds them: `noteAnchors` merges them in. */
  notes = $state.raw<NoteMeta[]>([]);
  /** The note shown in the main area ('' = none); exclusive with the session selection. */
  selectedNoteId = $state<string>('');
  /** A note waiting for its delete confirmation. */
  noteDeleteTarget = $state.raw<NoteMeta | null>(null);
  /** The note the next opened NotePane starts editing (a note just created). */
  noteEditRequest = $state<string>('');
  /** Latest change another client made to a note (`seq` makes repeats observable). */
  remoteNoteChange = $state.raw<{ id: string; revision: number; seq: number } | null>(null);
  /** R4F-18: notes with unsaved edits kept in this browser; opening one brings them back. */
  noteIdsWithDraft = $state.raw<ReadonlySet<string>>(EMPTY_KEY_SET);
  private stopWatchingDrafts: (() => void) | null = null;
  private draftCheckTimer: ReturnType<typeof setTimeout> | null = null;
  /** Drafts that look saved, compared with the note itself (key, write time, revision). */
  private draftComparisons = new Map<string, 'running' | 'differs'>();
  private notesReloadTimer: ReturnType<typeof setTimeout> | null = null;
  private remoteNoteSeq = 0;
  /** Session tree / subtree folders and session-to-folder memberships (merged in `folderIndex`). */
  folders = $state.raw<SessionFolder[]>([]);
  folderItems = $state.raw<SessionFolderItem[]>([]);
  folderModal = $state<FolderModalState | null>(null);
  folderDeleteTarget = $state.raw<SessionFolder | null>(null);
  folderDropConfirm = $state<FolderDropConfirmState | null>(null);
  /** Folder ID created during this browser session so empty root folders stay visible in a workspace. */
  private recentlyCreatedFolderIds = $state<Set<string>>(new Set());
  private foldersReloadTimer: ReturnType<typeof setTimeout> | null = null;
  selectedNodeKey = $state<string>('');
  selectedTmuxSessionID = $state<string>('');
  /** R3-M-04: tmux creation time of the selected `$N` (0 = not known yet). */
  selectedTmuxCreatedAt = $state<number>(0);
  /** R3-M-04: bumped when the selected `$N` turns out to be a different session. */
  private terminalGeneration = $state<number>(0);
  /**
   * R3-L-13: starts as 'connecting': on page load the selected terminal is shown before its
   * lazy TerminalPane chunk has even opened a socket, and that is not "已断开".
   */
  wsStatus = $state<WsConnectionStatus>('connecting');
  sseConnected = $state<boolean>(false);
  /**
   * R3-H-03: the live event stream broke (error or a stall the watchdog caught) and has not
   * delivered a frame since: session states shown may be out of date. Shown in the top bar.
   */
  sseLost = $state<boolean>(false);
  loadingTree = $state<boolean>(false);
  /** R3-L-11: a tree arrived at least once (before that the sidebar shows a skeleton). */
  treeLoaded = $state<boolean>(false);
  /** R3-L-11: whether there is a tree to show (loaded, or sessions already known). */
  get treeReady(): boolean {
    return this.treeLoaded || this.tree.roots.length > 0 || this.tree.collapsed.length > 0;
  }
  /** R3-L-11: why the last tree load failed (mapped for people); '' after a success. */
  treeLoadError = $state<string>('');
  /** The error strip: stays until the user closes it or the next action succeeds (R4-webstore-05). */
  actionError = $state<string>('');
  private preferencesLoadError = '';
  toastMessage = $state<string>('');
  /** R3-M-11: an action offered next to the toast message (e.g. 撤销). */
  toastAction = $state.raw<{ label: string; run: () => void } | null>(null);
  /** R3-H-04 (Web): the desktop client's notification channel (null outside the client). */
  desktopChannel = $state<DesktopChannelStatus | null>(null);
  /**
   * R3-L-10: the browser's notification permission ('unsupported' without the API, e.g. in
   * the desktop client's webview, which raises its own toasts).
   */
  browserNotificationPermission = $state<NotificationPermission | 'unsupported'>(
    readBrowserNotificationPermission(),
  );
  /** R3-L-10: the user closed the "allow notifications" banner for good. */
  notificationPromptDismissed = $state<boolean>(readNotificationPromptDismissed());
  /**
   * R3-M-06: actions now on their new, terminal-safe default, announced once per browser
   * (the server moved stored old defaults; see internal/store migrateLegacyShortcutDefaults).
   */
  shortcutDefaultsNotice = $state.raw<ShortcutActionId[]>([]);
  /** R3-M-06: the shortcut cheat sheet. */
  shortcutsHelpOpen = $state<boolean>(false);

  // Modal & layout state
  /** The desktop sidebar is folded away. R3-M-12: remembered across reloads. */
  sidebarCollapsed = $state<boolean>(readStoredSidebarCollapsed());
  /** The desktop sidebar's width in px. R3-M-12: remembered across reloads. */
  sidebarWidth = $state<number>(readStoredSidebarWidth());
  /**
   * R3-M-12: phone / touch-tablet-portrait layout (utils/responsiveLayout.ts): the rail and the
   * sidebar are a drawer over the terminal. Kept in sync by App.svelte.
   */
  narrowLayout = $state<boolean>(readLayoutMedia().narrow);
  /** R3-M-12: the primary pointer cannot hover (touch screen). Kept in sync by App.svelte. */
  touchInput = $state<boolean>(readLayoutMedia().touch);
  /**
   * R3-M-12: the narrow layout's drawer is open. Not remembered: a reload opens on the
   * terminal, and choosing a session closes it.
   */
  sidebarDrawerOpen = $state<boolean>(false);
  deriveModalOpen = $state<boolean>(false);
  deriveParentNode = $state<TreeNode | null>(null);
  /** Optional folder to place the newly derived session into once created. */
  deriveTargetFolderId = $state<string>('');
  settingsModalOpen = $state<boolean>(false);
  /** The tab SettingsModal opens on (read once when it mounts). */
  settingsInitialTab = $state<'general' | 'shortcuts'>('general');
  updateModalOpen = $state<boolean>(false);
  reparentTargetNode = $state<TreeNode | null>(null);
  /**
   * Sidebar rows whose children are folded away (chevron). Kept in the store so list
   * navigation (nav_list_prev / nav_list_next) skips the rows that are hidden.
   * R3-M-07: remembered across reloads; selecting a session unfolds the rows that hide it.
   */
  treeFoldedKeys = $state<Set<string>>(readStoredFoldedKeys());
  /**
   * R3-M-13: the sidebar's name filter (title, tmux session name, project, `$N`). Not
   * remembered across reloads: a forgotten filter would hide sessions on the next visit.
   */
  treeQuery = $state<string>('');
  /** R3-M-13: the quick switcher (quick_switch, Ctrl+Shift+K). */
  quickSwitchOpen = $state<boolean>(false);

  /** Tree node currently being dragged onto another node to change their relation. */
  dragSourceNode = $state<TreeNode | null>(null);
  dropTargetNodeKey = $state<string>('');
  /** What dropping on that row does: insert before / after it, or relate ('on'). */
  dropZone = $state<RowDropZone>('');
  /** Folder currently being dragged to reorder or nest inside another folder. */
  dragSourceFolder = $state<SessionFolder | null>(null);
  folderDropTargetId = $state<string>('');
  folderDropZone = $state<RowDropZone>('');
  rootUngroupDropActive = $state<boolean>(false);
  relationDrop = $state<{ source: TreeNode; target: TreeNode } | null>(null);
  renameTargetNode = $state<TreeNode | null>(null);
  /** Live node whose owning project (@cc_project) is being edited. */
  projectTargetNode = $state<TreeNode | null>(null);
  reviveTargetNode = $state<TreeNode | null>(null);
  /** R2-L-25: a ReviveModal submission is in flight; the modal must stay open. */
  reviveSubmitting = $state<boolean>(false);
  killConfirmOpen = $state<boolean>(false);
  /** R2-F-01: the "sessions lost with the tmux server" dialog. */
  recoveryModalOpen = $state<boolean>(false);
  /** Recoverable set (see recoverableSetKey) whose banner the user closed. */
  recoveryBannerDismissedKey = $state<string>('');
  /** A restore or dismiss request is in flight. */
  recoveryBusy = $state<boolean>(false);
  /** R4F-17: what the last restore could not bring back; shown until it is read. */
  recoveryWarnings = $state.raw<RestoreWarning[]>([]);
  shortcutRecordingActive = $state<boolean>(false);
  creatingQuickTerminal = $state<boolean>(false);

  // Live terminal navigation history (Alt+Left / Alt+Right)
  navHistory = $state<TerminalHistoryEntry[]>([]);
  navHistoryIndex = $state<number>(-1);

  // Update state
  updateStatus = $state<UpdateStatus | null>(null);
  updateBannerDismissed = $state<boolean>(false);
  checkingUpdates = $state<boolean>(false);
  applyingUpdate = $state<boolean>(false);
  restartingAfterUpdate = $state<boolean>(false);
  /** R3-M-10: the user collapsed the update dialog while the update runs (top-bar pill). */
  updateModalCollapsed = $state<boolean>(false);
  updateActionError = $state<string>('');
  /** Running inside the Windows desktop client (the Tauri bridge is present). */
  desktopBridge = $state<boolean>(false);
  /** The desktop client's own updater status (null outside the client / before it answers). */
  desktopUpdate = $state<DesktopUpdateSnapshot | null>(null);
  /** One-click update is checking both sides or handing off to an updater. */
  oneClickBusy = $state<boolean>(false);
  /**
   * The server update running in this page continues with the desktop client at this version
   * once the server is back ('' when it does not).
   */
  oneClickDesktopTarget = $state<string>('');

  // Pending focus target from URL (?focus= / #focus=) or Tauri notification click.
  // R2-L-23: expires after PENDING_FOCUS_TTL_MS so a reused tmux `$N` cannot match later.
  pendingFocusTarget = $state<PendingFocusTarget | null>(null);

  // AuthGate state synchronized into the store (M-10)
  authChecking = $state<boolean>(false);
  authAuthenticated = $state<boolean>(true);
  authGeneration = $state<number>(0);

  readonly clientId = createClientId();
  private eventSource: EventSource | null = null;
  private sseReconnectTimer: ReturnType<typeof setTimeout> | null = null;
  /** R3-L-18: consecutive failed connections; reset once a snapshot proves the stream healthy. */
  private sseReconnectAttempt = 0;
  /** R3-H-03: when the current stream last delivered anything (open, event, heartbeat). */
  private sseLastFrameAt = 0;
  private sseWatchdogTimer: ReturnType<typeof setTimeout> | null = null;
  /** R3-M-05: a snapshot arrived on an earlier stream, so the next one is a resync. */
  private sseHadSnapshot = false;
  /**
   * R3-L-01: what the state_changed and titles_changed (R4F-25) events received while
   * /api/tree requests are in flight do to a tree. A response replays the ones received after
   * its request started, so an older REST snapshot cannot roll back a newer state or title
   * (done is often a session's last event: nothing would fix it).
   */
  private treePatchesDuringRefresh: ((tree: TreeResponse) => TreeResponse)[] = [];
  private sseConnectionSeq = 0;
  private unmatchedStateRefreshTimer: ReturnType<typeof setTimeout> | null = null;
  /** R3-M-28: coalescing window for tree_updated events. */
  private treeResyncTimer: ReturnType<typeof setTimeout> | null = null;
  /** `terminalSessionKey` of the session passed over last while nav_list_* is held. */
  private heldSwitchKey = $state('');
  private heldSwitchTimer: ReturnType<typeof setTimeout> | null = null;
  /**
   * R3-M-28: a tree_updated arrived that no /api/tree request issued since covers yet. Cleared
   * when a request starts (it reflects every change broadcast before it), so the refresh an
   * action (kill, rename...) makes itself also absorbs the event the action broadcast.
   */
  private treeStale = false;
  private workspacesStale = false;
  /** R3-M-28: fallback for a bootstrap whose SSE snapshot carries no tree in time. */
  private initialTreeTimer: ReturnType<typeof setTimeout> | null = null;
  private toastTimer: ReturnType<typeof setTimeout> | null = null;
  private updatePollTimer: ReturnType<typeof setInterval> | null = null;
  private restartPollTimer: ReturnType<typeof setInterval> | null = null;
  private restartFromVersion = '';
  private restartTargetVersion = '';
  /** R2-L-21: restart-wait was entered because polls failed, not on a `restarting` status. */
  private restartWaitInferred = false;
  private updatePollFailures = 0;
  private fontSizeSaveTimer: ReturnType<typeof setTimeout> | null = null;
  private focusHeartbeatTimer: ReturnType<typeof setInterval> | null = null;
  private windowFocusedOverride: boolean | null = null;
  /** R3-M-26: the window has focus (AuthGate / desktop focus events); drives animations. */
  windowActive = $state<boolean>(true);
  private focusLifecycleActive = false;
  private manualUnreadSelectedTmux = '';
  private manualUnreadSelectedNodeKey = '';
  private desktopHasActiveSession = false;
  private hasAutoSelectedInitial = false;
  private treeRefreshSeq = 0;
  /**
   * The /api/tree requests in flight, by `treeRefreshSeq`. R4-webstore-02: a snapshot gives up
   * on them. It is newer, so their answers are ignored anyway, and one stuck on the connection
   * the stream just lost would hold back every later refresh.
   */
  private pendingTreeRequests = new Set<number>();
  /** The event stream (`sseConnectionSeq`) that was current when /api/tree was last requested. */
  private treeRequestConnSeq = 0;
  /** R4F-15: the event stream that was current at the last changeInactiveTrees. */
  private treeChangeConnSeq = 0;
  private workspaceLoads = new ListLoads();
  private noteLoads = new ListLoads();
  private folderLoads = new ListLoads();
  private dropCheckCache = new Map<string, boolean>();
  /** The former global switch hid project names: hide them in every workspace once known. */
  private legacyProjectTagsHidden =
    readStoredHiddenProjectTagScopes() === null && readLegacyProjectTagsHidden();

  activeWorkspace = $derived.by(
    () => this.workspaces.find((w) => w.id === this.activeWorkspaceId) ?? null,
  );

  /** The agent type filter of the active scope: each workspace remembers its own. */
  get typeFilter(): AgentTypeFilter {
    return getScopedTypeFilter(this.typeFilterByScope, this.activeWorkspace?.id);
  }

  set typeFilter(filter: AgentTypeFilter) {
    this.setTypeFilter(filter);
  }

  setTypeFilter(
    filter: AgentTypeFilter,
    workspaceId: string | null = this.activeWorkspace?.id ?? null,
  ): void {
    const next = withScopedTypeFilter(this.typeFilterByScope, workspaceId, filter);
    if (sameTypeFilterMap(next, this.typeFilterByScope)) return;
    this.typeFilterByScope = next;
    writeStoredTypeFilters(next);
  }

  private pruneTypeFilters(): void {
    const next = pruneTypeFilterMap(
      this.typeFilterByScope,
      this.workspaces.map((w) => w.id),
    );
    if (sameTypeFilterMap(next, this.typeFilterByScope)) return;
    this.typeFilterByScope = next;
    writeStoredTypeFilters(next);
  }

  /** Whether terminal rows of the active scope end with their project name: each workspace remembers its own. */
  get showProjectTags(): boolean {
    return areProjectTagsShown(this.hiddenProjectTagScopes, this.activeWorkspace?.id);
  }

  setShowProjectTags(
    show: boolean,
    workspaceId: string | null = this.activeWorkspace?.id ?? null,
  ): void {
    const next = withScopedProjectTags(this.hiddenProjectTagScopes, workspaceId, show);
    if (sameScopeList(next, this.hiddenProjectTagScopes)) return;
    this.hiddenProjectTagScopes = next;
    writeStoredHiddenProjectTagScopes(next);
  }

  private pruneProjectTagScopes(): void {
    const ids = this.workspaces.map((w) => w.id);
    let next = this.hiddenProjectTagScopes;
    if (this.legacyProjectTagsHidden) {
      this.legacyProjectTagsHidden = false;
      next = hideProjectTagsIn(next, ids);
    }
    next = pruneHiddenProjectTagScopes(next, ids);
    if (sameScopeList(next, this.hiddenProjectTagScopes)) return;
    this.hiddenProjectTagScopes = next;
    writeStoredHiddenProjectTagScopes(next);
  }

  /** Whether exited child sessions are kept as ghost nodes in the active scope: each workspace remembers its own. */
  get showExitedChildren(): boolean {
    return areExitedChildrenShown(this.exitedChildrenScopes, this.activeWorkspace?.id);
  }

  setShowExitedChildren(
    show: boolean,
    workspaceId: string | null = this.activeWorkspace?.id ?? null,
  ): void {
    const next = withScopedExitedChildren(this.exitedChildrenScopes, workspaceId, show);
    if (sameScopeList(next, this.exitedChildrenScopes)) return;
    this.exitedChildrenScopes = next;
    writeStoredExitedChildrenScopes(next);
  }

  private pruneExitedChildrenScopes(): void {
    const next = pruneExitedChildrenScopes(
      this.exitedChildrenScopes,
      this.workspaces.map((w) => w.id),
    );
    if (sameScopeList(next, this.exitedChildrenScopes)) return;
    this.exitedChildrenScopes = next;
    writeStoredExitedChildrenScopes(next);
  }

  private ensureExitedChildrenLoaded(): void {
    if (
      this.authAuthenticated &&
      this.treeLoaded &&
      this.showExitedChildren &&
      !this.tree.include_exited_children
    ) {
      void this.refreshTree(false);
    }
  }

  get agyProfiles(): Profile[] {
    return filterAgyProfiles(this.profiles);
  }

  /** R3-H-06: per-workspace roots, pending count and waiting flag from one walk over the tree. */
  workspaceIndex = $derived.by(() => indexWorkspaces(this.tree.roots, this.workspaces));

  /**
   * R3-M-09: sessions waiting for input vs. finished turns nobody looked at, counted apart (the
   * top bar used to add them up as one orange "待处理"). The server's unread_count may include
   * sessions outside the tree, so the total never drops below it.
   */
  attentionCounts = $derived.by(() => {
    const index = this.workspaceIndex;
    const waiting = index.totalWaiting;
    const total = Math.max(this.tree.unread_count ?? 0, index.totalUnread);
    return { waiting, unread: Math.max(0, total - waiting) };
  });

  /**
   * R3-L-10: offer browser notifications in-app the first time something waits for input
   * (a permission request needs a click, and nobody looks for it in the settings).
   */
  showNotificationPrompt = $derived.by(
    () =>
      this.browserNotificationPermission === 'default' &&
      !this.notificationPromptDismissed &&
      this.preferences.notify_on_waiting &&
      this.attentionCounts.waiting > 0,
  );

  activeWorkspaceInactiveRoots = $derived.by(() => {
    const ws = this.activeWorkspace;
    if (!ws) return [] as TreeNode[];
    const active = this.workspaceIndex.byId.get(ws.id)?.roots ?? [];
    return collectInactiveRootsForWorkspace(this.tree, ws, active);
  });

  allInactiveWorkspaceRoots = $derived.by(() => {
    const out: TreeNode[] = [];
    const seen = new Set<string>();
    const pushRoots = (roots: TreeNode[]) => {
      for (const r of roots) {
        if (seen.has(r.node_key)) continue;
        seen.add(r.node_key);
        out.push(r);
      }
    };
    if (this.activeWorkspace) {
      pushRoots(this.activeWorkspaceInactiveRoots);
    }
    for (const ws of this.workspaces) {
      if (ws.id === this.activeWorkspaceId) continue;
      const active = this.workspaceIndex.byId.get(ws.id)?.roots ?? [];
      pushRoots(collectInactiveRootsForWorkspace(this.tree, ws, active));
    }
    return out;
  });

  allSelectableRoots = $derived.by(() => {
    if (this.allInactiveWorkspaceRoots.length === 0) return this.tree.roots;
    return [...this.tree.roots, ...this.allInactiveWorkspaceRoots];
  });

  workspaceScopedRoots = $derived.by(() => {
    const ws = this.activeWorkspace;
    if (!ws) {
      return this.showExitedChildren ? this.tree.roots : pruneDeadGhostNodes(this.tree.roots);
    }
    const active = this.workspaceIndex.byId.get(ws.id)?.roots ?? [];
    const activePruned = this.showExitedChildren ? active : pruneDeadGhostNodes(active);
    const inactive = this.activeWorkspaceInactiveRoots;
    return mergeRootsByOrder(activePruned, inactive);
  });

  filteredRoots = $derived.by(() => {
    const wholeTree = this.preferences.type_filter_whole_tree;
    const includeExited = this.showExitedChildren;
    let scoped: TreeNode[];
    if (this.activeWorkspace) {
      const active = this.workspaceIndex.byId.get(this.activeWorkspace.id)?.roots ?? [];
      const activePruned = includeExited ? active : pruneDeadGhostNodes(active);
      const filteredActive = filterTreeNodes(activePruned, this.typeFilter, '', wholeTree, includeExited);
      const filteredInactive = filterInactiveTreeNodes(
        this.activeWorkspaceInactiveRoots,
        this.typeFilter,
        wholeTree,
      );
      scoped = mergeRootsByOrder(filteredActive, filteredInactive);
    } else {
      scoped = filterTreeNodes(this.tree.roots, this.typeFilter, this.projectFilter, wholeTree, includeExited);
    }
    // R3-M-13: the name filter keeps every match with its ancestors (a note title or enclosing
    // folder name counts for the session it hangs under).
    const byParent = this.noteAnchors.byParentKey;
    const folderMatches = buildNodeFolderSearchMatcher(
      this.allSelectableRoots,
      this.folders,
      this.folderItems,
    );
    return filterTreeByQuery(scoped, this.treeQuery, (node, tokens) =>
      notesMatchQuery(byParent.get(node.node_key), tokens) || folderMatches(node, tokens),
    );
  });

  folderIndex = $derived.by<FolderTreeIndex>(() =>
    resolveFolderTree({
      allRoots: this.allSelectableRoots,
      filteredRoots: this.filteredRoots,
      folders: this.folders,
      items: this.folderItems,
      activeWorkspaceId: this.activeWorkspace?.id ?? '',
      hasScopeFilter:
        this.typeFilter !== 'all' || (!this.activeWorkspace && Boolean(this.projectFilter)),
      treeQuery: this.treeQuery,
      recentlyCreatedFolderIds: this.recentlyCreatedFolderIds,
    }),
  );

  /** R3-M-13: while the name filter is on, folds are ignored so every match is shown. */
  treeQueryActive = $derived(queryTokens(this.treeQuery).length > 0);
  visibleFoldedKeys = $derived<ReadonlySet<string>>(
    this.treeQueryActive ? EMPTY_KEY_SET : this.treeFoldedKeys,
  );

  filteredCollapsed = $derived.by(() => {
    if (this.activeWorkspace) {
      const members = this.activeWorkspace.members ?? [];
      const includedAvIds = new Set(
        flattenTree(this.workspaceScopedRoots)
          .map((n) => n.av_session_id)
          .filter(Boolean) as string[],
      );
      return this.tree.collapsed.filter((n) => {
        const inWs =
          members.some((m) => memberMatchesNode(m, n)) ||
          Boolean(n.av_session_id && includedAvIds.has(n.av_session_id));
        if (!inWs) return false;
        return matchesNodeFilter(n, this.typeFilter, '');
      });
    }
    if (this.typeFilter === 'all' && !this.projectFilter) return this.tree.collapsed;
    return this.tree.collapsed.filter((n) =>
      matchesNodeFilter(n, this.typeFilter, this.projectFilter),
    );
  });

  selectedNode = $derived.by(() =>
    resolveSelectedNode(
      this.tree,
      this.selectedTmuxSessionID,
      this.selectedNodeKey,
      this.selectedTmuxCreatedAt,
      this.activeWorkspaceId,
    ),
  );

  /**
   * Notes by the tree node they hang under, and the notes whose session is not in the tree.
   * Resolved against the whole tree as the current scope would show it (dead ghosts pruned
   * unless exited children are kept), plus retained/pending inactive workspace trees so notes
   * attached to retained trees stay anchored instead of becoming orphans.
   */
  noteAnchors = $derived.by(() => {
    const activeRoots = this.showExitedChildren ? this.tree.roots : pruneDeadGhostNodes(this.tree.roots);
    const roots =
      this.allInactiveWorkspaceRoots.length > 0
        ? [...activeRoots, ...this.allInactiveWorkspaceRoots]
        : activeRoots;
    return resolveNoteAnchors({ ...this.tree, roots }, this.notes);
  });

  selectedNote = $derived.by(() =>
    this.selectedNoteId ? (this.notes.find((n) => n.id === this.selectedNoteId) ?? null) : null,
  );

  /** The session the selected note hangs under (null when it is an orphan). */
  selectedNoteParent = $derived.by(() => {
    const id = this.selectedNoteId;
    if (!id) return null;
    const key = this.noteParentKey(id);
    return key ? findNodeInTree(this.allSelectableRoots, (n) => n.node_key === key) : null;
  });

  /**
   * R3-M-04: the terminal pane's identity (`{#key}` in App.svelte): `$N` plus a generation
   * that changes when the same `$N` now names another session. Learning the creation time of
   * a session created a moment ago does not change it, so its terminal is not rebuilt.
   */
  get terminalSessionKey(): string {
    return `${this.selectedTmuxSessionID}#${this.terminalGeneration}`;
  }

  /** Sets the selection; the only writer of the `$N` / node key / creation time trio. */
  private setSelectedSession(tmuxSessionId: string, nodeKey: string, createdAt = 0): void {
    const prevTmux = this.selectedTmuxSessionID;
    const prevCreatedAt = this.selectedTmuxCreatedAt;
    if (tmuxSessionId && tmuxSessionId === prevTmux && !tmuxCreatedAtCompatible(prevCreatedAt, createdAt)) {
      this.terminalGeneration += 1;
    }
    if (tmuxSessionId || nodeKey) this.selectedNoteId = '';
    this.selectedTmuxSessionID = tmuxSessionId;
    this.selectedNodeKey = nodeKey;
    this.selectedTmuxCreatedAt = !tmuxSessionId
      ? 0
      : createdAt || (tmuxSessionId === prevTmux ? prevCreatedAt : 0);
    // R3-M-08: a reload (every server self-update reloads open pages) reopens this session.
    writeStoredSelection(
      tmuxSessionId || nodeKey
        ? { tmuxSessionId, nodeKey, tmuxCreatedAt: this.selectedTmuxCreatedAt }
        : null,
    );
  }

  breadcrumbs = $derived.by(() => {
    if (!this.selectedTmuxSessionID && !this.selectedNodeKey) return [] as TreeNode[];
    const livePath = findNodePath(
      this.tree.roots,
      (n) =>
        (this.selectedTmuxSessionID &&
          n.kind === 'live' &&
          n.tmux_session_id === this.selectedTmuxSessionID) ||
        (Boolean(this.selectedNodeKey) && n.node_key === this.selectedNodeKey),
    );
    if (livePath.length > 0 || !this.selectedNodeKey || this.activeWorkspaceInactiveRoots.length === 0) {
      return livePath;
    }
    return findNodePath(this.activeWorkspaceInactiveRoots, (n) => n.node_key === this.selectedNodeKey);
  });

  allProjects = $derived.by(() => {
    const names = new Set<string>();
    for (const p of this.configuredProjects) {
      if (p.name) names.add(p.name);
    }
    for (const p of this.tree.projects ?? []) {
      if (p) names.add(p);
    }
    for (const n of flattenTree(this.tree.roots)) {
      if (n.project) names.add(n.project);
    }
    for (const n of this.tree.collapsed ?? []) {
      if (n.project) names.add(n.project);
    }
    return Array.from(names).sort((a, b) => a.localeCompare(b));
  });

  hasAvailableUpdate = $derived.by(() =>
    Boolean(this.updateStatus?.update_available && this.updateStatus?.latest_version),
  );

  showUpdatePromptBanner = $derived.by(() =>
    shouldShowUpdateBanner(
      this.updateStatus,
      this.preferences.skipped_update_version,
      this.updateBannerDismissed,
    ),
  );

  /** The desktop client reports a newer version of itself. */
  hasDesktopUpdate = $derived.by(() =>
    Boolean(
      this.desktopBridge && this.desktopUpdate?.update_available && this.desktopUpdate?.latest_version,
    ),
  );

  /** One-click would install both a server update and a desktop client update by itself. */
  oneClickCoversBoth = $derived.by(
    () =>
      this.hasAvailableUpdate &&
      Boolean(this.updateStatus?.can_self_update) &&
      this.hasDesktopUpdate &&
      Boolean(this.desktopUpdate?.can_auto_install),
  );

  /**
   * The update dialog offers one-click: the server can update itself and the desktop client
   * has (or may have, not checked yet) an update it can install by itself.
   */
  oneClickOffered = $derived.by(() => {
    if (!this.desktopBridge || !this.hasAvailableUpdate || !this.updateStatus?.can_self_update) {
      return false;
    }
    const desktop = this.desktopUpdate;
    if (!desktop) return true;
    if (desktop.update_available) return Boolean(desktop.can_auto_install);
    return desktop.phase !== 'up_to_date';
  });

  shortcuts = $derived.by<ShortcutMap>(() => mergeShortcuts(this.preferences.shortcuts));

  /** Sessions lost with the tmux server that can be restored (R2-F-01). */
  recoverableSessions = $derived.by<RecoverableSession[]>(
    () => this.tree.recoverable_sessions ?? [],
  );

  showRecoveryBanner = $derived.by(() =>
    shouldShowRecoveryBanner(this.recoverableSessions, this.recoveryBannerDismissedKey),
  );

  authLocked = $derived.by(() => this.authChecking || !this.authAuthenticated);

  /** R3-M-10: a server update is downloading, installing or waiting for the restart. */
  updateInProgress = $derived(
    this.applyingUpdate ||
      this.restartingAfterUpdate ||
      this.updateStatus?.state === 'downloading' ||
      this.updateStatus?.state === 'installing' ||
      this.updateStatus?.state === 'restarting',
  );

  pendingInactiveWorkspaceTrees = $derived.by(() =>
    collectPendingInactiveWorkspaceTrees(
      this.tree,
      this.workspaces,
      this.activeWorkspaceId,
      new Set(this.deferredInactiveTreePromptKeys),
    ),
  );

  hasOtherBlockingModalOpen = $derived.by(
    () =>
      this.authLocked ||
      this.settingsModalOpen ||
      this.deriveModalOpen ||
      this.workspaceModalOpen ||
      this.updateModalOpen ||
      Boolean(this.reparentTargetNode) ||
      Boolean(this.relationDrop) ||
      Boolean(this.renameTargetNode) ||
      Boolean(this.projectTargetNode) ||
      Boolean(this.reviveTargetNode) ||
      this.recoveryModalOpen ||
      this.killConfirmOpen ||
      Boolean(this.noteDeleteTarget) ||
      Boolean(this.folderModal) ||
      Boolean(this.folderDeleteTarget) ||
      Boolean(this.folderDropConfirm) ||
      this.shortcutsHelpOpen ||
      this.quickSwitchOpen ||
      this.shortcutRecordingActive,
  );

  /** Active centered prompt for an all-exited workspace tree (queued behind other modals). */
  activeInactiveTreePrompt = $derived.by<InactiveWorkspaceTree | null>(() => {
    if (this.hasOtherBlockingModalOpen) return null;
    return this.pendingInactiveWorkspaceTrees[0] ?? null;
  });

  hasBlockingModalOpen = $derived.by(
    () => this.hasOtherBlockingModalOpen || Boolean(this.activeInactiveTreePrompt),
  );

  /**
   * R3-M-26: the tree's status animations stop while they cannot tell anyone anything: behind
   * a modal or the login screen (an overlay that blurs an animated page re-blurs it every
   * frame), and while the event stream is down (the states shown are frozen anyway).
   */
  treeMotionPaused = $derived.by(() => this.hasBlockingModalOpen || !this.sseConnected);

  setAuthState(next: {
    checking?: boolean;
    authenticated?: boolean;
    bumpGeneration?: boolean;
  }): void {
    const prevAuthenticated = this.authAuthenticated;
    if (typeof next.checking === 'boolean') {
      this.authChecking = next.checking;
    }
    if (typeof next.authenticated === 'boolean') {
      this.authAuthenticated = next.authenticated;
    }
    if (next.bumpGeneration || (!prevAuthenticated && this.authAuthenticated)) {
      this.authGeneration += 1;
    }
  }

  backHistoryTarget = $derived.by(() =>
    findNavHistoryTarget(
      this.tree,
      this.navHistory,
      this.navHistoryIndex,
      -1,
      this.selectedTmuxSessionID,
      this.selectedNodeKey,
    ),
  );

  forwardHistoryTarget = $derived.by(() =>
    findNavHistoryTarget(
      this.tree,
      this.navHistory,
      this.navHistoryIndex,
      1,
      this.selectedTmuxSessionID,
      this.selectedNodeKey,
    ),
  );

  canNavigateBack = $derived.by(() => this.backHistoryTarget !== null);
  canNavigateForward = $derived.by(() => this.forwardHistoryTarget !== null);

  getShortcutLabel(action: ShortcutActionId): string {
    return formatShortcutLabel(this.shortcuts[action] ?? '');
  }

  /**
   * R3-M-12: whether the session list is on screen: the drawer in the narrow layout, the
   * docked sidebar otherwise.
   */
  get sidebarShown(): boolean {
    return this.narrowLayout ? this.sidebarDrawerOpen : !this.sidebarCollapsed;
  }

  toggleSidebar(): void {
    this.setSidebarCollapsed(this.sidebarShown);
  }

  /**
   * Shows or hides the session list. In the narrow layout this opens / closes the drawer and
   * leaves the desktop sidebar's remembered state alone.
   */
  setSidebarCollapsed(collapsed: boolean): void {
    if (this.narrowLayout) {
      this.sidebarDrawerOpen = !collapsed;
      return;
    }
    this.sidebarCollapsed = collapsed;
    writeStoredSidebarCollapsed(collapsed);
  }

  /** R3-M-12: the sidebar was resized; `persist` once the drag ends. */
  setSidebarWidth(width: number, persist = false): void {
    this.sidebarWidth = clampSidebarWidth(width);
    if (persist) writeStoredSidebarWidth(this.sidebarWidth);
  }

  /** R3-M-12: App.svelte reports the layout media queries (and their changes). */
  setLayoutMedia(media: { narrow: boolean; touch: boolean }): void {
    if (this.narrowLayout !== media.narrow) {
      this.narrowLayout = media.narrow;
      // Leaving the narrow layout drops the drawer; the docked sidebar shows as remembered.
      if (!media.narrow) this.sidebarDrawerOpen = false;
    }
    this.touchInput = media.touch;
  }

  executeShortcutAction(action: ShortcutActionId, repeat = false): void {
    switch (action) {
      case 'font_zoom_in':
        this.adjustFontSize(1, true);
        break;
      case 'font_zoom_out':
        this.adjustFontSize(-1, true);
        break;
      case 'toggle_sidebar':
        this.toggleSidebar();
        break;
      case 'toggle_project_tags':
        this.toggleProjectTags(true);
        break;
      case 'nav_back':
        void this.navigateBack();
        break;
      case 'nav_forward':
        void this.navigateForward();
        break;
      case 'nav_list_prev':
        void this.selectAdjacentListTerminal(-1, repeat);
        break;
      case 'nav_list_next':
        void this.selectAdjacentListTerminal(1, repeat);
        break;
      case 'new_project_terminal':
        void this.quickCreateTerminalInCurrentProject();
        break;
      case 'jump_urgent':
        void this.jumpToNextUrgent();
        break;
      case 'quick_switch':
        this.openQuickSwitch();
        break;
    }
  }

  buildShortcutHandlers(): ShortcutDispatchHandlers {
    return {
      font_zoom_in: () => this.executeShortcutAction('font_zoom_in'),
      font_zoom_out: () => this.executeShortcutAction('font_zoom_out'),
      toggle_sidebar: () => this.executeShortcutAction('toggle_sidebar'),
      toggle_project_tags: () => this.executeShortcutAction('toggle_project_tags'),
      nav_back: () => this.executeShortcutAction('nav_back'),
      nav_forward: () => this.executeShortcutAction('nav_forward'),
      nav_list_prev: (repeat) => this.executeShortcutAction('nav_list_prev', repeat),
      nav_list_next: (repeat) => this.executeShortcutAction('nav_list_next', repeat),
      new_project_terminal: () => this.executeShortcutAction('new_project_terminal'),
      jump_urgent: () => this.executeShortcutAction('jump_urgent'),
      quick_switch: () => this.executeShortcutAction('quick_switch'),
    };
  }

  private recordLiveHistoryEntry(entry: TerminalHistoryEntry): void {
    const next = pushTerminalHistory(this.navHistory, this.navHistoryIndex, entry);
    this.navHistory = next.history;
    this.navHistoryIndex = next.index;
  }

  private syncHistoryMetadata(nextTree: TreeResponse): void {
    if (this.navHistory.length === 0) return;
    let changed = false;
    const synced = this.navHistory.map((entry) => {
      const live = resolveLiveHistoryEntry(nextTree, entry);
      if (!live) return entry;
      const nextTmux = live.tmux_session_id || entry.tmuxSessionId;
      const nextCreatedAt = live.tmux_created_at || entry.tmuxCreatedAt;
      const nextNodeKey = live.node_key || entry.nodeKey;
      const nextTitle = live.title || live.tmux_session_name || entry.title;
      const nextProject = live.project || entry.project;
      if (
        nextTmux !== entry.tmuxSessionId ||
        nextCreatedAt !== entry.tmuxCreatedAt ||
        nextNodeKey !== entry.nodeKey ||
        nextTitle !== entry.title ||
        nextProject !== entry.project
      ) {
        changed = true;
        return {
          // R3-M-04: follow a session restored under another `$N`.
          tmuxSessionId: nextTmux,
          tmuxCreatedAt: nextCreatedAt,
          nodeKey: nextNodeKey,
          title: nextTitle,
          project: nextProject,
        };
      }
      return entry;
    });
    if (changed) {
      this.navHistory = synced;
    }
  }

  async navigateBack(): Promise<boolean> {
    const target = this.backHistoryTarget;
    if (!target) {
      this.showToast('没有上一个终端记录', 1200);
      return false;
    }
    this.navHistoryIndex = target.index;
    this.ensureNodeVisibleInCurrentScope(target.node);
    await this.selectNode(target.node, { recordHistory: false });
    return true;
  }

  async navigateForward(): Promise<boolean> {
    const target = this.forwardHistoryTarget;
    if (!target) {
      this.showToast('没有下一个终端记录', 1200);
      return false;
    }
    this.navHistoryIndex = target.index;
    this.ensureNodeVisibleInCurrentScope(target.node);
    await this.selectNode(target.node, { recordHistory: false });
    return true;
  }

  /**
   * Moves the selection one terminal up (-1) or down (1) the sidebar list of the current
   * scope, skipping ghost rows and rows inside folded subtrees, wrapping at either end.
   * Unlike navigateBack/Forward this follows list order, not the visit history, and it
   * records the visit like a click does. While the key is held (`repeat`) the selection
   * only passes over the sessions; the one it stops at is opened.
   */
  async selectAdjacentListTerminal(delta: 1 | -1, repeat = false): Promise<boolean> {
    const target = findAdjacentListTerminal(
      this.filteredRoots,
      this.visibleFoldedKeys,
      this.selectedTmuxSessionID,
      this.selectedNodeKey,
      delta,
      this.folderIndex,
    );
    if (!target) {
      this.showToast('当前列表没有其他终端', 1200);
      return false;
    }
    if (repeat) {
      this.passOverTerminal(target);
      return true;
    }
    await this.selectNode(target);
    return true;
  }

  /** The selected terminal is only being passed over: App.svelte does not mount it yet. */
  get terminalMountDeferred(): boolean {
    return this.heldSwitchKey !== '' && this.heldSwitchKey === this.terminalSessionKey;
  }

  /**
   * Moves the selection without opening the session: mounting each terminal on the way would
   * connect a WebSocket and a tmux client per key repeat, and selectNode() would mark each
   * session as read and as visited.
   */
  private passOverTerminal(node: TreeNode): void {
    this.cancelHeldSwitch();
    this.clearManualUnreadSelectionGuard();
    this.setSelectedSession(node.tmux_session_id ?? '', node.node_key, node.tmux_created_at ?? 0);
    this.revealNodeInTree(node);
    this.heldSwitchKey = this.terminalSessionKey;
    this.heldSwitchTimer = setTimeout(() => {
      // Something else may have changed the selection meanwhile, e.g. the session ended.
      const settled = this.terminalMountDeferred ? this.selectedNode : null;
      this.cancelHeldSwitch();
      if (settled?.kind === 'live') void this.selectNode(settled);
    }, HELD_SWITCH_SETTLE_MS);
  }

  private cancelHeldSwitch(): void {
    if (this.heldSwitchTimer) clearTimeout(this.heldSwitchTimer);
    this.heldSwitchTimer = null;
    this.heldSwitchKey = '';
  }

  showToast(
    msg: string,
    durationMs = 3500,
    action: { label: string; run: () => void } | null = null,
  ): void {
    this.toastMessage = msg;
    this.toastAction = action;
    if (this.toastTimer) clearTimeout(this.toastTimer);
    this.toastTimer = setTimeout(() => {
      this.toastMessage = '';
      this.toastAction = null;
    }, durationMs);
  }

  /** R3-M-11: runs the toast's action once and closes the toast. */
  runToastAction(): void {
    const action = this.toastAction;
    this.toastAction = null;
    this.toastMessage = '';
    if (this.toastTimer) {
      clearTimeout(this.toastTimer);
      this.toastTimer = null;
    }
    action?.run();
  }

  applyThemeToDocument(): void {
    if (typeof document === 'undefined') return;
    document.documentElement.dataset.theme = this.preferences.theme || 'dark';
    document.documentElement.dataset.selectedRowStyle =
      this.preferences.selected_row_style === 'card' ? 'card' : 'solid';
  }

  async bootstrap(): Promise<void> {
    this.focusLifecycleActive = true;
    // R3-M-28: the SSE snapshot carries a freshly built tree, so fetching /api/tree as well made
    // the server build the tree twice per page load. Workspaces load before the stream opens so
    // the snapshot's initial selection sees the active workspace. Without EventSource, or when
    // no snapshot tree arrives in time, /api/tree remains the fallback.
    await Promise.all([this.loadPreferences(), this.loadWorkspaces()]);
    this.stopWatchingDrafts ??= watchNoteDrafts(() => this.scheduleDraftCheck());
    void this.loadNotes();
    void this.loadFolders();
    if (typeof EventSource === 'undefined') {
      await this.refreshTree(false);
    } else {
      this.armInitialTreeFallback();
    }
    this.connectSSE();
    if (this.isWindowForegroundFocused()) {
      this.startFocusHeartbeat();
    }
    void this.loadUpdateStatus();
  }

  async loadUpdateStatus(): Promise<void> {
    try {
      const status = await fetchUpdateStatus();
      this.handleUpdateStatusEvent(status);
      // One-click update: this load may be the reload after its server step.
      this.resumeOneClickUpdate(status);
      if (status.state === 'idle' && this.preferences.auto_check_updates) {
        void this.checkForUpdates(true);
      }
    } catch {
      // ignore if server doesn't expose update endpoint yet
    }
  }

  async checkForUpdates(silent = false): Promise<UpdateStatus | null> {
    if (this.checkingUpdates) {
      if (!silent) {
        this.showToast('正在检查更新，请稍候...');
      }
      return this.updateStatus;
    }
    this.checkingUpdates = true;
    this.updateActionError = '';
    try {
      const status = await checkForUpdates();
      this.handleUpdateStatusEvent(status);
      if (!silent) {
        if (status.state === 'error') {
          const detail = status.last_error?.trim() || '未知错误';
          this.updateActionError = detail;
          this.showToast(`检查更新失败: ${detail}`);
        } else if (status.state === 'checking') {
          this.showToast('正在检查更新，请稍候...');
        } else if (status.update_available && status.latest_version) {
          this.updateBannerDismissed = false;
          this.updateModalOpen = true;
        } else if (status.state === 'up_to_date') {
          this.showToast(`当前已是最新版本 (${status.current_version})`);
        }
      }
      return status;
    } catch (err) {
      const msg = err instanceof Error ? err.message : '检查更新失败';
      this.updateActionError = msg;
      if (!silent) {
        this.showToast(`检查更新失败: ${msg}`);
      }
      return null;
    } finally {
      this.checkingUpdates = false;
    }
  }

  /** Starts the server update; false when it could not be started. */
  async applyUpdate(): Promise<boolean> {
    if (!this.updateStatus?.update_available || !this.updateStatus?.latest_version) return false;
    if (this.applyingUpdate || this.restartingAfterUpdate) return false;
    this.applyingUpdate = true;
    this.updateActionError = '';
    try {
      const status = await applyServerUpdate(this.updateStatus.latest_version);
      this.handleUpdateStatusEvent(status);
      this.startUpdateProgressPolling();
      return true;
    } catch (err) {
      this.applyingUpdate = false;
      const msg = err instanceof Error ? err.message : '触发更新失败';
      this.updateActionError = msg;
      this.showToast(`更新失败: ${msg}`);
      return false;
    }
  }

  /** Records the desktop updater's status (from its event, a command reply or a check). */
  setDesktopUpdate(snap: DesktopUpdateSnapshot | null): void {
    if (snap) this.desktopBridge = true;
    this.desktopUpdate = snap;
  }

  /**
   * One-click update of the server and the desktop client (see `utils/oneClickUpdate.ts`).
   * Outside the desktop client it is the plain server update.
   */
  async startOneClickUpdate(): Promise<void> {
    if (this.oneClickBusy) return;
    if (this.updateInProgress) {
      this.settingsModalOpen = false;
      this.openUpdateModal();
      return;
    }
    const invoke = getTauriInvoke();
    if (!invoke) {
      if (this.hasAvailableUpdate) {
        this.settingsModalOpen = false;
        this.openUpdateModal();
        await this.applyUpdate();
      } else {
        await this.checkForUpdates(false);
      }
      return;
    }
    this.desktopBridge = true;
    this.oneClickBusy = true;
    try {
      const [server, desktop] = await Promise.all([
        this.freshServerStatusForOneClick(),
        this.freshDesktopStatusForOneClick(invoke),
      ]);
      const plan = planOneClickUpdate(server, desktop);
      if (!oneClickHasWork(plan)) {
        this.showToast(describeOneClickNothingToDo(plan), ONE_CLICK_TOAST_MS);
        return;
      }
      const manualNote = describeOneClickManualPart(plan);
      if (plan.server === 'update') {
        const queueDesktop = plan.desktop === 'update';
        if (queueDesktop) {
          // Saved before the apply request: its reload must find the intent.
          saveOneClickIntent({
            serverFrom: normalizeVersionTag(server?.current_version),
            serverTarget: plan.serverTarget,
            desktopTarget: plan.desktopTarget,
            createdAt: Date.now(),
          });
          this.oneClickDesktopTarget = plan.desktopTarget;
        }
        this.settingsModalOpen = false;
        this.openUpdateModal();
        const started = await this.applyUpdate();
        if (!started) {
          if (queueDesktop) this.clearOneClickIntentState();
          return;
        }
        if (queueDesktop) {
          // Run desktop download + SHA-256 verification in parallel while the server updates.
          await this.prepareDesktopUpdateForOneClick(invoke);
        }
        const desktopNote =
          plan.desktop === 'unknown' ? '未能获取桌面客户端的更新信息，本次只更新服务端' : '';
        if (manualNote || desktopNote) {
          this.showToast(manualNote || desktopNote, ONE_CLICK_TOAST_MS);
        }
        return;
      }
      // Only the desktop client has an update it can install.
      const unknownServer =
        plan.server === 'unknown' ? '未能获取服务端版本信息，服务端稍后可再次更新' : '';
      await this.runOneClickDesktopStep(invoke, plan.desktopTarget, manualNote || unknownServer);
    } finally {
      this.oneClickBusy = false;
    }
  }

  private clearOneClickIntentState(): void {
    clearOneClickIntent();
    this.oneClickDesktopTarget = '';
  }

  private abortPreparedDesktopUpdate(): void {
    const invoke = getTauriInvoke();
    if (!invoke) return;
    void invoke('cancel_prepared_desktop_update').catch(() => {
      // Older desktop build without `cancel_prepared_desktop_update`: nothing staged to cancel.
    });
  }

  /**
   * Starts pre-downloading and verifying the desktop package in parallel with the server update.
   * Silently falls back to the post-reload serial step on older desktop builds that do not expose
   * `prepare_desktop_update`.
   */
  private async prepareDesktopUpdateForOneClick(invoke: TauriInvokeFn): Promise<void> {
    try {
      await invoke('prepare_desktop_update');
      const snap = parseDesktopUpdateSnapshot(await invoke('get_update_status'));
      if (snap) this.setDesktopUpdate(snap);
    } catch {
      // Keep the saved oneClickIntent so the reloaded page falls back to `start_desktop_update`.
    }
  }

  /** A failed server update cancels the desktop step queued behind it and discards any staged package. */
  private abortOneClickOnServerError(status: UpdateStatus): void {
    const intent = loadOneClickIntent();
    if (!intent) {
      this.oneClickDesktopTarget = '';
      return;
    }
    const decision = decideOneClickResume(intent, status, false);
    if (decision.kind !== 'abort') return;
    this.clearOneClickIntentState();
    this.abortPreparedDesktopUpdate();
    this.showToast(decision.reason, ONE_CLICK_TOAST_MS);
  }

  /** The server's update status after a check (waits for a check already in flight). */
  private async freshServerStatusForOneClick(): Promise<UpdateStatus | null> {
    if (this.hasAvailableUpdate) return this.updateStatus;
    const deadline = Date.now() + ONE_CLICK_CHECK_WAIT_MS;
    while (this.checkingUpdates && Date.now() < deadline) {
      await sleep(ONE_CLICK_CHECK_POLL_MS);
    }
    if (this.hasAvailableUpdate) return this.updateStatus;
    return this.checkForUpdates(true);
  }

  /** Polls the desktop updater while a check started elsewhere is still running. */
  private async settleDesktopCheck(
    invoke: TauriInvokeFn,
    snap: DesktopUpdateSnapshot | null,
  ): Promise<DesktopUpdateSnapshot | null> {
    const deadline = Date.now() + ONE_CLICK_CHECK_WAIT_MS;
    let current = snap;
    while (current?.phase === 'checking' && Date.now() < deadline) {
      await sleep(ONE_CLICK_CHECK_POLL_MS);
      current = parseDesktopUpdateSnapshot(await invoke('get_update_status')) ?? current;
    }
    return current;
  }

  /** The desktop updater's status after a check; null when the client could not answer. */
  private async freshDesktopStatusForOneClick(
    invoke: TauriInvokeFn,
  ): Promise<DesktopUpdateSnapshot | null> {
    const known = this.desktopUpdate;
    if (known?.update_available && known.can_auto_install && known.phase !== 'checking') {
      return known;
    }
    try {
      let snap = parseDesktopUpdateSnapshot(
        await invoke('check_for_updates', { openDialogIfAvailable: false }),
      );
      snap = await this.settleDesktopCheck(invoke, snap);
      if (snap) this.setDesktopUpdate(snap);
      return snap;
    } catch {
      return null;
    }
  }

  /**
   * Starts the desktop update and shows the client's own progress window; the client quits
   * and relaunches when it is done. `note` is added to the toast.
   */
  private async runOneClickDesktopStep(
    invoke: TauriInvokeFn,
    expectedTarget: string,
    note = '',
  ): Promise<boolean> {
    const toast = (msg: string) => this.showToast(note ? `${msg}；${note}` : msg, ONE_CLICK_TOAST_MS);
    try {
      try {
        await invoke('open_update_dialog');
      } catch {
        // the progress window is a nicety; the update itself does not need it
      }
      let snap = parseDesktopUpdateSnapshot(await invoke('get_update_status'));
      const versionMatches =
        !expectedTarget || normalizeVersionTag(snap?.latest_version) === expectedTarget;
      if (snap?.phase === 'installing') {
        this.setDesktopUpdate(snap);
        toast('桌面客户端正在安装并重启，请在更新窗口查看进度');
        return true;
      }
      if (snap?.phase === 'ready_to_install' && snap.can_auto_install && versionMatches) {
        this.setDesktopUpdate(snap);
        await invoke('start_desktop_update');
        toast(`桌面客户端更新包已就绪，正在安装并重启至 ${snap.latest_version || expectedTarget}`);
        return true;
      }
      if (snap && isDesktopPreparingPhase(snap.phase)) {
        this.setDesktopUpdate(snap);
        try {
          await invoke('start_desktop_update');
          toast(
            `桌面客户端正在完成下载校验${snap.latest_version ? ` (${snap.latest_version})` : ''}，完成后将自动重启`,
          );
          return true;
        } catch (err) {
          if (describeInvokeError(err).includes('进行中')) {
            toast('桌面客户端正在更新中，请在更新窗口查看进度');
            return true;
          }
          throw err;
        }
      }
      const stale =
        !snap?.update_available ||
        !snap.can_auto_install ||
        snap.phase === 'checking' ||
        !versionMatches;
      if (stale) {
        snap = parseDesktopUpdateSnapshot(
          await invoke('check_for_updates', { openDialogIfAvailable: false }),
        );
        snap = await this.settleDesktopCheck(invoke, snap);
      }
      if (!snap) throw new Error('无法获取桌面客户端的更新状态');
      this.setDesktopUpdate(snap);
      if (!snap.update_available) {
        if (snap.phase === 'error' && snap.last_error) {
          throw new Error(snap.last_error);
        }
        toast(`桌面客户端已是最新版本${snap.current_version ? ` (${snap.current_version})` : ''}`);
        return false;
      }
      if (!snap.can_auto_install) {
        toast(`桌面客户端无法自动安装：${snap.auto_install_reason || '请前往 GitHub 手动下载'}`);
        return false;
      }
      await invoke('start_desktop_update');
      toast(`正在更新桌面客户端至 ${snap.latest_version}，下载校验完成后客户端会自动重启`);
      return true;
    } catch (err) {
      toast(`桌面客户端更新失败: ${describeInvokeError(err)}`);
      return false;
    }
  }

  /**
   * One-click update, second half: runs on page load. A server now on the target version starts
   * the desktop step; a server update that failed or never happened drops the intent.
   */
  private resumeOneClickUpdate(status: UpdateStatus): void {
    const invoke = getTauriInvoke();
    if (!invoke) return;
    const intent = loadOneClickIntent();
    const decision = decideOneClickResume(
      intent,
      status,
      this.applyingUpdate || this.restartingAfterUpdate,
    );
    if (decision.kind === 'none' || decision.kind === 'wait') return;
    // Cleared before any await, so a second load or event cannot start the step twice.
    this.clearOneClickIntentState();
    if (decision.kind === 'abort') {
      this.abortPreparedDesktopUpdate();
      this.showToast(decision.reason, ONE_CLICK_TOAST_MS);
      return;
    }
    this.desktopBridge = true;
    this.oneClickBusy = true;
    void this.runOneClickDesktopStep(
      invoke,
      decision.intent.desktopTarget,
      `服务端已更新至 ${normalizeVersionTag(status.current_version)}`,
    ).finally(() => {
      this.oneClickBusy = false;
    });
  }

  async skipLatestUpdate(): Promise<void> {
    const target = this.updateStatus?.latest_version?.trim();
    if (!target) return;
    try {
      const status = await skipUpdateVersion(target);
      this.preferences = { ...this.preferences, skipped_update_version: target };
      this.handleUpdateStatusEvent(status);
      this.updateModalOpen = false;
      this.showToast(`已跳过版本 ${target}`);
    } catch (err) {
      this.reportActionError('跳过版本失败', err);
    }
  }

  dismissUpdateBanner(): void {
    this.updateBannerDismissed = true;
  }

  openUpdateModal(): void {
    this.updateActionError = '';
    this.updateModalCollapsed = false;
    this.updateModalOpen = true;
  }

  /**
   * R3-M-10: always closes. While an update downloads, installs or waits for the restart it
   * only collapses: the top bar shows its progress, and the page still reloads when done.
   */
  closeUpdateModal(): void {
    this.updateModalCollapsed = this.updateInProgress;
    this.updateModalOpen = false;
  }

  private clearRestartWaitState(): void {
    this.restartingAfterUpdate = false;
    this.restartFromVersion = '';
    this.restartTargetVersion = '';
    this.restartWaitInferred = false;
    this.stopRestartHealthPolling();
  }

  private reloadWindowAfterUpdate(): void {
    this.applyingUpdate = false;
    this.clearRestartWaitState();
    if (typeof window !== 'undefined' && typeof window.location?.reload === 'function') {
      window.location.reload();
    }
  }

  private beginRestartWait(
    oldVersion: string,
    targetVersion: string,
    options: { inferred?: boolean } = {},
  ): void {
    this.applyingUpdate = true;
    this.restartingAfterUpdate = true;
    this.restartWaitInferred = Boolean(options.inferred);
    this.restartFromVersion = oldVersion.trim();
    this.restartTargetVersion = targetVersion.trim();
    this.stopUpdateProgressPolling();
    this.startRestartHealthPolling(this.restartFromVersion, this.restartTargetVersion);
  }

  handleUpdateStatusEvent(status: UpdateStatus): void {
    if (status.state === 'error') this.abortOneClickOnServerError(status);
    const prevLatest = this.updateStatus?.latest_version;
    const prevCur = (this.updateStatus?.current_version || '').trim();
    const normalizedCur = (status.current_version || '').trim();
    if (
      this.applyingUpdate &&
      !this.restartingAfterUpdate &&
      Boolean(prevCur) &&
      Boolean(normalizedCur) &&
      normalizedCur !== prevCur
    ) {
      // R2-L-21: the server came back on the new binary between two progress polls
      // (faster than restart-wait detection): reload exactly as restart-wait would.
      this.updateStatus = status;
      this.stopUpdateProgressPolling();
      this.reloadWindowAfterUpdate();
      return;
    }
    const versionUpdatedSinceRestart =
      this.restartingAfterUpdate &&
      Boolean(normalizedCur) &&
      ((Boolean(this.restartTargetVersion) && normalizedCur === this.restartTargetVersion) ||
        (Boolean(this.restartFromVersion) && normalizedCur !== this.restartFromVersion));

    if (
      this.restartingAfterUpdate &&
      !versionUpdatedSinceRestart &&
      (status.state === 'downloading' || status.state === 'installing')
    ) {
      if (!this.restartWaitInferred) {
        // Stale in-flight progress from before the server announced `restarting`.
        return;
      }
      // R2-L-21: restart-wait was only a guess from failed polls, and the server is
      // evidently still working on the update: go back to progress polling.
      this.clearRestartWaitState();
    }

    this.updateStatus = status;
    if (status.latest_version && status.latest_version !== prevLatest) {
      this.updateBannerDismissed = false;
    }
    if (status.state === 'downloading' || status.state === 'installing') {
      if (versionUpdatedSinceRestart) {
        this.clearRestartWaitState();
      }
      this.applyingUpdate = true;
      this.startUpdateProgressPolling();
    } else if (status.state === 'restarting') {
      if (!this.updateModalCollapsed) this.updateModalOpen = true;
      this.beginRestartWait(status.current_version || '', status.latest_version || '');
    } else if (
      status.state === 'idle' ||
      status.state === 'error' ||
      status.state === 'available' ||
      status.state === 'up_to_date'
    ) {
      const wasRestarting = this.restartingAfterUpdate;
      const wasCollapsed = this.updateModalCollapsed;
      this.applyingUpdate = false;
      this.updateModalCollapsed = false;
      this.stopUpdateProgressPolling();
      this.clearRestartWaitState();
      if (status.state === 'error' && status.last_error) {
        this.updateActionError = status.last_error;
        // R3-M-10: an update collapsed to the top bar that failed comes back to say why.
        if (wasCollapsed) this.updateModalOpen = true;
      } else if (wasRestarting && versionUpdatedSinceRestart) {
        this.reloadWindowAfterUpdate();
      }
    } else if (status.state === 'checking' && versionUpdatedSinceRestart) {
      this.reloadWindowAfterUpdate();
    }
  }

  private startUpdateProgressPolling(): void {
    if (this.updatePollTimer || typeof setInterval === 'undefined') return;
    this.updatePollFailures = 0;
    this.updatePollTimer = setInterval(() => {
      void fetchUpdateStatus()
        .then((st) => {
          this.updatePollFailures = 0;
          this.handleUpdateStatusEvent(st);
        })
        .catch(() => {
          // R2-L-21: only several consecutive failures mean the server closed to restart;
          // then transition to health polling.
          this.updatePollFailures += 1;
          if (
            this.updatePollFailures >= UPDATE_POLL_FAILURES_BEFORE_RESTART_WAIT &&
            this.applyingUpdate &&
            !this.restartingAfterUpdate
          ) {
            this.beginRestartWait(
              this.updateStatus?.current_version || '',
              this.updateStatus?.latest_version || '',
              { inferred: true },
            );
          }
        });
    }, 1000);
  }

  private stopUpdateProgressPolling(): void {
    if (this.updatePollTimer) {
      clearInterval(this.updatePollTimer);
      this.updatePollTimer = null;
    }
    this.updatePollFailures = 0;
  }

  private startRestartHealthPolling(oldVersion: string, targetVersion: string): void {
    if (this.restartPollTimer || typeof setInterval === 'undefined') return;
    let sawOffline = false;
    let inFlight = false;
    const startedAt = Date.now();
    this.restartPollTimer = setInterval(() => {
      const elapsed = Date.now() - startedAt;
      if (elapsed < RESTART_HEALTH_INITIAL_DELAY_MS) return;
      if (elapsed >= RESTART_HEALTH_TIMEOUT_MS) {
        this.applyingUpdate = false;
        this.clearRestartWaitState();
        this.updateActionError = '等待服务端重启超时，请手动刷新页面或检查服务端运行状态';
        return;
      }
      if (inFlight) return;
      inFlight = true;
      void fetchHealth()
        .then(async (res) => {
          if (!this.restartingAfterUpdate) return;
          if (res?.status !== 'ok') return;
          const versionUpdated =
            Boolean(res.version) &&
            ((Boolean(targetVersion) && res.version === targetVersion) ||
              (Boolean(oldVersion) && res.version !== oldVersion));
          if (versionUpdated) {
            this.reloadWindowAfterUpdate();
            return;
          }
          if (this.restartWaitInferred) {
            // R2-L-21: restart-wait was only inferred from failed polls and the server
            // still reports the old version, so the failures may have been a network blip.
            // Ask what it is doing instead of reloading: `downloading` / `installing`
            // resumes progress polling, `restarting` turns this into a confirmed wait, and
            // a terminal state ends the wait (reloading only if the version changed).
            try {
              const st = await fetchUpdateStatus();
              if (this.restartingAfterUpdate) this.handleUpdateStatusEvent(st);
            } catch {
              // status still unreachable: keep waiting for the restart
            }
            return;
          }
          if (sawOffline || Date.now() - startedAt > RESTART_HEALTH_FORCE_RELOAD_MS) {
            this.reloadWindowAfterUpdate();
          }
        })
        .catch(() => {
          sawOffline = true;
        })
        .finally(() => {
          inFlight = false;
        });
    }, RESTART_HEALTH_POLL_INTERVAL_MS);
  }

  private stopRestartHealthPolling(): void {
    if (this.restartPollTimer) {
      clearInterval(this.restartPollTimer);
      this.restartPollTimer = null;
    }
  }

  private armInitialTreeFallback(): void {
    this.clearInitialTreeFallback();
    this.initialTreeTimer = setTimeout(() => {
      this.initialTreeTimer = null;
      if (!this.authAuthenticated) return;
      void this.refreshTree(false);
    }, INITIAL_SNAPSHOT_FALLBACK_MS);
  }

  private clearInitialTreeFallback(): void {
    if (this.initialTreeTimer) {
      clearTimeout(this.initialTreeTimer);
      this.initialTreeTimer = null;
    }
  }

  async loadWorkspaces(): Promise<void> {
    const load = this.workspaceLoads.start();
    try {
      const res = await fetchWorkspaces();
      const verdict = this.workspaceLoads.judge(load);
      if (verdict === 'retry') return await this.loadWorkspaces();
      if (verdict === 'drop') return;
      const next = res.workspaces ?? [];
      // R3-M-28: unchanged content keeps the current array, so nothing that reads it re-runs.
      if (!sameWorkspaceList(this.workspaces, next)) {
        this.workspaces = next;
      }
      if (this.activeWorkspaceId && !this.workspaces.some((w) => w.id === this.activeWorkspaceId)) {
        this.activeWorkspaceId = '';
        writeStoredActiveWorkspace('');
      }
      this.pruneTypeFilters();
      this.pruneProjectTagScopes();
      this.pruneExitedChildrenScopes();
      this.ensureExitedChildrenLoaded();
    } catch {
      // keep existing workspaces if endpoint transiently fails
    }
  }

  /**
   * R4F-16: applies a change made in this window. A list requested before it may miss it (a new
   * workspace would vanish and the scope fall back to all sessions), so it is asked for again.
   */
  private changeWorkspaces(next: Workspace[]): void {
    this.workspaces = next;
    this.workspaceLoads.changed();
  }

  /**
   * R4F-15: the same for the exited trees listed with the session tree. An older tree would
   * bring back a prompt just answered.
   */
  private changeInactiveTrees(
    change: (entries: InactiveWorkspaceTree[]) => InactiveWorkspaceTree[],
  ): void {
    const entries = this.tree.inactive_workspace_trees ?? [];
    const next = change(entries);
    if (next.length !== entries.length || next.some((entry, i) => entry !== entries[i])) {
      this.tree = { ...this.tree, inactive_workspace_trees: next };
    }
    this.treeChangeConnSeq = this.sseConnectionSeq;
    if (this.pendingTreeRequests.size > 0) {
      this.treeRefreshSeq += 1;
      this.treeStale = true;
    }
  }

  selectAllScope(project = ''): void {
    this.activeWorkspaceId = '';
    writeStoredActiveWorkspace('');
    this.projectFilter = project;
    this.ensureExitedChildrenLoaded();
  }

  selectWorkspace(workspaceId: string): void {
    this.activeWorkspaceId = workspaceId;
    writeStoredActiveWorkspace(workspaceId);
    this.projectFilter = '';
    this.ensureExitedChildrenLoaded();
  }

  openCreateWorkspaceModal(preselectNode: TreeNode | null = null): void {
    this.editingWorkspaceId = '';
    this.workspacePreselectNode = preselectNode;
    this.workspaceModalOpen = true;
    void this.refreshProjects();
  }

  openEditWorkspaceModal(workspaceId: string): void {
    this.editingWorkspaceId = workspaceId;
    this.workspacePreselectNode = null;
    this.workspaceModalOpen = true;
    void this.refreshProjects();
  }

  closeWorkspaceModal(): void {
    this.workspaceModalOpen = false;
    this.editingWorkspaceId = '';
    this.workspacePreselectNode = null;
  }

  async saveNewWorkspace(payload: CreateWorkspaceRequest): Promise<Workspace> {
    const created = await createWorkspace(payload);
    this.actionError = '';
    // (Another window's reload may have listed it before this answer arrived.)
    this.changeWorkspaces([...this.workspaces.filter((w) => w.id !== created.id), created]);
    this.selectWorkspace(created.id);
    this.closeWorkspaceModal();
    // An exited tree is listed per workspace in the tree response.
    if (payload.members?.some((m) => m.lifecycle_state === 'retained')) void this.refreshTree(false);
    this.showToast(`已创建工作区「${created.name}」`);
    return created;
  }

  /**
   * Saves a workspace. `removedTrees` are the trees taken out of it: they are removed as whole
   * trees as well, since `payload.members` keeps every member that is not shown right now,
   * exited children of those trees included.
   */
  async saveUpdatedWorkspace(
    id: string,
    payload: UpdateWorkspaceRequest,
    removedTrees: TreeNode[] = [],
  ): Promise<Workspace> {
    let updated = await updateWorkspace(id, payload);
    for (const root of removedTrees) {
      updated = await removeWorkspaceMembers(id, collectTreeRemovalPayload([root], root));
    }
    this.actionError = '';
    this.changeWorkspaces(this.workspaces.map((w) => (w.id === id ? updated : w)));
    this.changeInactiveTrees((entries) =>
      entries.filter(
        (entry) =>
          entry.workspace_id !== id ||
          (Boolean(entry.root) && treeContainsMember(entry.root, updated.members)),
      ),
    );
    this.closeWorkspaceModal();
    this.showToast(`工作区「${updated.name}」已更新`);
    return updated;
  }

  async removeWorkspace(id: string): Promise<boolean> {
    const target = this.workspaces.find((w) => w.id === id);
    try {
      await deleteWorkspace(id);
      this.actionError = '';
      this.changeWorkspaces(this.workspaces.filter((w) => w.id !== id));
      if (this.activeWorkspaceId === id) {
        this.selectAllScope('');
      }
      this.pruneTypeFilters();
      this.pruneProjectTagScopes();
      this.pruneExitedChildrenScopes();
      this.closeWorkspaceModal();
      this.showToast(`已删除工作区${target ? `「${target.name}」` : ''}`);
      return true;
    } catch (err) {
      this.reportActionError('删除工作区失败', err);
      return false;
    }
  }

  async addTreeToWorkspace(workspaceId: string, node: TreeNode): Promise<boolean> {
    const candidateRoots = this.allSelectableRoots;
    const root = findContainingRoot(candidateRoots, node) ?? node;
    const isInactiveGhostTree = !treeHasLiveNode(root);
    const members = buildWorkspaceMembersForTree(candidateRoots, node).map((m) =>
      isInactiveGhostTree ? { ...m, lifecycle_state: 'retained' as const } : m,
    );
    const ws = this.workspaces.find((w) => w.id === workspaceId);
    try {
      const updated = await addWorkspaceMembers(workspaceId, members);
      this.actionError = '';
      this.changeWorkspaces(this.workspaces.map((w) => (w.id === workspaceId ? updated : w)));
      if (isInactiveGhostTree) {
        void this.refreshTree(false);
      }
      this.showToast(`已将整棵会话树拉入「${ws?.name ?? updated.name}」`);
      return true;
    } catch (err) {
      this.reportActionError('加入工作区失败', err);
      return false;
    }
  }

  async removeTreeFromWorkspace(workspaceId: string, node: TreeNode): Promise<boolean> {
    const ws = this.workspaces.find((w) => w.id === workspaceId);
    const wsInactive = ws
      ? collectInactiveRootsForWorkspace(
          this.tree,
          ws,
          this.workspaceIndex.byId.get(ws.id)?.roots ?? [],
        )
      : [];
    const candidateRoots = [...this.tree.roots, ...wsInactive, ...this.allInactiveWorkspaceRoots];
    const payload = collectTreeRemovalPayload(candidateRoots, node);
    const targetRoot = findContainingRoot(candidateRoots, node) ?? node;
    try {
      const updated = await removeWorkspaceMembers(workspaceId, payload);
      this.actionError = '';
      this.changeWorkspaces(this.workspaces.map((w) => (w.id === workspaceId ? updated : w)));
      this.changeInactiveTrees((entries) =>
        entries.filter(
          (entry) => !(entry.workspace_id === workspaceId && entry.tree_key === targetRoot.node_key),
        ),
      );
      this.showToast(`已从「${ws?.name ?? updated.name}」移出该会话树`);
      return true;
    } catch (err) {
      this.reportActionError('移出工作区失败', err);
      return false;
    }
  }

  async keepInactiveWorkspaceTree(entry: InactiveWorkspaceTree): Promise<boolean> {
    const payload = collectTreeRemovalPayload([entry.root], entry.root);
    const ws = this.workspaces.find((w) => w.id === entry.workspace_id);
    try {
      const updated = await keepInactiveWorkspaceTree(entry.workspace_id, {
        member_keys: payload.member_keys,
        av_session_ids: payload.av_session_ids,
      });
      this.actionError = '';
      this.changeWorkspaces(
        this.workspaces.map((w) => (w.id === entry.workspace_id ? updated : w)),
      );
      this.changeInactiveTrees((entries) =>
        entries.map((item) =>
          item.workspace_id === entry.workspace_id && item.tree_key === entry.tree_key
            ? { ...item, status: 'retained' }
            : item,
        ),
      );
      this.showToast(`已将该不活跃会话树保留在「${ws?.name ?? updated.name}」中`);
      return true;
    } catch (err) {
      this.reportActionError('保留会话树失败', err);
      return false;
    }
  }

  async removeInactiveWorkspaceTree(entry: InactiveWorkspaceTree): Promise<boolean> {
    return this.removeTreeFromWorkspace(entry.workspace_id, entry.root);
  }

  deferInactiveTreePrompt(entry: InactiveWorkspaceTree): void {
    const key = inactiveTreePromptKey(entry.workspace_id, entry.tree_key);
    if (!this.deferredInactiveTreePromptKeys.includes(key)) {
      this.deferredInactiveTreePromptKeys = [...this.deferredInactiveTreePromptKeys, key];
    }
  }

  isNodeInWorkspace(workspace: Workspace, node: TreeNode): boolean {
    const root = findContainingRoot(this.allSelectableRoots, node) ?? node;
    return treeContainsMember(root, workspace.members);
  }

  async loadPreferences(): Promise<void> {
    try {
      const res = await fetchPreferences();
      if (this.actionError === this.preferencesLoadError) this.actionError = '';
      this.preferencesLoadError = '';
      if (res.preferences) {
        this.preferences = {
          ...DEFAULT_PREFERENCES,
          ...res.preferences,
          shortcuts: mergeShortcuts(res.preferences.shortcuts),
        };
        this.announceShortcutDefaults();
      }
      if (res.profiles?.length) {
        this.profiles = res.profiles;
      }
      if (res.projects) {
        this.configuredProjects = res.projects.map((p) =>
          typeof p === 'string' ? { name: p } : p,
        );
      }
      if (res.agentsview_public_url) {
        this.agentsviewPublicUrl = res.agentsview_public_url.replace(/\/+$/, '');
      }
      this.applyThemeToDocument();
    } catch (err) {
      this.preferencesLoadError = describeLoadError(err, '设置');
      this.actionError = this.preferencesLoadError;
    }
  }

  async refreshTree(forceRefresh = false): Promise<void> {
    if (this.unmatchedStateRefreshTimer) {
      clearTimeout(this.unmatchedStateRefreshTimer);
      this.unmatchedStateRefreshTimer = null;
    }
    // R3-M-28: this request reflects every tree_updated received so far.
    this.treeStale = false;
    const seq = ++this.treeRefreshSeq;
    const replayFrom = this.treePatchesDuringRefresh.length;
    this.pendingTreeRequests.add(seq);
    this.treeRequestConnSeq = this.sseConnectionSeq;
    this.loadingTree = true;
    try {
      let nextTree = await fetchTree(forceRefresh, this.showExitedChildren);
      if (seq === this.treeRefreshSeq) {
        // R3-L-01: re-apply, in order, the changes that arrived while this request was in
        // flight; the response may predate them. Replaying one it already reflects is a
        // no-op, so the newest state always wins.
        for (const patch of this.treePatchesDuringRefresh.slice(replayFrom)) {
          nextTree = patch(nextTree);
        }
        this.applyTreeSnapshot(nextTree);
      }
    } catch (err) {
      if (seq === this.treeRefreshSeq) {
        // R3-L-11: say what went wrong instead of the raw message. Before the first tree the
        // sidebar shows it with a retry button; afterwards the error strip does.
        const msg = describeLoadError(err);
        this.treeLoadError = msg;
        if (this.treeReady) this.actionError = msg;
      }
    } finally {
      if (this.pendingTreeRequests.delete(seq) && this.pendingTreeRequests.size === 0) {
        this.endTreeRequests();
        // R3-M-28 single-flight: catch up once on tree_updated events that arrived while the
        // request(s) were in flight, unless the coalescing timer is about to do it anyway.
        if (this.treeStale && !this.treeResyncTimer && this.authAuthenticated) {
          this.flushTreeResync();
        }
      }
    }
  }

  /** No /api/tree answer is awaited any more: all arrived, or what they say no longer matters. */
  private endTreeRequests(): void {
    this.pendingTreeRequests.clear();
    this.loadingTree = false;
    this.treePatchesDuringRefresh = [];
  }

  /**
   * R3-M-28: coalesces tree_updated events: the first one opens a short window, the rest join
   * it, and one /api/tree (+ /api/workspaces) request then covers them all. While a tree
   * request is in flight the follow-up waits for it to finish (single-flight).
   */
  private scheduleTreeResync(treeChanged: boolean): void {
    if (treeChanged) this.treeStale = true;
    this.workspacesStale = true;
    if (this.treeResyncTimer) return;
    this.treeResyncTimer = setTimeout(() => {
      this.treeResyncTimer = null;
      if (!this.authAuthenticated) return;
      this.flushTreeResync();
    }, TREE_UPDATED_REFRESH_DEBOUNCE_MS);
  }

  private flushTreeResync(): void {
    if (this.workspacesStale) {
      this.workspacesStale = false;
      void this.loadWorkspaces();
    }
    if (this.treeStale && this.pendingTreeRequests.size === 0) {
      void this.refreshTree(false);
    }
  }

  /** R4F-25: applies new titles, and asks for the tree where only the server can place them. */
  private retitleTree(tree: TreeResponse, titles: SseSessionTitle[]): TreeResponse {
    const { tree: next, settled } = applyTitlesToTree(tree, titles);
    if (!settled) this.scheduleTreeResync(true);
    return next;
  }

  private applyTreeSnapshot(nextTree: TreeResponse): void {
    this.clearInitialTreeFallback();
    this.tree = nextTree;
    this.treeLoaded = true;
    // R4-webstore-05: a refresh only takes back its own error, not what an action reported.
    if (this.actionError === this.treeLoadError) this.actionError = '';
    this.treeLoadError = '';
    // R4-webstore-04: without AgentsView the server cannot list exited sessions at all, so one
    // missing from this tree is not gone.
    const historyListed = nextTree.agentsview_ok !== false;
    if (historyListed && this.deferredInactiveTreePromptKeys.length > 0) {
      const livePendingKeys = new Set(
        (nextTree.inactive_workspace_trees ?? [])
          .filter((e) => e.status === 'pending')
          .map((e) => inactiveTreePromptKey(e.workspace_id, e.tree_key)),
      );
      const nextDeferred = this.deferredInactiveTreePromptKeys.filter((k) => livePendingKeys.has(k));
      if (nextDeferred.length !== this.deferredInactiveTreePromptKeys.length) {
        this.deferredInactiveTreePromptKeys = nextDeferred;
      }
    }
    if (nextTree.inactive_workspace_trees?.length && this.authAuthenticated) {
      const needsWorkspaceSync = nextTree.inactive_workspace_trees.some((entry) => {
        const ws = this.workspaces.find((w) => w.id === entry.workspace_id);
        return Boolean(ws && entry.root && !treeContainsMember(entry.root, ws.members));
      });
      if (needsWorkspaceSync) {
        void this.loadWorkspaces();
      }
    }
    this.syncHistoryMetadata(nextTree);
    this.reportNewSyncFailures(nextTree);

    if (this.pendingFocusTarget) {
      const target = this.pendingFocusTarget;
      if (isPendingFocusTargetExpired(target)) {
        this.pendingFocusTarget = null;
      } else {
        const found = findFocusTargetNode(nextTree.roots, target.nodeKey, target.tmuxSessionId);
        if (found) {
          this.pendingFocusTarget = null;
          this.ensureNodeVisibleInCurrentScope(found);
          void this.selectNode(found);
          return;
        }
      }
    }

    const resolved = resolveSelectedNode(
      nextTree,
      this.selectedTmuxSessionID,
      this.selectedNodeKey,
      this.selectedTmuxCreatedAt,
      this.activeWorkspaceId,
    );
    if (resolved) {
      const hadLiveSelection = Boolean(this.selectedTmuxSessionID);
      if (resolved.kind === 'live' && resolved.tmux_session_id) {
        this.setSelectedSession(
          resolved.tmux_session_id,
          resolved.node_key,
          resolved.tmux_created_at ?? 0,
        );
      } else {
        this.setSelectedSession('', resolved.node_key);
      }
      this.syncDesktopActiveSession(resolved);
      if (hadLiveSelection && resolved.kind !== 'live') {
        this.stopFocusHeartbeat();
        void this.clearServerFocus();
      }
      this.hasAutoSelectedInitial = true;
      return;
    }

    if (!historyListed && this.selectedNodeKey && !this.selectedTmuxSessionID) return;

    if (this.selectedNodeKey || this.selectedTmuxSessionID || this.desktopHasActiveSession) {
      this.setSelectedSession('', '');
      this.clearManualUnreadSelectionGuard();
      this.stopFocusHeartbeat();
      this.syncDesktopActiveSession(null);
      void this.clearServerFocus();
    }

    if (!this.hasAutoSelectedInitial) {
      // R3-M-08: reopen the session selected before the reload, else one waiting for input,
      // else the first live one. Picking it is not looking at it: a finished turn stays
      // unread until the user selects the session (passive selection).
      const candidateRoots = this.activeWorkspace
        ? filterRootsByWorkspace(nextTree.roots, this.activeWorkspace)
        : nextTree.roots;
      const stored = readStoredSelection();
      const restored = stored
        ? resolveSelectedNode(nextTree, stored.tmuxSessionId, stored.nodeKey, stored.tmuxCreatedAt)
        : null;
      const initial = pickInitialSelection(candidateRoots, nextTree.roots, restored);
      if (initial) {
        this.hasAutoSelectedInitial = true;
        void this.selectNode(initial, { passive: true });
      }
    }
  }

  /**
   * Switches the sidebar scope / filters so `node` is listed (jumps, history, notifications).
   * R3-M-07: every change is announced in a toast; it used to happen silently, so the
   * workspace or filter the user had chosen was just gone.
   */
  private ensureNodeVisibleInCurrentScope(node: TreeNode): void {
    const changes: string[] = [];
    if (this.activeWorkspace && !this.isNodeInWorkspace(this.activeWorkspace, node)) {
      const from = this.activeWorkspace.name;
      const containingWs = this.workspaces.find((w) => this.isNodeInWorkspace(w, node));
      if (containingWs) {
        this.selectWorkspace(containingWs.id);
        changes.push(`从工作区「${from}」切换到「${containingWs.name}」`);
      } else {
        this.selectAllScope('');
        changes.push(`离开工作区「${from}」，切换到「全部」视图`);
      }
    } else if (!this.activeWorkspace) {
      // R4-webstore-09: an exited tree kept in a workspace is only listed inside it.
      const keptIn = this.workspaceKeepingExitedNode(node);
      if (keptIn) {
        this.selectWorkspace(keptIn.id);
        changes.push(`切换到工作区「${keptIn.name}」`);
      }
    }
    if (!this.activeWorkspace && this.projectFilter && node.project !== this.projectFilter) {
      changes.push(`清除了项目筛选「${this.projectFilter}」`);
      this.projectFilter = '';
    }
    // R3-M-13: the row stays listed under the name filter if it, or a session under it, matches.
    if (this.treeQueryActive && filterTreeByQuery([node], this.treeQuery).length === 0) {
      changes.push(`清除了名称筛选「${this.treeQuery.trim()}」`);
      this.treeQuery = '';
    }
    if (this.typeFilter !== 'all') {
      const visible = Boolean(
        findNodeInTree(
          this.filteredRoots,
          (n) =>
            n.node_key === node.node_key ||
            (Boolean(node.tmux_session_id) && n.tmux_session_id === node.tmux_session_id),
        ),
      );
      if (!visible) {
        changes.push('类型筛选重置为「全部」');
        this.typeFilter = 'all';
      }
    }
    if (changes.length > 0) {
      const label = node.title || node.tmux_session_name || node.tmux_session_id || '该会话';
      this.showToast(`为显示「${label}」，${changes.join('，')}`, 5000);
    }
  }

  /** The workspace listing `node` as part of an exited tree; null when the tree itself has it. */
  private workspaceKeepingExitedNode(node: TreeNode): Workspace | null {
    const isNode = (n: TreeNode) => n.node_key === node.node_key;
    if (findNodeInTree(this.tree.roots, isNode)) return null;
    for (const entry of this.tree.inactive_workspace_trees ?? []) {
      if (!entry.root || !findNodeInTree([entry.root], isNode)) continue;
      const ws = this.workspaces.find((w) => w.id === entry.workspace_id);
      if (ws) return ws;
    }
    return null;
  }

  private isWindowForegroundFocused(): boolean {
    if (this.windowFocusedOverride !== null) {
      return this.windowFocusedOverride;
    }
    if (typeof document === 'undefined') return true;
    return !document.hidden;
  }

  private isEventForSelectedNode(evt: SseStateChangedEvent): boolean {
    return stateEventMatchesSelection(
      this.selectedNode,
      this.selectedTmuxSessionID,
      this.selectedNodeKey,
      evt,
    );
  }

  private syncDesktopActiveSession(node: TreeNode | null): void {
    const isLive = Boolean(node && node.kind === 'live');
    this.desktopHasActiveSession = isLive;
    const invoke = getTauriInvoke();
    if (!invoke) return;
    void invoke('set_active_session', {
      nodeKey: isLive ? (node?.node_key ?? '') : '',
      tmuxSessionId: isLive ? (node?.tmux_session_id ?? '') : '',
      avSessionId: isLive ? (node?.av_session_id ?? '') : '',
    }).catch(() => {
      // ignore if desktop client is older or command unavailable
    });
  }

  private startFocusHeartbeat(): void {
    if (this.focusHeartbeatTimer || typeof setInterval === 'undefined') return;
    this.focusHeartbeatTimer = setInterval(() => {
      if (!this.isWindowForegroundFocused() || !this.authAuthenticated) {
        this.stopFocusHeartbeat();
        return;
      }
      void this.syncServerFocusForSelected({ silent: true });
    }, FOCUS_HEARTBEAT_INTERVAL_MS);
  }

  private stopFocusHeartbeat(): void {
    if (this.focusHeartbeatTimer) {
      clearInterval(this.focusHeartbeatTimer);
      this.focusHeartbeatTimer = null;
    }
  }

  private async clearServerFocus(opts: { keepalive?: boolean } = {}): Promise<void> {
    if (!this.authAuthenticated) return;
    try {
      await postFocus({ client_id: this.clientId, clear: true }, opts);
    } catch {
      // non-fatal if focus clear transiently fails
    }
  }

  private isSelectedLiveNode(node: Pick<TreeNode, 'kind' | 'node_key' | 'tmux_session_id'>): boolean {
    if (node.kind !== 'live') return false;
    const nodeTmux = (node.tmux_session_id ?? '').trim();
    const selTmux = (this.selectedTmuxSessionID ?? '').trim();
    if (nodeTmux && selTmux) {
      return nodeTmux === selTmux;
    }
    return Boolean(node.node_key && this.selectedNodeKey && node.node_key === this.selectedNodeKey);
  }

  private isSuppressedManualUnreadSelected(
    node: Pick<TreeNode, 'kind' | 'node_key' | 'tmux_session_id'> | null | undefined,
  ): boolean {
    if (!node || node.kind !== 'live') return false;
    if (!this.manualUnreadSelectedTmux && !this.manualUnreadSelectedNodeKey) return false;
    const nodeTmux = (node.tmux_session_id ?? '').trim();
    if (this.manualUnreadSelectedTmux && nodeTmux) {
      return this.manualUnreadSelectedTmux === nodeTmux;
    }
    return Boolean(
      this.manualUnreadSelectedNodeKey &&
        node.node_key &&
        this.manualUnreadSelectedNodeKey === node.node_key,
    );
  }

  private clearManualUnreadSelectionGuard(): void {
    this.manualUnreadSelectedTmux = '';
    this.manualUnreadSelectedNodeKey = '';
  }

  private async syncServerFocusForSelected(opts: { silent?: boolean } = {}): Promise<void> {
    if (!this.authAuthenticated) return;
    const node = this.selectedNode;
    if (!node || node.kind !== 'live') {
      if (!opts.silent) {
        await this.clearServerFocus();
      }
      return;
    }
    if (this.isSuppressedManualUnreadSelected(node)) {
      if (isNodePending(node)) {
        return;
      }
      this.clearManualUnreadSelectionGuard();
    }
    const wasDone = node.state !== 'waiting_input' && (node.state === 'done' || node.unread_done);
    if (wasDone) {
      this.tree = clearDoneOnNodeInTree(
        this.tree,
        node.node_key,
        node.tmux_session_id ?? '',
      );
    }
    try {
      const res = await postFocus({
        client_id: this.clientId,
        node_key: node.node_key,
        tmux_session_id: node.tmux_session_id,
      });
      if (typeof res?.unread_count === 'number') {
        this.tree = { ...this.tree, unread_count: res.unread_count };
      }
    } catch {
      // non-fatal if focus report transiently fails
    }
  }

  async handleWindowFocusChange(
    focused: boolean,
    opts: { keepalive?: boolean } = {},
  ): Promise<void> {
    this.windowFocusedOverride = focused;
    this.windowActive = focused;
    if (!this.authAuthenticated) {
      if (!focused) {
        this.stopFocusHeartbeat();
      }
      return;
    }
    if (!focused) {
      this.stopFocusHeartbeat();
      await this.clearServerFocus(opts);
      return;
    }
    if (this.focusLifecycleActive && !this.isSuppressedManualUnreadSelected(this.selectedNode)) {
      this.startFocusHeartbeat();
    }
    await this.syncServerFocusForSelected();
  }

  /**
   * Selects `node` (click, keyboard, jump, history...).
   * - R3-M-07: unfolds the sidebar rows that hide it, so the selection is always on screen.
   * - R3-M-08: `passive` is the page picking a session on its own (initial load): a pending
   *   session it lands on keeps its unread / waiting mark until the user selects it, exactly
   *   like a session marked unread by hand.
   */
  async selectNode(
    node: TreeNode,
    options?: { recordHistory?: boolean; passive?: boolean },
  ): Promise<void> {
    this.cancelHeldSwitch();
    this.clearManualUnreadSelectionGuard();
    this.setSelectedSession(
      node.kind === 'live' ? (node.tmux_session_id ?? '') : '',
      node.node_key,
      node.kind === 'live' ? (node.tmux_created_at ?? 0) : 0,
    );
    this.hasAutoSelectedInitial = true;
    // R3-M-12: choosing a session (row, filter, quick switch, jump, notification) shows it: the
    // narrow layout's drawer gets out of the way. The page's own initial pick leaves it alone.
    if (!options?.passive && this.narrowLayout) this.sidebarDrawerOpen = false;
    this.syncDesktopActiveSession(node);
    this.revealNodeInTree(node);

    const recordHistory = options?.recordHistory ?? true;
    if (node.kind === 'live' && recordHistory) {
      this.recordLiveHistoryEntry({
        tmuxSessionId: node.tmux_session_id ?? '',
        tmuxCreatedAt: node.tmux_created_at || undefined,
        nodeKey: node.node_key,
        title: node.title || node.tmux_session_name || node.node_key,
        project: node.project || '',
      });
    }

    if (options?.passive && node.kind === 'live' && isNodePending(node)) {
      this.manualUnreadSelectedTmux = node.tmux_session_id ?? '';
      this.manualUnreadSelectedNodeKey = node.node_key;
      this.stopFocusHeartbeat();
      return;
    }

    if (node.kind === 'live') {
      if (!this.isWindowForegroundFocused() || !this.authAuthenticated) {
        return;
      }
      const wasDone = node.state !== 'waiting_input' && (node.state === 'done' || node.unread_done);
      if (wasDone) {
        this.tree = clearDoneOnNodeInTree(
          this.tree,
          node.node_key,
          node.tmux_session_id ?? '',
        );
      }
      if (this.focusLifecycleActive) {
        this.startFocusHeartbeat();
      }
      try {
        const res = await postFocus({
          client_id: this.clientId,
          node_key: node.node_key,
          tmux_session_id: node.tmux_session_id,
        });
        if (typeof res?.unread_count === 'number') {
          this.tree = { ...this.tree, unread_count: res.unread_count };
        }
      } catch {
        // non-fatal if focus report transiently fails
      }
    } else {
      this.stopFocusHeartbeat();
      await this.clearServerFocus();
    }
  }

  /** Parks a focus request until the next tree snapshot contains it (or it expires). */
  setPendingFocusTarget(nodeKey: string, fallbackTmuxSessionId = ''): void {
    this.pendingFocusTarget = createPendingFocusTarget(nodeKey, fallbackTmuxSessionId);
  }

  clearPendingFocusTarget(): void {
    this.pendingFocusTarget = null;
  }

  /**
   * Restarts the TTL of a parked focus request, e.g. once the user finished logging in:
   * the time spent on the login screen must not expire a `#focus=` deep link.
   */
  renewPendingFocusTarget(): void {
    const target = this.pendingFocusTarget;
    if (!target) return;
    this.pendingFocusTarget = createPendingFocusTarget(target.nodeKey, target.tmuxSessionId);
  }

  async focusNodeByKey(targetKey: string, fallbackTmuxSessionId = ''): Promise<void> {
    if (!targetKey && !fallbackTmuxSessionId) return;
    const found = findFocusTargetNode(this.tree.roots, targetKey, fallbackTmuxSessionId);
    if (found) {
      this.pendingFocusTarget = null;
      this.ensureNodeVisibleInCurrentScope(found);
      await this.selectNode(found);
      return;
    }
    this.setPendingFocusTarget(targetKey, fallbackTmuxSessionId);
    await this.refreshTree(true);
  }

  async jumpToNextUrgent(): Promise<void> {
    const isCurrentSelection = (n: TreeNode): boolean =>
      Boolean(
        (this.selectedTmuxSessionID && n.tmux_session_id === this.selectedTmuxSessionID) ||
          (this.selectedNodeKey && n.node_key === this.selectedNodeKey),
      );

    // Prefer jumping to another pending node inside the active workspace first;
    // if the only pending node in the active workspace is already selected, fall through
    // to global roots so pending sessions in other workspaces remain reachable.
    if (this.activeWorkspace) {
      const inWsTarget = pickNextUrgentNode(
        this.workspaceScopedRoots,
        this.selectedNodeKey,
        this.selectedTmuxSessionID,
      );
      if (inWsTarget && !isCurrentSelection(inWsTarget)) {
        this.ensureNodeVisibleInCurrentScope(inWsTarget);
        await this.selectNode(inWsTarget);
        return;
      }
    }

    const localTarget = pickNextUrgentNode(
      this.tree.roots,
      this.selectedNodeKey,
      this.selectedTmuxSessionID,
    );
    if (localTarget) {
      this.ensureNodeVisibleInCurrentScope(localTarget);
      await this.selectNode(localTarget);
      return;
    }

    try {
      const remote = await getJumpNext();
      if (remote?.node_key || remote?.tmux_session_id) {
        await this.focusNodeByKey(remote.node_key || '', remote.tmux_session_id || '');
      } else {
        this.showToast('当前没有等待输入或未读的会话');
      }
    } catch {
      this.showToast('当前没有等待输入或未读的会话');
    }
  }

  async jumpToNextHighlighted(): Promise<boolean> {
    const scopedTarget = pickNextHighlightedNode(
      this.filteredRoots,
      this.selectedNodeKey,
      this.selectedTmuxSessionID,
    );
    const target =
      scopedTarget ??
      pickNextHighlightedNode(this.tree.roots, this.selectedNodeKey, this.selectedTmuxSessionID);
    if (!target) {
      this.showToast('当前没有手动高亮的会话');
      return false;
    }
    await this.switchToNode(target);
    return true;
  }

  private closeSSEStream(): void {
    this.sseConnectionSeq += 1;
    if (this.sseReconnectTimer) {
      clearTimeout(this.sseReconnectTimer);
      this.sseReconnectTimer = null;
    }
    if (this.sseWatchdogTimer) {
      clearTimeout(this.sseWatchdogTimer);
      this.sseWatchdogTimer = null;
    }
    if (this.unmatchedStateRefreshTimer) {
      clearTimeout(this.unmatchedStateRefreshTimer);
      this.unmatchedStateRefreshTimer = null;
    }
    if (this.treeResyncTimer) {
      clearTimeout(this.treeResyncTimer);
      this.treeResyncTimer = null;
    }
    this.treeStale = false;
    this.workspacesStale = false;
    if (this.eventSource) {
      this.eventSource.close();
      this.eventSource = null;
    }
    this.sseConnected = false;
  }

  private scheduleUnmatchedStateRefresh(): void {
    if (this.unmatchedStateRefreshTimer || !this.authAuthenticated) {
      return;
    }
    this.unmatchedStateRefreshTimer = setTimeout(() => {
      this.unmatchedStateRefreshTimer = null;
      if (!this.authAuthenticated) return;
      void this.refreshTree(false);
    }, UNMATCHED_STATE_REFRESH_DEBOUNCE_MS);
  }

  /** R3-H-03: any frame (or the open itself) proves the stream is alive. */
  private noteSseFrame(): void {
    this.sseLastFrameAt = Date.now();
    this.sseConnected = true;
    this.sseLost = false;
  }

  /**
   * R3-H-03: EventSource only reports errors it notices; a half-open connection stays "open"
   * forever while the tree silently freezes. The watchdog replaces a stream that delivered
   * nothing (not even a heartbeat) for SSE_STALL_TIMEOUT_MS.
   */
  private armSseWatchdog(connSeq: number, delay = SSE_STALL_TIMEOUT_MS): void {
    if (this.sseWatchdogTimer) clearTimeout(this.sseWatchdogTimer);
    this.sseWatchdogTimer = setTimeout(() => {
      this.sseWatchdogTimer = null;
      if (this.sseConnectionSeq !== connSeq || !this.eventSource) return;
      const silentFor = Date.now() - this.sseLastFrameAt;
      if (silentFor < SSE_STALL_TIMEOUT_MS) {
        this.armSseWatchdog(connSeq, SSE_STALL_TIMEOUT_MS - silentFor);
        return;
      }
      this.dropSseStream(connSeq);
    }, delay);
  }

  /** Closes the current stream after an error or a stall and starts the reconnect path. */
  private dropSseStream(connSeq: number): void {
    if (this.sseConnectionSeq !== connSeq) return;
    if (this.sseWatchdogTimer) {
      clearTimeout(this.sseWatchdogTimer);
      this.sseWatchdogTimer = null;
    }
    this.sseConnected = false;
    if (this.eventSource) {
      this.eventSource.close();
      this.eventSource = null;
    }
    if (!this.authAuthenticated) {
      return;
    }
    this.sseLost = true;
    void this.handleSSEErrorProbe(connSeq);
  }

  private async handleSSEErrorProbe(connSeq: number): Promise<void> {
    // R3-L-18: without any network, probing and reconnecting can only fail: wait for the
    // `online` event (probeRealtimeChannel) instead of retrying blind.
    if (isBrowserOffline()) {
      return;
    }

    let authValid: boolean | null = null;
    try {
      authValid = await checkSession();
    } catch {
      // Transient network / 5xx / server restart error — not a 401.
      authValid = null;
    }

    if (this.sseConnectionSeq !== connSeq) {
      return;
    }

    if (authValid === false) {
      this.setAuthState({ checking: false, authenticated: false });
      this.disconnectSSE();
      triggerUnauthorized();
      return;
    }

    if (!this.authAuthenticated) {
      return;
    }

    // R3-L-18: exponential backoff with jitter (1 s ... 30 s) instead of a fixed 3 s.
    const delay = reconnectDelayMs(this.sseReconnectAttempt, { maxMs: SSE_RECONNECT_MAX_MS });
    this.sseReconnectAttempt += 1;
    if (this.sseReconnectTimer) clearTimeout(this.sseReconnectTimer);
    this.sseReconnectTimer = setTimeout(() => {
      this.sseReconnectTimer = null;
      if (this.sseConnectionSeq !== connSeq || !this.authAuthenticated) return;
      this.connectSSE();
    }, delay);
  }

  /**
   * R3-H-03 / R3-L-18: called when the network comes back (`online`) or the page is shown
   * again. A stream waiting for its backoff timer (or for `online`) reconnects now, and one
   * that has been silent longer than a heartbeat interval (possibly half-open after sleep or
   * roaming) is replaced; a healthy stream is left alone.
   */
  probeRealtimeChannel(): void {
    if (!this.focusLifecycleActive || !this.authAuthenticated) return;
    if (typeof EventSource === 'undefined') return;
    if (this.eventSource && Date.now() - this.sseLastFrameAt < SSE_PROBE_STALE_MS) return;
    this.sseReconnectAttempt = 0;
    this.connectSSE();
  }

  /** R3-M-05: re-reads the update status after a reconnect (update_status events may be missed). */
  private async refreshUpdateStatus(): Promise<void> {
    try {
      const status = await fetchUpdateStatus();
      if (status?.current_version) {
        this.handleUpdateStatusEvent(status);
      }
    } catch {
      // keep the last known status
    }
  }

  connectSSE(): void {
    this.closeSSEStream();
    if (!this.authAuthenticated) return;
    if (typeof EventSource === 'undefined') return;

    const connSeq = this.sseConnectionSeq;
    // R2-M-02: the stream is authenticated by the HttpOnly session cookie, never a URL token.
    // onerror closes the stream and reconnects manually after probing the session.
    const es = new EventSource(buildEventsUrl());
    this.eventSource = es;
    // The stall clock starts now: a stream that never opens is replaced like a silent one.
    this.sseLastFrameAt = Date.now();
    this.armSseWatchdog(connSeq);
    const isCurrent = () => this.eventSource === es && this.sseConnectionSeq === connSeq;

    es.onopen = () => {
      if (!isCurrent()) return;
      this.noteSseFrame();
    };

    es.addEventListener('snapshot', (ev: MessageEvent) => {
      if (!isCurrent()) return;
      this.noteSseFrame();
      // R3-L-18: a snapshot proves the server is back: the next failure starts at 1 s again.
      this.sseReconnectAttempt = 0;
      // R3-M-05: every stream after the first one of this session resyncs what it missed.
      const resync = this.sseHadSnapshot;
      this.sseHadSnapshot = true;
      let hasTree = false;
      try {
        const payload = JSON.parse(ev.data) as SseSnapshotEvent;
        if (payload.tree) {
          hasTree = true;
          const needsExited = this.showExitedChildren && !payload.tree.include_exited_children;
          if (needsExited && this.treeLoaded && this.tree.include_exited_children) {
            // Reconnect while exited children are already displayed: merge live states
            // without flickering exited ghost children away, then refetch with them.
            const merged = applySnapshotStatesToTree(
              this.tree,
              payload.states,
              payload.unread_count,
            );
            if (merged !== this.tree) this.tree = merged;
            this.scheduleTreeResync(true);
          } else if (
            this.treeChangeConnSeq === connSeq ||
            this.snapshotMissesSelection(payload.tree, connSeq)
          ) {
            // R4-webstore-08 / R4F-15: it may be older than what is shown: keep that, ask again.
            this.scheduleTreeResync(true);
          } else {
            // Built after this stream subscribed: newer than any tree_updated of an older stream.
            this.treeStale = false;
            // R3-L-01: a /api/tree response still in flight may predate this snapshot.
            this.treeRefreshSeq += 1;
            this.endTreeRequests();
            this.applyTreeSnapshot(payload.tree);
            if (needsExited) {
              void this.refreshTree(false);
            }
          }
        } else {
          // R3-M-05: the server could not build the tree in time and sent states only:
          // apply them now, and fetch the topology through the regular coalesced refresh.
          const merged = applySnapshotStatesToTree(this.tree, payload.states, payload.unread_count);
          if (merged !== this.tree) this.tree = merged;
        }
      } catch {
        // ignore malformed event
      }
      if (!hasTree || resync) {
        // R3-M-05: refetch what the stream could not carry (workspaces always; the tree when
        // the snapshot had none).
        this.scheduleTreeResync(!hasTree);
      }
      if (resync) {
        void this.refreshUpdateStatus();
        // Notes and folders changed while the stream was down are not replayed.
        this.scheduleNotesReload();
        this.scheduleFoldersReload();
      }
    });

    es.addEventListener('state_changed', (ev: MessageEvent) => {
      if (!isCurrent()) return;
      this.noteSseFrame();
      try {
        const payload = JSON.parse(ev.data) as SseStateChangedEvent;
        if (this.pendingTreeRequests.size > 0) {
          // R3-L-01: replayed onto the /api/tree response(s) still in flight.
          this.treePatchesDuringRefresh.push((t) => applyStateChangedToTree(t, payload).tree);
        }
        const { tree, matched } = applyStateChangedToTree(this.tree, payload);
        if (matched) {
          this.tree = tree;
          if (
            this.isSuppressedManualUnreadSelected(this.selectedNode) &&
            !isNodePending(this.selectedNode)
          ) {
            this.clearManualUnreadSelectionGuard();
            if (this.focusLifecycleActive && this.isWindowForegroundFocused()) {
              this.startFocusHeartbeat();
            }
          }
        } else if (payload.tmux_session_id?.trim()) {
          this.scheduleUnmatchedStateRefresh();
        }
        this.maybeNotifyWeb(payload);
      } catch {
        // ignore malformed event
      }
    });

    es.addEventListener('tree_updated', (ev: MessageEvent) => {
      if (!isCurrent()) return;
      this.noteSseFrame();
      let workspacesOnly = false;
      try {
        const parsed = JSON.parse(ev.data) as { reason?: string };
        workspacesOnly = parsed?.reason === 'workspaces_updated';
      } catch {
        // ignore
      }
      // R3-M-28: debounced and single-flight instead of one tree build per event.
      this.scheduleTreeResync(!workspacesOnly);
    });

    es.addEventListener('titles_changed', (ev: MessageEvent) => {
      if (!isCurrent()) return;
      this.noteSseFrame();
      try {
        const { titles } = JSON.parse(ev.data) as SseTitlesChangedEvent;
        const patch = (t: TreeResponse) => this.retitleTree(t, titles);
        const next = patch(this.tree);
        if (this.pendingTreeRequests.size > 0) this.treePatchesDuringRefresh.push(patch);
        if (next !== this.tree) {
          this.tree = next;
          this.syncHistoryMetadata(next);
        }
      } catch {
        // ignore malformed event
      }
    });

    es.addEventListener('notes_updated', (ev: MessageEvent) => {
      if (!isCurrent()) return;
      this.noteSseFrame();
      try {
        this.handleNotesUpdated(JSON.parse(ev.data) as SseNotesUpdatedEvent);
      } catch {
        this.scheduleNotesReload();
      }
    });

    es.addEventListener('folders_updated', (ev: MessageEvent) => {
      if (!isCurrent()) return;
      this.noteSseFrame();
      try {
        this.handleFoldersUpdated(JSON.parse(ev.data) as SseFoldersUpdatedEvent);
      } catch {
        this.scheduleFoldersReload();
      }
    });

    es.addEventListener('heartbeat', () => {
      if (!isCurrent()) return;
      this.noteSseFrame();
    });

    es.addEventListener('update_status', (ev: MessageEvent) => {
      if (!isCurrent()) return;
      this.noteSseFrame();
      try {
        const payload = JSON.parse(ev.data) as UpdateStatus;
        if (payload && payload.current_version) {
          this.handleUpdateStatusEvent(payload);
        }
      } catch {
        // ignore malformed update status frame
      }
    });

    es.onerror = () => {
      es.close();
      if (!isCurrent()) {
        return;
      }
      this.dropSseStream(connSeq);
    };
  }

  /**
   * R4-webstore-08: the server may take seconds to build a stream's snapshot. When /api/tree was
   * requested since that stream opened (creating a session does) and the snapshot lacks the
   * selected session, the snapshot may simply be the older of the two.
   */
  private snapshotMissesSelection(snapshot: TreeResponse, connSeq: number): boolean {
    if (this.treeRequestConnSeq !== connSeq || !this.selectedTmuxSessionID) return false;
    return !resolveSelectedNode(
      snapshot,
      this.selectedTmuxSessionID,
      this.selectedNodeKey,
      this.selectedTmuxCreatedAt,
      this.activeWorkspaceId,
    );
  }

  disconnectSSE(): void {
    this.focusLifecycleActive = false;
    this.stopWatchingDrafts?.();
    this.stopWatchingDrafts = null;
    if (this.draftCheckTimer) clearTimeout(this.draftCheckTimer);
    this.draftCheckTimer = null;
    this.clearInitialTreeFallback();
    this.sseLost = false;
    this.sseHadSnapshot = false;
    this.sseReconnectAttempt = 0;
    this.clearManualUnreadSelectionGuard();
    this.stopFocusHeartbeat();
    this.stopUpdateProgressPolling();
    this.applyingUpdate = false;
    this.clearRestartWaitState();
    this.closeSSEStream();
  }

  private maybeNotifyWeb(evt: SseStateChangedEvent): void {
    if (typeof window === 'undefined' || typeof document === 'undefined') return;
    if ((window as unknown as Record<string, unknown>).__TAURI_INTERNALS__) return;
    if (!evt.should_notify || !evt.tmux_session_id) return;
    const foreground = this.isWindowForegroundFocused();
    if (foreground && this.isEventForSelectedNode(evt)) return;

    if (evt.state === 'waiting_input' && !this.preferences.notify_on_waiting) return;
    if (evt.state === 'done' && !this.preferences.notify_on_done) return;
    if (evt.state !== 'waiting_input' && evt.state !== 'done') return;

    const label = evt.state === 'waiting_input' ? '等待输入/审批' : '本轮已完成';
    if (foreground) {
      // R3-L-10: the user is looking at the page: an in-app toast, not a system notification.
      this.showToast(`「${evt.title || evt.tmux_session_id}」${label}`, 4000);
      return;
    }

    if (typeof Notification === 'undefined' || Notification.permission !== 'granted') return;
    const title = `AgentMux · ${evt.title || evt.tmux_session_id || '会话'} (${label})`;
    const body = evt.detail || `${evt.project ? `[${evt.project}] ` : ''}${evt.profile_id || ''}`;
    const notification = new Notification(title, {
      body: body.trim() || undefined,
      tag: evt.node_key || evt.tmux_session_id,
    });
    notification.onclick = () => {
      window.focus();
      void this.focusNodeByKey(evt.node_key || '', evt.tmux_session_id || '');
      notification.close();
    };
  }

  /** R3-L-10: asks for browser notifications from the in-app banner (a click is required). */
  async requestBrowserNotifications(): Promise<NotificationPermission | 'unsupported'> {
    if (typeof Notification === 'undefined' || isDesktopWebview()) {
      this.browserNotificationPermission = 'unsupported';
      return 'unsupported';
    }
    try {
      this.browserNotificationPermission = await Notification.requestPermission();
    } catch {
      this.browserNotificationPermission = Notification.permission;
    }
    if (this.browserNotificationPermission === 'granted') {
      this.showToast('已允许浏览器通知：页面在后台时会弹出等待输入 / 完成提醒', 3000);
    } else if (this.browserNotificationPermission === 'denied') {
      this.showToast('浏览器已拒绝通知，可在地址栏左侧的站点设置中重新允许', 5000);
    }
    return this.browserNotificationPermission;
  }

  /** Re-reads the permission (it can change in the browser's site settings). */
  syncBrowserNotificationPermission(): void {
    this.browserNotificationPermission = readBrowserNotificationPermission();
  }

  dismissNotificationPrompt(): void {
    this.notificationPromptDismissed = true;
    writeLocalFlag(NOTIFICATION_PROMPT_DISMISSED_KEY);
  }

  /** R3-M-06: lists the actions that now use the new defaults, unless already announced. */
  private announceShortcutDefaults(): void {
    if (readLocalFlag(SHORTCUT_DEFAULTS_NOTICE_KEY)) return;
    this.shortcutDefaultsNotice = MIGRATED_SHORTCUT_ACTIONS.filter(
      (id) => this.preferences.shortcuts[id] === DEFAULT_SHORTCUTS[id],
    );
  }

  dismissShortcutDefaultsNotice(): void {
    this.shortcutDefaultsNotice = [];
    writeLocalFlag(SHORTCUT_DEFAULTS_NOTICE_KEY);
  }

  /** R3-M-10: a backdrop click did not close a dialog because something was typed in it. */
  hintUnsavedModalInput(): void {
    this.showToast('对话框里有未保存的输入：按 Esc 或点「取消」才会关闭', 2500);
  }

  openSettings(tab: 'general' | 'shortcuts' = 'general'): void {
    this.settingsInitialTab = tab;
    this.settingsModalOpen = true;
  }

  openQuickSwitch(): void {
    this.quickSwitchOpen = true;
  }

  closeQuickSwitch(): void {
    this.quickSwitchOpen = false;
  }

  /**
   * R3-M-13: an explicit pick from the quick switcher (or the sidebar filter): makes the
   * session visible in the sidebar (announcing any scope / filter change) and selects it.
   */
  async switchToNode(node: TreeNode): Promise<void> {
    this.ensureNodeVisibleInCurrentScope(node);
    await this.selectNode(node);
  }

  openShortcutsHelp(): void {
    this.shortcutsHelpOpen = true;
  }

  closeShortcutsHelp(): void {
    this.shortcutsHelpOpen = false;
  }

  async refreshProjects(): Promise<void> {
    try {
      const res = await fetchPreferences();
      if (res.projects) {
        this.configuredProjects = res.projects.map((p) =>
          typeof p === 'string' ? { name: p } : p,
        );
      }
      if (res.profiles?.length) {
        this.profiles = res.profiles;
      }
    } catch {
      // keep existing project list if refresh transiently fails
    }
  }

  openDeriveModal(parent: TreeNode | null, targetFolderId = ''): void {
    this.deriveParentNode = parent;
    this.deriveTargetFolderId = targetFolderId;
    this.deriveModalOpen = true;
    void this.refreshProjects();
  }

  closeDeriveModal(): void {
    this.deriveModalOpen = false;
    this.deriveParentNode = null;
    this.deriveTargetFolderId = '';
  }

  async submitDerive(
    values: DeriveFormValues,
    options?: { toastMessage?: (res: DeriveResponse) => string },
  ): Promise<DeriveResponse> {
    const targetFolderId = this.deriveTargetFolderId;
    const payload = buildDerivePayload(values);
    const res = await deriveSession(payload);
    if (targetFolderId && res.tmux_session_id) {
      try {
        const createdAt = parseTmuxCreatedAtFromNodeKey(res.node_key);
        await setFolderMembership({
          folder_id: targetFolderId,
          tmux_session_id: res.tmux_session_id,
          tmux_created_at: createdAt || undefined,
          client_id: this.clientId,
        });
        this.unfoldKeys([folderFoldKey(targetFolderId)]);
      } catch {
        // The terminal is already running; folder assignment can be retried by dragging.
      }
    }
    this.actionError = '';
    this.closeDeriveModal();
    this.clearManualUnreadSelectionGuard();
    this.setSelectedSession(res.tmux_session_id, res.node_key);
    this.hasAutoSelectedInitial = true;
    this.recordLiveHistoryEntry({
      tmuxSessionId: res.tmux_session_id,
      nodeKey: res.node_key,
      title: res.tmux_session_name || res.node_key,
      project: payload.project || '',
    });
    await Promise.all([
      this.refreshTree(true),
      payload.workspace_id ? this.loadWorkspaces() : Promise.resolve(),
      targetFolderId ? this.loadFolders() : Promise.resolve(),
    ]);
    if (this.selectedNode?.kind === 'live') {
      this.syncDesktopActiveSession(this.selectedNode);
      if (this.isWindowForegroundFocused()) {
        if (this.focusLifecycleActive) {
          this.startFocusHeartbeat();
        }
        void this.syncServerFocusForSelected();
      }
    }
    this.showToast(
      options?.toastMessage ? options.toastMessage(res) : `已创建会话 ${res.tmux_session_name}`,
    );
    return res;
  }

  async quickCreateTerminalInCurrentProject(): Promise<DeriveResponse | null> {
    if (this.creatingQuickTerminal) return null;

    const values = buildQuickProjectDeriveValues(
      this.selectedNode,
      this.activeWorkspace,
      this.projectFilter,
      this.configuredProjects,
      this.preferences,
      this.agyProfiles,
    );
    if (!values) {
      this.showToast('请先选择一个终端以确定所属项目', 2200);
      return null;
    }

    this.creatingQuickTerminal = true;
    try {
      const label = values.project || values.cwd || '当前目录';
      return await this.submitDerive(values, {
        toastMessage: (res) => `已在「${label}」新建终端 ${res.tmux_session_name}`,
      });
    } catch (err) {
      this.reportActionError('新建同项目终端失败', err);
      return null;
    } finally {
      this.creatingQuickTerminal = false;
    }
  }

  private reportActionError(prefix: string, err: unknown): string {
    const detail = err instanceof Error ? err.message : String(err || '');
    const msg = detail ? `${prefix}: ${detail}` : prefix;
    this.actionError = msg;
    this.showToast(msg);
    return msg;
  }

  openReviveModal(node: TreeNode): void {
    if (!node.av_session_id || !node.raw_cid) {
      this.showToast('缺少会话 CID，无法复活');
      return;
    }
    this.reviveTargetNode = node;
  }

  closeReviveModal(): void {
    // R2-L-25: closing mid-request would hide the outcome (errors only render inside the
    // modal), so the modal stays until the request settles (same as RelationDropModal).
    if (this.reviveSubmitting) return;
    this.reviveTargetNode = null;
  }

  private async executeRevive(node: TreeNode, payload: ReviveRequest): Promise<ReviveResponse> {
    const res = await reviveSession(payload);
    this.actionError = '';
    this.reviveTargetNode = null;
    this.clearManualUnreadSelectionGuard();
    this.setSelectedSession(res.tmux_session_id, res.node_key);
    this.hasAutoSelectedInitial = true;
    this.recordLiveHistoryEntry({
      tmuxSessionId: res.tmux_session_id,
      nodeKey: res.node_key,
      title: node.title || res.tmux_session_name || res.node_key,
      project: node.project || '',
    });
    await Promise.all([
      this.refreshTree(true),
      payload.workspace_id ? this.loadWorkspaces() : Promise.resolve(),
    ]);
    if (this.selectedNode?.kind === 'live') {
      this.syncDesktopActiveSession(this.selectedNode);
      if (this.isWindowForegroundFocused()) {
        if (this.focusLifecycleActive) {
          this.startFocusHeartbeat();
        }
        void this.syncServerFocusForSelected();
      }
    }
    this.showToast(
      payload.launch_mode === 'shell'
        ? `已打开终端 ${res.tmux_session_name}（恢复命令已预填）`
        : `已复活终端 ${res.tmux_session_name}`,
    );
    return res;
  }

  async submitRevive(values: ReviveFormValues): Promise<ReviveResponse> {
    if (!values.node.av_session_id || !values.node.raw_cid) {
      throw new Error('缺少会话 CID，无法复活');
    }
    const payload = buildRevivePayload(values);
    this.reviveSubmitting = true;
    try {
      return await this.executeRevive(values.node, payload);
    } catch (err) {
      // The modal renders the error itself; if it is no longer showing this node
      // (closed by another path), surface the failure globally instead of dropping it.
      if (this.reviveTargetNode?.node_key !== values.node.node_key) {
        this.reportActionError('复活终端失败', err);
      }
      throw err;
    } finally {
      this.reviveSubmitting = false;
    }
  }

  async reviveGhostNode(node: TreeNode): Promise<ReviveResponse | null> {
    if (!node.av_session_id || !node.raw_cid) {
      this.showToast('缺少会话 CID，无法复活');
      return null;
    }
    const initial = resolveInitialReviveSelection(node, this.preferences, this.agyProfiles);
    const payload = buildRevivePayload({
      node,
      agentType: initial.agentType,
      profileId: initial.profileId,
      launchMode: 'direct',
      command: initial.defaultCommand,
      workspaceId: this.activeWorkspace?.id,
    });
    try {
      return await this.executeRevive(node, payload);
    } catch (err) {
      this.reportActionError('复活终端失败', err);
      return null;
    }
  }

  openRecoveryModal(): void {
    this.recoveryModalOpen = true;
  }

  closeRecoveryModal(): void {
    if (this.recoveryBusy) return;
    this.recoveryModalOpen = false;
    // (Only a real change: the dialog closes itself from an effect that reads them.)
    if (this.recoveryWarnings.length > 0) this.recoveryWarnings = [];
  }

  /** Hides the banner until the set of recoverable sessions changes. */
  dismissRecoveryBanner(): void {
    this.recoveryBannerDismissedKey = recoverableSetKey(this.recoverableSessions);
  }

  /**
   * Restores sessions lost with the tmux server. Returns the server's per-session results, or
   * null when the request itself failed.
   */
  async restoreRecoverableSessions(
    req: RestoreArchiveRequest,
  ): Promise<RestoreArchiveResponse | null> {
    if (this.recoveryBusy) return null;
    const known = [...this.recoverableSessions];
    this.recoveryBusy = true;
    this.recoveryWarnings = [];
    try {
      const res = await restoreArchivedSessions(req);
      const summary = summarizeRestoreResult(res, known);
      this.actionError = summary.failedIds.length > 0 ? summary.message : '';
      this.recoveryWarnings = summary.warnings;
      this.showToast(summary.message, summary.failedIds.length > 0 ? 6000 : 3500);
      if (summary.focusNodeKey || summary.focusTmuxSessionId) {
        await this.focusNodeByKey(summary.focusNodeKey, summary.focusTmuxSessionId);
      } else {
        await this.refreshTree(true);
      }
      if (summary.warnings.length > 0 && !this.recoveryModalOpen) {
        // Restored from the banner: the dialog that lists them is one click away. Last, so that
        // a scope change announced on the way does not replace it.
        this.showToast(summary.message, 15000, {
          label: '查看',
          run: () => this.openRecoveryModal(),
        });
      }
      return res;
    } catch (err) {
      this.reportActionError('恢复会话失败', err);
      return null;
    } finally {
      this.recoveryBusy = false;
    }
  }

  /** Stops offering the given lost sessions (or all of them) for restore. */
  async dismissRecoverableSessions(ids: number[] | 'all'): Promise<boolean> {
    if (this.recoveryBusy) return false;
    this.recoveryBusy = true;
    try {
      const res = await dismissArchivedSessions(ids === 'all' ? { all: true } : { ids });
      this.actionError = '';
      this.showToast(`已忽略 ${res?.dismissed ?? 0} 个会话`);
      await this.refreshTree(false);
      return true;
    } catch (err) {
      this.reportActionError('忽略会话失败', err);
      return false;
    } finally {
      this.recoveryBusy = false;
    }
  }

  async collapseNode(node: TreeNode): Promise<boolean> {
    if (!node.tmux_session_id) return false;
    try {
      await collapseSession(node.tmux_session_id);
      this.actionError = '';
      const wasSelected =
        Boolean(this.selectedTmuxSessionID && this.selectedTmuxSessionID === node.tmux_session_id) ||
        Boolean(
          this.selectedNode?.tmux_session_id &&
            this.selectedNode.tmux_session_id === node.tmux_session_id,
        ) ||
        (!this.selectedTmuxSessionID &&
          Boolean(node.node_key && this.selectedNodeKey === node.node_key));
      if (wasSelected) {
        this.setSelectedSession('', '');
        this.clearManualUnreadSelectionGuard();
        this.stopFocusHeartbeat();
        this.syncDesktopActiveSession(null);
        void this.clearServerFocus();
      }
      await this.refreshTree(true);
      // R3-M-11: one click brings it back.
      this.showToast(`已收起 ${node.title || node.tmux_session_name}`, 6000, {
        label: '撤销',
        run: () => void this.restoreNode(node, { focus: wasSelected }),
      });
      return true;
    } catch (err) {
      this.reportActionError('收起终端失败', err);
      return false;
    }
  }

  async restoreNode(node: TreeNode, options: { focus?: boolean } = {}): Promise<boolean> {
    if (!node.tmux_session_id) return false;
    try {
      await restoreSession(node.tmux_session_id);
      this.actionError = '';
      await this.refreshTree(true);
      if (options.focus ?? true) await this.focusNodeByKey(node.tmux_session_id);
      this.showToast(`已恢复 ${node.title || node.tmux_session_name}`);
      return true;
    } catch (err) {
      this.reportActionError('恢复终端失败', err);
      return false;
    }
  }

  async killNode(node: TreeNode): Promise<boolean> {
    if (!node.tmux_session_id) return false;
    try {
      await killSession(node.tmux_session_id);
      this.actionError = '';
      const wasSelected =
        Boolean(this.selectedTmuxSessionID && this.selectedTmuxSessionID === node.tmux_session_id) ||
        Boolean(
          this.selectedNode?.tmux_session_id &&
            this.selectedNode.tmux_session_id === node.tmux_session_id,
        ) ||
        (!this.selectedTmuxSessionID &&
          Boolean(node.node_key && this.selectedNodeKey === node.node_key));
      if (wasSelected) {
        this.setSelectedSession('', '');
        this.clearManualUnreadSelectionGuard();
        this.stopFocusHeartbeat();
        this.syncDesktopActiveSession(null);
        void this.clearServerFocus();
      }
      await this.refreshTree(true);
      this.showToast(`已销毁终端 ${node.tmux_session_name || node.title}`);
      return true;
    } catch (err) {
      this.reportActionError('销毁终端失败', err);
      return false;
    }
  }

  async clearPendingNode(node: TreeNode): Promise<boolean> {
    if (node.kind !== 'live' || !node.tmux_session_id) return false;
    try {
      const res = await clearPendingSession(node.tmux_session_id, node.node_key);
      this.actionError = '';
      const validStates = new Set(['working', 'waiting_input', 'done', 'idle', 'shell', 'other', 'ghost']);
      const resolvedState =
        typeof res?.state === 'string' && validStates.has(res.state)
          ? (res.state as TreeNode['state'])
          : undefined;
      const nextTree = clearPendingOnNodeInTree(
        this.tree,
        node.node_key,
        node.tmux_session_id,
        resolvedState,
      );
      this.tree = {
        ...nextTree,
        unread_count:
          typeof res?.unread_count === 'number' ? res.unread_count : nextTree.unread_count,
      };
      if (this.isSuppressedManualUnreadSelected(node)) {
        this.clearManualUnreadSelectionGuard();
        if (this.isSelectedLiveNode(node) && this.isWindowForegroundFocused() && this.authAuthenticated) {
          if (this.focusLifecycleActive) {
            this.startFocusHeartbeat();
          }
          void this.syncServerFocusForSelected({ silent: true });
        }
      }
      const label = node.title || node.tmux_session_name || node.tmux_session_id;
      this.showToast(`已清除「${label}」的提醒`, 1800);
      return true;
    } catch (err) {
      this.reportActionError('清除提醒失败', err);
      return false;
    }
  }

  async markUnreadNode(node: TreeNode): Promise<boolean> {
    if (node.kind !== 'live' || !node.tmux_session_id) return false;
    try {
      const res = await markUnreadSession(node.tmux_session_id, node.node_key);
      this.actionError = '';
      const validStates = new Set(['working', 'waiting_input', 'done', 'idle', 'shell', 'other', 'ghost']);
      const resolvedState =
        typeof res?.state === 'string' && validStates.has(res.state)
          ? (res.state as TreeNode['state'])
          : undefined;
      const resolvedUnreadDone = typeof res?.unread_done === 'boolean' ? res.unread_done : true;
      const nextTree = markUnreadOnNodeInTree(
        this.tree,
        node.node_key,
        node.tmux_session_id,
        resolvedState,
        resolvedUnreadDone,
      );
      this.tree = {
        ...nextTree,
        unread_count:
          typeof res?.unread_count === 'number' ? res.unread_count : nextTree.unread_count,
      };
      if (this.isSelectedLiveNode(node)) {
        this.manualUnreadSelectedTmux = node.tmux_session_id;
        this.manualUnreadSelectedNodeKey = node.node_key;
        this.stopFocusHeartbeat();
      }
      const label = node.title || node.tmux_session_name || node.tmux_session_id;
      this.showToast(`已将「${label}」设为未读`, 1800);
      return true;
    } catch (err) {
      this.reportActionError('设为未读失败', err);
      return false;
    }
  }

  async setHighlightNode(node: TreeNode, highlighted: boolean): Promise<boolean> {
    if (node.kind !== 'live' || !node.tmux_session_id) return false;
    try {
      const res = await setSessionHighlight(node.tmux_session_id, highlighted, node.node_key);
      this.actionError = '';
      const resolvedHighlighted =
        typeof res?.highlighted === 'boolean' ? res.highlighted : highlighted;
      this.tree = setHighlightOnNodeInTree(
        this.tree,
        node.node_key,
        node.tmux_session_id,
        resolvedHighlighted,
      );
      const label = node.title || node.tmux_session_name || node.tmux_session_id;
      this.showToast(
        resolvedHighlighted ? `已高亮「${label}」（标识后台运行中）` : `已取消「${label}」的高亮`,
        1800,
      );
      return true;
    } catch (err) {
      this.reportActionError(highlighted ? '设置高亮失败' : '取消高亮失败', err);
      return false;
    }
  }

  async toggleHighlightNode(node: TreeNode): Promise<boolean> {
    return this.setHighlightNode(node, !node.highlighted);
  }

  /**
   * Renames a live tmux session and/or one agent session running in it. The
   * agent name goes to AgentsView as the session's display name (an empty name
   * clears it). The tmux rename runs first; if the agent rename then fails, the
   * tree is still refreshed and the error says the tmux part is done.
   */
  async renameNode(node: TreeNode, plan: RenamePlan): Promise<void> {
    const tmuxId = node.tmux_session_id;
    if (!tmuxId) return;
    if (plan.tmux) {
      await renameSession(tmuxId, plan.tmux.name, plan.tmux.full);
    }
    if (plan.agent) {
      try {
        await renameAgentSession(tmuxId, plan.agent.avSessionId, plan.agent.name);
      } catch (err) {
        if (plan.tmux) {
          await this.refreshTree(true);
          const reason = err instanceof Error ? err.message : String(err);
          throw new Error(`tmux 会话已重命名，但 agent 会话重命名失败：${reason}`);
        }
        throw err;
      }
    }
    this.renameTargetNode = null;
    if (!plan.tmux && !plan.agent) return;
    this.actionError = '';
    await this.refreshTree(true);
    this.showToast(renameToast(plan));
  }

  /**
   * Manually reassign the project of a live tmux session. An empty project
   * clears the override so the project is inferred from the working directory.
   */
  async changeNodeProject(node: TreeNode, project: string, renameAutoName = false): Promise<void> {
    if (!node.tmux_session_id) return;
    const res = await setSessionProject(node.tmux_session_id, project.trim(), renameAutoName);
    this.projectTargetNode = null;
    this.actionError = '';
    await this.refreshTree(true);
    const label = res.project ? `「${res.project}」` : '按目录自动推断';
    const suffix = res.renamed ? `，会话名改为 ${res.tmux_session_name}` : '';
    this.showToast(`所属项目已改为${label}${suffix}`);
  }

  async reparentNode(child: TreeNode, previousSessionId: string): Promise<void> {
    const childKey = child.av_session_id || child.node_key;
    await setContinuation(childKey, previousSessionId);
    this.reparentTargetNode = null;
    this.actionError = '';
    await this.refreshTree(true);
    this.showToast('已更新父子关系');
  }

  // --- Markdown notes -------------------------------------------------------------------

  /** Loads the note list (metadata). Unchanged content keeps the current array. */
  async loadNotes(): Promise<void> {
    const load = this.noteLoads.start();
    try {
      const res = await listNotes();
      // R4F-20: a list older than a note saved, created or deleted here would take that back.
      const verdict = this.noteLoads.judge(load);
      if (verdict === 'retry') return await this.loadNotes();
      if (verdict === 'drop') return;
      const next = res?.notes ?? [];
      const isOpen = (n: NoteMeta) => n.id === this.selectedNoteId;
      const knownRevision = this.notes.find(isOpen)?.revision ?? 0;
      if (!sameNoteList(this.notes, next)) this.notes = next;
      if (Array.isArray(res?.notes)) expireNoteDrafts(new Set(next.map((n) => n.id)));
      this.scheduleDraftCheck();
      if (!this.selectedNoteId) return;
      const open = next.find(isOpen);
      if (!open) {
        this.selectedNoteId = '';
      } else if (open.revision > knownRevision) {
        // R4-webstore-06: its notes_updated event may have been missed (stream down).
        this.announceRemoteNoteChange(open.id, open.revision);
      }
    } catch {
      // keep the current notes when the endpoint transiently fails
    }
  }

  private scheduleDraftCheck(delayMs = 200): void {
    if (!this.stopWatchingDrafts) return;
    if (this.draftCheckTimer) clearTimeout(this.draftCheckTimer);
    this.draftCheckTimer = setTimeout(() => {
      this.draftCheckTimer = null;
      this.checkNoteDrafts();
    }, delayMs);
  }

  /** R4F-18: finds the notes to mark in the sidebar. */
  private checkNoteDrafts(): void {
    const now = Date.now();
    const marked = new Set<string>();
    let nextCheck = Infinity;
    for (const draft of readAllNoteDrafts()) {
      const note = this.notes.find((n) => n.id === draft.noteId);
      if (!note || marked.has(note.id)) continue;
      const age = now - draft.savedAt;
      if (age >= 0 && age < NOTE_DRAFT_SETTLE_MS) {
        nextCheck = Math.min(nextCheck, NOTE_DRAFT_SETTLE_MS - age);
      } else if (this.differsFromNote(draft, note)) {
        marked.add(note.id);
      }
    }
    const shown = this.noteIdsWithDraft;
    if (marked.size !== shown.size || [...marked].some((id) => !shown.has(id))) {
      this.noteIdsWithDraft = marked;
    }
    if (nextCheck < Infinity) this.scheduleDraftCheck(nextCheck);
  }

  /**
   * Whether the draft holds edits the server does not have. One that looks like the stored note
   * may be a leftover (the save arrived after its page was gone), which only the note's text
   * can tell: it is fetched once, and a leftover is removed as opening the note would.
   */
  private differsFromNote(draft: StoredNoteDraft, note: NoteMeta): boolean {
    const sameTitle = normalizeNoteTitle(draft.title) === normalizeNoteTitle(note.title);
    if (!sameTitle || new Blob([draft.content]).size !== note.size) return true;
    const key = `${draft.key}@${draft.savedAt}@${note.revision}`;
    const known = this.draftComparisons.get(key);
    if (known) return known === 'differs';
    this.draftComparisons.set(key, 'running');
    void getNote(note.id)
      .then((current) => sameNoteText(draft, current))
      .catch(() => false) // cannot tell: rather point to the note than say nothing
      .then((leftover) => {
        if (leftover) dropNoteDraft(draft);
        else this.draftComparisons.set(key, 'differs');
        this.scheduleDraftCheck(0);
      });
    return false;
  }

  private scheduleNotesReload(delayMs = 250): void {
    if (this.notesReloadTimer) return;
    this.notesReloadTimer = setTimeout(() => {
      this.notesReloadTimer = null;
      void this.loadNotes();
    }, delayMs);
  }

  /** Tells the open editor that its note is now at `revision` (it ignores what it already has). */
  private announceRemoteNoteChange(id: string, revision: number): void {
    this.remoteNoteSeq += 1;
    this.remoteNoteChange = { id, revision, seq: this.remoteNoteSeq };
  }

  private handleNotesUpdated(evt: SseNotesUpdatedEvent): void {
    const own = Boolean(evt.client_id) && evt.client_id === this.clientId;
    if (
      !own &&
      evt.note_id &&
      evt.note_id === this.selectedNoteId &&
      (evt.reason === 'updated' || evt.reason === 'reanchored') &&
      typeof evt.revision === 'number'
    ) {
      this.announceRemoteNoteChange(evt.note_id, evt.revision);
    }
    // The sender already applied its own change; everyone else reloads the list.
    if (!own || evt.reason === 'deleted' || evt.reason === 'created') this.scheduleNotesReload();
  }

  /** Key of the tree node the note hangs under ('' = orphan). */
  noteParentKey(noteId: string): string {
    for (const [key, list] of this.noteAnchors.byParentKey) {
      if (list.some((n) => n.id === noteId)) return key;
    }
    return '';
  }

  /** Notes shown under a tree node. */
  notesFor(nodeKey: string): NoteMeta[] {
    return this.noteAnchors.byParentKey.get(nodeKey) ?? EMPTY_NOTES;
  }

  /** Records a note the open editor just saved (title / revision / size) without a reload. */
  applyNoteSaved(note: Note | NoteMeta): void {
    const meta: NoteMeta = {
      id: note.id,
      title: note.title,
      anchor: note.anchor,
      revision: note.revision,
      size: note.size,
      created_at: note.created_at,
      updated_at: note.updated_at,
    };
    const idx = this.notes.findIndex((n) => n.id === meta.id);
    if (idx < 0) {
      this.changeNotes([...this.notes, meta]);
      return;
    }
    const cur = this.notes[idx];
    if (
      cur.revision === meta.revision &&
      cur.title === meta.title &&
      cur.size === meta.size &&
      sameAnchor(cur.anchor, meta.anchor)
    ) {
      return;
    }
    const next = [...this.notes];
    next[idx] = meta;
    this.changeNotes(next);
  }

  private changeNotes(next: NoteMeta[]): void {
    this.notes = next;
    this.noteLoads.changed();
  }

  /** Creates an empty note under `node`, opens it and starts editing. */
  async createNoteFor(node: TreeNode): Promise<boolean> {
    if (!canAnchorToNode(node)) {
      this.showToast('这个节点还没有可识别的会话，暂时无法添加笔记');
      return false;
    }
    try {
      const note = await createNote({ anchor: anchorFromNode(node), client_id: this.clientId });
      this.actionError = '';
      this.applyNoteSaved(note);
      if (this.treeFoldedKeys.has(node.node_key)) this.toggleTreeFold(node.node_key);
      await this.selectNote(note.id, { edit: true });
      return true;
    } catch (err) {
      this.actionError = `添加笔记失败：${errorText(err)}`;
      return false;
    }
  }

  /** Shows a note in the main area (the session selection is cleared, like a ghost's). */
  async selectNote(id: string, options?: { edit?: boolean }): Promise<void> {
    if (!id) return;
    this.clearManualUnreadSelectionGuard();
    this.setSelectedSession('', '', 0);
    this.selectedNoteId = id;
    if (options?.edit) this.noteEditRequest = id;
    this.hasAutoSelectedInitial = true;
    if (this.narrowLayout) this.sidebarDrawerOpen = false;
    this.syncDesktopActiveSession(null);
    const parentKey = this.noteParentKey(id);
    if (parentKey) {
      const parent = findNodeInTree(this.tree.roots, (n) => n.node_key === parentKey);
      if (parent) this.revealNodeInTree(parent);
      if (this.treeFoldedKeys.has(parentKey)) this.toggleTreeFold(parentKey);
    }
    this.stopFocusHeartbeat();
    await this.clearServerFocus();
  }

  /** Closes the note view (back to the empty main area). */
  closeNote(): void {
    this.selectedNoteId = '';
  }

  requestDeleteNote(note: NoteMeta): void {
    this.noteDeleteTarget = note;
  }

  async confirmDeleteNote(): Promise<boolean> {
    const target = this.noteDeleteTarget;
    if (!target) return false;
    try {
      await deleteNote(target.id, this.clientId);
    } catch (err) {
      if (!(err instanceof Error && 'status' in err && (err as { status: number }).status === 404)) {
        this.actionError = `删除笔记失败：${errorText(err)}`;
        return false;
      }
    }
    this.actionError = '';
    this.noteDeleteTarget = null;
    this.changeNotes(this.notes.filter((n) => n.id !== target.id));
    dropPageNoteDrafts(target.id, this.clientId);
    if (this.selectedNoteId === target.id) this.selectedNoteId = '';
    this.showToast('已删除笔记', 1800);
    return true;
  }

  /** Moves a note under another session (orphaned notes: "attach to the selected session"). */
  async reanchorNote(note: NoteMeta, node: TreeNode): Promise<boolean> {
    if (!canAnchorToNode(node)) return false;
    const anchor = anchorFromNode(node);
    const attempt = (rev: number) =>
      updateNote(note.id, { base_revision: rev, anchor, client_id: this.clientId });
    try {
      let saved: Note;
      try {
        saved = await attempt(note.revision);
      } catch (err) {
        // The anchor is independent of the content: retry on top of the newer revision.
        if (!(err instanceof NoteConflictError)) throw err;
        saved = await attempt(err.current.revision);
      }
      this.actionError = '';
      this.applyNoteSaved(saved);
      this.showToast(`已将笔记挂到「${node.title || node.tmux_session_name || '会话'}」`, 2200);
      return true;
    } catch (err) {
      this.actionError = `移动笔记失败：${errorText(err)}`;
      return false;
    }
  }

  /** Copies a note's Markdown source. */
  async copyNoteMarkdown(noteId: string): Promise<void> {
    try {
      const note = await getNote(noteId);
      this.actionError = '';
      const ok = await copyTextToClipboard(note.content);
      this.showToast(ok ? '已复制 Markdown' : '复制失败', 1600);
    } catch (err) {
      this.actionError = `读取笔记失败：${errorText(err)}`;
    }
  }

  /** Downloads a note as a `.md` file. */
  async exportNote(noteId: string): Promise<void> {
    try {
      const note = await getNote(noteId);
      this.actionError = '';
      downloadMarkdown(noteExportFileName(note.title), note.content);
    } catch (err) {
      this.actionError = `导出笔记失败：${errorText(err)}`;
    }
  }

  toggleTreeFold(nodeKey: string): void {
    const next = new Set(this.treeFoldedKeys);
    if (next.has(nodeKey)) {
      next.delete(nodeKey);
    } else {
      next.add(nodeKey);
    }
    this.treeFoldedKeys = next;
    writeStoredFoldedKeys(next);
  }

  private unfoldKeys(keys: string[]): void {
    const missing = keys.filter((k) => k && this.treeFoldedKeys.has(k));
    if (missing.length === 0) return;
    const next = new Set(this.treeFoldedKeys);
    for (const k of missing) next.delete(k);
    this.treeFoldedKeys = next;
    writeStoredFoldedKeys(next);
  }

  /** R3-M-07: unfolds every folded ancestor session and folder of `node` so its row is visible. */
  private revealNodeInTree(node: TreeNode): void {
    const tmux = node.kind === 'live' ? (node.tmux_session_id ?? '') : '';
    const isTarget = (n: TreeNode) =>
      tmux ? n.kind === 'live' && n.tmux_session_id === tmux : n.node_key === node.node_key;
    const hidden =
      this.folders.length > 0
        ? foldedAncestorKeysWithFolders(
            this.allSelectableRoots,
            this.folders,
            this.folderItems,
            this.treeFoldedKeys,
            isTarget,
          )
        : foldedAncestorKeys(this.allSelectableRoots, this.treeFoldedKeys, isTarget);
    this.unfoldKeys(hidden);
  }

  // --- Session tree & subtree folders ---------------------------------------------------

  async loadFolders(): Promise<void> {
    const load = this.folderLoads.start();
    try {
      const res = await listFolders();
      const verdict = this.folderLoads.judge(load);
      if (verdict === 'retry') return await this.loadFolders();
      if (verdict === 'drop') return;
      const nextFolders = res?.folders ?? [];
      const nextItems = res?.items ?? [];
      if (!sameFolderList(this.folders, nextFolders)) this.folders = nextFolders;
      if (!sameFolderItemList(this.folderItems, nextItems)) this.folderItems = nextItems;
    } catch {
      // keep existing folders on transient error
    }
  }

  private scheduleFoldersReload(delayMs = 200): void {
    if (this.foldersReloadTimer) return;
    this.foldersReloadTimer = setTimeout(() => {
      this.foldersReloadTimer = null;
      void this.loadFolders();
    }, delayMs);
  }

  private handleFoldersUpdated(evt: SseFoldersUpdatedEvent): void {
    const own = Boolean(evt.client_id) && evt.client_id === this.clientId;
    if (!own) this.scheduleFoldersReload();
  }

  childLayoutFor(nodeKey: string): ScopeChildrenLayout {
    return this.folderIndex.layoutByScope.get(nodeKey) ?? EMPTY_SCOPE_LAYOUT;
  }

  folderChoicesForScope(scopeKey: string): FolderChoiceOption[] {
    return this.folderIndex.choicesByScope.get(scopeKey) ?? EMPTY_FOLDER_CHOICES;
  }

  folderIdForNode(nodeKey: string): string {
    return this.folderIndex.folderIdByNodeKey.get(nodeKey) ?? '';
  }

  openCreateFolderModal(opts: {
    scopeNode?: TreeNode | null;
    parentFolderId?: string;
    assignNode?: TreeNode | null;
  } = {}): void {
    this.folderModal = {
      mode: 'create',
      scopeNode: opts.scopeNode ?? null,
      parentFolderId: opts.parentFolderId ?? '',
      assignNode: opts.assignNode ?? null,
    };
  }

  openEditFolderModal(folder: SessionFolder): void {
    this.folderModal = { mode: 'edit', folder };
  }

  closeFolderModal(): void {
    this.folderModal = null;
  }

  openDeriveModalInFolder(folder: SessionFolder): void {
    let scopeNode: TreeNode | null = null;
    if (!isRootFolderScope(folder.scope)) {
      const scopeKey = this.folderIndex.scopeKeyByFolderId.get(folder.id);
      if (scopeKey) {
        scopeNode = this.folderIndex.scopeNodeByKey.get(scopeKey) ?? null;
      }
    }
    this.openDeriveModal(scopeNode, folder.id);
  }

  async submitCreateFolder(input: { name: string; color: string }): Promise<SessionFolder> {
    const modal = this.folderModal;
    if (!modal || modal.mode !== 'create') {
      throw new Error('文件夹对话框未打开');
    }
    const scope = modal.scopeNode ? folderScopeFromNode(modal.scopeNode) : {};
    const createdWorkspaceId = !modal.scopeNode && this.activeWorkspace ? this.activeWorkspace.id : '';
    const created = await createFolder({
      name: input.name,
      color: input.color,
      scope,
      parent_folder_id: modal.parentFolderId || undefined,
      created_workspace_id: createdWorkspaceId || undefined,
      client_id: this.clientId,
    });
    this.folderLoads.changed();
    if (!modal.scopeNode && this.activeWorkspace) {
      const nextRecent = new Set(this.recentlyCreatedFolderIds);
      nextRecent.add(created.id);
      this.recentlyCreatedFolderIds = nextRecent;
    }
    const toUnfold: string[] = [];
    if (modal.scopeNode) toUnfold.push(modal.scopeNode.node_key);
    if (modal.parentFolderId) toUnfold.push(folderFoldKey(modal.parentFolderId));
    this.unfoldKeys(toUnfold);

    if (modal.assignNode && canAssignToFolder(modal.assignNode)) {
      await setFolderMembership({
        folder_id: created.id,
        ...folderSessionRefFromNode(modal.assignNode),
        client_id: this.clientId,
      });
    }
    this.actionError = '';
    this.folderModal = null;
    await this.loadFolders();
    this.showToast(
      modal.assignNode ? `已创建文件夹「${created.name}」并移入` : `已创建文件夹「${created.name}」`,
      1800,
    );
    return created;
  }

  async submitUpdateFolder(
    id: string,
    patch: { name?: string; color?: string; parent_folder_id?: string },
  ): Promise<SessionFolder> {
    const updated = await updateFolder(id, { ...patch, client_id: this.clientId });
    this.folderLoads.changed();
    this.actionError = '';
    if (this.folderModal?.mode === 'edit' && this.folderModal.folder?.id === id) {
      this.folderModal = null;
    }
    await this.loadFolders();
    this.showToast(`已更新文件夹「${updated.name}」`, 1600);
    return updated;
  }

  requestDeleteFolder(folder: SessionFolder): void {
    this.folderDeleteTarget = folder;
  }

  cancelDeleteFolder(): void {
    this.folderDeleteTarget = null;
  }

  async confirmDeleteFolder(): Promise<boolean> {
    const target = this.folderDeleteTarget;
    if (!target) return false;
    try {
      await deleteFolder(target.id, this.clientId);
      this.folderLoads.changed();
    } catch (err) {
      if (!(err instanceof Error && 'status' in err && (err as { status: number }).status === 404)) {
        this.reportActionError('删除文件夹失败', err);
        return false;
      }
    }
    this.actionError = '';
    this.folderDeleteTarget = null;
    await this.loadFolders();
    this.showToast(`已删除文件夹「${target.name}」`, 1800);
    return true;
  }

  async moveFolderOrder(
    folderId: string,
    targetId: string,
    placement: SiblingPlacement,
  ): Promise<boolean> {
    try {
      await reorderFolder({
        folder_id: folderId,
        target_id: targetId,
        placement,
        client_id: this.clientId,
      });
      this.folderLoads.changed();
      this.actionError = '';
      await this.loadFolders();
      this.showToast('已调整文件夹顺序', 1500);
      return true;
    } catch (err) {
      await this.loadFolders();
      this.reportActionError('调整文件夹顺序失败', err);
      return false;
    }
  }

  async moveFolderToParent(folderId: string, newParentFolderId: string): Promise<boolean> {
    try {
      await updateFolder(folderId, {
        parent_folder_id: newParentFolderId,
        client_id: this.clientId,
      });
      this.folderLoads.changed();
      if (newParentFolderId) this.unfoldKeys([folderFoldKey(newParentFolderId)]);
      this.actionError = '';
      await this.loadFolders();
      this.showToast(newParentFolderId ? '已移入上级文件夹' : '已移出上级文件夹', 1600);
      return true;
    } catch (err) {
      await this.loadFolders();
      this.reportActionError('移动文件夹失败', err);
      return false;
    }
  }

  async assignSessionToFolder(
    node: TreeNode,
    folderId: string,
    options?: { silent?: boolean },
  ): Promise<boolean> {
    if (!canAssignToFolder(node)) return false;
    try {
      await setFolderMembership({
        folder_id: folderId,
        ...folderSessionRefFromNode(node),
        client_id: this.clientId,
      });
      this.folderLoads.changed();
      if (folderId) this.unfoldKeys([folderFoldKey(folderId)]);
      this.actionError = '';
      await this.loadFolders();
      if (!options?.silent) {
        if (folderId) {
          const folder = this.folderIndex.folderById.get(folderId);
          this.showToast(folder ? `已移入文件夹「${folder.name}」` : '已移入文件夹', 1600);
        } else {
          this.showToast('已移出文件夹', 1600);
        }
      }
      return true;
    } catch (err) {
      await this.loadFolders();
      this.reportActionError(folderId ? '移入文件夹失败' : '移出文件夹失败', err);
      return false;
    }
  }

  /**
   * Moves `source` before or after its sibling `target`. When the two siblings sit in different
   * folders (or one is ungrouped), `source` also joins `target`'s folder first.
   */
  async moveSiblingWithFolder(
    source: TreeNode,
    target: TreeNode,
    placement: SiblingPlacement,
  ): Promise<boolean> {
    const sourceFolderId = this.folderIdForNode(source.node_key);
    const targetFolderId = this.folderIdForNode(target.node_key);
    if (sourceFolderId !== targetFolderId && canAssignToFolder(source)) {
      const ok = await this.assignSessionToFolder(source, targetFolderId, { silent: true });
      if (!ok) return false;
    }
    return this.moveSibling(source.node_key, target.node_key, placement);
  }

  beginNodeDrag(node: TreeNode): void {
    this.dropCheckCache.clear();
    this.setDropTarget('', '');
    this.setFolderDropTarget('', '');
    this.rootUngroupDropActive = false;
    this.dragSourceFolder = null;
    this.dragSourceNode = node;
  }

  endNodeDrag(): void {
    this.dropCheckCache.clear();
    this.setDropTarget('', '');
    this.setFolderDropTarget('', '');
    this.rootUngroupDropActive = false;
    this.dragSourceNode = null;
  }

  beginFolderDrag(folder: SessionFolder): void {
    this.dropCheckCache.clear();
    this.setDropTarget('', '');
    this.setFolderDropTarget('', '');
    this.rootUngroupDropActive = false;
    this.dragSourceNode = null;
    this.dragSourceFolder = folder;
  }

  endFolderDrag(): void {
    this.setDropTarget('', '');
    this.setFolderDropTarget('', '');
    this.rootUngroupDropActive = false;
    this.dragSourceFolder = null;
  }

  setFolderDropTarget(folderId: string, zone: RowDropZone): void {
    this.folderDropTargetId = folderId;
    this.folderDropZone = zone;
  }

  evaluateDropOnFolder(targetFolder: SessionFolder): SessionDropOnFolderEvaluation {
    const source = this.dragSourceNode;
    if (!source) return { allowed: false, kind: 'noop', reason: '' };
    return evaluateSessionDropOnFolder(
      this.allSelectableRoots,
      this.folderIndex,
      source,
      targetFolder,
    );
  }

  canReorderFolderOn(targetFolder: SessionFolder): boolean {
    return Boolean(this.dragSourceFolder && canReorderFolders(this.dragSourceFolder, targetFolder));
  }

  canNestFolderOn(targetFolder: SessionFolder): boolean {
    return Boolean(
      this.dragSourceFolder && canNestFolder(this.folders, this.dragSourceFolder, targetFolder),
    );
  }

  /** True when dropping the dragged child session onto its own parent session ungroups it from a folder. */
  canUngroupNodeOntoParent(target: TreeNode): boolean {
    const source = this.dragSourceNode;
    if (!source || source.node_key === target.node_key) return false;
    return (
      (source.parent_node_key ?? '') === target.node_key &&
      Boolean(this.folderIdForNode(source.node_key))
    );
  }

  /** True when dropping a nested in-tree folder onto its own host session unnests it to top-level of that session. */
  canUnnestFolderOntoScopeNode(target: TreeNode): boolean {
    const source = this.dragSourceFolder;
    if (!source || !source.parent_folder_id) return false;
    return this.folderIndex.scopeKeyByFolderId.get(source.id) === target.node_key;
  }

  /** True when dropping onto the empty root tree area ungroups a root session or unnests a root folder. */
  canDropOnRootCanvas(): boolean {
    if (this.dragSourceNode) {
      return (
        !this.dragSourceNode.parent_node_key &&
        Boolean(this.folderIdForNode(this.dragSourceNode.node_key))
      );
    }
    if (this.dragSourceFolder) {
      return (
        isRootFolderScope(this.dragSourceFolder.scope) &&
        Boolean(this.dragSourceFolder.parent_folder_id)
      );
    }
    return false;
  }

  dropOnRootCanvas(): void {
    const node = this.dragSourceNode;
    const folder = this.dragSourceFolder;
    this.endNodeDrag();
    this.endFolderDrag();
    if (node && !node.parent_node_key && this.folderIdForNode(node.node_key)) {
      void this.assignSessionToFolder(node, '');
      return;
    }
    if (folder && isRootFolderScope(folder.scope) && folder.parent_folder_id) {
      void this.moveFolderToParent(folder.id, '');
    }
  }

  handleDropOnFolder(targetFolder: SessionFolder, zone: RowDropZone): void {
    if (this.dragSourceFolder) {
      const sourceFolder = this.dragSourceFolder;
      this.endFolderDrag();
      if (zone === 'before' || zone === 'after') {
        if (canReorderFolders(sourceFolder, targetFolder)) {
          void this.moveFolderOrder(sourceFolder.id, targetFolder.id, zone);
        }
        return;
      }
      if (zone === 'on' && canNestFolder(this.folders, sourceFolder, targetFolder)) {
        void this.moveFolderToParent(sourceFolder.id, targetFolder.id);
      }
      return;
    }

    if (this.dragSourceNode) {
      const source = this.dragSourceNode;
      const evalRes = this.evaluateDropOnFolder(targetFolder);
      this.endNodeDrag();
      if (!evalRes.allowed) return;
      if (evalRes.kind === 'same_scope') {
        void this.assignSessionToFolder(source, targetFolder.id);
        return;
      }
      this.folderDropConfirm = {
        source,
        targetFolder,
        targetParentAvId: evalRes.targetParentAvId,
        targetParentNode: evalRes.targetParentNode,
        description: evalRes.description,
      };
    }
  }

  closeFolderDropConfirm(): void {
    this.folderDropConfirm = null;
  }

  /** Confirms a cross-scope drag onto a folder: updates continuation relation, then assigns folder. */
  async confirmFolderDrop(): Promise<void> {
    const pending = this.folderDropConfirm;
    if (!pending) return;
    const child = pending.source;
    const childKey = child.av_session_id || child.node_key;
    if (pending.targetParentAvId) {
      await setContinuation(childKey, pending.targetParentAvId);
    } else {
      await deleteContinuation(childKey);
    }
    await setFolderMembership({
      folder_id: pending.targetFolder.id,
      ...folderSessionRefFromNode(child),
      client_id: this.clientId,
    });
    this.folderLoads.changed();
    const toUnfold = [folderFoldKey(pending.targetFolder.id)];
    if (pending.targetParentNode) toUnfold.push(pending.targetParentNode.node_key);
    this.unfoldKeys(toUnfold);

    this.folderDropConfirm = null;
    this.actionError = '';
    await Promise.all([this.refreshTree(true), this.loadFolders()]);
    this.showToast(`已调整父子关系并移入「${pending.targetFolder.name}」`);
  }

  /** Whether the node being dragged can be dropped on `target` (cached per drag). */
  canDropOn(target: TreeNode): boolean {
    if (this.canUnnestFolderOntoScopeNode(target)) return true;
    const source = this.dragSourceNode;
    if (!source || source.node_key === target.node_key) return false;
    if (this.canUngroupNodeOntoParent(target)) return true;
    const cached = this.dropCheckCache.get(target.node_key);
    if (cached !== undefined) return cached;
    const ok = canDropRelation(this.tree.roots, source, target);
    this.dropCheckCache.set(target.node_key, ok);
    return ok;
  }

  /** Whether the node being dragged can be placed before / after `target`. */
  canReorderOn(target: TreeNode): boolean {
    return Boolean(this.dragSourceNode && areSiblings(this.dragSourceNode, target));
  }

  setDropTarget(nodeKey: string, zone: RowDropZone): void {
    this.dropTargetNodeKey = nodeKey;
    this.dropZone = zone;
  }

  /** Moves a session directly before / after a sibling; every window keeps the new order. */
  async moveSibling(nodeKey: string, targetKey: string, placement: SiblingPlacement): Promise<boolean> {
    return this.changeSiblingOrder(
      () => reorderSession(nodeKey, targetKey, placement),
      '已调整顺序',
      '调整顺序失败',
    );
  }

  async resetSiblingOrder(node: TreeNode): Promise<boolean> {
    return this.changeSiblingOrder(
      () => resetSessionOrder(node.node_key),
      '已恢复默认排序',
      '恢复默认排序失败',
    );
  }

  private async changeSiblingOrder(
    change: () => Promise<void>,
    doneText: string,
    failText: string,
  ): Promise<boolean> {
    try {
      await change();
      this.actionError = '';
      await this.refreshTree(false);
      this.showToast(doneText, 1600);
      return true;
    } catch (err) {
      // Usually a tree that changed meanwhile: show the current one.
      await this.refreshTree(false);
      this.reportActionError(failText, err);
      return false;
    }
  }

  openRelationDrop(target: TreeNode): void {
    if (this.canUnnestFolderOntoScopeNode(target) && this.dragSourceFolder) {
      const folder = this.dragSourceFolder;
      this.endFolderDrag();
      void this.moveFolderToParent(folder.id, '');
      return;
    }
    const source = this.dragSourceNode;
    if (source && this.canUngroupNodeOntoParent(target)) {
      this.endNodeDrag();
      void this.assignSessionToFolder(source, '');
      return;
    }
    const ok = this.canDropOn(target);
    this.endNodeDrag();
    if (!source || !ok) return;
    this.relationDrop = { source, target };
  }

  closeRelationDrop(): void {
    this.relationDrop = null;
  }

  /** Applies a choice from the drag & drop relation dialog; throws on API failure. */
  async applyRelationDrop(option: RelationDropOption): Promise<void> {
    if (!option.enabled) {
      throw new Error(option.reason || '该操作不可用');
    }
    const child = option.childNode;
    const childKey = child.av_session_id || child.node_key;
    if (option.parentAvId) {
      await setContinuation(childKey, option.parentAvId);
    } else {
      await deleteContinuation(childKey);
    }
    this.relationDrop = null;
    this.actionError = '';
    await this.refreshTree(true);
    this.showToast(option.parentAvId ? '已更新父子关系' : '已解除父子关系');
  }

  async unparentNode(node: TreeNode): Promise<boolean> {
    const key = node.av_session_id || node.node_key;
    // R3-M-11: the relation is written back to AgentsView at once; remember the parent so the
    // toast can undo it.
    const parentAvId = node.parent_node_key
      ? (findNodeInTree(this.tree.roots, (n) => n.node_key === node.parent_node_key)?.av_session_id ?? '')
      : '';
    try {
      await deleteContinuation(key);
      this.actionError = '';
      await this.refreshTree(true);
      if (parentAvId) {
        this.showToast('已解除父子关系', 8000, {
          label: '撤销',
          run: () => void this.restoreParentLink(key, parentAvId),
        });
      } else {
        this.showToast('已解除父子关系');
      }
      return true;
    } catch (err) {
      this.reportActionError('解除父子关系失败', err);
      return false;
    }
  }

  /**
   * "立即同步父子关系": pushes the node's unsynced (pending or failed) parent relation to
   * AgentsView now. Returns the relation's state afterwards ('' on a request error).
   */
  async syncContinuationNode(node: TreeNode): Promise<string> {
    if (!node.tmux_session_id) return '';
    try {
      const res = await syncSessionContinuation(node.tmux_session_id, node.tmux_created_at ?? 0);
      this.actionError = '';
      await this.refreshTree(true);
      switch (res.status) {
        case 'synced':
        case 'cleared':
          this.showToast('父子关系已同步到 AgentsView');
          break;
        case 'pending':
          this.showToast('AgentsView 尚未收录该会话，已重新排队，收录后会自动同步', 5000);
          break;
        default:
          this.reportActionError('同步父子关系失败', res.error || res.status);
      }
      return res.status;
    } catch (err) {
      this.reportActionError('同步父子关系失败', err);
      return '';
    }
  }

  /** Relations already reported as failed (see reportNewSyncFailures). */
  private seenSyncFailures = new Set<string>();

  /**
   * Toasts parent relations that newly failed to sync to AgentsView, with the reason
   * (e.g. the session's directory is not imported in AgentsView) and a button that
   * copies the directory to add.
   */
  private reportNewSyncFailures(tree: TreeResponse): void {
    const fresh = takeNewSyncFailures(collectSyncFailures(tree.roots ?? []), this.seenSyncFailures);
    const toast = syncFailureToast(fresh);
    if (!toast) return;
    const dir = toast.dir;
    this.showToast(
      toast.message,
      15000,
      dir ? { label: '复制目录', run: () => void this.copySyncFailureDir(dir) } : null,
    );
  }

  private async copySyncFailureDir(dir: string): Promise<void> {
    try {
      if (!navigator.clipboard?.writeText) throw new Error('clipboard unavailable');
      await navigator.clipboard.writeText(dir);
      this.showToast(`已复制目录：${dir}`);
    } catch {
      this.showToast(`复制失败，请手动复制：${dir}`, 10000);
    }
  }

  /** R3-M-11: undoes "解除父子关系". */
  private async restoreParentLink(childKey: string, parentAvId: string): Promise<void> {
    try {
      await setContinuation(childKey, parentAvId);
      this.actionError = '';
      await this.refreshTree(true);
      this.showToast('已恢复父子关系');
    } catch (err) {
      this.reportActionError('恢复父子关系失败', err);
    }
  }

  async savePreferences(partial: Partial<Preferences>): Promise<void> {
    if (this.fontSizeSaveTimer) {
      clearTimeout(this.fontSizeSaveTimer);
      this.fontSizeSaveTimer = null;
    }
    const updated = await updatePreferences(partial);
    this.preferences = {
      ...this.preferences,
      ...updated,
      shortcuts: mergeShortcuts(updated.shortcuts ?? this.preferences.shortcuts),
    };
    this.applyThemeToDocument();
  }

  /** Toggles the trailing project name for the active scope only (each workspace remembers its own). */
  toggleProjectTags(showFeedback = false): boolean {
    const next = !this.showProjectTags;
    this.setShowProjectTags(next);
    if (showFeedback) {
      const ws = this.activeWorkspace;
      const scope = ws ? `工作区「${ws.name}」` : '「全部」视图';
      this.showToast(
        next
          ? `${scope}已显示终端末尾项目名`
          : `${scope}已隐藏终端末尾项目名（扩大标题空间）`,
        1400,
      );
    }
    return next;
  }

  /**
   * Toggles keeping exited historical child sessions as ghost nodes for the active scope only
   * (each workspace remembers its own). When enabled, fetches the AgentsView-expanded tree if
   * the current snapshot does not include exited children yet.
   */
  toggleExitedChildren(showFeedback = false): boolean {
    const next = !this.showExitedChildren;
    this.setShowExitedChildren(next);
    if (showFeedback) {
      const ws = this.activeWorkspace;
      const scope = ws ? `工作区「${ws.name}」` : '「全部」视图';
      this.showToast(
        next
          ? `${scope}已开启保留已退出子节点（以历史骨架展示）`
          : `${scope}已隐藏已退出子节点`,
        1600,
      );
    }
    if (this.authAuthenticated && next && !this.tree.include_exited_children) {
      void this.refreshTree(false);
    }
    return next;
  }

  async toggleTheme(): Promise<void> {
    const next = this.preferences.theme === 'dark' ? 'light' : 'dark';
    this.preferences = { ...this.preferences, theme: next };
    this.applyThemeToDocument();
    try {
      await updatePreferences({ theme: next });
    } catch {
      // keep optimistic UI theme
    }
  }

  adjustFontSize(delta: number, showFeedback = false): number {
    const current = clampFontSize(this.preferences.font_size || DEFAULT_FONT_SIZE);
    const next = clampFontSize(current + delta);
    if (next === current) {
      if (showFeedback) {
        const limitLabel = delta > 0 ? '最大' : '最小';
        this.showToast(`终端字号已达${limitLabel} (${next}px)`, 1200);
      }
      return next;
    }

    this.preferences = { ...this.preferences, font_size: next };
    if (showFeedback) {
      this.showToast(`终端字号: ${next}px`, 1200);
    }

    if (this.fontSizeSaveTimer) {
      clearTimeout(this.fontSizeSaveTimer);
    }
    this.fontSizeSaveTimer = setTimeout(() => {
      this.fontSizeSaveTimer = null;
      const persistedSize = clampFontSize(this.preferences.font_size || DEFAULT_FONT_SIZE);
      void updatePreferences({ font_size: persistedSize }).catch(() => {
        // keep optimistic font size
      });
    }, FONT_SIZE_SAVE_DEBOUNCE_MS);

    return next;
  }

  openExternalUrl(rawUrl: string): void {
    const url = rawUrl.trim();
    if (!url) return;
    const invoke = getTauriInvoke();
    if (invoke) {
      void invoke('open_external_url', { url }).catch((err) => {
        const msg = err instanceof Error ? err.message : String(err || '');
        if (/not found|not allowed|unknown command|acl|permission/i.test(msg)) {
          if (typeof window !== 'undefined') {
            window.open(url, '_blank', 'noopener,noreferrer');
          }
          return;
        }
        this.reportActionError('打开外部链接失败', err);
      });
      return;
    }
    if (typeof window !== 'undefined') {
      window.open(url, '_blank', 'noopener,noreferrer');
    }
  }

  openInAgentsView(node: TreeNode | null): void {
    const url = buildAgentsViewSessionUrl(this.agentsviewPublicUrl, node?.av_session_id);
    if (!url) return;
    this.openExternalUrl(url);
  }
}

/** The toast after a rename from the session menu. */
function renameToast(plan: RenamePlan): string {
  const agentCleared = plan.agent !== undefined && !plan.agent.name;
  if (plan.tmux && plan.agent) {
    return agentCleared
      ? '已重命名 tmux 会话，并恢复 agent 会话自身标题'
      : '已重命名 tmux 会话和 agent 会话，并同步到 AgentsView';
  }
  if (plan.agent) {
    return agentCleared ? '已恢复 agent 会话自身标题' : '已重命名 agent 会话，并同步到 AgentsView';
  }
  return '已重命名 tmux 会话';
}

export const appStore = new AppStore();
