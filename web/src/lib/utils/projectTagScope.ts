import { ALL_SCOPE_KEY, typeFilterScopeKey } from './typeFilterScope';

/**
 * Whether sidebar terminal rows end with their project name is remembered per sidebar scope,
 * like the agent type filter: each workspace keeps its own choice, and the no-workspace
 * "全部" scope has its own too. Showing is the default, so only the scopes that hide the
 * project name are stored.
 */
export const HIDDEN_PROJECT_TAGS_STORAGE_KEY = 'agentmux_hidden_project_tags_by_scope';
/** The former global switch ('0' = hidden), read once to migrate it to every scope. */
export const LEGACY_SHOW_PROJECT_TAGS_STORAGE_KEY = 'agentmux_show_project_tags';

type StorageLike = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;

function normalize(keys: Iterable<string>): string[] {
  return [...new Set(keys)].filter(Boolean).sort();
}

export function areProjectTagsShown(
  hiddenScopes: readonly string[],
  workspaceId: string | null | undefined,
): boolean {
  return !hiddenScopes.includes(typeFilterScopeKey(workspaceId));
}

/** Returns a new sorted list. */
export function withScopedProjectTags(
  hiddenScopes: readonly string[],
  workspaceId: string | null | undefined,
  show: boolean,
): string[] {
  const key = typeFilterScopeKey(workspaceId);
  const rest = hiddenScopes.filter((k) => k !== key);
  return normalize(show ? rest : [...rest, key]);
}

/** Hides the project name in every given workspace (`null`/empty id = the "全部" scope). */
export function hideProjectTagsIn(
  hiddenScopes: readonly string[],
  workspaceIds: Iterable<string | null>,
): string[] {
  return normalize([...hiddenScopes, ...[...workspaceIds].map(typeFilterScopeKey)]);
}

/** Drops entries of workspaces that no longer exist (the "全部" scope is always kept). */
export function pruneHiddenProjectTagScopes(
  hiddenScopes: readonly string[],
  workspaceIds: Iterable<string>,
): string[] {
  const alive = new Set(workspaceIds);
  return hiddenScopes.filter((k) => k === ALL_SCOPE_KEY || alive.has(k));
}

export function sameScopeList(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every((k, i) => k === b[i]);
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

/** Returns null when nothing per-scope has been stored yet. */
export function readStoredHiddenProjectTagScopes(storage?: StorageLike | null): string[] | null {
  const s = resolveStorage(storage);
  if (!s || typeof s.getItem !== 'function') return null;
  try {
    const raw = s.getItem(HIDDEN_PROJECT_TAGS_STORAGE_KEY);
    if (raw === null) return null;
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    return normalize(parsed.filter((k): k is string => typeof k === 'string'));
  } catch {
    return [];
  }
}

export function writeStoredHiddenProjectTagScopes(
  hiddenScopes: readonly string[],
  storage?: StorageLike | null,
): void {
  const s = resolveStorage(storage);
  if (!s || typeof s.setItem !== 'function') return;
  try {
    // An empty list is kept (not removed) so that the legacy global switch is never re-applied.
    s.setItem(HIDDEN_PROJECT_TAGS_STORAGE_KEY, JSON.stringify(hiddenScopes));
    if (typeof s.removeItem === 'function') s.removeItem(LEGACY_SHOW_PROJECT_TAGS_STORAGE_KEY);
  } catch {
    // ignore quota / privacy-mode errors
  }
}

/** True when the former global switch hid the project name. */
export function readLegacyProjectTagsHidden(storage?: StorageLike | null): boolean {
  const s = resolveStorage(storage);
  if (!s || typeof s.getItem !== 'function') return false;
  try {
    const raw = s.getItem(LEGACY_SHOW_PROJECT_TAGS_STORAGE_KEY);
    return raw === '0' || raw === 'false';
  } catch {
    return false;
  }
}
