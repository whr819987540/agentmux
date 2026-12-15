import { describe, expect, it } from 'vitest';
import type { Profile, TreeNode } from '../types';
import {
  buildDefaultReviveCommand,
  buildRevivePayload,
  buildReviveProfileOptions,
  normalizeReviveCid,
  resolveInitialReviveSelection,
  shellQuoteArg,
} from './reviveHelpers';

const AGY_PROFILES: Profile[] = [
  { id: 'agy', label: 'agy', color: '#1565C0', agent_type: 'agy' },
  { id: 'agy2', label: 'agy2', color: '#E65100', agent_type: 'agy' },
  { id: 'agy4', label: 'agy4', color: '#00838F', agent_type: 'agy' },
];

function makeGhost(overrides: Partial<TreeNode> = {}): TreeNode {
  return {
    node_key: 'av:antigravity-cli:da5e2417-9a71-403e-9b0b-95fffd087fd4',
    kind: 'ghost',
    agent_type: 'agy',
    profile_id: 'agy4',
    profile_color: '#00838F',
    profile_detected: true,
    title: 'Cloud Transmission and Simulation Issues',
    project: 'autodl-tmp',
    project_color: '#00838F',
    cwd: '/home/user/projects/autodl-tmp',
    av_session_id: 'antigravity-cli:da5e2417-9a71-403e-9b0b-95fffd087fd4',
    raw_cid: 'da5e2417-9a71-403e-9b0b-95fffd087fd4',
    state: 'ghost',
    unread_done: false,
    children: [],
    ...overrides,
  };
}

describe('reviveHelpers', () => {
  it('quotes unsafe shell arguments while keeping UUIDs unquoted', () => {
    expect(shellQuoteArg('da5e2417-9a71-403e-9b0b-95fffd087fd4')).toBe(
      'da5e2417-9a71-403e-9b0b-95fffd087fd4',
    );
    expect(shellQuoteArg("a b'c")).toBe("'a b'\"'\"'c'");
  });

  it('normalizes legacy prefixes and builds default resume commands', () => {
    expect(normalizeReviveCid('agy', 'av:antigravity-cli:da5e2417')).toBe('da5e2417');
    expect(normalizeReviveCid('claude', 'claude-code:5941ad82-393c')).toBe('5941ad82-393c');

    expect(
      buildDefaultReviveCommand('agy', 'agy4', 'da5e2417-9a71-403e-9b0b-95fffd087fd4'),
    ).toBe('agy4 --resume da5e2417-9a71-403e-9b0b-95fffd087fd4');
    expect(
      buildDefaultReviveCommand('claude', 'claude', 'claude-code:5941ad82-393c'),
    ).toBe('claude --resume 5941ad82-393c');
  });

  it('prefers disk-detected AGY profile over default_profile preference', () => {
    const ghost = makeGhost({ profile_id: 'agy4', profile_detected: true });
    const sel = resolveInitialReviveSelection(ghost, { default_profile: 'agy' }, AGY_PROFILES);
    expect(sel).toEqual({
      agentType: 'agy',
      profileId: 'agy4',
      matchedFromDisk: true,
      defaultCommand: 'agy4 --resume da5e2417-9a71-403e-9b0b-95fffd087fd4',
    });
  });

  it('falls back to user default_profile when local conversations/<cid>.db was not found', () => {
    const ghost = makeGhost({ profile_id: 'agy', profile_detected: false });
    const sel = resolveInitialReviveSelection(ghost, { default_profile: 'agy4' }, AGY_PROFILES);
    expect(sel.profileId).toBe('agy4');
    expect(sel.matchedFromDisk).toBe(false);
    expect(sel.defaultCommand).toBe('agy4 --resume da5e2417-9a71-403e-9b0b-95fffd087fd4');
  });

  it('keeps dynamic disk-detected profile even if not in startup agyProfiles list', () => {
    const ghost = makeGhost({
      profile_id: 'agy5',
      profile_color: '#C62828',
      profile_detected: true,
    });
    const sel = resolveInitialReviveSelection(ghost, { default_profile: 'agy' }, AGY_PROFILES);
    expect(sel.profileId).toBe('agy5');
    expect(sel.matchedFromDisk).toBe(true);

    const options = buildReviveProfileOptions(ghost, AGY_PROFILES);
    expect(options.map((p) => p.id)).toEqual(['agy', 'agy2', 'agy4', 'agy5', 'claude', 'codex']);
  });

  it('selects claude for claude ghost nodes', () => {
    const ghost = makeGhost({
      agent_type: 'claude',
      profile_id: 'claude',
      av_session_id: '5941ad82-393c-4e23-929d-515d71da108e',
      raw_cid: '5941ad82-393c-4e23-929d-515d71da108e',
      profile_detected: false,
    });
    const sel = resolveInitialReviveSelection(ghost, { default_profile: 'agy4' }, AGY_PROFILES);
    expect(sel).toEqual({
      agentType: 'claude',
      profileId: 'claude',
      matchedFromDisk: false,
      defaultCommand: 'claude --resume 5941ad82-393c-4e23-929d-515d71da108e',
    });
  });

  it('selects codex with positional resume command and strips revert-page rollout suffix', () => {
    const threadId = '019d0000-0000-7000-8000-000000000001';
    const rolloutId = '019d0000-0000-7000-8000-000000000099';
    const ghost = makeGhost({
      agent_type: 'codex',
      profile_id: 'codex',
      av_session_id: `codex:${threadId}_${rolloutId}`,
      raw_cid: `${threadId}_${rolloutId}`,
      profile_detected: false,
    });
    const sel = resolveInitialReviveSelection(ghost, { default_profile: 'agy4' }, AGY_PROFILES);
    expect(sel).toEqual({
      agentType: 'codex',
      profileId: 'codex',
      matchedFromDisk: false,
      defaultCommand: `codex resume ${threadId}`,
    });
  });

  it('omits command in ReviveRequest when unchanged from default, and includes it when customized', () => {
    const ghost = makeGhost();
    const defaultPayload = buildRevivePayload({
      node: ghost,
      agentType: 'agy',
      profileId: 'agy4',
      launchMode: 'direct',
      command: 'agy4 --resume da5e2417-9a71-403e-9b0b-95fffd087fd4',
      name: '',
      workspaceId: 'ws-1',
    });
    expect(defaultPayload).toEqual({
      av_session_id: ghost.av_session_id,
      raw_cid: ghost.raw_cid,
      agent_type: 'agy',
      profile_id: 'agy4',
      launch_mode: 'direct',
      cwd: ghost.cwd,
      project: ghost.project,
      workspace_id: 'ws-1',
    });
    expect(defaultPayload.command).toBeUndefined();

    const customPayload = buildRevivePayload({
      node: ghost,
      agentType: 'agy',
      profileId: 'agy4',
      launchMode: 'shell',
      command: 'AGY4_PROXY_PROFILE=none agy4 --resume da5e2417-9a71-403e-9b0b-95fffd087fd4 --model pro',
      name: 'custom-revive',
    });
    expect(customPayload).toEqual({
      av_session_id: ghost.av_session_id,
      raw_cid: ghost.raw_cid,
      agent_type: 'agy',
      profile_id: 'agy4',
      launch_mode: 'shell',
      command: 'AGY4_PROXY_PROFILE=none agy4 --resume da5e2417-9a71-403e-9b0b-95fffd087fd4 --model pro',
      cwd: ghost.cwd,
      project: ghost.project,
      name: 'custom-revive',
    });
  });
});
