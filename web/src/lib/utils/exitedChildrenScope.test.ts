import { describe, expect, it } from 'vitest';
import {
  SHOW_EXITED_CHILDREN_STORAGE_KEY,
  areExitedChildrenShown,
  pruneExitedChildrenScopes,
  readStoredExitedChildrenScopes,
  withScopedExitedChildren,
  writeStoredExitedChildrenScopes,
} from './exitedChildrenScope';

function memoryStorage(initial: Record<string, string> = {}) {
  const map = new Map(Object.entries(initial));
  return {
    map,
    getItem: (k: string) => map.get(k) ?? null,
    setItem: (k: string, v: string) => {
      map.set(k, String(v));
    },
    removeItem: (k: string) => {
      map.delete(k);
    },
  };
}

describe('exitedChildrenScope', () => {
  it('hides exited children by default and enables them per scope', () => {
    expect(areExitedChildrenShown([], 'ws_a')).toBe(false);
    expect(areExitedChildrenShown([], null)).toBe(false);

    let enabled = withScopedExitedChildren([], 'ws_b', true);
    enabled = withScopedExitedChildren(enabled, null, true);
    enabled = withScopedExitedChildren(enabled, 'ws_a', true);
    expect(enabled).toEqual(['__all__', 'ws_a', 'ws_b']);
    expect(areExitedChildrenShown(enabled, 'ws_a')).toBe(true);
    expect(areExitedChildrenShown(enabled, '  ')).toBe(true);
    expect(areExitedChildrenShown(enabled, 'ws_c')).toBe(false);

    enabled = withScopedExitedChildren(enabled, 'ws_a', false);
    expect(enabled).toEqual(['__all__', 'ws_b']);
    expect(withScopedExitedChildren(enabled, 'ws_b', true)).toEqual(enabled);
  });

  it('prunes deleted workspaces while keeping the all scope', () => {
    expect(pruneExitedChildrenScopes(['__all__', 'ws_a', 'ws_gone'], ['ws_a'])).toEqual([
      '__all__',
      'ws_a',
    ]);
  });

  it('round-trips through storage and tolerates malformed data', () => {
    const storage = memoryStorage();
    expect(readStoredExitedChildrenScopes(storage)).toEqual([]);

    writeStoredExitedChildrenScopes(['ws_a'], storage);
    expect(readStoredExitedChildrenScopes(storage)).toEqual(['ws_a']);

    writeStoredExitedChildrenScopes([], storage);
    expect(storage.map.has(SHOW_EXITED_CHILDREN_STORAGE_KEY)).toBe(false);
    expect(readStoredExitedChildrenScopes(storage)).toEqual([]);

    storage.map.set(SHOW_EXITED_CHILDREN_STORAGE_KEY, JSON.stringify(['ws_b', 1, '', 'ws_b', 'ws_a']));
    expect(readStoredExitedChildrenScopes(storage)).toEqual(['ws_a', 'ws_b']);
    storage.map.set(SHOW_EXITED_CHILDREN_STORAGE_KEY, '{bad');
    expect(readStoredExitedChildrenScopes(storage)).toEqual([]);
    storage.map.set(SHOW_EXITED_CHILDREN_STORAGE_KEY, '{"ws_a":true}');
    expect(readStoredExitedChildrenScopes(storage)).toEqual([]);
  });
});
