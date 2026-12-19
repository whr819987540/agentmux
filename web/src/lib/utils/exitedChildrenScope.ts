import { ALL_SCOPE_KEY, typeFilterScopeKey } from './typeFilterScope';

/**
 * Whether exited child sessions are kept in the session tree as ghost nodes (expanded
 * downward from AgentsView) is remembered per sidebar scope, like the agent type filter
 * and project tag visibility: each workspace keeps its own choice, and the no-workspace
 * "全部" scope has its own too. Off is the default, so only scopes where it is enabled
 * are stored.
 */
export const SHOW_EXITED_CHILDREN_STORAGE_KEY = 'agentmux_show_exited_children_by_scope';

type StorageLike = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;

function normalize(keys: Iterable<string>): string[] {
  return [...new Set(keys)].filter(Boolean).sort();
}

export function areExitedChildrenShown(
  enabledScopes: readonly string[],
  workspaceId: string | null | undefined,
): boolean {
  return enabledScopes.includes(typeFilterScopeKey(workspaceId));
}

/** Returns a new sorted list. */
export function withScopedExitedChildren(
  enabledScopes: readonly string[],
  workspaceId: string | null | undefined,
  show: boolean,
): string[] {
  const key = typeFilterScopeKey(workspaceId);
  const rest = enabledScopes.filter((k) => k !== key);
  return normalize(show ? [...rest, key] : rest);
}

/** Drops entries of workspaces that no longer exist (the "全部" scope is always kept). */
export function pruneExitedChildrenScopes(
  enabledScopes: readonly string[],
  workspaceIds: Iterable<string>,
): string[] {
  const alive = new Set(workspaceIds);
  return enabledScopes.filter((k) => k === ALL_SCOPE_KEY || alive.has(k));
}

function resolveStorage(storage?: StorageLike | null): StorageLike | null {
  if (storage) return storage;
  try {
    if (typeof localStorage !== 'undefined' && localStorage) return localStorage;
  } catch {
    // ignore (e.g. storage disabled)
  }
  return null;
}

export function readStoredExitedChildrenScopes(storage?: StorageLike | null): string[] {
  const s = resolveStorage(storage);
  if (!s || typeof s.getItem !== 'function') return [];
  try {
    const raw = s.getItem(SHOW_EXITED_CHILDREN_STORAGE_KEY);
    if (!raw) return [];
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    return normalize(parsed.filter((k): k is string => typeof k === 'string'));
  } catch {
    return [];
  }
}

export function writeStoredExitedChildrenScopes(
  enabledScopes: readonly string[],
  storage?: StorageLike | null,
): void {
  const s = resolveStorage(storage);
  if (!s) return;
  try {
    if (enabledScopes.length === 0) {
      if (typeof s.removeItem === 'function') s.removeItem(SHOW_EXITED_CHILDREN_STORAGE_KEY);
      return;
    }
    if (typeof s.setItem === 'function') {
      s.setItem(SHOW_EXITED_CHILDREN_STORAGE_KEY, JSON.stringify(enabledScopes));
    }
  } catch {
    // ignore quota / privacy-mode errors
  }
}
