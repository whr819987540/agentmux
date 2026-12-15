import type { AgentTypeFilter } from '../types';

/**
 * Agent type filters (全部 / AGY / Claude / Codex / Shell) are remembered per sidebar scope:
 * each workspace keeps its own choice, and the no-workspace "全部" scope has its own too.
 */
export const TYPE_FILTER_STORAGE_KEY = 'agentmux_type_filter_by_scope';
export const ALL_SCOPE_KEY = '__all__';

export type TypeFilterMap = Record<string, AgentTypeFilter>;

const VALID_FILTERS: ReadonlySet<string> = new Set<AgentTypeFilter>([
  'all',
  'agy',
  'claude',
  'codex',
  'other',
]);

type StorageLike = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;

export function isAgentTypeFilter(value: unknown): value is AgentTypeFilter {
  return typeof value === 'string' && VALID_FILTERS.has(value);
}

export function typeFilterScopeKey(workspaceId: string | null | undefined): string {
  const id = (workspaceId ?? '').trim();
  return id || ALL_SCOPE_KEY;
}

export function getScopedTypeFilter(
  map: TypeFilterMap,
  workspaceId: string | null | undefined,
): AgentTypeFilter {
  const value = map[typeFilterScopeKey(workspaceId)];
  return isAgentTypeFilter(value) ? value : 'all';
}

/** Returns a new map; 'all' is the default and is stored as an absent key. */
export function withScopedTypeFilter(
  map: TypeFilterMap,
  workspaceId: string | null | undefined,
  filter: AgentTypeFilter,
): TypeFilterMap {
  const key = typeFilterScopeKey(workspaceId);
  const next: TypeFilterMap = { ...map };
  if (filter === 'all') {
    delete next[key];
  } else {
    next[key] = filter;
  }
  return next;
}

/** Drops entries of workspaces that no longer exist (the "全部" scope is always kept). */
export function pruneTypeFilterMap(map: TypeFilterMap, workspaceIds: Iterable<string>): TypeFilterMap {
  const alive = new Set(workspaceIds);
  const next: TypeFilterMap = {};
  for (const [key, value] of Object.entries(map)) {
    if (key === ALL_SCOPE_KEY || alive.has(key)) {
      next[key] = value;
    }
  }
  return next;
}

export function sameTypeFilterMap(a: TypeFilterMap, b: TypeFilterMap): boolean {
  const aKeys = Object.keys(a);
  if (aKeys.length !== Object.keys(b).length) return false;
  return aKeys.every((k) => a[k] === b[k]);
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

export function readStoredTypeFilters(storage?: StorageLike | null): TypeFilterMap {
  const s = resolveStorage(storage);
  if (!s || typeof s.getItem !== 'function') return {};
  try {
    const raw = s.getItem(TYPE_FILTER_STORAGE_KEY);
    if (!raw) return {};
    const parsed: unknown = JSON.parse(raw);
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {};
    const out: TypeFilterMap = {};
    for (const [key, value] of Object.entries(parsed as Record<string, unknown>)) {
      if (key && isAgentTypeFilter(value) && value !== 'all') {
        out[key] = value;
      }
    }
    return out;
  } catch {
    return {};
  }
}

export function writeStoredTypeFilters(map: TypeFilterMap, storage?: StorageLike | null): void {
  const s = resolveStorage(storage);
  if (!s) return;
  try {
    if (Object.keys(map).length === 0) {
      if (typeof s.removeItem === 'function') s.removeItem(TYPE_FILTER_STORAGE_KEY);
      return;
    }
    if (typeof s.setItem === 'function') {
      s.setItem(TYPE_FILTER_STORAGE_KEY, JSON.stringify(map));
    }
  } catch {
    // ignore quota / privacy-mode errors
  }
}
