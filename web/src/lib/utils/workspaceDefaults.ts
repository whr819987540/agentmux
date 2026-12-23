import type { ProjectInfo, Workspace } from '../types';

export function normalizeComparePath(p: string): string {
  const trimmed = p.trim();
  if (!trimmed) return '';
  if (trimmed === '/') return '/';
  return trimmed.replace(/\/+$/, '');
}

export function isSameDir(a: string, b: string, altB = ''): boolean {
  const na = normalizeComparePath(a);
  if (!na) return false;
  if (b && na === normalizeComparePath(b)) return true;
  if (altB && na === normalizeComparePath(altB)) return true;
  return false;
}

export function findConfiguredProject(
  projName: string,
  configuredProjects: ProjectInfo[],
): ProjectInfo | undefined {
  const trimmed = projName.trim();
  if (!trimmed) return undefined;
  return (
    configuredProjects.find((item) => item.name === trimmed) ??
    configuredProjects.find((item) => item.name.toLowerCase() === trimmed.toLowerCase())
  );
}

/** The directory field of a form that fills it in from the project name. */
export interface ProjectCwdField {
  cwd: string;
  /** What the form filled in last; any other directory is the user's own and stays. */
  autoCwd: string;
  /** The directory a typed project name replaced; null when it replaced none. */
  replacedCwd: string | null;
}

/**
 * The directory field after the project name was typed: a known project fills in its directory.
 * R4-webui-12: typing on ("agentmux" -> "agentmux-docs") leaves that project again, and the
 * field gets back what it held before.
 */
export function fillCwdFromProject(
  field: ProjectCwdField,
  projName: string,
  configuredProjects: ProjectInfo[],
): ProjectCwdField {
  if (field.cwd.trim() && field.cwd !== field.autoCwd) return field;
  const found = findConfiguredProject(projName, configuredProjects);
  const target = found?.path || found?.expanded_path || '';
  if (target) {
    return { cwd: target, autoCwd: target, replacedCwd: field.replacedCwd ?? field.cwd };
  }
  if (field.replacedCwd === null) return field;
  return { cwd: field.replacedCwd, autoCwd: field.replacedCwd, replacedCwd: null };
}

/**
 * Matches a working directory against known configured/discovered projects:
 * 1. Exact directory match against `path` or `expanded_path`.
 * 2. Longest directory-prefix match (e.g. `~/projects/foo/sub` -> `foo`).
 */
export function findConfiguredProjectByPath(
  cwd: string,
  configuredProjects: ProjectInfo[],
): ProjectInfo | undefined {
  const normCwd = normalizeComparePath(cwd);
  if (!normCwd) return undefined;

  const exact = configuredProjects.find(
    (p) =>
      (p.path && isSameDir(normCwd, p.path, p.expanded_path)) ||
      (p.expanded_path && isSameDir(normCwd, p.expanded_path, p.path)),
  );
  if (exact) return exact;

  let best: ProjectInfo | undefined;
  let bestLen = -1;
  for (const p of configuredProjects) {
    for (const rawCandidate of [p.path, p.expanded_path]) {
      if (!rawCandidate) continue;
      const cand = normalizeComparePath(rawCandidate);
      if (!cand || cand === '/') continue;
      if (normCwd.startsWith(cand + '/') && cand.length > bestLen) {
        bestLen = cand.length;
        best = p;
      }
    }
  }
  return best;
}

export interface WorkspaceResolvedDefaults {
  project: string;
  cwd: string;
}

/**
 * Resolves the default project and working directory for new root sessions in a workspace:
 * 1. Explicit `default_project` / `default_cwd` configured on the workspace take precedence
 *    (and never fall back to `workspace.name` once either explicit field is set).
 *    - `default_project` alone resolves its directory from `configuredProjects` if known.
 *    - `default_cwd` alone infers the project from `configuredProjects` if the path matches.
 * 2. When neither explicit field is set, falls back to matching `workspace.name` against
 *    `configuredProjects` (preserving prior behavior).
 */
export function resolveWorkspaceDefaults(
  workspace: Workspace | null | undefined,
  configuredProjects: ProjectInfo[],
): WorkspaceResolvedDefaults {
  if (!workspace) return { project: '', cwd: '' };

  const explicitProject = (workspace.default_project || '').trim();
  const explicitCwd = (workspace.default_cwd || '').trim();

  if (explicitProject || explicitCwd) {
    let project = explicitProject;
    let cwd = explicitCwd;

    if (project && !cwd) {
      const matched = findConfiguredProject(project, configuredProjects);
      if (matched) {
        cwd = matched.path || matched.expanded_path || '';
      }
    } else if (cwd && !project) {
      const matched = findConfiguredProjectByPath(cwd, configuredProjects);
      if (matched) {
        project = matched.name;
      }
    }

    return { project, cwd };
  }

  const wsMatch = findConfiguredProject(workspace.name || '', configuredProjects);
  if (wsMatch) {
    return {
      project: wsMatch.name,
      cwd: wsMatch.path || wsMatch.expanded_path || '',
    };
  }

  return { project: '', cwd: '' };
}
