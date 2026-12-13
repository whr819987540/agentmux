import { describe, expect, it } from 'vitest';
import type { ProjectInfo } from '../types';
import { projectForCwd } from './projectMatch';

const PROJECTS: ProjectInfo[] = [
  { name: 'agentmux', path: '~/projects/agentmux', expanded_path: '/home/u/projects/agentmux' },
  { name: 'agentsview', path: '~/projects/agentsview', expanded_path: '/home/u/projects/agentsview/' },
  { name: 'nested', expanded_path: '/home/u/projects/agentmux/web' },
  { name: 'tilde-only', path: '~/projects/other' },
];

describe('projectForCwd', () => {
  it('matches the project containing the cwd, longest prefix first', () => {
    expect(projectForCwd('/home/u/projects/agentsview', PROJECTS)?.name).toBe('agentsview');
    expect(projectForCwd('/home/u/projects/agentsview/src/', PROJECTS)?.name).toBe('agentsview');
    expect(projectForCwd('/home/u/projects/agentmux/internal', PROJECTS)?.name).toBe('agentmux');
    expect(projectForCwd('/home/u/projects/agentmux/web/src', PROJECTS)?.name).toBe('nested');
  });

  it('does not match sibling directories sharing a name prefix or unexpanded paths', () => {
    expect(projectForCwd('/home/u/projects/agentmux-old', PROJECTS)).toBeNull();
    expect(projectForCwd('/home/u/projects/other', PROJECTS)).toBeNull();
    expect(projectForCwd('', PROJECTS)).toBeNull();
    expect(projectForCwd('relative/dir', PROJECTS)).toBeNull();
  });
});
