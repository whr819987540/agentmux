import type { TreeNode } from '../types';

/**
 * R2-L-23: Notification / URL focus targets.
 *
 * A focus request names a node_key and optionally the tmux session id it belonged to.
 * When the node is not in the current tree yet, the request is parked as a pending
 * target that expires: tmux reuses `$N` ids after a server restart, so a stale target
 * must not grab an unrelated session that shows up much later.
 */

export const PENDING_FOCUS_TTL_MS = 30_000;

export interface PendingFocusTarget {
  nodeKey: string;
  tmuxSessionId: string;
  expiresAt: number;
}

export function createPendingFocusTarget(
  nodeKey: string,
  tmuxSessionId = '',
  now = Date.now(),
  ttlMs = PENDING_FOCUS_TTL_MS,
): PendingFocusTarget | null {
  const key = (nodeKey || '').trim();
  const tmux = (tmuxSessionId || '').trim();
  if (!key && !tmux) return null;
  return { nodeKey: key, tmuxSessionId: tmux, expiresAt: now + ttlMs };
}

export function isPendingFocusTargetExpired(
  target: PendingFocusTarget | null | undefined,
  now = Date.now(),
): boolean {
  return !target || now >= target.expiresAt;
}

/** Parses `tmux:<session_id>:<created_at>` node keys produced by the tree projection. */
export function parseTmuxNodeKey(
  key: string,
): { tmuxSessionId: string; createdAt: number } | null {
  const m = /^tmux:(\$\d+):(\d+)$/.exec((key || '').trim());
  if (!m) return null;
  return { tmuxSessionId: m[1], createdAt: Number(m[2]) };
}

function findInTree(roots: TreeNode[], pred: (n: TreeNode) => boolean): TreeNode | null {
  for (const node of roots) {
    if (pred(node)) return node;
    const hit = findInTree(node.children ?? [], pred);
    if (hit) return hit;
  }
  return null;
}

/**
 * Looks up the node a focus request refers to, most specific match first:
 * 1. node_key / tmux_session_id / av_session_id equal to `nodeKey`;
 * 2. a `tmux:$N:<created>` key whose live session got upgraded to an `av:` node_key
 *    (same tmux id and creation time, so a reused `$N` never matches);
 * 3. the live node currently holding `fallbackTmuxSessionId`.
 */
export function findFocusTargetNode(
  roots: TreeNode[],
  nodeKey: string,
  fallbackTmuxSessionId = '',
): TreeNode | null {
  const key = (nodeKey || '').trim();
  const fallback = (fallbackTmuxSessionId || '').trim();

  if (key) {
    const exact = findInTree(
      roots,
      (n) => n.node_key === key || n.tmux_session_id === key || n.av_session_id === key,
    );
    if (exact) return exact;

    const parsed = parseTmuxNodeKey(key);
    if (parsed) {
      const upgraded = findInTree(
        roots,
        (n) =>
          n.kind === 'live' &&
          n.tmux_session_id === parsed.tmuxSessionId &&
          (!n.tmux_created_at || n.tmux_created_at === parsed.createdAt),
      );
      if (upgraded) return upgraded;
    }
  }

  if (fallback) {
    return findInTree(roots, (n) => n.kind === 'live' && n.tmux_session_id === fallback);
  }
  return null;
}
