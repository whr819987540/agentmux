import { describe, expect, it, vi } from 'vitest';
import { checkAuth, clearStoredToken, getStoredToken, setStoredToken } from '../api';
import type { Preferences, Profile, TreeNode, UpdateStatus } from '../types';
import { DEFAULT_PREFERENCES } from '../stores/app.svelte';
import { DEFAULT_SHORTCUTS } from './shortcuts';
import {
  areShortcutMapsEqual,
  canReparentNode,
  classifyDesktopUpdateBadge,
  classifyServerUpdateBadge,
  classifyServerUpdateModalView,
  collapsedItemKey,
  collectExcludedReparentSets,
  createSidebarResizeController,
  diffPreferences,
  filterReparentCandidates,
  formatDesktopCheckUpdateToast,
  normalizeDefaultAgyProfile,
  resolveDeriveProfileSelection,
  saveSettingsChanges,
  type DesktopUpdateSnapshot,
} from './modalsTreeHelpers';

function makeNode(overrides: Partial<TreeNode> = {}): TreeNode {
  return {
    node_key: 'tmux:$1:100',
    kind: 'live',
    agent_type: 'agy',
    profile_id: 'agy',
    profile_color: '#1565C0',
    title: 'session',
    project: 'agentmux',
    project_color: '#1565C0',
    cwd: '/tmp/work',
    state: 'idle',
    unread_done: false,
    children: [],
    ...overrides,
  };
}

function makePrefs(overrides: Partial<Preferences> = {}): Preferences {
  return {
    ...DEFAULT_PREFERENCES,
    shortcuts: { ...DEFAULT_SHORTCUTS },
    ...overrides,
  };
}

const AGY_PROFILES: Profile[] = [
  { id: 'agy', label: 'agy', color: '#1565C0', agent_type: 'agy' },
  { id: 'agy2', label: 'agy2', color: '#2E7D32', agent_type: 'agy' },
];

describe('H-06: collapsedItemKey', () => {
  it('produces distinct keys for two collapsed sessions sharing the same av_session_id and node_key', () => {
    const a = makeNode({
      node_key: 'av:antigravity-cli:shared-1',
      av_session_id: 'antigravity-cli:shared-1',
      tmux_session_id: '$1',
      tmux_created_at: 1000,
    });
    const b = makeNode({
      node_key: 'av:antigravity-cli:shared-1',
      av_session_id: 'antigravity-cli:shared-1',
      tmux_session_id: '$2',
      tmux_created_at: 1005,
    });

    const keyA = collapsedItemKey(a);
    const keyB = collapsedItemKey(b);
    expect(keyA).toBe('tmux:$1:1000');
    expect(keyB).toBe('tmux:$2:1005');
    expect(keyA).not.toBe(keyB);
  });

  it('uses tmux_session_id even without tmux_created_at and falls back to node_key when tmux_session_id is missing', () => {
    const withTmuxOnly = makeNode({
      node_key: 'av:antigravity-cli:shared-1',
      tmux_session_id: '$7',
      tmux_created_at: undefined,
    });
    const withoutTmux = makeNode({
      node_key: 'av:antigravity-cli:ghost-only',
      tmux_session_id: '',
    });

    expect(collapsedItemKey(withTmuxOnly)).toBe('tmux:$7');
    expect(collapsedItemKey(withoutTmux)).toBe('av:antigravity-cli:ghost-only');
  });

  it('disambiguates reused tmux_session_id when tmux_created_at differs', () => {
    const older = makeNode({ node_key: 'av:a', tmux_session_id: '$1', tmux_created_at: 100 });
    const newer = makeNode({ node_key: 'av:b', tmux_session_id: '$1', tmux_created_at: 200 });
    expect(collapsedItemKey(older)).not.toBe(collapsedItemKey(newer));
  });
});

describe('M-08 / L-19: canReparentNode', () => {
  it('allows only agy and claude nodes', () => {
    expect(canReparentNode(makeNode({ agent_type: 'agy' }))).toBe(true);
    expect(canReparentNode(makeNode({ agent_type: 'claude' }))).toBe(true);
    expect(canReparentNode(makeNode({ agent_type: 'shell' }))).toBe(false);
    expect(canReparentNode(makeNode({ agent_type: 'other' }))).toBe(false);
    expect(canReparentNode(makeNode({ agent_type: '' }))).toBe(false);
    expect(canReparentNode(null)).toBe(false);
    expect(canReparentNode(undefined)).toBe(false);
  });
});

describe('M-14: AGY vs Claude profile separation helpers', () => {
  it('switches cleanly between AGY profiles, Claude, and Shell while remembering last AGY profile', () => {
    const toAgy2 = resolveDeriveProfileSelection('agy2', 'agy', AGY_PROFILES);
    expect(toAgy2).toEqual({ agentType: 'agy', profileId: 'agy2', lastAgyProfileId: 'agy2' });

    const toClaude = resolveDeriveProfileSelection('claude', toAgy2.lastAgyProfileId, AGY_PROFILES);
    expect(toClaude).toEqual({
      agentType: 'claude',
      profileId: 'claude',
      lastAgyProfileId: 'agy2',
    });

    const toShell = resolveDeriveProfileSelection('shell', toClaude.lastAgyProfileId, AGY_PROFILES);
    expect(toShell).toEqual({
      agentType: 'shell',
      profileId: '',
      lastAgyProfileId: 'agy2',
    });

    const backToAgyDefault = resolveDeriveProfileSelection('', toShell.lastAgyProfileId, AGY_PROFILES);
    expect(backToAgyDefault).toEqual({
      agentType: 'agy',
      profileId: 'agy2',
      lastAgyProfileId: 'agy2',
    });

    const backToAgy1 = resolveDeriveProfileSelection('agy', toShell.lastAgyProfileId, AGY_PROFILES);
    expect(backToAgy1).toEqual({
      agentType: 'agy',
      profileId: 'agy',
      lastAgyProfileId: 'agy',
    });
  });

  it('normalizes stale non-AGY default_profile (like claude) to first AGY profile', () => {
    expect(normalizeDefaultAgyProfile('claude', AGY_PROFILES)).toBe('agy');
    expect(normalizeDefaultAgyProfile('', AGY_PROFILES)).toBe('agy');
    expect(normalizeDefaultAgyProfile('nonexistent', AGY_PROFILES)).toBe('agy');
    expect(normalizeDefaultAgyProfile('agy2', AGY_PROFILES)).toBe('agy2');
    expect(normalizeDefaultAgyProfile('claude', [])).toBe('agy');
    expect(normalizeDefaultAgyProfile('agy3', [])).toBe('agy3');
  });
});

describe('L-09: UpdateModal & SettingsModal update state classification', () => {
  it('never classifies error, checking, idle, or checkingUpdates=true as up_to_date in UpdateModal', () => {
    expect(classifyServerUpdateModalView(null, false)).toBe('none');
    expect(classifyServerUpdateModalView({ state: 'idle', update_available: false }, false)).toBe(
      'idle',
    );
    expect(classifyServerUpdateModalView({ state: 'idle', update_available: false }, true)).toBe(
      'checking',
    );
    expect(
      classifyServerUpdateModalView({ state: 'checking', update_available: false }, false),
    ).toBe('checking');
    expect(classifyServerUpdateModalView({ state: 'error', update_available: false }, false)).toBe(
      'error',
    );
    expect(
      classifyServerUpdateModalView({ state: 'up_to_date', update_available: false }, true),
    ).toBe('checking');
    expect(
      classifyServerUpdateModalView({ state: 'up_to_date', update_available: false }, false),
    ).toBe('up_to_date');
    expect(
      classifyServerUpdateModalView({ state: 'available', update_available: true }, false),
    ).toBe('available');
  });

  it('classifies server update badge without false up-to-date on error or checking', () => {
    const base: Pick<UpdateStatus, 'state' | 'update_available' | 'latest_version' | 'last_error'> =
      {
        state: 'up_to_date',
        update_available: false,
      };
    expect(classifyServerUpdateBadge(base, false, false, false)).toEqual({
      variant: 'ok',
      label: '已是最新',
    });
    expect(classifyServerUpdateBadge(base, true, false, false)).toEqual({
      variant: 'checking',
      label: '检查中...',
    });
    expect(
      classifyServerUpdateBadge(
        { state: 'error', update_available: false, last_error: 'timeout' },
        false,
        false,
        false,
      ),
    ).toEqual({
      variant: 'error',
      label: '检查失败',
      title: 'timeout',
    });
    expect(
      classifyServerUpdateBadge(
        { state: 'downloading', update_available: true, latest_version: 'v0.3.0' },
        false,
        true,
        true,
      ),
    ).toEqual({
      variant: 'available',
      label: '更新中...',
    });
    expect(
      classifyServerUpdateBadge({ state: 'idle', update_available: false }, false, false, false),
    ).toBeNull();
  });

  it('classifies desktop update badge and check-update toast for all UpdatePhase values', () => {
    const phases: Array<[DesktopUpdateSnapshot, string | null]> = [
      [
        { phase: 'available', update_available: true, latest_version: 'v0.3.0', current_version: 'v0.2.8' },
        '发现桌面客户端新版本 v0.3.0',
      ],
      [
        { phase: 'error', update_available: false, last_error: 'GitHub rate limit', current_version: 'v0.2.8' },
        '检查桌面客户端更新失败: GitHub rate limit',
      ],
      [
        { phase: 'error', update_available: false, last_error: null, current_version: 'v0.2.8' },
        '检查桌面客户端更新失败: 未知错误',
      ],
      [
        { phase: 'checking', update_available: false, current_version: 'v0.2.8' },
        '正在检查桌面客户端更新，请稍候...',
      ],
      [
        { phase: 'up_to_date', update_available: false, current_version: 'v0.2.8' },
        '桌面客户端已是最新版本 (v0.2.8)',
      ],
      [
        { phase: 'idle', update_available: false, current_version: 'v0.2.8' },
        null,
      ],
      [
        { phase: 'downloading', update_available: true, latest_version: 'v0.3.0', current_version: 'v0.2.8' },
        '桌面客户端正在更新中，请在更新窗口查看进度',
      ],
      [
        { phase: 'verifying', update_available: true, latest_version: 'v0.3.0', current_version: 'v0.2.8' },
        '桌面客户端正在更新中，请在更新窗口查看进度',
      ],
      [
        { phase: 'installing', update_available: true, latest_version: 'v0.3.0', current_version: 'v0.2.8' },
        '桌面客户端正在更新中，请在更新窗口查看进度',
      ],
    ];

    for (const [snap, expectedToast] of phases) {
      expect(formatDesktopCheckUpdateToast(snap)).toBe(expectedToast);
    }

    expect(classifyDesktopUpdateBadge({ phase: 'error', last_error: 'boom' }, false)).toEqual({
      variant: 'error',
      label: '检查失败',
      title: 'boom',
    });
    expect(classifyDesktopUpdateBadge({ phase: 'checking' }, false)).toEqual({
      variant: 'checking',
      label: '检查中...',
    });
    expect(classifyDesktopUpdateBadge({ phase: 'idle' }, false)).toBeNull();
    expect(classifyDesktopUpdateBadge({ phase: 'up_to_date', update_available: false }, false)).toEqual({
      variant: 'ok',
      label: '已是最新',
    });
    expect(classifyDesktopUpdateBadge({ phase: 'up_to_date', update_available: false }, true)).toEqual({
      variant: 'checking',
      label: '检查中...',
    });
  });
});

describe('L-14: diffPreferences minimal patch', () => {
  it('returns empty object when no fields changed', () => {
    const baseline = makePrefs();
    const draft = makePrefs();
    expect(diffPreferences(baseline, draft)).toEqual({});
    expect(areShortcutMapsEqual(baseline.shortcuts, draft.shortcuts)).toBe(true);
  });

  it('includes only changed scalar fields and excludes untouched theme and skipped_update_version', () => {
    const baseline = makePrefs({
      theme: 'dark',
      skipped_update_version: 'v0.2.9',
      notify_on_done: true,
      font_size: 14,
    });
    const draft = makePrefs({
      theme: 'dark',
      skipped_update_version: 'v0.2.9',
      notify_on_done: false,
      font_size: 16,
    });

    const patch = diffPreferences(baseline, draft);
    expect(patch).toEqual({
      notify_on_done: false,
      font_size: 16,
    });
    expect('theme' in patch).toBe(false);
    expect('skipped_update_version' in patch).toBe(false);
    expect('shortcuts' in patch).toBe(false);
  });

  it('includes shortcuts only when shortcut values actually differ', () => {
    const baseline = makePrefs();
    const sameShortcutsDraft = makePrefs({
      shortcuts: { ...DEFAULT_SHORTCUTS },
    });
    expect(diffPreferences(baseline, sameShortcutsDraft)).toEqual({});

    const changedShortcutsDraft = makePrefs({
      shortcuts: { ...DEFAULT_SHORTCUTS, jump_urgent: 'Alt+J' },
    });
    const patch = diffPreferences(baseline, changedShortcutsDraft);
    expect(Object.keys(patch)).toEqual(['shortcuts']);
    expect(patch.shortcuts?.jump_urgent).toBe('Alt+J');
  });
});

describe('L-14: filterReparentCandidates', () => {
  it('excludes target itself, all descendants, and duplicate av_session_id nodes while preserving ancestors and siblings', () => {
    const grandChild = makeNode({
      node_key: 'av:antigravity-cli:gc-1',
      av_session_id: 'antigravity-cli:gc-1',
      tmux_session_id: '$3',
      title: 'grandchild',
    });
    const child = makeNode({
      node_key: 'av:antigravity-cli:c-1',
      av_session_id: 'antigravity-cli:c-1',
      tmux_session_id: '$2',
      title: 'child',
      children: [grandChild],
    });
    const target = makeNode({
      node_key: 'av:antigravity-cli:target',
      av_session_id: 'antigravity-cli:target',
      tmux_session_id: '$1',
      title: 'target',
      children: [child],
    });
    const sibling = makeNode({
      node_key: 'av:antigravity-cli:sibling',
      av_session_id: 'antigravity-cli:sibling',
      tmux_session_id: '$4',
      title: 'sibling',
    });
    const ancestor = makeNode({
      node_key: 'av:antigravity-cli:ancestor',
      av_session_id: 'antigravity-cli:ancestor',
      tmux_session_id: '$0',
      title: 'ancestor',
      children: [target, sibling],
    });

    // Duplicate of target sharing same av_session_id with a different tmux session & node_key
    const dupOfTarget = makeNode({
      node_key: 'tmux:$5:500',
      av_session_id: 'antigravity-cli:target',
      tmux_session_id: '$5',
      title: 'dup-target',
    });
    // Duplicate of grandchild sharing same av_session_id, with its own child
    const childOfDup = makeNode({
      node_key: 'av:antigravity-cli:under-dup',
      av_session_id: 'antigravity-cli:under-dup',
      tmux_session_id: '$7',
      title: 'under-dup',
    });
    const dupOfGrandChild = makeNode({
      node_key: 'tmux:$6:600',
      av_session_id: 'antigravity-cli:gc-1',
      tmux_session_id: '$6',
      title: 'dup-grandchild',
      children: [childOfDup],
    });

    const unrelated = makeNode({
      node_key: 'av:antigravity-cli:unrelated',
      av_session_id: 'antigravity-cli:unrelated',
      tmux_session_id: '$8',
      title: 'unrelated',
    });
    const noAvNode = makeNode({
      node_key: 'tmux:$9:900',
      av_session_id: undefined,
      tmux_session_id: '$9',
      title: 'no-av',
    });

    const roots = [ancestor, dupOfTarget, dupOfGrandChild, unrelated, noAvNode];

    const candidates = filterReparentCandidates(roots, target);
    expect(candidates.map((n) => n.node_key)).toEqual([
      'av:antigravity-cli:ancestor',
      'av:antigravity-cli:sibling',
      'av:antigravity-cli:unrelated',
    ]);

    // Also works if caller passed a shallow copy of target without populated children!
    const shallowTarget: TreeNode = { ...target, children: [] };
    const candidatesFromShallow = filterReparentCandidates(roots, shallowTarget);
    expect(candidatesFromShallow.map((n) => n.node_key)).toEqual([
      'av:antigravity-cli:ancestor',
      'av:antigravity-cli:sibling',
      'av:antigravity-cli:unrelated',
    ]);

    const excluded = collectExcludedReparentSets(roots, shallowTarget);
    expect(excluded.avIds.has('antigravity-cli:target')).toBe(true);
    expect(excluded.avIds.has('antigravity-cli:c-1')).toBe(true);
    expect(excluded.avIds.has('antigravity-cli:gc-1')).toBe(true);
    expect(excluded.avIds.has('antigravity-cli:under-dup')).toBe(true);
    expect(excluded.avIds.has('antigravity-cli:ancestor')).toBe(false);
  });

  it('excludes target matched by tmux_session_id even if node_key upgraded', () => {
    const child = makeNode({
      node_key: 'av:antigravity-cli:child',
      av_session_id: 'antigravity-cli:child',
      tmux_session_id: '$2',
    });
    const liveInTree = makeNode({
      node_key: 'av:antigravity-cli:live',
      av_session_id: 'antigravity-cli:live',
      tmux_session_id: '$1',
      children: [child],
    });
    const staleTarget = makeNode({
      node_key: 'tmux:$1:100',
      av_session_id: undefined,
      tmux_session_id: '$1',
      children: [],
    });
    const other = makeNode({
      node_key: 'av:antigravity-cli:other',
      av_session_id: 'antigravity-cli:other',
      tmux_session_id: '$9',
    });

    const candidates = filterReparentCandidates([liveInTree, other], staleTarget);
    expect(candidates.map((n) => n.node_key)).toEqual(['av:antigravity-cli:other']);
  });
});

describe('L-10: createSidebarResizeController', () => {
  it('cleans up window listeners and restores body cursor/userSelect when stopped mid-drag (unmount/collapse)', () => {
    document.body.style.cursor = '';
    document.body.style.userSelect = '';

    const onResizeWidth = vi.fn();
    const resizingStates: boolean[] = [];
    const controller = createSidebarResizeController({
      onResizeWidth,
      onResizingChange: (active) => resizingStates.push(active),
    });

    const preventDefault = vi.fn();
    controller.start({ preventDefault });
    expect(preventDefault).toHaveBeenCalledTimes(1);
    expect(controller.isResizing()).toBe(true);
    expect(document.body.style.cursor).toBe('col-resize');
    expect(document.body.style.userSelect).toBe('none');

    // Drag moves clamp to [230, 520] after subtracting 52px rail
    window.dispatchEvent(new MouseEvent('mousemove', { clientX: 352 }));
    expect(onResizeWidth).toHaveBeenLastCalledWith(300);
    window.dispatchEvent(new MouseEvent('mousemove', { clientX: 100 }));
    expect(onResizeWidth).toHaveBeenLastCalledWith(230);
    window.dispatchEvent(new MouseEvent('mousemove', { clientX: 900 }));
    expect(onResizeWidth).toHaveBeenLastCalledWith(520);

    // Simulate unmount or collapse mid-drag (no mouseup!)
    controller.stop();
    expect(controller.isResizing()).toBe(false);
    expect(document.body.style.cursor).toBe('');
    expect(document.body.style.userSelect).toBe('');
    expect(resizingStates).toEqual([true, false]);

    // Subsequent mousemove must NOT fire leaked listener
    window.dispatchEvent(new MouseEvent('mousemove', { clientX: 400 }));
    expect(onResizeWidth).toHaveBeenCalledTimes(3);

    // Stopping again is idempotent
    controller.stop();
    expect(resizingStates).toEqual([true, false]);
  });

  it('stops cleanly on mouseup and window blur, and avoids leaking listeners on re-entrant start', () => {
    const onResizeWidth = vi.fn();
    const controller = createSidebarResizeController({ onResizeWidth });

    controller.start();
    controller.start(); // re-entrant start cleans up previous listeners first
    window.dispatchEvent(new MouseEvent('mousemove', { clientX: 352 }));
    expect(onResizeWidth).toHaveBeenCalledTimes(1);

    window.dispatchEvent(new MouseEvent('mouseup'));
    expect(controller.isResizing()).toBe(false);
    expect(document.body.style.cursor).toBe('');

    controller.start();
    expect(controller.isResizing()).toBe(true);
    window.dispatchEvent(new Event('blur'));
    expect(controller.isResizing()).toBe(false);
    expect(document.body.style.cursor).toBe('');
  });
});

describe('L-14: saveSettingsChanges token verification gate & minimal diff', () => {
  it('blocks invalid token via checkAuth without overwriting stored token or calling savePreferences', async () => {
    clearStoredToken();
    setStoredToken('existing-valid-token');
    const savePreferences = vi.fn().mockResolvedValue(undefined);
    const connectSSE = vi.fn();
    const fetchSpy = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(new Response(JSON.stringify({ error: 'unauthorized' }), { status: 401 }));

    const baseline = makePrefs();
    const draft = makePrefs({ notify_on_done: false });

    const res = await saveSettingsChanges({
      baseline,
      draft,
      agyProfiles: AGY_PROFILES,
      localToken: 'bad-token',
      getStoredToken,
      setStoredToken,
      checkAuth,
      connectSSE,
      savePreferences,
    });

    expect(res).toEqual({ ok: false, error: '访问令牌无效，已保留原有本地凭证' });
    expect(fetchSpy).toHaveBeenCalledTimes(1);
    expect(getStoredToken()).toBe('existing-valid-token');
    expect(connectSSE).not.toHaveBeenCalled();
    expect(savePreferences).not.toHaveBeenCalled();
    fetchSpy.mockRestore();
  });

  it('keeps stored token intact when checkAuth throws a network error', async () => {
    setStoredToken('existing-valid-token');
    const savePreferences = vi.fn().mockResolvedValue(undefined);
    const connectSSE = vi.fn();
    const fetchSpy = vi
      .spyOn(globalThis, 'fetch')
      .mockRejectedValueOnce(new Error('network unreachable'));

    const res = await saveSettingsChanges({
      baseline: makePrefs(),
      draft: makePrefs(),
      agyProfiles: AGY_PROFILES,
      localToken: 'another-token',
      getStoredToken,
      setStoredToken,
      checkAuth,
      connectSSE,
      savePreferences,
    });

    expect(res.ok).toBe(false);
    if (!res.ok) {
      expect(res.error).toContain('校验访问令牌失败');
      expect(res.error).toContain('network unreachable');
    }
    expect(getStoredToken()).toBe('existing-valid-token');
    expect(connectSSE).not.toHaveBeenCalled();
    expect(savePreferences).not.toHaveBeenCalled();
    fetchSpy.mockRestore();
  });

  it('blocks clearing an existing token without overwriting stored token', async () => {
    setStoredToken('existing-valid-token');
    const checkAuthSpy = vi.fn();
    const savePreferences = vi.fn();
    const connectSSE = vi.fn();

    const res = await saveSettingsChanges({
      baseline: makePrefs(),
      draft: makePrefs(),
      agyProfiles: AGY_PROFILES,
      localToken: '   ',
      getStoredToken,
      setStoredToken,
      checkAuth: checkAuthSpy,
      connectSSE,
      savePreferences,
    });

    expect(res.ok).toBe(false);
    if (!res.ok) {
      expect(res.error).toContain('访问令牌不能为空');
    }
    expect(getStoredToken()).toBe('existing-valid-token');
    expect(checkAuthSpy).not.toHaveBeenCalled();
    expect(connectSSE).not.toHaveBeenCalled();
    expect(savePreferences).not.toHaveBeenCalled();
  });

  it('updates token only after checkAuth returns true and saves minimal preference diff excluding untouched theme/skipped_update_version', async () => {
    setStoredToken('old-token');
    const callOrder: string[] = [];
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation(async () => {
      callOrder.push('checkAuth');
      return new Response(JSON.stringify({ authenticated: true }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      });
    });

    const savePreferences = vi.fn(async () => {
      callOrder.push('savePreferences');
    });
    const onTokenUpdated = vi.fn(() => {
      callOrder.push('onTokenUpdated');
    });
    const connectSSE = vi.fn(() => {
      callOrder.push('connectSSE');
    });
    const trackedSetToken = (tok: string) => {
      callOrder.push(`setStoredToken:${tok}`);
      setStoredToken(tok);
    };

    const baseline = makePrefs({
      theme: 'dark',
      skipped_update_version: 'v0.2.9',
      default_profile: 'claude', // stale value from before M-14
      notify_on_done: true,
    });
    const draft = makePrefs({
      theme: 'dark',
      skipped_update_version: 'v0.2.9',
      default_profile: 'claude',
      notify_on_done: false,
    });

    const res = await saveSettingsChanges({
      baseline,
      draft,
      agyProfiles: AGY_PROFILES,
      localToken: '  new-valid-token  ',
      getStoredToken,
      setStoredToken: trackedSetToken,
      checkAuth,
      onTokenUpdated,
      connectSSE,
      savePreferences,
    });

    expect(res).toEqual({
      ok: true,
      tokenUpdated: true,
      patch: { default_profile: 'agy', notify_on_done: false },
    });
    expect(callOrder).toEqual([
      'checkAuth',
      'setStoredToken:new-valid-token',
      'onTokenUpdated',
      'connectSSE',
      'savePreferences',
    ]);
    expect(getStoredToken()).toBe('new-valid-token');
    expect(savePreferences).toHaveBeenCalledWith({
      default_profile: 'agy',
      notify_on_done: false,
    });
    fetchSpy.mockRestore();
  });

  it('skips savePreferences when nothing changed', async () => {
    setStoredToken('same-token');
    const checkAuthSpy = vi.fn();
    const savePreferences = vi.fn();
    const connectSSE = vi.fn();

    const res = await saveSettingsChanges({
      baseline: makePrefs({ default_profile: 'agy' }),
      draft: makePrefs({ default_profile: 'agy' }),
      agyProfiles: AGY_PROFILES,
      localToken: 'same-token',
      getStoredToken,
      setStoredToken,
      checkAuth: checkAuthSpy,
      connectSSE,
      savePreferences,
    });

    expect(res).toEqual({ ok: true, tokenUpdated: false, patch: {} });
    expect(checkAuthSpy).not.toHaveBeenCalled();
    expect(connectSSE).not.toHaveBeenCalled();
    expect(savePreferences).not.toHaveBeenCalled();
  });
});
