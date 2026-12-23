import type { TreeNode } from '../types';

/**
 * R3-M-07 / R3-M-08: what the sidebar remembers across reloads (every server self-update
 * reloads all open pages): which subtrees are folded and which session was selected.
 */

export const TREE_FOLDED_STORAGE_KEY = 'agentmux_tree_folded';
export const LAST_SELECTION_STORAGE_KEY = 'agentmux_last_selection';
/** Folded keys are kept for sessions that may come back later; the oldest beyond this go. */
export const MAX_STORED_FOLDED_KEYS = 300;

function storage(): Storage | null {
  try {
    return typeof localStorage !== 'undefined' ? localStorage : null;
  } catch {
    return null;
  }
}

/**
 * R4-webstore-03: what one window shows (its session, its workspace). Each window keeps its own
 * value in sessionStorage, which survives a reload; localStorage holds the last one of any
 * window, for windows that have none yet. `''` is a value too ("nothing", "all sessions").
 */
export function readWindowValue(key: string): string {
  try {
    const own = typeof sessionStorage !== 'undefined' ? sessionStorage.getItem(key) : null;
    if (typeof own === 'string') return own;
  } catch {
    // fall through to the shared value
  }
  try {
    return storage()?.getItem(key) ?? '';
  } catch {
    return '';
  }
}

export function writeWindowValue(key: string, value: string): void {
  try {
    if (typeof sessionStorage !== 'undefined') sessionStorage.setItem(key, value);
  } catch {
    // storage full or unavailable
  }
  try {
    if (value) storage()?.setItem(key, value);
    else storage()?.removeItem(key);
  } catch {
    // ignore
  }
}

export function readStoredFoldedKeys(): Set<string> {
  try {
    const raw = storage()?.getItem(TREE_FOLDED_STORAGE_KEY);
    if (!raw) return new Set();
    const parsed = JSON.parse(raw) as unknown;
    if (!Array.isArray(parsed)) return new Set();
    return new Set(parsed.filter((k): k is string => typeof k === 'string' && k !== ''));
  } catch {
    return new Set();
  }
}

export function writeStoredFoldedKeys(keys: ReadonlySet<string>): void {
  try {
    const list = Array.from(keys);
    const kept = list.length > MAX_STORED_FOLDED_KEYS ? list.slice(-MAX_STORED_FOLDED_KEYS) : list;
    if (kept.length === 0) storage()?.removeItem(TREE_FOLDED_STORAGE_KEY);
    else storage()?.setItem(TREE_FOLDED_STORAGE_KEY, JSON.stringify(kept));
  } catch {
    // storage full or unavailable: folding still works for this page
  }
}

/**
 * Keys of the folded ancestors of the node matching `isTarget`: the rows that hide it. Empty
 * when the node is not in `roots` or nothing above it is folded.
 */
export function foldedAncestorKeys(
  roots: readonly TreeNode[],
  folded: ReadonlySet<string>,
  isTarget: (node: TreeNode) => boolean,
): string[] {
  if (folded.size === 0) return [];
  const path: TreeNode[] = [];
  const walk = (list: readonly TreeNode[]): boolean => {
    for (const node of list) {
      if (isTarget(node)) return true;
      if (node.children?.length) {
        path.push(node);
        if (walk(node.children)) return true;
        path.pop();
      }
    }
    return false;
  };
  if (!walk(roots)) return [];
  return path.map((n) => n.node_key).filter((k) => folded.has(k));
}

/** The selection to restore after a reload (R3-M-04 identity: `$N` + creation time, node key). */
export interface StoredSelection {
  tmuxSessionId: string;
  tmuxCreatedAt: number;
  nodeKey: string;
}

export function readStoredSelection(): StoredSelection | null {
  try {
    const raw = readWindowValue(LAST_SELECTION_STORAGE_KEY);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as Partial<StoredSelection> | null;
    if (!parsed || typeof parsed !== 'object') return null;
    const tmuxSessionId = typeof parsed.tmuxSessionId === 'string' ? parsed.tmuxSessionId : '';
    const nodeKey = typeof parsed.nodeKey === 'string' ? parsed.nodeKey : '';
    if (!tmuxSessionId && !nodeKey) return null;
    const createdAt = Number(parsed.tmuxCreatedAt);
    return {
      tmuxSessionId,
      nodeKey,
      tmuxCreatedAt: Number.isFinite(createdAt) && createdAt > 0 ? createdAt : 0,
    };
  } catch {
    return null;
  }
}

export function writeStoredSelection(sel: StoredSelection | null): void {
  const empty = !sel || (!sel.tmuxSessionId && !sel.nodeKey);
  writeWindowValue(LAST_SELECTION_STORAGE_KEY, empty ? '' : JSON.stringify(sel));
}

function firstLive(roots: readonly TreeNode[], pred: (n: TreeNode) => boolean): TreeNode | null {
  for (const node of roots) {
    if (node.kind === 'live' && pred(node)) return node;
    if (node.children?.length) {
      const found = firstLive(node.children, pred);
      if (found) return found;
    }
  }
  return null;
}

/**
 * R3-M-08: the session a fresh page opens on when it has nothing selected yet: the one that
 * was selected before the reload (`restored`, resolved by the caller), else the first one
 * waiting for input, else the first live one; the active scope (workspace) is searched before
 * all sessions.
 */
export function pickInitialSelection(
  scopeRoots: readonly TreeNode[],
  allRoots: readonly TreeNode[],
  restored: TreeNode | null,
): TreeNode | null {
  if (restored && restored.kind === 'live') return restored;
  const waiting = (n: TreeNode) => n.state === 'waiting_input';
  const any = () => true;
  return (
    firstLive(scopeRoots, waiting) ??
    firstLive(scopeRoots, any) ??
    firstLive(allRoots, waiting) ??
    firstLive(allRoots, any)
  );
}

/**
 * R3-M-12: the desktop sidebar's width (dragged with the resize handle) and whether it is
 * folded away, remembered across reloads like the folds and the selection above. The narrow
 * layout's drawer has its own, unremembered open state (see AppStore.sidebarDrawerOpen).
 */
export const SIDEBAR_WIDTH_STORAGE_KEY = 'agentmux_sidebar_width';
export const SIDEBAR_COLLAPSED_STORAGE_KEY = 'agentmux_sidebar_collapsed';
export const SIDEBAR_DEFAULT_WIDTH = 320;
/** The resize handle's limits (createSidebarResizeController). */
export const SIDEBAR_MIN_WIDTH = 230;
export const SIDEBAR_MAX_WIDTH = 520;

export function clampSidebarWidth(width: number): number {
  if (!Number.isFinite(width)) return SIDEBAR_DEFAULT_WIDTH;
  return Math.round(Math.min(SIDEBAR_MAX_WIDTH, Math.max(SIDEBAR_MIN_WIDTH, width)));
}

export function readStoredSidebarWidth(): number {
  try {
    const raw = storage()?.getItem(SIDEBAR_WIDTH_STORAGE_KEY);
    if (!raw) return SIDEBAR_DEFAULT_WIDTH;
    const width = Number(raw);
    return Number.isFinite(width) && width > 0 ? clampSidebarWidth(width) : SIDEBAR_DEFAULT_WIDTH;
  } catch {
    return SIDEBAR_DEFAULT_WIDTH;
  }
}

export function writeStoredSidebarWidth(width: number): void {
  try {
    const clamped = clampSidebarWidth(width);
    if (clamped === SIDEBAR_DEFAULT_WIDTH) storage()?.removeItem(SIDEBAR_WIDTH_STORAGE_KEY);
    else storage()?.setItem(SIDEBAR_WIDTH_STORAGE_KEY, String(clamped));
  } catch {
    // ignore
  }
}

export function readStoredSidebarCollapsed(): boolean {
  try {
    return storage()?.getItem(SIDEBAR_COLLAPSED_STORAGE_KEY) === '1';
  } catch {
    return false;
  }
}

export function writeStoredSidebarCollapsed(collapsed: boolean): void {
  try {
    if (collapsed) storage()?.setItem(SIDEBAR_COLLAPSED_STORAGE_KEY, '1');
    else storage()?.removeItem(SIDEBAR_COLLAPSED_STORAGE_KEY);
  } catch {
    // ignore
  }
}
