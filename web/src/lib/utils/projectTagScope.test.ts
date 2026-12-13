import { describe, expect, it } from 'vitest';
import {
  HIDDEN_PROJECT_TAGS_STORAGE_KEY,
  LEGACY_SHOW_PROJECT_TAGS_STORAGE_KEY,
  areProjectTagsShown,
  hideProjectTagsIn,
  pruneHiddenProjectTagScopes,
  readLegacyProjectTagsHidden,
  readStoredHiddenProjectTagScopes,
  sameScopeList,
  withScopedProjectTags,
  writeStoredHiddenProjectTagScopes,
} from './projectTagScope';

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

describe('projectTagScope', () => {
  it('shows project names by default and hides them per scope', () => {
    expect(areProjectTagsShown([], 'ws_a')).toBe(true);
    let hidden = withScopedProjectTags([], 'ws_b', false);
    hidden = withScopedProjectTags(hidden, null, false);
    hidden = withScopedProjectTags(hidden, 'ws_a', false);
    expect(hidden).toEqual(['__all__', 'ws_a', 'ws_b']);
    expect(areProjectTagsShown(hidden, 'ws_a')).toBe(false);
    expect(areProjectTagsShown(hidden, '  ')).toBe(false);
    expect(areProjectTagsShown(hidden, 'ws_c')).toBe(true);

    hidden = withScopedProjectTags(hidden, 'ws_a', true);
    expect(hidden).toEqual(['__all__', 'ws_b']);
    expect(withScopedProjectTags(hidden, 'ws_b', false)).toEqual(hidden);
  });

  it('hides in many scopes at once and prunes deleted workspaces but keeps the all scope', () => {
    expect(hideProjectTagsIn(['ws_a'], [null, 'ws_b', 'ws_a'])).toEqual(['__all__', 'ws_a', 'ws_b']);
    expect(pruneHiddenProjectTagScopes(['__all__', 'ws_a', 'ws_gone'], ['ws_a'])).toEqual([
      '__all__',
      'ws_a',
    ]);
    expect(sameScopeList(['a', 'b'], ['a', 'b'])).toBe(true);
    expect(sameScopeList(['a'], ['a', 'b'])).toBe(false);
  });

  it('round-trips through storage, tolerates bad data, and retires the legacy key on write', () => {
    const storage = memoryStorage({ [LEGACY_SHOW_PROJECT_TAGS_STORAGE_KEY]: '0' });
    expect(readStoredHiddenProjectTagScopes(storage)).toBeNull();
    expect(readLegacyProjectTagsHidden(storage)).toBe(true);

    writeStoredHiddenProjectTagScopes([], storage);
    expect(readStoredHiddenProjectTagScopes(storage)).toEqual([]);
    expect(storage.map.has(LEGACY_SHOW_PROJECT_TAGS_STORAGE_KEY)).toBe(false);
    expect(readLegacyProjectTagsHidden(storage)).toBe(false);

    writeStoredHiddenProjectTagScopes(['ws_a'], storage);
    expect(readStoredHiddenProjectTagScopes(storage)).toEqual(['ws_a']);

    storage.map.set(HIDDEN_PROJECT_TAGS_STORAGE_KEY, JSON.stringify(['ws_b', 1, '', 'ws_b', 'ws_a']));
    expect(readStoredHiddenProjectTagScopes(storage)).toEqual(['ws_a', 'ws_b']);
    storage.map.set(HIDDEN_PROJECT_TAGS_STORAGE_KEY, '{oops');
    expect(readStoredHiddenProjectTagScopes(storage)).toEqual([]);
    storage.map.set(HIDDEN_PROJECT_TAGS_STORAGE_KEY, '{"ws_a":true}');
    expect(readStoredHiddenProjectTagScopes(storage)).toEqual([]);

    expect(readLegacyProjectTagsHidden(memoryStorage({ [LEGACY_SHOW_PROJECT_TAGS_STORAGE_KEY]: '1' }))).toBe(false);
  });
});
