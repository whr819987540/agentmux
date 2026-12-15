import type { TreeNode } from '../types';
import type { ExcludedReparentSets } from './modalsTreeHelpers';

/**
 * Searchable parent picker for ReparentModal: one query box that fuzzy-matches the
 * candidate tree nodes and also accepts a hand-typed AgentsView session ID.
 */

export const AV_ID_PREFIXES = {
  agy: 'antigravity-cli:',
  claude: 'claude-code:',
  codex: 'codex:',
} as const;

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export const SELF_OR_DESCENDANT_ERROR = '不能将当前会话或其子孙会话设为父节点';

export interface ReparentSearchItem {
  /** Unique key for {#each}. */
  key: string;
  /** The AgentsView session ID submitted as previous_session_id. */
  avId: string;
  source: 'tree' | 'manual';
  node?: TreeNode;
  label: string;
  meta: string;
  disabledReason?: string;
}

export interface ReparentSearchResult {
  items: ReparentSearchItem[];
  /** Number of tree matches beyond `limit` that were not returned. */
  hiddenCount: number;
}

function norm(value: string | undefined | null): string {
  return (value ?? '').trim().toLowerCase();
}

export function rawCidOf(avId: string): string {
  const idx = avId.indexOf(':');
  return idx >= 0 ? avId.slice(idx + 1) : avId;
}

export function nodeLabel(node: TreeNode): string {
  return node.title || node.tmux_session_name || node.av_session_id || node.node_key;
}

function nodeMeta(node: TreeNode): string {
  const parts: string[] = [];
  if (node.tmux_session_name && node.tmux_session_name !== node.title) {
    parts.push(node.tmux_session_name);
  }
  if (node.project) parts.push(node.project);
  if (node.profile_id) parts.push(node.profile_id);
  return parts.join(' · ');
}

function searchFields(node: TreeNode): Array<{ value: string; weight: number }> {
  return [
    { value: norm(node.title), weight: 3 },
    { value: norm(node.tmux_session_name), weight: 3 },
    { value: norm(node.av_session_id), weight: 2 },
    { value: norm(node.raw_cid || (node.av_session_id ? rawCidOf(node.av_session_id) : '')), weight: 2 },
    { value: norm(node.project), weight: 1 },
    { value: norm(node.profile_id), weight: 1 },
    { value: norm(node.agent_type), weight: 1 },
    { value: norm(node.cwd), weight: 1 },
  ].filter((f) => f.value !== '');
}

function isWordBoundary(text: string, idx: number): boolean {
  if (idx <= 0) return true;
  return /[\s\-_:/.·()[\]]/.test(text[idx - 1]);
}

/**
 * Scores how well `node` matches every whitespace-separated token of `query`.
 * Returns -1 when some token matches no field.
 */
export function scoreReparentCandidate(node: TreeNode, query: string): number {
  const tokens = norm(query).split(/\s+/).filter(Boolean);
  if (tokens.length === 0) return 0;
  const fields = searchFields(node);
  let total = 0;
  for (const token of tokens) {
    let best = -1;
    for (const { value, weight } of fields) {
      const idx = value.indexOf(token);
      if (idx < 0) continue;
      let s: number;
      if (value === token) s = 100;
      else if (idx === 0) s = 60;
      else if (isWordBoundary(value, idx)) s = 40;
      else s = 20;
      s *= weight;
      if (s > best) best = s;
    }
    if (best < 0) return -1;
    total += best;
  }
  if (node.kind === 'live') total += 5;
  return total;
}

function preferredPrefixes(child: TreeNode | null | undefined): string[] {
  if (child?.agent_type === 'claude') {
    return [AV_ID_PREFIXES.claude, AV_ID_PREFIXES.agy, AV_ID_PREFIXES.codex];
  }
  if (child?.agent_type === 'codex') {
    return [AV_ID_PREFIXES.codex, AV_ID_PREFIXES.agy, AV_ID_PREFIXES.claude];
  }
  return [AV_ID_PREFIXES.agy, AV_ID_PREFIXES.claude, AV_ID_PREFIXES.codex];
}

function isExcludedAv(excluded: ExcludedReparentSets | null | undefined, avId: string): boolean {
  if (!excluded) return false;
  if (excluded.avIds.has(avId)) return true;
  const raw = norm(rawCidOf(avId));
  for (const id of excluded.avIds) {
    if (norm(id) === norm(avId) || norm(rawCidOf(id)) === raw) return true;
  }
  return false;
}

/**
 * Builds the picker list: tree candidates matching `query` (best first), followed by
 * manual-ID entries when the query looks like an AV session ID or a bare UUID that is
 * not already in the tree. A bare UUID is offered with each known AV prefix, since the
 * server needs the full `<agent>:<uuid>` form.
 */
export function buildReparentSearchItems(
  candidates: TreeNode[],
  query: string,
  opts: {
    childNode?: TreeNode | null;
    excluded?: ExcludedReparentSets | null;
    limit?: number;
  } = {},
): ReparentSearchResult {
  const limit = opts.limit ?? 50;
  const q = query.trim();

  const scored = candidates
    .map((node, index) => ({ node, index, score: q ? scoreReparentCandidate(node, q) : 0 }))
    .filter((entry) => entry.score >= 0 && Boolean(entry.node.av_session_id));
  if (q) {
    scored.sort((a, b) => b.score - a.score || a.index - b.index);
  }

  const items: ReparentSearchItem[] = scored.slice(0, limit).map(({ node }) => ({
    key: `tree:${node.node_key}`,
    avId: node.av_session_id as string,
    source: 'tree',
    node,
    label: nodeLabel(node),
    meta: nodeMeta(node),
  }));
  const hiddenCount = Math.max(0, scored.length - limit);

  if (q && !/\s/.test(q)) {
    const qn = norm(q);
    const inTree = candidates.some(
      (n) =>
        Boolean(n.av_session_id) &&
        (norm(n.av_session_id) === qn || norm(n.raw_cid) === qn || norm(rawCidOf(n.av_session_id ?? '')) === qn),
    );
    if (!inTree) {
      const manualIds: string[] = [];
      if (q.includes(':')) {
        manualIds.push(q);
      } else if (UUID_RE.test(q)) {
        for (const prefix of preferredPrefixes(opts.childNode)) {
          manualIds.push(prefix + q);
        }
      }
      for (const avId of manualIds) {
        items.push({
          key: `manual:${avId}`,
          avId,
          source: 'manual',
          label: '使用手动输入的 ID',
          meta: avId,
          disabledReason: isExcludedAv(opts.excluded, avId) ? SELF_OR_DESCENDANT_ERROR : undefined,
        });
      }
    }
  }

  return { items, hiddenCount };
}

export type ReparentResolution =
  | { ok: true; avId: string }
  | { ok: false; error: string };

/**
 * Resolves what to submit when the user presses save without picking a list item.
 * Exact ID matches (full AV ID or bare UUID) win; otherwise a single enabled match.
 */
export function resolveReparentQuery(
  candidates: TreeNode[],
  query: string,
  opts: {
    childNode?: TreeNode | null;
    excluded?: ExcludedReparentSets | null;
  } = {},
): ReparentResolution {
  const q = query.trim();
  if (!q) {
    return { ok: false, error: '请选择或输入目标父节点 AgentsView 会话 ID' };
  }
  const qn = norm(q);

  if (isExcludedAv(opts.excluded, q.includes(':') ? q : `x:${q}`)) {
    return { ok: false, error: SELF_OR_DESCENDANT_ERROR };
  }

  const exact = candidates.find(
    (n) =>
      Boolean(n.av_session_id) &&
      (norm(n.av_session_id) === qn || norm(n.raw_cid) === qn || norm(rawCidOf(n.av_session_id ?? '')) === qn),
  );
  if (exact?.av_session_id) {
    return { ok: true, avId: exact.av_session_id };
  }

  const { items } = buildReparentSearchItems(candidates, q, { ...opts, limit: Number.MAX_SAFE_INTEGER });
  const enabled = items.filter((it) => !it.disabledReason);
  if (enabled.length === 1) {
    return { ok: true, avId: enabled[0].avId };
  }
  if (enabled.length === 0) {
    return {
      ok: false,
      error: q.includes(':')
        ? SELF_OR_DESCENDANT_ERROR
        : '没有匹配的父节点：请输入标题 / 会话名 / ID 片段，或完整 AV Session ID',
    };
  }
  return { ok: false, error: `有 ${enabled.length} 个匹配，请在列表中选择一个父节点` };
}
