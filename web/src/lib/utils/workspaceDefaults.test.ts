import { describe, expect, it } from 'vitest';
import type { ProjectInfo, Workspace } from '../types';
import {
  findConfiguredProject,
  findConfiguredProjectByPath,
  isSameDir,
  normalizeComparePath,
  resolveWorkspaceDefaults,
} from './workspaceDefaults';

const PROJECTS: ProjectInfo[] = [
  {
    name: 'agentmux',
    path: '~/projects/agentmux',
    expanded_path: '/home/u/projects/agentmux',
  },
  {
    name: 'fedlora_sec',
    path: '~/projects/fedlora_sec',
    expanded_path: '/home/u/projects/fedlora_sec',
  },
  {
    name: 'fedlora_sec_sub',
    path: '~/projects/fedlora_sec/sub',
    expanded_path: '/home/u/projects/fedlora_sec/sub',
  },
];

function makeWorkspace(overrides: Partial<Workspace> = {}): Workspace {
  return {
    id: 'ws_1',
    name: 'fedlora',
    color: '#f472b6',
    description: '',
    sort_order: 0,
    members: [],
    created_at: '',
    updated_at: '',
    ...overrides,
  };
}

describe('workspaceDefaults utilities', () => {
  it('normalizes paths while preserving root slash', () => {
    expect(normalizeComparePath('  ~/projects/foo///  ')).toBe('~/projects/foo');
    expect(normalizeComparePath('/')).toBe('/');
    expect(normalizeComparePath('   ')).toBe('');
    expect(isSameDir('~/projects/agentmux/', '~/projects/agentmux')).toBe(true);
    expect(isSameDir('/home/u/projects/agentmux', '~/projects/agentmux', '/home/u/projects/agentmux')).toBe(true);
    expect(isSameDir('', '~/projects/agentmux')).toBe(false);
  });

  it('finds configured projects by exact name or case-insensitive fallback', () => {
    expect(findConfiguredProject('fedlora_sec', PROJECTS)?.name).toBe('fedlora_sec');
    expect(findConfiguredProject('FEDLORA_SEC', PROJECTS)?.name).toBe('fedlora_sec');
    expect(findConfiguredProject('missing', PROJECTS)).toBeUndefined();
  });

  it('matches configured projects by exact path or longest directory prefix', () => {
    expect(findConfiguredProjectByPath('~/projects/fedlora_sec/', PROJECTS)?.name).toBe('fedlora_sec');
    expect(findConfiguredProjectByPath('/home/u/projects/fedlora_sec/exp/run1', PROJECTS)?.name).toBe(
      'fedlora_sec',
    );
    expect(findConfiguredProjectByPath('~/projects/fedlora_sec/sub/deep', PROJECTS)?.name).toBe(
      'fedlora_sec_sub',
    );
    expect(findConfiguredProjectByPath('~/projects/fedlora_sec_other', PROJECTS)).toBeUndefined();
    expect(findConfiguredProjectByPath('/tmp/scratch', PROJECTS)).toBeUndefined();
  });

  it('resolves explicit default_project and default_cwd verbatim', () => {
    const ws = makeWorkspace({
      name: 'fedlora',
      default_project: 'fedlora_sec',
      default_cwd: '~/projects/fedlora_sec/experiments',
    });
    expect(resolveWorkspaceDefaults(ws, PROJECTS)).toEqual({
      project: 'fedlora_sec',
      cwd: '~/projects/fedlora_sec/experiments',
    });
  });

  it('resolves cwd from configuredProjects when only default_project is set', () => {
    const ws = makeWorkspace({
      name: 'fedlora',
      default_project: 'fedlora_sec',
      default_cwd: '',
    });
    expect(resolveWorkspaceDefaults(ws, PROJECTS)).toEqual({
      project: 'fedlora_sec',
      cwd: '~/projects/fedlora_sec',
    });
  });

  it('infers project from configuredProjects when only default_cwd is set', () => {
    const ws = makeWorkspace({
      name: 'fedlora',
      default_project: '',
      default_cwd: '~/projects/fedlora_sec',
    });
    expect(resolveWorkspaceDefaults(ws, PROJECTS)).toEqual({
      project: 'fedlora_sec',
      cwd: '~/projects/fedlora_sec',
    });

    const subWs = makeWorkspace({
      name: 'fedlora',
      default_cwd: '/home/u/projects/fedlora_sec/runs',
    });
    expect(resolveWorkspaceDefaults(subWs, PROJECTS)).toEqual({
      project: 'fedlora_sec',
      cwd: '/home/u/projects/fedlora_sec/runs',
    });
  });

  it('does not fall back to workspace name when explicit default_cwd is set to an unmatched directory', () => {
    const ws = makeWorkspace({
      name: 'agentmux',
      default_project: '',
      default_cwd: '/tmp/sandbox',
    });
    expect(resolveWorkspaceDefaults(ws, PROJECTS)).toEqual({
      project: '',
      cwd: '/tmp/sandbox',
    });
  });

  it('falls back to matching workspace.name when neither default_project nor default_cwd is configured', () => {
    expect(resolveWorkspaceDefaults(makeWorkspace({ name: 'agentmux' }), PROJECTS)).toEqual({
      project: 'agentmux',
      cwd: '~/projects/agentmux',
    });
    expect(resolveWorkspaceDefaults(makeWorkspace({ name: 'fedlora' }), PROJECTS)).toEqual({
      project: '',
      cwd: '',
    });
    expect(resolveWorkspaceDefaults(null, PROJECTS)).toEqual({
      project: '',
      cwd: '',
    });
  });
});
