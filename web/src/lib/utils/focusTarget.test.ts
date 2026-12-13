import { describe, expect, it } from 'vitest';
import type { TreeNode } from '../types';
import {
  PENDING_FOCUS_TTL_MS,
  createPendingFocusTarget,
  findFocusTargetNode,
  isPendingFocusTargetExpired,
  parseTmuxNodeKey,
} from './focusTarget';

function node(overrides: Partial<TreeNode>): TreeNode {
  return {
    node_key: 'tmux:$1:100',
    kind: 'live',
    agent_type: 'agy',
    profile_id: 'agy',
    profile_color: '',
    title: '',
    project: '',
    project_color: '',
    cwd: '',
    state: 'idle',
    unread_done: false,
    children: [],
    ...overrides,
  };
}

describe('focusTarget (R2-L-23)', () => {
  it('creates pending targets with a TTL and expires them', () => {
    expect(createPendingFocusTarget('', '')).toBeNull();
    const t = createPendingFocusTarget(' av:x ', ' $3 ', 1_000);
    expect(t).toEqual({ nodeKey: 'av:x', tmuxSessionId: '$3', expiresAt: 1_000 + PENDING_FOCUS_TTL_MS });
    expect(isPendingFocusTargetExpired(t, 1_000)).toBe(false);
    expect(isPendingFocusTargetExpired(t, 1_000 + PENDING_FOCUS_TTL_MS)).toBe(true);
    expect(isPendingFocusTargetExpired(null, 0)).toBe(true);
  });

  it('parses tmux node keys', () => {
    expect(parseTmuxNodeKey('tmux:$12:1700000000')).toEqual({
      tmuxSessionId: '$12',
      createdAt: 1700000000,
    });
    expect(parseTmuxNodeKey('av:antigravity-cli:abc')).toBeNull();
    expect(parseTmuxNodeKey('tmux:$12')).toBeNull();
  });

  it('matches exact keys first, then upgraded tmux keys, then the tmux fallback', () => {
    const upgraded = node({
      node_key: 'av:antigravity-cli:c1',
      av_session_id: 'antigravity-cli:c1',
      tmux_session_id: '$5',
      tmux_created_at: 100,
    });
    const reused = node({ node_key: 'tmux:$7:999', tmux_session_id: '$7', tmux_created_at: 999 });
    const ghost = node({ node_key: 'av:antigravity-cli:g', kind: 'ghost', av_session_id: 'antigravity-cli:g' });
    const exactTarget = node({ node_key: 'av:antigravity-cli:e', tmux_session_id: '$8', tmux_created_at: 1 });
    const roots = [node({ node_key: 'av:root', children: [upgraded, reused] }), ghost, exactTarget];

    // node_key upgraded from tmux:$5:100 to av:... is still found via tmux id + creation time
    expect(findFocusTargetNode(roots, 'tmux:$5:100')).toBe(upgraded);
    // A reused $7 (different creation time) is NOT the old tmux:$7:100 session
    expect(findFocusTargetNode(roots, 'tmux:$7:100')).toBeNull();
    // Explicit tmux fallback for web notifications
    expect(findFocusTargetNode(roots, 'av:antigravity-cli:gone', '$7')).toBe(reused);
    // Exact matches win over the fallback, wherever they are in the tree
    expect(findFocusTargetNode(roots, 'av:antigravity-cli:e', '$5')).toBe(exactTarget);
    expect(findFocusTargetNode(roots, 'antigravity-cli:g')).toBe(ghost);
    // Fallback never matches ghosts
    expect(findFocusTargetNode(roots, '', '$404')).toBeNull();
    expect(findFocusTargetNode(roots, '', '')).toBeNull();
  });
});
