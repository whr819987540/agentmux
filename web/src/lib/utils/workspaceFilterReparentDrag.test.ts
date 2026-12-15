import { describe, expect, it } from 'vitest';
import type { TreeNode } from '../types';
import { collectExcludedReparentSets, filterReparentCandidates } from './modalsTreeHelpers';
import {
  buildReparentSearchItems,
  resolveReparentQuery,
  scoreReparentCandidate,
  SELF_OR_DESCENDANT_ERROR,
} from './reparentSearch';
import {
  canDropRelation,
  computeRelationDropOptions,
  isRelationDragSource,
} from './relationDrop';
import {
  ALL_SCOPE_KEY,
  TYPE_FILTER_STORAGE_KEY,
  getScopedTypeFilter,
  pruneTypeFilterMap,
  readStoredTypeFilters,
  typeFilterScopeKey,
  withScopedTypeFilter,
  writeStoredTypeFilters,
} from './typeFilterScope';

function node(overrides: Partial<TreeNode> = {}): TreeNode {
  return {
    node_key: 'tmux:$1:100',
    kind: 'live',
    agent_type: 'agy',
    profile_id: 'agy4',
    profile_color: '#1565C0',
    title: 'session',
    project: 'autodl-tmp',
    project_color: '#1565C0',
    cwd: '/tmp/work',
    state: 'idle',
    unread_done: false,
    children: [],
    ...overrides,
  };
}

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

describe('typeFilterScope', () => {
  it('keys scopes by workspace id with a dedicated all-scope key', () => {
    expect(typeFilterScopeKey('ws_1')).toBe('ws_1');
    expect(typeFilterScopeKey('')).toBe(ALL_SCOPE_KEY);
    expect(typeFilterScopeKey(null)).toBe(ALL_SCOPE_KEY);
    expect(typeFilterScopeKey('  ')).toBe(ALL_SCOPE_KEY);
  });

  it('sets, reads and clears per-scope filters without touching other scopes', () => {
    let map = withScopedTypeFilter({}, 'ws_a', 'agy');
    map = withScopedTypeFilter(map, 'ws_b', 'claude');
    map = withScopedTypeFilter(map, null, 'other');
    expect(getScopedTypeFilter(map, 'ws_a')).toBe('agy');
    expect(getScopedTypeFilter(map, 'ws_b')).toBe('claude');
    expect(getScopedTypeFilter(map, '')).toBe('other');
    expect(getScopedTypeFilter(map, 'ws_unknown')).toBe('all');

    map = withScopedTypeFilter(map, 'ws_a', 'all');
    expect(map).toEqual({ ws_b: 'claude', [ALL_SCOPE_KEY]: 'other' });
  });

  it('prunes deleted workspaces but always keeps the all scope', () => {
    const map = { ws_a: 'agy', ws_gone: 'claude', [ALL_SCOPE_KEY]: 'other' } as const;
    expect(pruneTypeFilterMap({ ...map }, ['ws_a'])).toEqual({
      ws_a: 'agy',
      [ALL_SCOPE_KEY]: 'other',
    });
  });

  it('round-trips through storage and ignores malformed values', () => {
    const storage = memoryStorage();
    writeStoredTypeFilters({ ws_a: 'agy' }, storage);
    expect(JSON.parse(storage.map.get(TYPE_FILTER_STORAGE_KEY)!)).toEqual({ ws_a: 'agy' });
    expect(readStoredTypeFilters(storage)).toEqual({ ws_a: 'agy' });

    writeStoredTypeFilters({}, storage);
    expect(storage.map.has(TYPE_FILTER_STORAGE_KEY)).toBe(false);

    const bad = memoryStorage({
      [TYPE_FILTER_STORAGE_KEY]: JSON.stringify({ ws_a: 'bogus', ws_b: 'claude', ws_c: 'all' }),
    });
    expect(readStoredTypeFilters(bad)).toEqual({ ws_b: 'claude' });
    expect(readStoredTypeFilters(memoryStorage({ [TYPE_FILTER_STORAGE_KEY]: '{oops' }))).toEqual({});
    expect(readStoredTypeFilters(memoryStorage({ [TYPE_FILTER_STORAGE_KEY]: '[1]' }))).toEqual({});
  });
});

describe('reparentSearch', () => {
  const parent12 = node({
    node_key: 'av:antigravity-cli:c5d95a73-c650-4c38-b56a-7c73bac494f8',
    av_session_id: 'antigravity-cli:c5d95a73-c650-4c38-b56a-7c73bac494f8',
    raw_cid: 'c5d95a73-c650-4c38-b56a-7c73bac494f8',
    tmux_session_name: 'autodl-tmp-12',
    title: '/home/x/projects/-home-autodl-tmp/5941ad82.jsonl',
  });
  const root1 = node({
    node_key: 'av:antigravity-cli:da5e2417-9a71-403e-9b0b-95fffd087fd4',
    av_session_id: 'antigravity-cli:da5e2417-9a71-403e-9b0b-95fffd087fd4',
    raw_cid: 'da5e2417-9a71-403e-9b0b-95fffd087fd4',
    tmux_session_name: 'autodl_tmp-1',
    title: 'Cloud Transmission and Simulation Issues',
    children: [parent12],
  });
  const claudeNode = node({
    node_key: 'av:claude-code:11111111-2222-3333-4444-555555555555',
    av_session_id: 'claude-code:11111111-2222-3333-4444-555555555555',
    agent_type: 'claude',
    profile_id: 'claude',
    tmux_session_name: 'agentmux-3',
    project: 'agentmux',
    title: 'Refactor tree sidebar',
  });
  const ghost = node({
    node_key: 'av:antigravity-cli:ghost',
    av_session_id: 'antigravity-cli:ghost',
    kind: 'ghost',
    title: 'Cloud archive',
  });
  const child15 = node({
    node_key: 'av:antigravity-cli:ee60a292-5b30-4e3a-9573-2ddb88b21074',
    av_session_id: 'antigravity-cli:ee60a292-5b30-4e3a-9573-2ddb88b21074',
    tmux_session_name: 'autodl-tmp-15',
    title: 'Handoff Dynamic Prefill Phase 1',
  });
  const roots = [root1, claudeNode, ghost, child15];
  const candidates = filterReparentCandidates(roots, child15);
  const excluded = collectExcludedReparentSets(roots, child15);

  it('matches tmux session names, titles, projects and ID fragments with AND tokens', () => {
    const byName = buildReparentSearchItems(candidates, 'tmp-12', { childNode: child15, excluded });
    expect(byName.items.map((i) => i.avId)).toEqual([parent12.av_session_id]);

    const byCid = buildReparentSearchItems(candidates, 'c5d95a73', { childNode: child15, excluded });
    expect(byCid.items[0].avId).toBe(parent12.av_session_id);

    const multi = buildReparentSearchItems(candidates, 'cloud issues', { childNode: child15, excluded });
    expect(multi.items.map((i) => i.avId)).toEqual([root1.av_session_id]);

    const byProject = buildReparentSearchItems(candidates, 'AGENTMUX', { childNode: child15, excluded });
    expect(byProject.items.map((i) => i.avId)).toEqual([claudeNode.av_session_id]);

    expect(buildReparentSearchItems(candidates, 'nothing-like-this', { excluded }).items).toEqual([]);
  });

  it('ranks prefix matches and live nodes ahead of weaker matches', () => {
    expect(scoreReparentCandidate(root1, 'cloud')).toBeGreaterThan(scoreReparentCandidate(ghost, 'cloud'));
    const cloud = buildReparentSearchItems(candidates, 'cloud', { excluded });
    expect(cloud.items.map((i) => i.node?.kind)).toEqual(['live', 'ghost']);
  });

  it('never lists the child itself, and caps the list with a hidden count', () => {
    const all = buildReparentSearchItems(candidates, '', { excluded });
    expect(all.items.map((i) => i.avId)).not.toContain(child15.av_session_id);
    const capped = buildReparentSearchItems(candidates, '', { excluded, limit: 2 });
    expect(capped.items).toHaveLength(2);
    expect(capped.hiddenCount).toBe(candidates.length - 2);
  });

  it('resolves a bare UUID of a tree node to its full AV session ID', () => {
    expect(
      resolveReparentQuery(candidates, 'c5d95a73-c650-4c38-b56a-7c73bac494f8', {
        childNode: child15,
        excluded,
      }),
    ).toEqual({ ok: true, avId: parent12.av_session_id });
  });

  it('offers prefixed manual IDs for an unknown bare UUID, preferring the child agent prefix', () => {
    const uuid = '9f1c2b3a-1111-2222-3333-444455556666';
    const agyItems = buildReparentSearchItems(candidates, uuid, { childNode: child15, excluded }).items;
    expect(agyItems.map((i) => i.avId)).toEqual([
      `antigravity-cli:${uuid}`,
      `claude-code:${uuid}`,
      `codex:${uuid}`,
    ]);
    expect(agyItems.every((i) => i.source === 'manual')).toBe(true);

    const claudeItems = buildReparentSearchItems(candidates, uuid, { childNode: claudeNode }).items;
    expect(claudeItems[0].avId).toBe(`claude-code:${uuid}`);

    const codexNode = { ...claudeNode, node_key: 'tmux:$99:1', agent_type: 'codex', profile_id: 'codex' };
    const codexItems = buildReparentSearchItems(candidates, uuid, { childNode: codexNode }).items;
    expect(codexItems[0].avId).toBe(`codex:${uuid}`);

    const r = resolveReparentQuery(candidates, uuid, { childNode: child15, excluded });
    expect(r.ok).toBe(false);
  });

  it('accepts a full manual AV ID not in the tree and rejects self / descendants', () => {
    expect(
      resolveReparentQuery(candidates, 'antigravity-cli:not-in-tree', { childNode: child15, excluded }),
    ).toEqual({ ok: true, avId: 'antigravity-cli:not-in-tree' });

    const selfItems = buildReparentSearchItems(candidates, child15.av_session_id!, {
      childNode: child15,
      excluded,
    }).items;
    expect(selfItems).toHaveLength(1);
    expect(selfItems[0].disabledReason).toBe(SELF_OR_DESCENDANT_ERROR);
    expect(
      resolveReparentQuery(candidates, child15.av_session_id!, { childNode: child15, excluded }),
    ).toEqual({ ok: false, error: SELF_OR_DESCENDANT_ERROR });
    expect(
      resolveReparentQuery(candidates, 'ee60a292-5b30-4e3a-9573-2ddb88b21074', {
        childNode: child15,
        excluded,
      }),
    ).toEqual({ ok: false, error: SELF_OR_DESCENDANT_ERROR });
  });

  it('resolves a unique fuzzy match and asks to choose when ambiguous', () => {
    expect(resolveReparentQuery(candidates, 'tmp-12', { excluded })).toEqual({
      ok: true,
      avId: parent12.av_session_id,
    });
    const amb = resolveReparentQuery(candidates, 'cloud', { excluded });
    expect(amb.ok).toBe(false);
    if (!amb.ok) expect(amb.error).toContain('2 个匹配');
    const empty = resolveReparentQuery(candidates, '   ', { excluded });
    expect(empty.ok).toBe(false);
  });
});

describe('relationDrop', () => {
  const grandChild = node({
    node_key: 'av:antigravity-cli:gc',
    av_session_id: 'antigravity-cli:gc',
    parent_node_key: 'av:antigravity-cli:c',
    title: 'GC',
  });
  const child = node({
    node_key: 'av:antigravity-cli:c',
    av_session_id: 'antigravity-cli:c',
    parent_node_key: 'av:antigravity-cli:p',
    title: 'C',
    children: [grandChild],
  });
  const parent = node({
    node_key: 'av:antigravity-cli:p',
    av_session_id: 'antigravity-cli:p',
    title: 'P',
    children: [child],
  });
  const loose = node({
    node_key: 'av:antigravity-cli:loose',
    av_session_id: 'antigravity-cli:loose',
    title: 'Loose',
  });
  const shell = node({
    node_key: 'tmux:$9:900',
    agent_type: 'other',
    profile_id: '',
    tmux_session_id: '$9',
    title: 'zsh',
  });
  const pendingNoAv = node({
    node_key: 'tmux:$10:1000',
    tmux_session_id: '$10',
    title: 'agy starting',
  });
  const roots = [parent, loose, shell, pendingNoAv];

  function byId(opts: ReturnType<typeof computeRelationDropOptions>) {
    return Object.fromEntries(opts.map((o) => [o.id, o]));
  }

  it('offers child-under-target, reverse, and sibling-at-root for two root sessions', () => {
    const o = byId(computeRelationDropOptions(roots, loose, parent));
    expect(o.source_under_target.enabled).toBe(true);
    expect(o.source_under_target.childNode.node_key).toBe(loose.node_key);
    expect(o.source_under_target.parentAvId).toBe('antigravity-cli:p');

    expect(o.target_under_source.enabled).toBe(true);
    expect(o.target_under_source.childNode.node_key).toBe(parent.node_key);
    expect(o.target_under_source.parentAvId).toBe('antigravity-cli:loose');

    expect(o.source_beside_target.enabled).toBe(false);
    expect(o.source_beside_target.reason).toContain('已经同为根节点');
  });

  it('uses the target parent for siblings and detaches when the target is a root', () => {
    const besideGc = byId(computeRelationDropOptions(roots, loose, grandChild)).source_beside_target;
    expect(besideGc.enabled).toBe(true);
    expect(besideGc.parentAvId).toBe('antigravity-cli:c');

    const besideLoose = byId(computeRelationDropOptions(roots, child, loose)).source_beside_target;
    expect(besideLoose.enabled).toBe(true);
    expect(besideLoose.parentAvId).toBe('');
    expect(besideLoose.description).toContain('解除');
  });

  it('blocks cycles and no-op moves', () => {
    const o = byId(computeRelationDropOptions(roots, parent, grandChild));
    expect(o.source_under_target.enabled).toBe(false);
    expect(o.source_under_target.reason).toContain('会形成环');
    expect(o.target_under_source.enabled).toBe(true);

    const already = byId(computeRelationDropOptions(roots, child, parent));
    expect(already.source_under_target.enabled).toBe(false);
    expect(already.source_under_target.reason).toContain('已经是');

    expect(canDropRelation(roots, parent, parent)).toBe(false);
  });

  it('looks nodes up in the full tree even when given filtered copies', () => {
    const filteredParent = { ...parent, children: [] };
    const o = byId(computeRelationDropOptions(roots, filteredParent, grandChild));
    expect(o.source_under_target.enabled).toBe(false);
  });

  it('treats shell terminals and AV-less nodes correctly', () => {
    expect(isRelationDragSource(shell)).toBe(false);
    expect(isRelationDragSource(pendingNoAv)).toBe(true);
    expect(isRelationDragSource(node({ kind: 'ghost', av_session_id: 'antigravity-cli:g' }))).toBe(true);

    const shellOnto = byId(computeRelationDropOptions(roots, loose, shell));
    expect(shellOnto.source_under_target.enabled).toBe(false);
    expect(shellOnto.source_under_target.reason).toContain('没有 AgentsView 会话 ID');
    expect(shellOnto.target_under_source.enabled).toBe(false);
    expect(shellOnto.target_under_source.reason).toContain('普通终端');

    const pendingOnto = byId(computeRelationDropOptions(roots, pendingNoAv, loose));
    expect(pendingOnto.source_under_target.enabled).toBe(true);
    expect(pendingOnto.target_under_source.enabled).toBe(false);
  });
});
