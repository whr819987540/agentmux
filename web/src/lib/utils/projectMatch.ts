import type { ProjectInfo } from '../types';

function normalizeDir(path: string): string {
  const trimmed = path.trim().replace(/\\/g, '/');
  if (trimmed === '/') return trimmed;
  return trimmed.replace(/\/+$/, '');
}

/**
 * Returns the project whose directory contains `cwd` (longest path prefix wins),
 * mirroring the server's cwd-based project inference. Only absolute
 * `expanded_path` values are considered, since `path` may still contain `~`.
 */
export function projectForCwd(cwd: string, projects: ProjectInfo[]): ProjectInfo | null {
  const dir = normalizeDir(cwd);
  if (!dir.startsWith('/')) return null;
  let best: ProjectInfo | null = null;
  let bestLen = -1;
  for (const p of projects) {
    const root = normalizeDir(p.expanded_path || '');
    if (!p.name || !root.startsWith('/')) continue;
    const contains = root === '/' || dir === root || dir.startsWith(root + '/');
    if (contains && root.length > bestLen) {
      best = p;
      bestLen = root.length;
    }
  }
  return best;
}
