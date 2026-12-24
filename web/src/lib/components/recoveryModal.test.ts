import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { DEFAULT_PREFERENCES, appStore } from '../stores/app.svelte';
import type { RecoverableSession, TreeResponse } from '../types';
import { diffPreferences } from '../utils/modalsTreeHelpers';
import { DEFAULT_SHORTCUTS } from '../utils/shortcuts';
import RecoveryModal from './RecoveryModal.svelte';

function lostSession(overrides: Partial<RecoverableSession> = {}): RecoverableSession {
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

function treeWith(recoverable: RecoverableSession[]): TreeResponse {
  return {
    roots: [],
    collapsed: [],
    unread_count: 0,
    projects: [],
    synced_at: '',
    recoverable_sessions: recoverable,
  };
}

async function flushPromises(): Promise<void> {
  for (let i = 0; i < 4; i++) {
    await new Promise((resolve) => setTimeout(resolve, 0));
    flushSync();
  }
}

const SESSIONS = [
  lostSession(),
  lostSession({
    id: 2,
    session_name: 'proj-2',
    profile_id: 'agy',
    profile_detected: false,
    raw_cid: 'cid-2',
    av_session_id: 'antigravity-cli:cid-2',
    restore_command: "agy --resume 'cid-2'",
  }),
  lostSession({
    id: 3,
    session_name: 'notes',
    agent_type: 'other',
    profile_id: '',
    profile_detected: false,
    av_session_id: '',
    raw_cid: '',
    hidden: true,
    launch_command: 'sleep 1000',
    restore_kind: 'shell',
    restore_command: '',
    cwd: '/srv/notes',
  }),
];

describe('RecoveryModal', () => {
  let target: HTMLDivElement;
  let instance: Record<string, unknown> | null = null;

  beforeEach(() => {
    target = document.createElement('div');
    document.body.appendChild(target);
    appStore.setAuthState({ checking: false, authenticated: true });
    appStore.profiles = [
      { id: 'agy', label: 'agy', color: '#1565C0', agent_type: 'agy' },
      { id: 'agy2', label: 'agy2', color: '#E65100', agent_type: 'agy' },
      { id: 'claude', label: 'claude', color: '#D97706', agent_type: 'claude' },
    ];
    appStore.preferences = { ...DEFAULT_PREFERENCES, shortcuts: { ...DEFAULT_SHORTCUTS } };
    appStore.tree = treeWith(SESSIONS);
    appStore.recoveryBannerDismissedKey = '';
    appStore.recoveryModalOpen = true;
  });

  afterEach(() => {
    if (instance) {
      unmount(instance);
      instance = null;
    }
    appStore.recoveryModalOpen = false;
    appStore.recoveryBusy = false;
    appStore.tree = treeWith([]);
    appStore.disconnectSSE();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    target.remove();
  });

  function mountModal(): void {
    instance = mount(RecoveryModal, { target });
    flushSync();
  }

  it('lists lost sessions with what a restore runs, the original command as reference and the scope note', () => {
    vi.stubGlobal('fetch', vi.fn());
    mountModal();

    const rows = target.querySelectorAll('.session-row');
    expect(rows).toHaveLength(3);
    expect(rows[0].textContent).toContain("agy2 --resume 'cid-1'");
    expect(rows[0].textContent).toContain("agy2 -i '实现登录页'");
    expect(rows[2].textContent).toContain('在 /srv/notes 新开 Shell');
    expect(rows[2].textContent).toContain('已收起');
    expect(rows[2].querySelector('select')).toBeNull();
    // The undetected AGY account gets a hint next to its picker.
    expect(rows[1].textContent).toContain('未识别账号');

    const note = target.querySelector('[data-testid="recovery-scope-note"]');
    expect(note?.textContent).toContain('只恢复 Agent 所在的 pane');
    expect(note?.textContent).toContain('滚动历史不会恢复');
    // R3-M-11: nothing is selected until the user picks.
    expect(target.textContent).toContain('已选 0 / 3');
    const dismiss = Array.from(target.querySelectorAll<HTMLButtonElement>('.btn')).find((b) =>
      b.textContent?.includes('忽略所选'),
    );
    expect(dismiss?.disabled).toBe(true);
  });

  it('restores only the checked sessions and sends a changed account', async () => {
    const posts: Record<string, unknown>[] = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.includes('/api/session-archive/restore')) {
        posts.push(JSON.parse(String(init?.body ?? '{}')));
        return new Response(
          JSON.stringify({
            results: [
              { id: 2, ok: true, restore_kind: 'resume', tmux_session_id: '$7' },
              { id: 3, ok: true, restore_kind: 'shell', tmux_session_id: '$8' },
            ],
            restored: 2,
            failed: 0,
          }),
          { status: 200 },
        );
      }
      if (url.includes('/api/tree')) {
        return new Response(JSON.stringify(treeWith([SESSIONS[0]])), { status: 200 });
      }
      return new Response(null, { status: 204 });
    });
    vi.stubGlobal('fetch', fetchMock);
    mountModal();

    const boxes = target.querySelectorAll<HTMLInputElement>('.session-row > input[type="checkbox"]');
    boxes[1].click();
    boxes[2].click();
    flushSync();
    expect(target.textContent).toContain('已选 2 / 3');

    const select = target.querySelector<HTMLSelectElement>('#recovery-profile-2');
    expect(select).not.toBeNull();
    select!.value = 'agy2';
    select!.dispatchEvent(new Event('change', { bubbles: true }));
    flushSync();

    const restoreSelected = Array.from(target.querySelectorAll<HTMLButtonElement>('.btn')).find((b) =>
      b.textContent?.includes('恢复所选'),
    );
    restoreSelected!.click();
    await flushPromises();

    expect(posts).toEqual([{ ids: [2, 3], profiles: { '2': 'agy2' } }]);
    expect(appStore.recoveryModalOpen).toBe(false);
    expect(appStore.toastMessage).toBe('已恢复 2 个会话');
  });

  it('keeps failed sessions selected and shows the server error', async () => {
    const posts: Record<string, unknown>[] = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.includes('/api/session-archive/restore')) {
        posts.push(JSON.parse(String(init?.body ?? '{}')));
        return new Response(
          JSON.stringify({
            results: [
              { id: 1, ok: true, tmux_session_id: '$7' },
              { id: 2, ok: true, tmux_session_id: '$8' },
              { id: 3, ok: false, error: 'tmux new-session failed' },
            ],
            restored: 2,
            failed: 1,
          }),
          { status: 200 },
        );
      }
      if (url.includes('/api/tree')) {
        return new Response(JSON.stringify(treeWith([SESSIONS[2]])), { status: 200 });
      }
      return new Response(null, { status: 204 });
    });
    vi.stubGlobal('fetch', fetchMock);
    mountModal();

    const restoreAll = target.querySelector<HTMLButtonElement>('.btn.primary');
    restoreAll!.click();
    await flushPromises();

    expect(posts).toEqual([{ all: true }]);
    expect(appStore.recoveryModalOpen).toBe(true);
    expect(target.querySelector('[role="alert"]')?.textContent).toContain(
      'notes: tmux new-session failed',
    );
    expect(target.querySelectorAll('.session-row')).toHaveLength(1);
    expect(target.textContent).toContain('已选 1 / 1');
  });

  describe('R4F-17: a session restored without everything it had', () => {
    const raw = 'move workspace membership to $7: database is locked';

    function stubRestore(results: unknown[], remaining: RecoverableSession[]): void {
      vi.stubGlobal(
        'fetch',
        vi.fn(async (input: RequestInfo | URL) => {
          const url = String(input);
          if (url.includes('/api/session-archive/restore')) {
            return new Response(JSON.stringify({ results, restored: 1, failed: 0 }), { status: 200 });
          }
          if (url.includes('/api/tree')) {
            return new Response(JSON.stringify(treeWith(remaining)), { status: 200 });
          }
          return new Response(null, { status: 204 });
        }),
      );
    }
    const warnings = () => target.querySelector('[data-testid="recovery-warnings"]');
    const button = (label: string) =>
      Array.from(target.querySelectorAll<HTMLButtonElement>('.btn')).find((b) => b.textContent?.includes(label))!;

    it('says so in the dialog, which stays open until it is read', async () => {
      stubRestore([{ id: 1, ok: true, tmux_session_id: '$7', warnings: [raw] }], []);
      mountModal();
      button('全部恢复').click();
      await flushPromises();

      expect(appStore.recoveryModalOpen).toBe(true);
      expect(warnings()?.textContent).toContain('已经恢复');
      expect(warnings()?.querySelector('li')?.textContent).toBe('proj-1：没有回到原来的工作区，可在会话菜单里重新加入');
      expect(warnings()?.querySelector('details')?.textContent).toContain(raw);
      // Not a failure: no error box, no error strip.
      expect(target.querySelector('.error-box')).toBeNull();
      expect(appStore.actionError).toBe('');
      expect(target.querySelector('[data-testid="recovery-scope-note"]')).toBeNull();

      button('知道了').click();
      flushSync();
      expect(appStore.recoveryModalOpen).toBe(false);
    });

    it('shows them next to failures', async () => {
      stubRestore(
        [
          { id: 1, ok: true, tmux_session_id: '$7', warnings: [raw] },
          { id: 2, ok: false, error: 'tmux new-session failed' },
        ],
        [SESSIONS[1]],
      );
      mountModal();
      button('全部恢复').click();
      await flushPromises();
      expect(target.querySelector('.error-box')?.textContent).toBe('proj-2: tmux new-session failed');
      expect(warnings()?.textContent).not.toContain('tmux new-session failed');
      button('知道了').click();
      flushSync();
      expect(warnings()).toBeNull();
      expect(appStore.recoveryModalOpen).toBe(true);
    });

    it('offers them from the toast when restored from the banner', async () => {
      stubRestore([{ id: 1, ok: true, tmux_session_id: '$7', warnings: [raw] }], []);
      appStore.recoveryModalOpen = false;
      await appStore.restoreRecoverableSessions({ all: true });
      expect(appStore.toastMessage).toContain('1 个会话有部分信息没有恢复');
      expect(appStore.toastAction?.label).toBe('查看');
      appStore.runToastAction();
      mountModal();
      expect(appStore.recoveryModalOpen).toBe(true);
      expect(warnings()?.textContent).toContain('proj-1');
      appStore.closeRecoveryModal();
      expect(appStore.recoveryWarnings).toEqual([]);
    });
  });

  it('dismisses the checked sessions only after a second confirmation that shows the count (R3-M-11)', async () => {
    const posts: Record<string, unknown>[] = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.includes('/api/session-archive/dismiss')) {
        posts.push(JSON.parse(String(init?.body ?? '{}')));
        return new Response(JSON.stringify({ dismissed: 1 }), { status: 200 });
      }
      if (url.includes('/api/tree')) {
        return new Response(JSON.stringify(treeWith(SESSIONS.slice(0, 2))), { status: 200 });
      }
      return new Response(null, { status: 204 });
    });
    vi.stubGlobal('fetch', fetchMock);
    mountModal();

    const boxes = target.querySelectorAll<HTMLInputElement>('.session-row > input[type="checkbox"]');
    boxes[2].click();
    flushSync();
    const dismiss = () =>
      Array.from(target.querySelectorAll<HTMLButtonElement>('.btn')).find((b) =>
        b.textContent?.includes('忽略所选'),
      )!;
    expect(dismiss().textContent).toContain('忽略所选（1）');
    dismiss().click();
    await flushPromises();
    // Nothing sent yet: a confirmation with the count, focused on 取消.
    expect(posts).toEqual([]);
    const confirm = target.querySelector('[data-testid="recovery-dismiss-confirm"]');
    expect(confirm?.textContent).toContain('确定忽略所选的 1 个会话');
    expect(document.activeElement?.textContent?.trim()).toBe('取消');

    // 取消 backs out.
    (document.activeElement as HTMLButtonElement).click();
    flushSync();
    expect(target.querySelector('[data-testid="recovery-dismiss-confirm"]')).toBeNull();
    expect(posts).toEqual([]);

    // Esc takes back the confirmation first; the dialog itself stays open.
    dismiss().click();
    await flushPromises();
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
    flushSync();
    expect(target.querySelector('[data-testid="recovery-dismiss-confirm"]')).toBeNull();
    expect(appStore.recoveryModalOpen).toBe(true);
    expect(posts).toEqual([]);

    // Changing the selection withdraws a pending confirmation.
    dismiss().click();
    await flushPromises();
    boxes[1].click();
    flushSync();
    expect(target.querySelector('[data-testid="recovery-dismiss-confirm"]')).toBeNull();
    boxes[1].click();
    flushSync();

    dismiss().click();
    await flushPromises();
    Array.from(target.querySelectorAll<HTMLButtonElement>('.dismiss-confirm .btn'))
      .find((b) => b.textContent?.includes('确认忽略 1 个'))!
      .click();
    await flushPromises();

    expect(posts).toEqual([{ ids: [3] }]);
    expect(target.querySelectorAll('.session-row')).toHaveLength(2);
  });
});

describe('recovery banner state and auto-restore preference', () => {
  afterEach(() => {
    appStore.tree = treeWith([]);
    appStore.recoveryBannerDismissedKey = '';
  });

  it('shows the banner for recoverable sessions until dismissed, and again for new ones', () => {
    appStore.tree = treeWith([lostSession({ id: 4 })]);
    flushSync();
    expect(appStore.showRecoveryBanner).toBe(true);
    appStore.dismissRecoveryBanner();
    flushSync();
    expect(appStore.showRecoveryBanner).toBe(false);
    appStore.tree = treeWith([lostSession({ id: 4 }), lostSession({ id: 5 })]);
    flushSync();
    expect(appStore.showRecoveryBanner).toBe(true);
    appStore.tree = treeWith([]);
    flushSync();
    expect(appStore.showRecoveryBanner).toBe(false);
  });

  it('defaults auto-restore to off and saves it like other preferences', () => {
    expect(DEFAULT_PREFERENCES.auto_restore_sessions).toBe(false);
    const baseline = { ...DEFAULT_PREFERENCES, shortcuts: { ...DEFAULT_SHORTCUTS } };
    expect(diffPreferences(baseline, { ...baseline, auto_restore_sessions: true })).toEqual({
      auto_restore_sessions: true,
    });
  });
});
