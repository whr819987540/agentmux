import type { TreeNode } from '../types';

/**
 * R3-M-13: finding a session by name once there are dozens of them.
 *
 * One matcher serves the sidebar filter and the quick switcher (Ctrl+Shift+K). A query is
 * split on whitespace; every token must appear (case-insensitive) in the title, the tmux
 * session name, the project or the tmux ID. A token that starts with `$` is a tmux ID and
 * must match it exactly (`$3` does not find `$31`).
 */

function norm(value: string | undefined | null): string {
  return (value ?? '').trim().toLowerCase();
}

export function queryTokens(query: string): string[] {
  return norm(query).split(/\s+/).filter(Boolean);
}

function tokenMatches(node: TreeNode, token: string): boolean {
  if (token.startsWith('$')) return norm(node.tmux_session_id) === token;
  return [node.title, node.tmux_session_name, node.project, node.tmux_session_id].some((field) =>
    norm(field).includes(token),
  );
}

export function nodeMatchesQuery(node: TreeNode, query: string): boolean {
  const tokens = queryTokens(query);
  return tokens.length > 0 && tokens.every((token) => tokenMatches(node, token));
}

/**
 * The tree restricted to the nodes matching `query` and their ancestors (so a match keeps
 * its place in the hierarchy). Children of a match that do not match themselves are left
 * out. An empty query returns `roots` unchanged; unchanged subtrees keep their identity.
 */
export function filterTreeByQuery(
  roots: TreeNode[],
  query: string,
  /** Extra match (e.g. a note title under the node), given the query tokens. */
  extraMatch?: (node: TreeNode, tokens: string[]) => boolean,
): TreeNode[] {
  const tokens = queryTokens(query);
  if (tokens.length === 0) return roots;
  const matches = (node: TreeNode) =>
    tokens.every((token) => tokenMatches(node, token)) || Boolean(extraMatch?.(node, tokens));

  const filterList = (list: TreeNode[]): TreeNode[] => {
    const out: TreeNode[] = [];
    for (const node of list) {
      const children = node.children?.length ? filterList(node.children) : [];
      if (children.length > 0 || matches(node)) {
        const sameChildren =
          children.length === (node.children?.length ?? 0) &&
          children.every((child, i) => child === node.children[i]);
        out.push(sameChildren ? node : { ...node, children });
      }
    }
    return out;
  };
  return filterList(roots);
}

/** How a node ranks in the quick switcher before the text score: waiting first, then unread, then highlighted. */
export function urgencyRank(node: TreeNode): number {
  if (node.kind !== 'live') return 4;
  if (node.state === 'waiting_input') return 0;
  if (node.state === 'done' || node.unread_done) return 1;
  if (node.highlighted) return 2;
  return 3;
}

function textScore(node: TreeNode, tokens: string[]): number {
  let total = 0;
  for (const token of tokens) {
    if (token.startsWith('$')) {
      total += 100;
      continue;
    }
    let best = 0;
    for (const [field, weight] of [
      [node.title, 3],
      [node.tmux_session_name, 3],
      [node.tmux_session_id, 2],
      [node.project, 1],
    ] as const) {
      const value = norm(field);
      const idx = value.indexOf(token);
      if (idx < 0) continue;
      const s = (value === token ? 100 : idx === 0 ? 60 : 20) * weight;
      if (s > best) best = s;
    }
    total += best;
  }
  return total;
}

/**
 * The quick switcher's list: every live terminal (ghost rows are history, not something to
 * switch to), filtered by `query`. Waiting sessions come first, then unread ones, then the
 * rest; within a group the better text match first, then the most recently visited
 * (`recentKeys`, most recent first), then tree order.
 */
export function rankQuickSwitchNodes(
  nodes: TreeNode[],
  query: string,
  recentKeys: string[] = [],
  limit = 50,
): TreeNode[] {
  const tokens = queryTokens(query);
  const recency = new Map<string, number>();
  recentKeys.forEach((key, i) => {
    if (!recency.has(key)) recency.set(key, i);
  });
  return nodes
    .map((node, index) => ({ node, index }))
    .filter(({ node }) => node.kind === 'live' && Boolean(node.tmux_session_id))
    .filter(({ node }) => tokens.length === 0 || tokens.every((token) => tokenMatches(node, token)))
    .map((entry) => ({
      ...entry,
      urgency: urgencyRank(entry.node),
      score: tokens.length ? textScore(entry.node, tokens) : 0,
      recent: recency.get(entry.node.tmux_session_id ?? '') ?? Number.MAX_SAFE_INTEGER,
    }))
    .sort(
      (a, b) =>
        a.urgency - b.urgency || b.score - a.score || a.recent - b.recent || a.index - b.index,
    )
    .slice(0, limit)
    .map((entry) => entry.node);
}
