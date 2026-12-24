import { describe, expect, it } from 'vitest';
import type { Profile, RecoverableSession } from '../types';
import {
  RECOVERY_SCOPE_NOTE,
  buildRestoreRequest,
  describeRestore,
  describeRestoreWarning,
  needsProfileChoice,
  profilesForSession,
  recoverableSetKey,
  restoreKindLabel,
  shouldShowRecoveryBanner,
  summarizeRestoreResult,
} from './recoveryHelpers';

const PROFILES: Profile[] = [
  { id: 'agy', label: 'agy', color: '#1565C0', agent_type: 'agy' },
  { id: 'agy2', label: 'agy2', color: '#E65100', agent_type: 'agy' },
  { id: 'claude', label: 'claude', color: '#D97706', agent_type: 'claude' },
];

function session(overrides: Partial<RecoverableSession> = {}): RecoverableSession {
  return {
    id: 1,
    tmux_session_id: '$3',
    tmux_created_at: 1797216389,
    session_name: 'proj-1',
    project: 'proj',
    cwd: '/home/u/proj',
    agent_type: 'agy',
    profile_id: 'agy2',
    profile_detected: true,
    av_session_id: 'antigravity-cli:cid-1',
    raw_cid: 'cid-1',
    hidden: false,
    launch_command: "agy2 -i '实现登录页'",
    restore_kind: 'resume',
    restore_command: "agy2 --resume 'cid-1'",
    first_seen_at: '2026-12-13T10:00:00.000Z',
    last_seen_at: '2026-12-13T11:00:00.000Z',
    lost_at: '2026-12-13T11:00:02.000Z',
    ...overrides,
  };
}

describe('recovery banner', () => {
  it('shows while sessions are recoverable and the current set was not dismissed', () => {
    const list = [session({ id: 7 }), session({ id: 3 })];
    expect(recoverableSetKey(list)).toBe('3,7');
    expect(shouldShowRecoveryBanner(list, '')).toBe(true);
    expect(shouldShowRecoveryBanner(list, '3,7')).toBe(false);
    expect(shouldShowRecoveryBanner([], '')).toBe(false);
    expect(shouldShowRecoveryBanner(undefined, '')).toBe(false);
  });

  it('comes back when a new session is lost after dismissing', () => {
    const dismissed = recoverableSetKey([session({ id: 3 })]);
    expect(shouldShowRecoveryBanner([session({ id: 3 }), session({ id: 9 })], dismissed)).toBe(
      true,
    );
  });

  it('states that only the agent pane is restored', () => {
    expect(RECOVERY_SCOPE_NOTE).toContain('只恢复 Agent 所在的 pane');
    expect(RECOVERY_SCOPE_NOTE).toContain('滚动历史不会恢复');
    expect(RECOVERY_SCOPE_NOTE).toContain('不会重新执行');
  });
});

describe('restore descriptions', () => {
  it('shows the resume command for agents, never the original command', () => {
    const s = session();
    expect(describeRestore(s)).toBe("agy2 --resume 'cid-1'");
    expect(describeRestore(s)).not.toContain('实现登录页');
    expect(restoreKindLabel('resume')).toBe('接回对话');
  });

  it('describes shells as a fresh shell in the recorded cwd', () => {
    const s = session({
      agent_type: 'other',
      restore_kind: 'shell',
      restore_command: '',
      launch_command: 'sleep 1000',
      cwd: '/srv/work',
    });
    expect(describeRestore(s)).toBe('在 /srv/work 新开 Shell');
    expect(describeRestore(s)).not.toContain('sleep');
    expect(restoreKindLabel('shell')).toBe('新开 Shell');
  });

  it('explains agents without a conversation ID start without the initial prompt', () => {
    const s = session({ restore_kind: 'fresh_agent', restore_command: 'agy2', raw_cid: '' });
    expect(describeRestore(s)).toContain('agy2');
    expect(describeRestore(s)).toContain('不带初始提示词');
    expect(restoreKindLabel('fresh_agent')).toBe('重新启动 Agent');
  });
});

describe('account choice', () => {
  it('offers only accounts of the same agent type', () => {
    expect(profilesForSession(session(), PROFILES).map((p) => p.id)).toEqual(['agy', 'agy2']);
    expect(profilesForSession(session({ agent_type: 'claude' }), PROFILES).map((p) => p.id)).toEqual(
      ['claude'],
    );
    expect(profilesForSession(session({ agent_type: 'shell' }), PROFILES)).toEqual([]);
  });

  it('asks only for AGY sessions whose account is undetected or no longer configured', () => {
    expect(needsProfileChoice(session(), PROFILES)).toBe(false);
    expect(needsProfileChoice(session({ profile_detected: false, profile_id: 'agy' }), PROFILES)).toBe(
      true,
    );
    expect(needsProfileChoice(session({ profile_id: 'agy9' }), PROFILES)).toBe(true);
    expect(needsProfileChoice(session({ agent_type: 'claude', profile_id: 'claude', profile_detected: false }), PROFILES)).toBe(false);
    expect(
      needsProfileChoice(session({ restore_kind: 'shell', agent_type: 'shell', profile_detected: false }), PROFILES),
    ).toBe(false);
  });
});

describe('buildRestoreRequest', () => {
  const list = [session({ id: 1 }), session({ id: 2, profile_id: 'agy', profile_detected: false }), session({ id: 3, agent_type: 'shell', restore_kind: 'shell', profile_id: '' })];

  it('restores the selected sessions in list order and sends only changed accounts', () => {
    const req = buildRestoreRequest(list, [3, 2], { 1: 'agy2', 2: 'agy2', 3: '' });
    expect(req).toEqual({ ids: [2, 3], profiles: { '2': 'agy2' } });
  });

  it('leaves unchanged accounts to the server so it can resolve them on disk', () => {
    expect(buildRestoreRequest(list, [1, 2], { 1: 'agy2', 2: 'agy' })).toEqual({ ids: [1, 2] });
  });

  it('uses all:true for restore-all, keeping account overrides', () => {
    expect(buildRestoreRequest(list, 'all', {})).toEqual({ all: true });
    expect(buildRestoreRequest(list, 'all', { 1: 'agy' })).toEqual({
      all: true,
      profiles: { '1': 'agy' },
    });
  });
});

describe('R4F-17: describeRestoreWarning', () => {
  it('says what each of the server’s warnings means, and points to the details for others', () => {
    // The texts of restoreArchivedSession (internal/server/handlers_archive.go).
    for (const [raw, text] of [
      ['move workspace membership to $7: database is locked', '工作区'],
      ['move notes to $7: database is locked', '孤立笔记'],
      ['move manual order to $7: x', '排序'],
      ['move pending continuation to $7: x', '父会话'],
      ['re-create pending continuation for $7: x', '父会话'],
      ['re-collapse restored session $7: x', '收起'],
      ['record restored session $7: x', '启动信息'],
      ['mark archived session restored: ok=false err=<nil>', '待恢复列表'],
      ['something new', '详情'],
    ]) {
      expect(describeRestoreWarning(raw), raw).toContain(text);
    }
  });
});

describe('summarizeRestoreResult', () => {
  const list = [session({ id: 1, session_name: 'a' }), session({ id: 2, session_name: 'b' })];

  it('reports success and focuses a single restored session', () => {
    const summary = summarizeRestoreResult(
      {
        results: [{ id: 1, ok: true, tmux_session_id: '$9', node_key: 'av:antigravity-cli:cid-1' }],
        restored: 1,
        failed: 0,
      },
      list,
    );
    expect(summary.message).toBe('已恢复 1 个会话');
    expect(summary.failedIds).toEqual([]);
    expect(summary.focusNodeKey).toBe('av:antigravity-cli:cid-1');
    expect(summary.focusTmuxSessionId).toBe('$9');
  });

  it('R4F-17: counts sessions that came back incomplete apart from failures', () => {
    const summary = summarizeRestoreResult(
      {
        results: [
          { id: 1, ok: true, tmux_session_id: '$9', warnings: ['move notes to $9: locked'] },
          { id: 2, ok: true, tmux_session_id: '$10' },
        ],
        restored: 2,
        failed: 0,
      },
      list,
    );
    expect(summary.message).toBe('已恢复 2 个会话；其中 1 个会话有部分信息没有恢复');
    expect(summary.failedIds).toEqual([]);
    expect(summary.warnings).toHaveLength(1);
    expect(summary.warnings[0]).toMatchObject({ id: 1, name: 'a', items: [{ raw: 'move notes to $9: locked' }] });
  });

  it('names failures and still focuses the one session that came back', () => {
    const summary = summarizeRestoreResult(
      {
        results: [
          { id: 1, ok: true, tmux_session_id: '$9' },
          { id: 2, ok: false, error: 'tmux new-session failed' },
        ],
        restored: 1,
        failed: 1,
      },
      list,
    );
    expect(summary.message).toContain('已恢复 1 个会话，1 个失败');
    expect(summary.message).toContain('b: tmux new-session failed');
    expect(summary.failedIds).toEqual([2]);
    expect(summary.focusNodeKey).toBe('');
    expect(summary.focusTmuxSessionId).toBe('$9');
  });

  it('does not focus when several sessions were restored', () => {
    const summary = summarizeRestoreResult(
      {
        results: [
          { id: 1, ok: true, tmux_session_id: '$9' },
          { id: 2, ok: true, tmux_session_id: '$10' },
        ],
        restored: 2,
        failed: 0,
      },
      list,
    );
    expect(summary.message).toBe('已恢复 2 个会话');
    expect(summary.focusTmuxSessionId).toBe('');
  });

  it('handles an empty result', () => {
    expect(summarizeRestoreResult({ results: [], restored: 0, failed: 0 }, list).message).toBe(
      '没有可恢复的会话',
    );
  });
});
