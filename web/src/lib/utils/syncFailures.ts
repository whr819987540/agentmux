import type { TreeNode } from '../types';

/** A tree node whose parent relation failed to sync to AgentsView, with its reason. */
export interface SyncFailure {
  /** node key + reason: a changed reason is a new failure to report. */
  key: string;
  title: string;
  reason: string;
  /** The directory to add in AgentsView, when that is the cause. */
  dir: string;
}

export function collectSyncFailures(roots: readonly TreeNode[]): SyncFailure[] {
  const out: SyncFailure[] = [];
  const walk = (nodes: readonly TreeNode[] | undefined): void => {
    for (const n of nodes ?? []) {
      if (n.pending_sync && n.pending_status === 'failed' && n.pending_reason) {
        out.push({
          key: `${n.node_key}\u0000${n.pending_reason}`,
          title: n.title || n.tmux_session_name || n.node_key,
          reason: n.pending_reason,
          dir: n.pending_dir ?? '',
        });
      }
      walk(n.children);
    }
  };
  walk(roots);
  return out;
}

/**
 * The failures not reported yet. `seen` becomes the current set, so a relation that
 * recovers and fails again is reported again.
 */
export function takeNewSyncFailures(current: SyncFailure[], seen: Set<string>): SyncFailure[] {
  const fresh = current.filter((f) => !seen.has(f.key));
  seen.clear();
  for (const f of current) seen.add(f.key);
  return fresh;
}

/** The toast for newly failed relations: the one that names a directory first. */
export function syncFailureToast(fresh: SyncFailure[]): { message: string; dir: string } | null {
  if (fresh.length === 0) return null;
  const first = fresh.find((f) => f.dir) ?? fresh[0];
  if (fresh.length === 1) {
    return { message: `「${first.title}」父子关系同步失败：${first.reason}`, dir: first.dir };
  }
  return {
    message:
      `${fresh.length} 个会话的父子关系同步失败。「${first.title}」：${first.reason}` +
      '（其余原因见各会话红色 ! 的提示）',
    dir: first.dir,
  };
}
